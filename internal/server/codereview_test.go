package server

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/codereview"
	"github.com/jbeshir/demesne/internal/sandbox"
)

const (
	testRepo          = "/src/repo"
	testReferenceFile = "docs/api.md"
	bgCodeReviewJobID = "bg-review-job"
)

func TestHandleSandboxCodeReview_Blocking(t *testing.T) {
	findings := []codereview.Finding{{ID: "F1", Title: "off by one", Path: "sum.go", LineStart: 3, LineEnd: 3,
		Kind: codereview.KindDefect, Finders: []string{"generalist#1"}}}
	r := &fakeRunner{codeReviewRes: sandbox.CodeReviewResult{
		JobID: "job-r", OutputPath: "/out/job-r", Findings: findings,
		Summary: codereview.Summary{
			Mode: codereview.ModeQuick, BaseSHA: "b", HeadSHA: "h",
			FailedStages: []codereview.StageFailure{{ID: "design", Error: "exit 1"}},
		},
		Review: "# Code review\n", CostUSD: 0.2, TotalUsageUSD: 0.2,
	}}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{
		paramRepo: testRepo, paramBase: "main", paramHead: "feature", paramMode: "quick",
		paramModel: testModelSonnet, paramInstructions: "CLAUDE.md", paramDesign: false,
		paramFetchDocs: false,
	}))
	require.NoError(t, err)
	require.False(t, res.IsError, msgUnexpectedErr, resultText(t, res))

	assert.Equal(t, 1, r.codeReviewCalls)
	assert.Equal(t, sandbox.CodeReviewRequest{
		Repo: testRepo, Base: "main", Head: "feature", Mode: codereview.ModeQuick,
		Model: testModelSonnet, Instructions: "CLAUDE.md", Design: false,
	}, r.gotCodeReviewReq)
	out := resultStructured[codeReviewOutput](t, res)
	assert.Equal(t, findings, out.Findings)
	assert.Equal(t, "quick", out.Mode)
	assert.Equal(t, "h", out.HeadSHA)
	assert.Equal(t, []codereview.StageFailure{{ID: "design", Error: "exit 1"}}, out.FailedStages)
	assert.Equal(t, "# Code review\n", out.Review)
	assert.Contains(t, resultText(t, res), "findings: 1")
}

func TestHandleSandboxCodeReview_Defaults(t *testing.T) {
	r := &fakeRunner{}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{paramRepo: testRepo}))
	require.NoError(t, err)
	require.False(t, res.IsError, msgUnexpectedErr, resultText(t, res))
	assert.Equal(t, sandbox.CodeReviewRequest{
		Repo: testRepo, Mode: codereview.ModeStandard, Design: true, FetchDocs: true,
	}, r.gotCodeReviewReq)
	assert.Equal(t, []codereview.Finding{}, resultStructured[codeReviewOutput](t, res).Findings)
}

func TestHandleSandboxCodeReview_Background(t *testing.T) {
	r := &fakeRunner{startCodeReviewJobID: bgCodeReviewJobID}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{
		paramRepo: testRepo, paramBackground: true,
	}))
	require.NoError(t, err)
	require.False(t, res.IsError, msgUnexpectedErr, resultText(t, res))
	assert.Equal(t, 1, r.startCodeReviewCalls)
	assert.Equal(t, 0, r.codeReviewCalls)
	assert.Equal(t, testRepo, r.gotStartCodeReviewReq.Repo)
	out := resultStructured[jobStartedOutput](t, res)
	assert.Equal(t, bgCodeReviewJobID, out.JobID)
	assert.Equal(t, statusRunning, out.Status)
}

func TestHandleSandboxCodeReview_BackgroundRejected(t *testing.T) {
	r := &fakeRunner{startCodeReviewErr: sandbox.ErrRepoNotDirectory}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{
		paramRepo: testRepo, paramBackground: true,
	}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), sandbox.ErrRepoNotDirectory.Error())
}

func TestHandleSandboxCodeReview_MissingRepo(t *testing.T) {
	r := &fakeRunner{}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{paramRepo: ""}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Equal(t, 0, r.codeReviewCalls)
}

func TestHandleSandboxCodeReview_UnknownMode(t *testing.T) {
	r := &fakeRunner{}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{
		paramRepo: testRepo, paramMode: "exhaustive",
	}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), codereview.ErrUnknownMode.Error())
	assert.Equal(t, 0, r.codeReviewCalls)
	assert.Equal(t, 0, r.startCodeReviewCalls)
}

func TestHandleSandboxCodeReview_RunnerError(t *testing.T) {
	r := &fakeRunner{codeReviewErr: errors.New(testError)}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{paramRepo: testRepo}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), testError)
}

func TestCodeReviewModelEnum(t *testing.T) {
	available := []sandbox.AgentOption{{Name: agentNameClaudeCode, Models: []string{testModelSonnet, testModelHaiku}}}
	s := NewServer(&fakeRunner{available: available})

	models, ok := toolEnumStrings(t, s, sandbox.ToolSandboxCodeReview, paramModel)
	require.True(t, ok)
	assert.Equal(t, []string{testModelSonnet, testModelHaiku}, models)

	modes, ok := toolEnumStrings(t, s, sandbox.ToolSandboxCodeReview, paramMode)
	require.True(t, ok)
	assert.Equal(t, []string{"quick", "standard", "deep"}, modes)
}

func TestCodeReviewRepoDescriptionReflectsAllowlist(t *testing.T) {
	s := NewServer(&fakeRunner{allowedPaths: []string{"/srv/code"}})
	assert.Contains(t, toolPropDescription(t, s, sandbox.ToolSandboxCodeReview, paramRepo), "`/srv/code`")
}

func TestHandleSandboxCodeReview_ReferencesForwardedAndDeepModeAccepted(t *testing.T) {
	r := &fakeRunner{}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{
		paramRepo: testRepo, paramMode: "deep",
		paramReferences: []any{testReferenceFile, "https://example.com/spec"},
	}))
	require.NoError(t, err)
	require.False(t, res.IsError, msgUnexpectedErr, resultText(t, res))
	assert.Equal(t, sandbox.CodeReviewRequest{
		Repo: testRepo, Mode: codereview.ModeDeep, Design: true,
		References: []string{testReferenceFile, "https://example.com/spec"}, FetchDocs: true,
	}, r.gotCodeReviewReq)
}

func TestHandleSandboxCodeReview_ReferencesMustBeStrings(t *testing.T) {
	r := &fakeRunner{}
	s := NewServer(r)

	res, err := s.handleSandboxCodeReview(context.Background(), newRequest(map[string]any{
		paramRepo: testRepo, paramReferences: []any{testReferenceFile, 3},
	}))
	require.NoError(t, err)
	require.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), "references[1] is not a string")
	assert.Zero(t, r.codeReviewCalls)
}

func TestCodeReviewFetchDocsParamDefaultsTrue(t *testing.T) {
	s := NewServer(&fakeRunner{})
	st, ok := s.mcpServer.ListTools()[sandbox.ToolSandboxCodeReview]
	require.True(t, ok)
	prop, ok := st.Tool.InputSchema.Properties[paramFetchDocs].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "boolean", prop["type"])
	assert.Equal(t, true, prop["default"])
	assert.Equal(t, sandbox.FetchDocsDescription, prop["description"])
}
