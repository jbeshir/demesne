package sandbox

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/codereview"
)

const (
	testDocJobName      = "docs-1"
	testReviewJob       = JobID("job-review")
	testDocsRepoSandbox = "/in/reviewed"
	testDocsOutHost     = "/host/review/out"
	testDocsJobOut      = "/host/out/child/docs-1"
)

func TestResearchDocSpec_IsIsolatedOpenEgressChild(t *testing.T) {
	review := &spawnContext{outHost: testDocsOutHost, bgJobID: testReviewJob, usedNames: map[string]bool{}}
	job := codereview.DocJob{Name: testDocJobName, Model: testModelSonnet, Prompt: "Fetch https://example.com/x."}

	spec := researchDocSpec(job, review)

	assert.Equal(t, EgressOpen, spec.egress)
	assert.Equal(t, ToolSandboxResearch, spec.tool)
	require.NotNil(t, spec.child)
	assert.Equal(t, testDocJobName, spec.child.name)
	assert.Same(t, review, spec.child.parent)
	assert.True(t, spec.child.isolated)
	assert.Equal(t, testReviewJob, spec.bgSelf)
	assert.Equal(t, testModelSonnet, spec.model)
	assert.Equal(t, job.Prompt, spec.prompt)
	assert.Empty(t, spec.preamble)
	assert.Equal(t, "/out/docs/", spec.outputPath)
	assert.Empty(t, spec.files)
	assert.Empty(t, spec.directories)
}

func TestReviewSpawnContext_NestsResearchUnderReviewOut(t *testing.T) {
	r := NewRunner(Config{OutputRoot: t.TempDir()})
	layout := sandboxLayout{outHost: t.TempDir(), workspaceHost: t.TempDir(), depth: 1}
	review := reviewSpawnContext(layout, testReviewJob)
	assert.Equal(t, testReviewJob, review.bgJobID)

	l, err := r.buildChildLayout(&childSpawn{name: testDocJobName, parent: review, isolated: true})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(layout.outHost, "child", testDocJobName), l.outHost)
	assert.NotEqual(t, layout.workspaceHost, l.workspaceHost)
	assert.DirExists(t, l.workspaceHost)
	assert.Empty(t, l.inputVolumes)
	assert.Empty(t, l.previousJobs)
	assert.Equal(t, layout.depth+1, l.depth)

	_, err = r.buildChildLayout(&childSpawn{name: testDocJobName, parent: review, isolated: true})
	require.Error(t, err)
}

func TestResearchDocsDir(t *testing.T) {
	dir, err := researchDocsDir(AgentResult{OutputPath: testDocsJobOut})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(testDocsJobOut, codereview.ResearchOutDocs), dir)

	_, err = researchDocsDir(AgentResult{OutputPath: testDocsJobOut, ExitCode: 2})
	require.ErrorIs(t, err, errDocResearchExited)
}

func TestCodeReviewJobSpec_StampsHooks(t *testing.T) {
	spec := codeReviewSpec{agent: internalAgentSpec{tool: ToolSandboxCodeReview}, repoSandbox: testDocsRepoSandbox}
	var ready string
	h := JobHooks{Self: testReviewJob, OnOutputReady: func(outHost, _ string) { ready = outHost }}

	got := codeReviewJobSpec(spec, h)

	assert.Equal(t, testReviewJob, got.agent.bgSelf)
	require.NotNil(t, got.agent.onOutputReady)
	got.agent.onOutputReady(testDocsOutHost, "")
	assert.Equal(t, testDocsOutHost, ready)
	assert.Equal(t, testDocsRepoSandbox, got.repoSandbox)
	assert.Empty(t, spec.agent.bgSelf)
	assert.Nil(t, spec.agent.onOutputReady)
}

func TestReviewRequest_MapsFetchDocs(t *testing.T) {
	for _, fetch := range []bool{true, false} {
		review, err := reviewRequest(CodeReviewRequest{FetchDocs: fetch})
		require.NoError(t, err)
		assert.Equal(t, fetch, review.FetchDocs)
	}
}
