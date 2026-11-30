package sandbox

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/codereview"
)

const testReviewRepoPath = "/workspace/repo"

// newReviewWorkspace returns a host workspace holding a repo directory, a
// regular file and a symlink to a directory outside the workspace.
func newReviewWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "repo", "sub"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(ws, "escape")))
	return ws
}

func TestChildReviewPath(t *testing.T) {
	ws := newReviewWorkspace(t)
	tests := []struct {
		name        string
		path        string
		wantSandbox string
		wantHost    string
		wantErr     error
	}{
		{name: "repo", path: testReviewRepoPath, wantSandbox: testReviewRepoPath,
			wantHost: filepath.Join(ws, "repo")},
		{name: "trailing slash", path: "/workspace/repo/", wantSandbox: testReviewRepoPath,
			wantHost: filepath.Join(ws, "repo")},
		{name: "subdirectory", path: "/workspace/repo/sub", wantSandbox: "/workspace/repo/sub",
			wantHost: filepath.Join(ws, "repo", "sub")},
		{name: "workspace itself", path: "/workspace", wantSandbox: "/workspace", wantHost: ws},
		{name: "dotdot staying inside", path: "/workspace/../workspace/repo", wantSandbox: testReviewRepoPath,
			wantHost: filepath.Join(ws, "repo")},
		{name: "traversal", path: "/workspace/../etc", wantErr: ErrReviewPathOutsideWorkspace},
		{name: "input mount", path: "/in/fixture", wantErr: ErrReviewPathOutsideWorkspace},
		{name: "sibling prefix", path: "/workspacefoo", wantErr: ErrReviewPathOutsideWorkspace},
		{name: "relative", path: "workspace/repo", wantErr: ErrReviewPathOutsideWorkspace},
		{name: "empty path", path: "", wantErr: ErrReviewPathOutsideWorkspace},
		{name: "file", path: "/workspace/notes.txt", wantErr: ErrRepoNotDirectory},
		{name: "missing", path: "/workspace/missing", wantErr: fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sandboxPath, hostPath, err := childReviewPath(ws, tt.path)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantSandbox, sandboxPath)
			assert.Equal(t, tt.wantHost, hostPath)
		})
	}
}

func TestChildReviewPath_RejectsSymlinkLeavingWorkspace(t *testing.T) {
	_, _, err := childReviewPath(newReviewWorkspace(t), "/workspace/escape")
	require.Error(t, err)
}

// childReviewCall registers a parent with workspace ws and returns a
// context carrying its identity plus a code_review request with args.
func childReviewCall(t *testing.T, r *Runner, ws string, args map[string]any) (context.Context, mcp.CallToolRequest) {
	t.Helper()
	r.registry.Register(JobID("job-review"), &spawnContext{usedNames: map[string]bool{}, workspaceHost: ws})
	req := mcp.CallToolRequest{}
	req.Params.Name = ToolChildCodeReview
	req.Params.Arguments = args
	return context.WithValue(context.Background(), parentKey, "job-review"), req
}

func TestHandleChildCodeReview_RejectsBadRequests(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
	}{
		{name: "missing name", args: map[string]any{childParamPath: testReviewRepoPath}},
		{name: "invalid name", args: map[string]any{childParamName: "Bad_Name", childParamPath: testReviewRepoPath}},
		{name: "missing path", args: map[string]any{childParamName: testChildName}},
		{name: "path outside workspace", args: map[string]any{childParamName: testChildName, childParamPath: "/in/fixture"}},
		{name: "path is a file", args: map[string]any{
			childParamName: testChildName, childParamPath: "/workspace/notes.txt"}},
		{name: "unknown mode", args: map[string]any{
			childParamName: testChildName, childParamPath: testReviewRepoPath, childParamMode: "thorough"}},
		{name: "references not strings", args: map[string]any{
			childParamName: testChildName, childParamPath: testReviewRepoPath, childParamReferences: []any{1}}},
		{name: "background validates first", args: map[string]any{
			childParamName: testChildName, childParamPath: "/workspace/../etc", childParamBackground: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRunner(Config{})
			ctx, req := childReviewCall(t, r, newReviewWorkspace(t), tt.args)
			res, err := r.handleChildCodeReview(ctx, req)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.True(t, res.IsError)
		})
	}
}

func TestHandleChildCodeReview_NoParentIdentity(t *testing.T) {
	r := NewRunner(Config{})
	req := mcp.CallToolRequest{}
	req.Params.Name = ToolChildCodeReview
	req.Params.Arguments = map[string]any{childParamName: testChildName, childParamPath: testReviewRepoPath}
	res, err := r.handleChildCodeReview(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, res.IsError)
}

func TestChildCodeReviewSpec_MapsRequest(t *testing.T) {
	ws := newReviewWorkspace(t)
	parent := &spawnContext{usedNames: map[string]bool{}, workspaceHost: ws}
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{
		childParamName:         testChildName,
		childParamPath:         testReviewRepoPath,
		childParamBase:         "v1.0",
		childParamHead:         "feature",
		childParamMode:         string(codereview.ModeDeep),
		childParamModel:        testModelOpus,
		childParamInstructions: "docs/RULES.md",
		childParamReferences:   []any{"spec/api.md"},
	}
	spec, err := childCodeReviewSpec(parent, testChildName, req)
	require.NoError(t, err)

	assert.Equal(t, testReviewRepoPath, spec.repoSandbox)
	assert.Equal(t, filepath.Join(ws, "repo"), spec.repoIdentity)
	assert.Equal(t, codereview.Request{
		Mode: codereview.ModeDeep, Base: "v1.0", Head: "feature", Instructions: "docs/RULES.md", Design: true,
		References: []string{"spec/api.md"}, FetchDocs: true,
	}, spec.review)
	assert.Equal(t, testModelOpus, spec.agent.model)
	assert.Equal(t, EgressPackageManagers, spec.agent.egress)
	assert.Equal(t, ToolSandboxCodeReview, spec.agent.tool)
	require.NotNil(t, spec.agent.child)
	assert.Equal(t, testChildName, spec.agent.child.name)
	assert.Same(t, parent, spec.agent.child.parent)
	assert.False(t, spec.agent.child.isolated)
	assert.Empty(t, spec.agent.directories)
}

func TestChildCodeReviewSpec_DefaultsAndDesignOff(t *testing.T) {
	parent := &spawnContext{usedNames: map[string]bool{}, workspaceHost: newReviewWorkspace(t)}
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{
		childParamName: testChildName, childParamPath: testReviewRepoPath, childParamDesign: false,
		childParamFetchDocs: false,
	}
	spec, err := childCodeReviewSpec(parent, testChildName, req)
	require.NoError(t, err)
	assert.Equal(t, codereview.ModeStandard, spec.review.Mode)
	assert.False(t, spec.review.Design)
	assert.False(t, spec.review.FetchDocs)
	assert.Empty(t, spec.agent.model)
}

func TestChildCodeReviewTool_Params(t *testing.T) {
	tool := childCodeReviewTool()
	assert.Equal(t, "code_review", tool.Name)
	assert.ElementsMatch(t, []string{childParamName, childParamPath}, tool.InputSchema.Required)
	for _, p := range []string{
		childParamBase, childParamHead, childParamMode, childParamModel, childParamInstructions,
		childParamDesign, childParamReferences, childParamFetchDocs, childParamBackground,
	} {
		assert.Contains(t, tool.InputSchema.Properties, p)
	}
	fetchDocs, ok := tool.InputSchema.Properties[childParamFetchDocs].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, fetchDocs["default"])
	mode, ok := tool.InputSchema.Properties[childParamMode].(map[string]any)
	require.True(t, ok)
	assert.ElementsMatch(t, []string{"quick", "standard", "deep"}, mode["enum"])
}

func TestFormatChildCodeReviewResult(t *testing.T) {
	out := formatChildCodeReviewResult("reviewer", CodeReviewResult{
		OutputPath: "/host/out/child/reviewer",
		ExitCode:   0,
		Findings:   []codereview.Finding{{ID: "F1"}, {ID: "F2"}},
		Summary: codereview.Summary{
			Mode: codereview.ModeQuick, BaseSHA: "aaa", HeadSHA: "bbb",
			FailedStages: []codereview.StageFailure{{ID: "design", Error: "boom"}},
		},
		Review:        "# Review\n\nF1 off by one\n",
		CostUSD:       0.0123,
		TotalUsageUSD: 0.0456,
	})
	assert.Equal(t, "name: reviewer\nexit_code: 0\noutput_dir: /host/out/child/reviewer\n"+
		"mode: quick\nbase_sha: aaa\nhead_sha: bbb\nfindings: 2\nfailed_stages: design\n"+
		"cost_usd: 0.0123\ntotal_usage_usd: 0.0456\n---\n# Review\n\nF1 off by one\n", out)
}

func TestFormatChildCodeReviewResult_OmitsFailedStagesWhenNone(t *testing.T) {
	out := formatChildCodeReviewResult("reviewer", CodeReviewResult{Summary: codereview.Summary{Mode: "standard"}})
	assert.NotContains(t, out, "failed_stages")
	assert.Contains(t, out, "findings: 0\n")
}
