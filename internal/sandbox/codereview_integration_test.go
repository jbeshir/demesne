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

// depsFixturePlantedFile is the file whose head version misuses the bumped
// dependency.
const depsFixturePlantedFile = "limit.go"

// depsFixtureModule and the versions are the real, small and stable module
// the dependency fixture bumps.
const (
	depsFixtureModule = "golang.org/x/time"
	depsFixtureFrom   = "v0.5.0"
	depsFixtureTo     = "v0.6.0"
)

// depsFixtureScript builds a git repository at /out/fixture: main holds a
// Throttle that waits on a golang.org/x/time/rate limiter with burst 1 and
// returns Wait's error; branch feature (checked out) bumps the module to
// v0.6.0, sets the burst to 0 and discards Wait's error. The rate docs say
// a zero burst allows no events (the limit is not Inf) and Wait fails when
// n exceeds the burst, so every Wait fails at once, throttling is gone and
// the error is swallowed: two defects in one file.
const depsFixtureScript = `set -eu
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.com
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.com
git init -q -b main /out/fixture
cd /out/fixture
printf 'module example.com/limit\n\ngo 1.22\n\nrequire golang.org/x/time v0.5.0\n' > go.mod
cat > go.sum <<'EOF'
golang.org/x/time v0.5.0 h1:o7cqy6amK/52YcAKIPlM3a+Fpj35zvRj2TP+e1xFSfk=
golang.org/x/time v0.5.0/go.mod h1:3BpzKBy/shNhVucY/MWOyx10tF3SFh9QdLuxbVysPQM=
EOF
cat > limit.go <<'EOF'
// Package limit runs work at a bounded rate.
package limit

import (
	"context"
	"time"

	"golang.org/x/time/rate"
)

// Throttle calls fn n times, at most once per interval, and stops early
// when ctx is done.
func Throttle(ctx context.Context, interval time.Duration, n int, fn func()) error {
	l := rate.NewLimiter(rate.Every(interval), 1)
	for i := 0; i < n; i++ {
		if err := l.Wait(ctx); err != nil {
			return err
		}
		fn()
	}
	return nil
}
EOF
git add go.mod go.sum limit.go
git commit -q -m "Add Throttle"
git checkout -q -b feature
printf 'module example.com/limit\n\ngo 1.22\n\nrequire golang.org/x/time v0.6.0\n' > go.mod
cat > go.sum <<'EOF'
golang.org/x/time v0.6.0 h1:eTDhh4ZXt5Qf0augr54TN6suAUudPcawVZeIAPU7D4U=
golang.org/x/time v0.6.0/go.mod h1:3BpzKBy/shNhVucY/MWOyx10tF3SFh9QdLuxbVysPQM=
EOF
cat > limit.go <<'EOF'
// Package limit runs work at a bounded rate.
package limit

import (
	"context"
	"time"

	"golang.org/x/time/rate"
)

// Throttle calls fn n times, at most once per interval.
func Throttle(ctx context.Context, interval time.Duration, n int, fn func()) error {
	l := rate.NewLimiter(rate.Every(interval), 0)
	for i := 0; i < n; i++ {
		_ = l.Wait(ctx)
		fn()
	}
	return nil
}
EOF
git commit -q -am "Bump x/time and simplify Throttle"
echo FIXTURE_OK`

// TestRunner_Integration_CodeReviewDependencyDocs runs a standard review of
// a fixture whose feature branch bumps golang.org/x/time and misuses its
// rate limiter. TestRunner_Integration_CodeReviewQuick does not exercise
// go mod download (its go.mod has no requires, so deps.sh resolves
// nothing); this test does: prepare must resolve the bumped module into
// the review's module cache through the package-manager egress, and the
// bump must trigger a docs research job (open egress, isolated) whose cost
// rolls into the review's total_usage_usd.
//
// Slow: builds the review image on first use, runs research sandboxes and
// makes real Anthropic API round-trips. Model output varies, so it asserts
// only that some finding lands on the planted file and that the docs
// fetch was attempted; a failed docs job is logged, not asserted, but an
// ok one must have placed its documents and listed them in
// meta/context.md.
func TestRunner_Integration_CodeReviewDependencyDocs(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for code review integration tests")
	runner := codeReviewIntegrationRunner(t, oauthToken)

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()

	fixture, err := runner.RunScript(ctx, ScriptRequest{Command: depsFixtureScript, Image: imageGo, Egress: EgressNone})
	require.NoError(t, err)
	require.Equal(t, 0, fixture.ExitCode, "stdout=%q stderr=%q", fixture.Stdout, fixture.Stderr)
	require.Contains(t, fixture.Stdout, "FIXTURE_OK")

	res, err := runner.CodeReview(ctx, CodeReviewRequest{
		Repo:      filepath.Join(fixture.OutputPath, fixtureRepoDir),
		Mode:      codereview.ModeStandard,
		FetchDocs: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "review=%q", res.Review)

	var prepared codereview.Prepared
	readOutputJSON(t, res.OutputPath, "prepare.json", &prepared)
	assertModuleResolved(t, prepared)

	var summary codereview.Summary
	readOutputJSON(t, res.OutputPath, "review.json", &summary)
	results, ok := readResultsFile(res.OutputPath)
	require.True(t, ok, "results.json missing or invalid")
	reviewDir := reviewPaths(runner.cfg.OutputRoot,
		sandboxLayout{jobID: res.JobID, workspaceHost: filepath.Join(runner.cfg.OutputRoot, string(res.JobID), "workspace")},
		codeReviewSpec{}).ReviewHost
	assertDocsFetched(t, summary.Docs, results, reviewDir)

	var findings []codereview.Finding
	readOutputJSON(t, res.OutputPath, "findings.json", &findings)
	assert.True(t, anyFindingOn(findings, depsFixturePlantedFile),
		"no finding on %s: %+v", depsFixturePlantedFile, findings)

	assert.Equal(t, ToolSandboxCodeReview, results.Tool)
	assert.GreaterOrEqual(t, results.TotalUsageUSD, results.OwnUsageUSD)
}

// assertModuleResolved checks that prepare downloaded the bumped module
// into the module cache and recorded the bump.
func assertModuleResolved(t *testing.T, prepared codereview.Prepared) {
	t.Helper()
	assert.Equal(t, codereview.DependencyOK, depStatus(prepared, "go"), "dependencies: %+v", prepared.Dependencies)
	installed := false
	for _, gi := range prepared.ExternalSymbols.Go {
		if gi.Module == depsFixtureModule && gi.Version == depsFixtureTo && gi.Installed {
			installed = true
		}
	}
	assert.True(t, installed, "%s@%s not in the module cache: %+v",
		depsFixtureModule, depsFixtureTo, prepared.ExternalSymbols.Go)
	assert.Contains(t, prepared.ExternalSymbols.ManifestChanges, codereview.ManifestChange{
		File: "go.mod", Name: depsFixtureModule, Before: depsFixtureFrom, After: depsFixtureTo,
	})
}

// depStatus is how prepare resolved ecosystem eco, or "" when it did not
// record it.
func depStatus(prepared codereview.Prepared, eco string) codereview.DependencyState {
	for _, d := range prepared.Dependencies {
		if d.Ecosystem == eco {
			return d.Status
		}
	}
	return ""
}

// assertDocsFetched checks that the bump planned a docs job for the module,
// and that every ok job ran as a child of the review and placed sourced
// documents in reviewDir's docs/ that meta/context.md lists.
func assertDocsFetched(t *testing.T, docs codereview.DocsReport, results Results, reviewDir string) {
	t.Helper()
	require.NotEmpty(t, docs.Jobs, "no docs job recorded; skipped: %+v", docs.Skipped)
	assert.Contains(t, docs.Jobs[0].Subject, depsFixtureModule)
	for _, job := range docs.Jobs {
		if job.Status == codereview.DocJobFailed {
			t.Logf("docs job %s (%s) failed: %s", job.Name, job.Subject, job.Error)
			continue
		}
		assert.NotEmpty(t, job.Files, "docs job %s", job.Name)
		for _, f := range job.Files {
			assert.NotEmpty(t, f.Sources, "%s has no source", f.Path)
		}
		if job.Status != codereview.DocJobOK {
			continue
		}
		assert.Contains(t, results.Children, job.Name, "docs job %s not in results.json children", job.Name)
		stageContext, err := os.ReadFile(filepath.Join(reviewDir, "meta", "context.md"))
		require.NoError(t, err)
		for _, f := range job.Files {
			assert.FileExists(t, filepath.Join(reviewDir, filepath.FromSlash(f.Path)))
			assert.Contains(t, string(stageContext), "`"+f.Path+"`", "meta/context.md does not list %s", f.Path)
		}
	}
}
