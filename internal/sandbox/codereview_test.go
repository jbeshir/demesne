package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/agents"
	"github.com/jbeshir/demesne/internal/codereview"
)

// Model aliases used by the review tests.
const (
	testModelOpus   = "opus"
	testModelSonnet = "sonnet"
)

func TestSandboxExecutor_CommandShape(t *testing.T) {
	got := invocationCommand(codereview.Invocation{
		Dir:    "/tmp/stages/generalist",
		Argv:   []string{"claude", "-p", "it's a prompt"},
		Stdout: "/out/stages/generalist/transcript.jsonl",
		Stderr: "/out/stages/generalist/stderr.log",
	})
	assert.Equal(t,
		"mkdir -p '/tmp/stages/generalist' '/out/stages/generalist' '/out/stages/generalist' && "+
			"cd '/tmp/stages/generalist' && 'claude' '-p' 'it'\\''s a prompt' "+
			"> '/out/stages/generalist/transcript.jsonl' 2> '/out/stages/generalist/stderr.log'",
		got)
}

func TestHostCodeReviewSpec_ValidatesRepo(t *testing.T) {
	allowed := t.TempDir()
	repo := filepath.Join(allowed, "myrepo")
	require.NoError(t, os.Mkdir(repo, 0o750))
	file := filepath.Join(allowed, "notes.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	r := NewRunner(Config{AllowedPaths: []string{allowed}, OutputRoot: t.TempDir()})

	_, err := r.hostCodeReviewSpec(CodeReviewRequest{Repo: t.TempDir()})
	require.ErrorIs(t, err, ErrPathNotAllowed)

	_, err = r.hostCodeReviewSpec(CodeReviewRequest{Repo: file})
	require.ErrorIs(t, err, ErrRepoNotDirectory)

	spec, err := r.hostCodeReviewSpec(CodeReviewRequest{
		Repo: repo, Base: "main", Model: testModelOpus, Instructions: "CLAUDE.md", Design: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "/in/myrepo", spec.repoSandbox)
	assert.Equal(t, repo, spec.repoIdentity)
	assert.Equal(t, EgressPackageManagers, spec.agent.egress)
	assert.Equal(t, ToolSandboxCodeReview, spec.agent.tool)
	assert.Equal(t, []string{repo}, spec.agent.directories)
	assert.Equal(t, testModelOpus, spec.agent.model)
	assert.Equal(t, codereview.Request{
		Mode: codereview.ModeStandard, Base: "main", Instructions: "CLAUDE.md", Design: true,
	}, spec.review)
}

func TestHostCodeReviewSpec_RejectsBadRequest(t *testing.T) {
	repo := t.TempDir()
	r := NewRunner(Config{AllowedPaths: []string{repo}, OutputRoot: t.TempDir()})

	_, err := r.hostCodeReviewSpec(CodeReviewRequest{Repo: repo, Mode: "thorough"})
	require.ErrorIs(t, err, codereview.ErrUnknownMode)

	_, err = r.hostCodeReviewSpec(CodeReviewRequest{Repo: repo, Base: "--output=/tmp/x"})
	require.ErrorIs(t, err, codereview.ErrInvalidRevision)

	_, err = r.StartCodeReview(CodeReviewRequest{Repo: repo, Instructions: "../CLAUDE.md"}, nil)
	require.ErrorIs(t, err, codereview.ErrInvalidInstructionsPath)

	_, err = r.StartCodeReview(CodeReviewRequest{Repo: repo, References: []string{"ftp://example.com/x"}}, nil)
	require.ErrorIs(t, err, codereview.ErrInvalidReference)
}

func TestHostCodeReviewSpec_ForwardsReferencesAndDeepMode(t *testing.T) {
	repo := t.TempDir()
	r := NewRunner(Config{AllowedPaths: []string{repo}, OutputRoot: t.TempDir()})
	refs := []string{"docs/api.md", "https://example.com/spec"}

	spec, err := r.hostCodeReviewSpec(CodeReviewRequest{Repo: repo, Mode: codereview.ModeDeep, References: refs})
	require.NoError(t, err)
	assert.Equal(t, codereview.ModeDeep, spec.review.Mode)
	assert.Equal(t, refs, spec.review.References)
}

func TestStdoutBasenameForTool_CodeReview(t *testing.T) {
	assert.Equal(t, codereview.ProgressLogName, stdoutBasenameForTool(ToolSandboxCodeReview))
}

func TestReviewPaths_StagesOutsideWorkspace(t *testing.T) {
	layout := sandboxLayout{jobID: "job-1", workspaceHost: "/host/ws", outHost: "/host/out"}
	paths := reviewPaths("/host/root", layout, codeReviewSpec{repoSandbox: "/in/repo", repoIdentity: "/src/repo"})
	assert.Equal(t, codereview.Paths{
		ReviewSandbox:    "/workspace/.demesne/job-1/review",
		ReviewHost:       "/host/ws/.demesne/job-1/review",
		OutSandbox:       "/out",
		OutHost:          "/host/out",
		CacheHost:        "/host/root/code-review-cache",
		StageWorkSandbox: reviewStagesSandbox,
		RepoSandbox:      "/in/repo",
		RepoIdentity:     "/src/repo",
	}, paths)
	assert.False(t, strings.HasPrefix(paths.StageWorkSandbox, mountWorkspace+"/"))
}

func TestGeneralistModel_OverrideVsTier(t *testing.T) {
	assert.Equal(t, agents.ModelName(""), generalistModel("", testModelSonnet),
		"no requested model leaves the mode's tier")
	assert.Equal(t, agents.ModelName(testModelOpus), generalistModel(testModelOpus, testModelOpus))
}

func TestHeadReview(t *testing.T) {
	short := "# Code review\n"
	assert.Equal(t, short, headReview(short))

	long := strings.Repeat("a", reviewResultLimit-1) + "é" + "tail"
	got := headReview(long)
	assert.True(t, strings.HasSuffix(got, reviewTruncationMarker))
	kept := strings.TrimSuffix(got, reviewTruncationMarker)
	assert.Equal(t, strings.Repeat("a", reviewResultLimit-1), kept, "cut backs off the split rune")
}

func TestCodeReviewSummary(t *testing.T) {
	res := CodeReviewResult{
		Findings: []codereview.Finding{{ID: "F1"}, {ID: "F2"}},
		Summary:  codereview.Summary{Mode: codereview.ModeQuick},
		Review:   "# Code review\n",
	}
	assert.Equal(t,
		"2 findings (quick mode); full results in output_dir/findings.json and REVIEW.md\n---\n# Code review\n",
		codeReviewSummary(res))
}

func TestCollectRunUsage_WritesResultsAndCopiesUsage(t *testing.T) {
	results := t.TempDir()
	out := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(results, "usage.json"), []byte(`{"cost_usd":0.25}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(results, "usage.jsonl"), []byte(
		`{"model":"claude-opus","input":10,"output":5,"cache_creation":0,"cache_read":30}`+"\n"), 0o600))
	writeChildResults(t, out, testChildAlpha, 0.5)
	layout := sandboxLayout{jobID: "job-usage", outHost: out, resultsHost: results}

	usage := collectRunUsage(layout, ToolSandboxCodeReview, 1)

	assert.InDelta(t, 0.25, usage.CostUSD, 1e-9)
	assert.InDelta(t, 0.75, usage.TotalUsageUSD, 1e-9)
	assert.Equal(t, map[string]TokenTotals{"claude-opus": {Input: 10, Output: 5, CacheRead: 30}}, usage.PerModelTokens)
	assert.Contains(t, usage.UsageSummary, "cache-read 75%")
	assert.FileExists(t, filepath.Join(out, "usage.json"))
	assert.FileExists(t, filepath.Join(out, "usage.jsonl"))
	written, ok := readResultsFile(out)
	require.True(t, ok)
	assert.Equal(t, ToolSandboxCodeReview, written.Tool)
	assert.Equal(t, 1, written.ExitCode)
	assert.InDelta(t, 0.25, written.OwnUsageUSD, 1e-9)
}

func TestRunAgent_RejectsBlankPrompt(t *testing.T) {
	r := NewRunner(Config{OutputRoot: t.TempDir()})
	_, err := r.runAgent(context.Background(), internalAgentSpec{prompt: " \n\t", tool: ToolSandboxAgent})
	require.EqualError(t, err, "prompt is required")
}

func TestLaunchedSandbox_EnvForCarriesAgentEnvOnlyWhenAsked(t *testing.T) {
	sb := launchedSandbox{env: map[string]string{"AGENT_TOKEN": "synthetic"}}
	assert.Equal(t, sb.env, sb.envFor(true))
	assert.Nil(t, sb.envFor(false))
}
