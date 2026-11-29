package codereview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newExecutor(t *testing.T, fixture prepareFixture, stages map[string]stageHandler) *fakeExecutor {
	return &fakeExecutor{t: t, prepare: fixture.handler(t), stages: stages}
}

func TestRun_Quick_ProducesFindingsAndReview(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
	})
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode)

	var findings []Finding
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, findingsFileName), &findings))
	require.Len(t, findings, 1)
	assert.Equal(t, "F1", findings[0].ID)
	assert.Equal(t, []string{testCandidateID}, findings[0].Finders)
	assert.Equal(t, res.Findings, findings)

	review := string(readTestFile(t, paths.OutHost, reviewFileName))
	assert.Equal(t, res.ReviewMarkdown, review)
	assert.Contains(t, review, sampleCandidate().Title)

	var prep Prepared
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, prepareFileName), &prep))
	assert.Equal(t, testHeadSHA, prep.HeadSHA)
	assert.Equal(t, testBaseSHA, prep.BaseSHA)
	assert.Equal(t, []string{testFile}, prep.ChangedFiles)

	var summary Summary
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, summaryFileName), &summary))
	assert.Equal(t, ModeQuick, summary.Mode)
	assert.Equal(t, testProvider, summary.Provider)
	assert.Equal(t, []StageRun{{ID: stageGeneralist, Model: testCheap}}, summary.Stages)
	assert.Empty(t, summary.FailedStages)

	assert.Contains(t, string(readTestFile(t, paths.OutHost, ProgressLogName)), "generalist: finished")
	assert.JSONEq(t, string(readTestFile(t, paths.OutHost, "stages/generalist/transcript.jsonl")),
		string(readTestFile(t, paths.OutHost, "stages/generalist/output.json")))
}

func TestRun_PrepareInvocation(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	var got Invocation
	prepare := exec.prepare
	exec.prepare = func(inv Invocation) int { got = inv; return prepare(inv) }
	paths := testPaths(t, t.TempDir())
	req := quickRequest()
	req.Base = "origin/main"

	_, err := Run(t.Context(), exec, paths, req)
	require.NoError(t, err)

	assert.Equal(t, []string{
		"sh", paths.ReviewSandbox + "/prepare.sh", paths.ReviewSandbox, testRepoSandbox, "origin/main", "HEAD",
	}, got.Argv)
	assert.Equal(t, prepareScript, readTestFile(t, paths.ReviewHost, prepareScriptName))
	assert.NotEmpty(t, readTestFile(t, paths.ReviewHost, "prompts/_context.md"))
	assert.NotEmpty(t, readTestFile(t, paths.ReviewHost, "schemas/findings.json"))
}

func TestRun_StagePromptNamesReviewFiles(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	paths := testPaths(t, t.TempDir())

	_, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)

	require.Len(t, exec.stageCalls, 1)
	argv := exec.stageCalls[0].Argv
	assert.Equal(t, string(testCheap), argv[1])
	assert.Equal(t, paths.ReviewSandbox+"/schemas/findings.json", argv[2])
	prompt := argv[3]
	assert.True(t, strings.HasPrefix(prompt, "REVIEW_DIR="+paths.ReviewSandbox+"\n"))
	for _, file := range []string{"/prompts/_context.md", "/meta/context.md", "/prompts/finder_generalist.md"} {
		assert.Contains(t, prompt, paths.ReviewSandbox+file)
	}
	assert.Equal(t, paths.StageWorkSandbox+"/generalist", exec.stageCalls[0].Dir)
	assert.Equal(t, paths.OutSandbox+"/stages/generalist/transcript.jsonl", exec.stageCalls[0].Stdout)
}

func TestRun_PrepareExitCodesMapToTypedErrors(t *testing.T) {
	cases := []struct {
		code int
		want error
	}{
		{prepareExitHeadNotFound, ErrHeadNotFound},
		{prepareExitBaseNotFound, ErrBaseNotFound},
		{prepareExitBaseRequired, ErrBaseRequired},
		{prepareExitNoMergeBase, ErrNoMergeBase},
	}
	for _, tc := range cases {
		exec := &fakeExecutor{t: t, prepare: exitPrepare(t, tc.code, "")}
		_, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), quickRequest())
		require.ErrorIs(t, err, tc.want)
		assert.Zero(t, exec.stageCallCount())
	}
}

func TestRun_PrepareOtherExit_PrepareErrorWithStderr(t *testing.T) {
	exec := &fakeExecutor{t: t, prepare: exitPrepare(t, 3, "fatal: not a git repository\n")}
	_, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), quickRequest())

	var prepErr *PrepareError
	require.ErrorAs(t, err, &prepErr)
	assert.Equal(t, 3, prepErr.ExitCode)
	assert.Equal(t, "fatal: not a git repository", prepErr.Stderr)
}

func TestRun_ResolvesDependenciesAfterCheckout(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	var got Invocation
	exec.deps = func(inv Invocation) int { got = inv; return 0 }
	paths := testPaths(t, t.TempDir())

	_, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)

	assert.Equal(t, []string{prepareScriptName, depsScriptName}, exec.scriptCalls)
	assert.Equal(t, []string{"sh", paths.ReviewSandbox + "/deps.sh", paths.ReviewSandbox}, got.Argv)
	assert.Equal(t, depsScript, readTestFile(t, paths.ReviewHost, depsScriptName))
}

func TestRun_DepsScriptFailureIsPrepareError(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), nil)
	exec.deps = exitPrepare(t, 13, "cd: head: No such file or directory\n")
	_, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), quickRequest())

	var prepErr *PrepareError
	require.ErrorAs(t, err, &prepErr)
	assert.Equal(t, 13, prepErr.ExitCode)
	assert.Equal(t, "cd: head: No such file or directory", prepErr.Stderr)
	assert.Zero(t, exec.stageCallCount())
}

func TestRun_InvalidRequestRunsNothing(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{"option-like base", func(r *Request) { r.Base = "--output=/tmp/x" }, ErrInvalidRevision},
		{"head with space", func(r *Request) { r.Head = "a b" }, ErrInvalidRevision},
		{"absolute instructions", func(r *Request) { r.Instructions = "/etc/passwd" }, ErrInvalidInstructionsPath},
		{"traversing instructions", func(r *Request) { r.Instructions = "../CLAUDE.md" }, ErrInvalidInstructionsPath},
		{"unknown mode", func(r *Request) { r.Mode = "exhaustive" }, ErrUnknownMode},
		{"absolute reference", func(r *Request) { r.References = []string{"/abs/ref.md"} }, ErrInvalidReference},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeExecutor{t: t, prepare: func(Invocation) int {
				t.Error("prepare ran for an invalid request")
				return 0
			}}
			req := quickRequest()
			tc.edit(&req)
			_, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), req)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestRun_DependencyFailureIsNonFatal(t *testing.T) {
	fixture := defaultPrepareFixture()
	fixture.deps = map[string]string{"go": "failed", "npm": "skipped"}
	fixture.headFiles["yarn.lock"] = "# yarn lockfile v1\n"
	exec := newExecutor(t, fixture, map[string]stageHandler{stageGeneralist: answer(t)})
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode)

	var prep Prepared
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, prepareFileName), &prep))
	assert.Equal(t, []DependencyStatus{
		{Ecosystem: "go", Status: DependencyFailed, Log: "deps/go.log"},
		{Ecosystem: "npm", Status: DependencySkipped, Reason: SkipToolMissing},
		{Ecosystem: "yarn", Status: DependencySkipped, Reason: SkipRunsRepositoryCode},
	}, prep.Dependencies)
	assert.Equal(t, prep.Dependencies, res.Summary.Dependencies)
	stageContext := string(readTestFile(t, paths.ReviewHost, contextFile))
	assert.Contains(t, stageContext, "| go | failed | `deps/go.log` |")
	assert.Contains(t, stageContext, "| yarn | skipped (runs_repository_code) | none |")
}

func TestRun_AllFindersFail_ExitCode1(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: failStage})
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)
	assert.Equal(t, 1, res.ExitCode)
	require.Len(t, res.Summary.FailedStages, 1)
	assert.Equal(t, stageGeneralist, res.Summary.FailedStages[0].ID)
	assert.Contains(t, res.Summary.FailedStages[0].Error, "exit 2")
	assert.JSONEq(t, "[]", string(readTestFile(t, paths.OutHost, findingsFileName)))
	assert.Contains(t, res.ReviewMarkdown, "## Failed stages")
}

func TestRun_Standard_OneFinderFails_ExitCode0(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
		stageDesign:     failStage,
	})
	req := quickRequest()
	req.Mode, req.Design = ModeStandard, true

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), req)
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode)
	assert.Len(t, res.Findings, 1)
	require.Len(t, res.Summary.FailedStages, 1)
	assert.Equal(t, stageDesign, res.Summary.FailedStages[0].ID)
	assert.Equal(t, []StageRun{{ID: stageGeneralist, Model: testStrong}, {ID: stageDesign, Model: testStrong}},
		res.Summary.Stages)
}

func TestRun_Standard_DesignDisabledRunsGeneralistOnly(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	req := quickRequest()
	req.Mode = ModeStandard

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), req)
	require.NoError(t, err)
	assert.Equal(t, 1, exec.stageCallCount())
	assert.Equal(t, []StageRun{{ID: stageGeneralist, Model: testStrong}}, res.Summary.Stages)
}

func TestRun_RerunSkipsCheckpointedStages(t *testing.T) {
	cache := t.TempDir()
	stages := map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
		stageDesign:     answer(t),
	}
	req := quickRequest()
	req.Mode, req.Design = ModeStandard, true

	first := newExecutor(t, defaultPrepareFixture(), stages)
	firstRes, err := Run(t.Context(), first, testPaths(t, cache), req)
	require.NoError(t, err)
	assert.Equal(t, 2, first.stageCallCount())
	assert.Empty(t, firstRes.Summary.CachedStages)

	second := newExecutor(t, defaultPrepareFixture(), stages)
	paths := testPaths(t, cache)
	secondRes, err := Run(t.Context(), second, paths, req)
	require.NoError(t, err)
	assert.Zero(t, second.stageCallCount())
	assert.Equal(t, []string{stageGeneralist, stageDesign}, secondRes.Summary.CachedStages)
	assert.Equal(t, firstRes.Findings, secondRes.Findings)
	assert.NotEmpty(t, readTestFile(t, paths.OutHost, "stages/generalist/output.json"))

	moved := defaultPrepareFixture()
	moved.headSHA = "3333333333333333333333333333333333333333"
	third := newExecutor(t, moved, stages)
	_, err = Run(t.Context(), third, testPaths(t, cache), req)
	require.NoError(t, err)
	assert.Equal(t, 2, third.stageCallCount())
}

func TestRun_FailedStageIsNotCheckpointed(t *testing.T) {
	cache := t.TempDir()
	_, err := Run(t.Context(), newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{
		stageGeneralist: failStage,
	}), testPaths(t, cache), quickRequest())
	require.NoError(t, err)

	retry := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	res, err := Run(t.Context(), retry, testPaths(t, cache), quickRequest())
	require.NoError(t, err)
	assert.Equal(t, 1, retry.stageCallCount())
	assert.Equal(t, 0, res.ExitCode)
}

func TestRun_Instructions(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		wantFound   bool
		wantContext string
	}{
		{"found", testInstructions, true, "`head/CLAUDE.md` holds this project's review rules"},
		{"missing", "docs/RULES.md", false, "`docs/RULES.md` does not exist at head"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := defaultPrepareFixture()
			fixture.headFiles[testInstructions] = "Never panic.\n"
			exec := newExecutor(t, fixture, map[string]stageHandler{stageGeneralist: answer(t)})
			paths := testPaths(t, t.TempDir())
			req := quickRequest()
			req.Instructions = tc.path

			res, err := Run(t.Context(), exec, paths, req)
			require.NoError(t, err)
			want := &InstructionsFile{Path: tc.path, Found: tc.wantFound}
			assert.Equal(t, want, res.Summary.Instructions)

			var prep Prepared
			require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, prepareFileName), &prep))
			assert.Equal(t, want, prep.Instructions)
			assert.Contains(t, string(readTestFile(t, paths.ReviewHost, contextFile)), tc.wantContext)
		})
	}
}

func TestRun_NoInstructionsOmittedFromPrepare(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	paths := testPaths(t, t.TempDir())

	_, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)
	assert.NotContains(t, string(readTestFile(t, paths.OutHost, prepareFileName)), `"instructions"`)
	assert.Contains(t, string(readTestFile(t, paths.ReviewHost, contextFile)), "No instructions file was named")
}

func TestRun_DefectsBeyondBudgetAreDropped(t *testing.T) {
	var many []candidateFinding
	for i := range defaultDefectBudget + 2 {
		c := sampleCandidate()
		c.LineStart, c.LineEnd = 10*(i+1), 10*(i+1)
		c.Confidence = 0.5 + float64(i)/100
		many = append(many, c)
	}
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t, many...)})

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), quickRequest())
	require.NoError(t, err)
	assert.Len(t, res.Findings, defaultDefectBudget)
	require.Len(t, res.Summary.Dropped, 2)
	for _, d := range res.Summary.Dropped {
		assert.Equal(t, dropOverBudget, d.Reason)
	}
	// The lowest-confidence defects are the ones dropped.
	assert.ElementsMatch(t, []int{10, 20}, []int{res.Summary.Dropped[0].LineStart, res.Summary.Dropped[1].LineStart})
}

func TestStageError_UnwrapsCause(t *testing.T) {
	err := error(&StageError{StageID: stageDesign, Err: ErrMalformedOutput})
	require.ErrorIs(t, err, ErrMalformedOutput)
	var stageErr *StageError
	require.ErrorAs(t, err, &stageErr)
	assert.Equal(t, stageDesign, stageErr.StageID)
}
