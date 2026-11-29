//go:build integration

package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	// Side-effect: register the claude-code agent and the anthropic + mcp proxies.
	_ "github.com/jbeshir/demesne/internal/agents/anthropic"
	"github.com/jbeshir/demesne/internal/codereview"
	_ "github.com/jbeshir/demesne/internal/proxies/anthropic"
	_ "github.com/jbeshir/demesne/internal/proxies/mcp"
)

// fixtureRepoDir is the fixture repository's directory in the fixture
// script's /out.
const fixtureRepoDir = "fixture"

// fixturePlantedFile is the file whose head version carries the planted bug.
const fixturePlantedFile = "sum.go"

// fixtureScript builds a git repository at /out/fixture: main holds a
// correct Sum; branch feature (checked out) changes its loop to start at 1
// and run to len(xs) inclusive, which skips the first element and indexes
// out of range.
const fixtureScript = `set -eu
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.com
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.com
git init -q -b main /out/fixture
cd /out/fixture
printf 'module example.com/sum\n\ngo 1.22\n' > go.mod
cat > sum.go <<'EOF'
// Package sum adds up integers.
package sum

// Sum returns the sum of xs.
func Sum(xs []int) int {
	total := 0
	for i := 0; i < len(xs); i++ {
		total += xs[i]
	}
	return total
}
EOF
git add go.mod sum.go
git commit -q -m "Add Sum"
git checkout -q -b feature
sed -i 's/i := 0; i < len(xs); i++/i := 1; i <= len(xs); i++/' sum.go
grep -q 'i <= len(xs)' sum.go
git commit -q -am "Rework the Sum loop"
echo FIXTURE_OK`

// TestRunner_Integration_CodeReviewQuick runs a quick review of a fixture
// repository whose feature branch plants an off-by-one bug. No base is
// given, so the review diffs against the merge-base with main.
//
// Slow: builds the review image on first use and makes a real Anthropic
// API round-trip.
func TestRunner_Integration_CodeReviewQuick(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for code review integration tests")
	runner := codeReviewIntegrationRunner(t, oauthToken)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	fixture, err := runner.RunScript(ctx, ScriptRequest{Command: fixtureScript, Image: imageGo, Egress: EgressNone})
	require.NoError(t, err)
	require.Equal(t, 0, fixture.ExitCode, "stdout=%q stderr=%q", fixture.Stdout, fixture.Stderr)
	require.Contains(t, fixture.Stdout, "FIXTURE_OK")

	res, err := runner.CodeReview(ctx, CodeReviewRequest{
		Repo: filepath.Join(fixture.OutputPath, fixtureRepoDir),
		Mode: codereview.ModeQuick,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "review=%q", res.Review)

	var findings []codereview.Finding
	readOutputJSON(t, res.OutputPath, "findings.json", &findings)
	require.NotEmpty(t, findings, "review=%q", res.Review)
	assert.True(t, anyFindingOn(findings, fixturePlantedFile), "no finding on %s: %+v", fixturePlantedFile, findings)

	review, err := readOutputFile(res.OutputPath, "REVIEW.md")
	require.NoError(t, err)
	assert.NotEmpty(t, review)

	var prepared codereview.Prepared
	readOutputJSON(t, res.OutputPath, "prepare.json", &prepared)
	assert.NotEmpty(t, prepared.BaseSHA)
	assert.NotEqual(t, prepared.BaseSHA, prepared.HeadSHA)

	results, ok := readResultsFile(res.OutputPath)
	require.True(t, ok, "results.json missing or invalid")
	assert.Equal(t, ToolSandboxCodeReview, results.Tool)
}

// codeReviewIntegrationRunner builds a claude-code Runner whose output
// root is also its only allowed mount root, so a fixture repository a
// script writes to its /out can be reviewed.
func codeReviewIntegrationRunner(t *testing.T, oauthToken string) *Runner {
	t.Helper()
	domain := os.Getenv("OPEN_SANDBOX_DOMAIN")
	apiKey := os.Getenv("OPEN_SANDBOX_API_KEY")
	require.NotEmpty(t, domain, "OPEN_SANDBOX_DOMAIN is required for integration tests")
	require.NotEmpty(t, apiKey, "OPEN_SANDBOX_API_KEY is required for integration tests")
	outRoot := t.TempDir()
	return NewRunner(Config{
		ClaudeCodeEnabled:    true,
		AllowedPaths:         []string{outRoot},
		OutputRoot:           outRoot,
		OpenSandboxDomain:    domain,
		OpenSandboxProtocol:  envOr("OPEN_SANDBOX_PROTOCOL", "http"),
		OpenSandboxAPIKey:    apiKey,
		ClaudeCodeOAuthToken: oauthToken,
	})
}

// readOutputJSON decodes the JSON file base in the output directory dir
// into v.
func readOutputJSON(t *testing.T, dir, base string, v any) {
	t.Helper()
	data, err := readOutputFile(dir, base)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, v), "%s: %s", base, data)
}

// anyFindingOn reports whether some finding is on the repo-relative file p.
func anyFindingOn(findings []codereview.Finding, p string) bool {
	for _, f := range findings {
		if f.Path == p {
			return true
		}
	}
	return false
}
