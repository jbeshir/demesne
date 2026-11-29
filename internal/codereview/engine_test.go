package codereview

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

const (
	testPlantedSentinel = "PLANTED_REPO_SECRET_7f3a"
	testRateDocURL      = "https://pkg.go.dev/golang.org/x/time@v0.6.0/rate"
	testRateDoc         = "docs/docs-1-rate.md"
)

// docsFixture bumps golang.org/x/time in go.mod, with secret planted in the
// diff, a head and a base source file and a go.mod comment.
func docsFixture(secret string) prepareFixture {
	f := defaultPrepareFixture()
	goMod := func(version string) string {
		return "module example.com/sum\n\n// " + secret + "\ngo 1.22\n\nrequire golang.org/x/time " + version + "\n"
	}
	f.diff = "diff --git a/sum.go b/sum.go\n--- a/sum.go\n+++ b/sum.go\n@@ -1 +1,2 @@\n package sum\n" +
		"+const token = \"" + secret + "\"\n" +
		"diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -5 +5 @@\n" +
		"-require golang.org/x/time v0.5.0\n+require golang.org/x/time v0.6.0\n"
	f.headFiles[goModName] = goMod(testV060)
	f.headFiles[testFile] = "package sum\n\nconst token = \"" + secret + "\"\n"
	f.baseFiles[goModName] = goMod(testV050)
	f.baseFiles["secret.go"] = "package sum // " + secret + "\n"
	return f
}

// rateDocFetcher writes one rate doc with body for every job.
func rateDocFetcher(t *testing.T, body string) *fakeDocFetcher {
	return &fakeDocFetcher{t: t, handle: func(_ DocJob, dir string) error {
		writeDoc(t, dir, "rate.md", []string{testRateDocURL}, body)
		return nil
	}}
}

func readSummary(t *testing.T, paths Paths) Summary {
	t.Helper()
	var summary Summary
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, summaryFileName), &summary))
	return summary
}

func TestRun_ResearchPromptsCarryNoRepositoryContent(t *testing.T) {
	fixture := docsFixture(testPlantedSentinel)
	exec := newExecutor(t, fixture, map[string]stageHandler{stageGeneralist: answer(t)})
	fetcher := rateDocFetcher(t, "rate docs\n")
	req := docsRequest(ModeStandard, fetcher)
	req.References = []string{testDocURL}

	_, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), req)
	require.NoError(t, err)

	var prompts []string
	for _, job := range fetcher.recorded() {
		prompts = append(prompts, job.Prompt)
		assert.NotContains(t, job.Prompt, testPlantedSentinel)
		for _, line := range strings.Split(fixture.diff, "\n") {
			if len(line) >= 4 {
				assert.NotContains(t, job.Prompt, line)
			}
		}
	}
	assert.ElementsMatch(t, []string{
		researchPrompt(dependencyChange{ecosystem: ecosystemGo, name: testXTime, from: testV050, to: testV060}),
		researchPrompt(referenceURL(testDocURL)),
	}, prompts)
}

func TestRun_DocsFailuresAreNonFatal(t *testing.T) {
	exec := newExecutor(t, docsFixture("x"), map[string]stageHandler{stageGeneralist: answer(t)})
	fetcher := &fakeDocFetcher{t: t, handle: func(job DocJob, dir string) error {
		switch job.Name {
		case "docs-1":
			return errors.New("research sandbox exploded")
		case "docs-3":
			writeDoc(t, dir, "spec.md", []string{testSpecURL}, "spec\n")
		}
		return nil
	}}
	req := docsRequest(ModeStandard, fetcher)
	req.References = []string{testDocURL, testSpecURL}
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), exec, paths, req)
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode)
	assert.Equal(t, []string{stageGeneralist}, exec.stageCallsIn())

	jobs := readSummary(t, paths).Docs.Jobs
	require.Len(t, jobs, 3)
	assert.Equal(t, DocJobFailed, jobs[0].Status)
	assert.Equal(t, "research sandbox exploded", jobs[0].Error)
	assert.Equal(t, DocJobFailed, jobs[1].Status)
	assert.Equal(t, ErrNoDocs.Error(), jobs[1].Error)
	assert.Equal(t, DocJobOK, jobs[2].Status)
	assert.Empty(t, jobs[2].Error)
	assert.Equal(t, []DocFile{{Path: "docs/docs-3-spec.md", Sources: []string{testSpecURL},
		Fetched: testFetchDate}}, jobs[2].Files)
	assert.Equal(t, res.Summary.Docs, readSummary(t, paths).Docs)

	stageContext := string(readTestFile(t, paths.ReviewHost, contextFile))
	assert.Contains(t, stageContext, `Could not be fetched: "`+testXTimeBump+`"`)
	assert.Contains(t, stageContext, `Could not be fetched: "`+testDocURL+`"`)
	assert.NotContains(t, stageContext, "exploded")
	assert.NotContains(t, stageContext, ErrNoDocs.Error())
}

func TestRun_PlacesDocsBeforeFinders(t *testing.T) {
	paths := testPaths(t, t.TempDir())
	ran := false
	exec := newExecutor(t, docsFixture("x"), map[string]stageHandler{stageGeneralist: func(inv Invocation) int {
		ran = true
		assert.Equal(t, "rate docs\n", strings.SplitN(string(readTestFile(t, paths.ReviewHost, testRateDoc)),
			"---\n", 3)[2])
		stageContext := string(readTestFile(t, paths.ReviewHost, contextFile))
		assert.Contains(t, stageContext, "`"+testRateDoc+"`")
		assert.Contains(t, stageContext, testRateDocURL)
		return answer(t)(inv)
	}})

	_, err := Run(t.Context(), exec, paths, docsRequest(ModeStandard, rateDocFetcher(t, "rate docs\n")))
	require.NoError(t, err)
	assert.True(t, ran)
}

func TestRun_OverlapsDocsWithDependencyResolution(t *testing.T) {
	entered := make(chan struct{})
	exec := newExecutor(t, docsFixture("x"), map[string]stageHandler{stageGeneralist: answer(t)})
	exec.deps = func(Invocation) int {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Error("deps.sh finished without the docs fetch running alongside it")
		}
		return 0
	}
	fetcher := &fakeDocFetcher{t: t, handle: func(_ DocJob, dir string) error {
		close(entered)
		writeDoc(t, dir, "rate.md", []string{testRateDocURL}, "rate docs\n")
		return nil
	}}

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), docsRequest(ModeStandard, fetcher))
	require.NoError(t, err)
	assert.Equal(t, DocJobOK, res.Summary.Docs.Jobs[0].Status)
}

func TestRun_ReusesCachedDocsAndStageCheckpoints(t *testing.T) {
	cache := t.TempDir()
	stages := map[string]stageHandler{stageGeneralist: answer(t)}
	withJunk := &fakeDocFetcher{t: t, handle: func(_ DocJob, dir string) error {
		writeDoc(t, dir, "rate.md", []string{testRateDocURL}, "rate docs\n")
		writeTestFile(t, filepath.Join(dir, "junk.md"), "no header\n")
		return nil
	}}
	first, err := Run(t.Context(), newExecutor(t, docsFixture("x"), stages), testPaths(t, cache),
		docsRequest(ModeStandard, withJunk))
	require.NoError(t, err)
	require.Len(t, first.Summary.Docs.Jobs[0].Rejected, 1)

	refused := &fakeDocFetcher{t: t, handle: func(job DocJob, _ string) error {
		t.Errorf("%s fetched again despite its checkpoint", job.Name)
		return errors.New("unexpected fetch")
	}}
	second := newExecutor(t, docsFixture("x"), stages)
	paths := testPaths(t, cache)
	res, err := Run(t.Context(), second, paths, docsRequest(ModeStandard, refused))
	require.NoError(t, err)

	assert.Equal(t, DocJobCached, res.Summary.Docs.Jobs[0].Status)
	assert.Equal(t, first.Summary.Docs.Jobs[0].Rejected, res.Summary.Docs.Jobs[0].Rejected)
	assert.Equal(t, []string{stageGeneralist}, res.Summary.CachedStages)
	assert.Zero(t, second.stageCallCount())
	assert.NotEmpty(t, readTestFile(t, paths.ReviewHost, testRateDoc))
}

func TestRun_RefetchedDocsInvalidateStageCheckpoints(t *testing.T) {
	cache := t.TempDir()
	stages := map[string]stageHandler{stageGeneralist: answer(t)}
	_, err := Run(t.Context(), newExecutor(t, docsFixture("x"), stages), testPaths(t, cache),
		docsRequest(ModeStandard, rateDocFetcher(t, "rate docs\n")))
	require.NoError(t, err)
	saved, err := filepath.Glob(filepath.Join(cache, "*", "docs-1.json"))
	require.NoError(t, err)
	require.Len(t, saved, 1)
	require.NoError(t, os.Remove(saved[0]))

	second := newExecutor(t, docsFixture("x"), stages)
	res, err := Run(t.Context(), second, testPaths(t, cache),
		docsRequest(ModeStandard, rateDocFetcher(t, "rate docs, revised\n")))
	require.NoError(t, err)

	assert.Equal(t, DocJobOK, res.Summary.Docs.Jobs[0].Status)
	assert.Empty(t, res.Summary.CachedStages)
	assert.Equal(t, 1, second.stageCallCount())
}

func TestRun_NoDocsFetcherNeededWhenDocsAreOff(t *testing.T) {
	exec := newExecutor(t, docsFixture("x"), map[string]stageHandler{stageGeneralist: answer(t)})
	paths := testPaths(t, t.TempDir())
	req := quickRequest()
	req.Mode = ModeStandard

	res, err := Run(t.Context(), exec, paths, req)
	require.NoError(t, err)

	assert.Empty(t, res.Summary.Docs.Jobs)
	assert.Equal(t, []SkippedDoc{{Subject: testXTimeBump, Reason: DocSkipFetchDocsOff}}, res.Summary.Docs.Skipped)
	assert.Contains(t, string(readTestFile(t, paths.OutHost, ProgressLogName)),
		"docs: skipped "+testXTimeBump+" (fetch_docs_off)")
	assert.Contains(t, string(readTestFile(t, paths.ReviewHost, contextFile)),
		"No external documentation was fetched for this review.")
	_, err = os.Stat(filepath.Join(paths.ReviewHost, reviewDocsDir))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRun_FetchDocsNeedsAFetcher(t *testing.T) {
	exec := newExecutor(t, docsFixture("x"), map[string]stageHandler{stageGeneralist: answer(t)})

	_, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), docsRequest(ModeStandard, nil))

	require.ErrorIs(t, err, ErrNoDocFetcher)
}

// docFetcherFunc is a DocFetcher played by a function.
type docFetcherFunc func(ctx context.Context, job DocJob) (string, error)

func (f docFetcherFunc) Fetch(ctx context.Context, job DocJob) (string, error) { return f(ctx, job) }

func TestRun_DependencyFailureCancelsDocsJobs(t *testing.T) {
	exec := newExecutor(t, docsFixture("x"), map[string]stageHandler{})
	exec.deps = func(Invocation) int { return 13 }
	untilCancelled := docFetcherFunc(func(ctx context.Context, _ DocJob) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	_, err := Run(ctx, exec, testPaths(t, t.TempDir()), docsRequest(ModeStandard, untilCancelled))

	var prepErr *PrepareError
	require.ErrorAs(t, err, &prepErr)
	assert.Equal(t, 13, prepErr.ExitCode)
	require.NoError(t, ctx.Err(), "Run waited for the docs jobs instead of cancelling them")
}
