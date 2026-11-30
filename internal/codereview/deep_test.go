package codereview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/agents"
)

const (
	testSumSource      = "package sum\n\nfunc Sum(xs []int) int {\n\tfor i := 1; i <= len(xs); i++ {\n\t}\n\treturn 0\n}\n"
	testModFile        = "gomodcache/golang.org/x/mod@v0.41.0/modfile/rule.go"
	testModCite        = "golang.org/x/mod@v0.41.0/modfile/rule.go:2"
	testLensLogic      = "logic"
	stageLogic         = lensStagePrefix + testLensLogic
	testRefFile        = "docs/api.md"
	testEscapedModFile = "gomodcache/github.com/!burnt!sushi/toml@v1.3.2/decode.go"
	testRefURL         = "https://example.com/spec"
	testCandA          = "g#1"
	testCandB          = "g#2"
	stageVerifyC1      = verifyStagePrefix + "c1"
	testFetchedDoc     = "docs/docs-1-x.md"
	testDocSourceURL   = "https://pkg.go.dev/golang.org/x/mod"
	testUntrusted      = "untrusted"
)

// deepFixture has a seven-line sum.go and one module-cache file.
func deepFixture() prepareFixture {
	f := defaultPrepareFixture()
	f.headFiles[testFile] = testSumSource
	f.baseFiles[testFile] = testSumSource
	f.reviewFiles = map[string]string{testModFile: "package modfile\n\nfunc Parse() {}\n"}
	return f
}

func deepRequest() Request {
	return Request{Mode: ModeDeep, Agent: fakeAgent{}}
}

// jsonStage is a stage that succeeds with v as its answer.
func jsonStage(t *testing.T, v any) stageHandler {
	return func(inv Invocation) int {
		data, err := json.Marshal(v)
		require.NoError(t, err)
		writeTestFile(t, inv.Stdout, string(data))
		return 0
	}
}

func routeTo(t *testing.T, ids ...string) stageHandler {
	return jsonStage(t, routerOutput{Lenses: append([]string{}, ids...), Rationale: "test"})
}

func keepVerdict(t *testing.T) stageHandler {
	return jsonStage(t, verdictOutput{Verdict: verdictKeep, Reason: "real", Confidence: 0.8, Severity: 2, Evidence: "ok"})
}

func stageIDs(s Summary) []string {
	ids := make([]string, len(s.Stages))
	for i, st := range s.Stages {
		ids[i] = st.ID
	}
	return ids
}

func TestRun_Deep_TierAssignment(t *testing.T) {
	const override agents.ModelName = "override"
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
		stageDesign:     answer(t),
		stageRouter:     routeTo(t, testLensLogic),
		stageLogic:      answer(t),
		stageVerifyC1:   keepVerdict(t),
	})
	req := deepRequest()
	req.Design, req.Model = true, override

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), req)
	require.NoError(t, err)
	assert.Equal(t, []StageRun{
		{ID: stageGeneralist, Model: override},
		{ID: stageDesign, Model: testStrong},
		{ID: stageRouter, Model: testCheap},
		{ID: stageLogic, Model: testCheap},
		{ID: stageVerifyC1, Model: testStrong},
	}, res.Summary.Stages)
}

func TestRun_Deep_RouterSelectsLenses(t *testing.T) {
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist:                   answer(t),
		stageRouter:                       routeTo(t, testLensLogic, lensIntegration),
		stageLogic:                        answer(t),
		lensStagePrefix + lensIntegration: answer(t),
	})

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), deepRequest())
	require.NoError(t, err)
	assert.Equal(t, []string{stageGeneralist, stageRouter, stageLogic, lensStagePrefix + lensIntegration},
		stageIDs(res.Summary))
	assert.Empty(t, res.Findings)

	var logicCall Invocation
	for _, inv := range exec.stageCalls {
		if filepath.Base(inv.Dir) == stageLogic {
			logicCall = inv
		}
	}
	prompt := logicCall.Argv[3]
	assert.Less(t, strings.Index(prompt, "/prompts/_lens.md"), strings.Index(prompt, "/prompts/lens_logic.md"))
	assert.Contains(t, prompt, "/meta/context.md")
}

func TestRun_Deep_RouterFailureRunsAllLenses(t *testing.T) {
	stages := map[string]stageHandler{stageGeneralist: answer(t), stageRouter: failStage}
	var want []string
	for _, l := range lenses {
		stages[lensStagePrefix+l.ID] = answer(t)
		want = append(want, lensStagePrefix+l.ID)
	}
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), newExecutor(t, deepFixture(), stages), paths, deepRequest())
	require.NoError(t, err)
	assert.Equal(t, append([]string{stageGeneralist, stageRouter}, want...), stageIDs(res.Summary))
	assert.Len(t, want, 7)
	assert.Equal(t, 0, res.ExitCode, "a failed router is not a failed finder")
	assert.Contains(t, string(readTestFile(t, paths.OutHost, ProgressLogName)), "router: running every lens")
}

func TestRun_Deep_AllFindersFailExitCode1(t *testing.T) {
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: failStage,
		stageRouter:     routeTo(t),
	})
	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), deepRequest())
	require.NoError(t, err)
	assert.Equal(t, 1, res.ExitCode)
}

func TestRun_Deep_ClustersAndVerifies(t *testing.T) {
	dup := sampleCandidate()
	dup.Title, dup.Confidence, dup.Severity = "Bounds wrong", 0.6, 0
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
		stageRouter:     routeTo(t, testLensLogic),
		stageLogic:      answer(t, dup),
		stageCluster: jsonStage(t, clusterOutput{Clusters: []rawCluster{{
			Members: []string{stageLogic + "#1", testCandidateID}, Title: "Loop bounds wrong", Path: testFile,
			LineStart: 4, LineEnd: 4, Kind: KindAdvisory, Description: "Sum skips xs[0] and reads past the end.",
		}}}),
		stageVerifyC1: keepVerdict(t),
	})
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), exec, paths, deepRequest())
	require.NoError(t, err)
	require.Len(t, res.Findings, 1)
	f := res.Findings[0]
	assert.Equal(t, "Loop bounds wrong", f.Title)
	assert.Equal(t, KindDefect, f.Kind, "kind is recomputed from the members")
	assert.Equal(t, 2, f.Severity, "the verifier's severity")
	assert.InDelta(t, 0.8, f.Confidence, 1e-9)
	assert.Equal(t, sampleCandidate().Evidence, f.Evidence, "the highest-confidence member's evidence")
	assert.Equal(t, []string{stageLogic + "#1", testCandidateID}, f.Finders)
	assert.Equal(t, &Verdict{Verdict: verdictKeep, Reason: "real", Evidence: "ok"}, f.Verdict)

	var input []clusterCandidate
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.ReviewHost, "inputs/cluster.json"), &input))
	assert.Len(t, input, 2)
	var finding verifyFinding
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.ReviewHost, "inputs/verify-c1.json"), &finding))
	assert.Len(t, finding.Reports, 2)
	assert.Contains(t, string(readTestFile(t, paths.OutHost, findingsFileName)), `"verdict"`)
	assert.Contains(t, res.ReviewMarkdown, "**Verifier.** keep")
}

func TestRun_Deep_RefutedClusterDropped(t *testing.T) {
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
		stageRouter:     routeTo(t),
		stageVerifyC1: jsonStage(t, verdictOutput{
			Verdict: verdictDrop, Reason: "refuted_by_code", Confidence: 0.1, Severity: 3, Evidence: "sum.go:2 guards it",
		}),
	})
	paths := testPaths(t, t.TempDir())

	res, err := Run(t.Context(), exec, paths, deepRequest())
	require.NoError(t, err)
	assert.Empty(t, res.Findings)
	assert.JSONEq(t, "[]", string(readTestFile(t, paths.OutHost, findingsFileName)))
	require.Len(t, res.Summary.Dropped, 1)
	assert.Equal(t, DroppedFinding{
		Title: sampleCandidate().Title, Path: testFile, LineStart: 3, Reason: "refuted_by_code",
		Detail: "sum.go:2 guards it", Finders: []string{testCandidateID},
	}, res.Summary.Dropped[0])
	assert.NotContains(t, exec.stageCallsIn(), stageCluster, "one candidate needs no clustering")
}

func TestRun_Deep_VerifierFailureKeepsUnverified(t *testing.T) {
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, sampleCandidate()),
		stageRouter:     routeTo(t),
		stageVerifyC1:   failStage,
	})

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), deepRequest())
	require.NoError(t, err)
	require.Len(t, res.Findings, 1)
	f := res.Findings[0]
	assert.Equal(t, sampleCandidate().Severity, f.Severity)
	require.NotNil(t, f.Verdict)
	assert.Equal(t, verdictUnverified, f.Verdict.Verdict)
	assert.Equal(t, reasonVerifierFailed, f.Verdict.Reason)
	assert.Contains(t, f.Verdict.Evidence, "exit 2")
	assert.Equal(t, []StageFailure{{ID: stageVerifyC1, Error: res.Summary.FailedStages[0].Error}},
		res.Summary.FailedStages)
}

func TestRun_Deep_ClusterFailureLeavesSingletons(t *testing.T) {
	other := sampleCandidate()
	other.LineStart, other.LineEnd, other.Title = 6, 6, "Always returns 0"
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist:          answer(t, sampleCandidate(), other),
		stageRouter:              routeTo(t),
		stageCluster:             failStage,
		stageVerifyC1:            keepVerdict(t),
		verifyStagePrefix + "c2": keepVerdict(t),
	})

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), deepRequest())
	require.NoError(t, err)
	assert.Len(t, res.Findings, 2)
	assert.Equal(t, stageCluster, res.Summary.FailedStages[0].ID)
}

func TestRun_Deep_UnresolvedCitationsDropped(t *testing.T) {
	bad := sampleCandidate()
	bad.Evidence = "sum.go:40 and other.go:1"
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: answer(t, bad),
		stageRouter:     routeTo(t),
	})

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), deepRequest())
	require.NoError(t, err)
	assert.Empty(t, res.Findings)
	require.Len(t, res.Summary.Dropped, 1)
	assert.Equal(t, dropUnresolvedCitation, res.Summary.Dropped[0].Reason)
	assert.Contains(t, res.Summary.Dropped[0].Detail, "sum.go:40")
	assert.ElementsMatch(t, []string{stageGeneralist, stageRouter}, exec.stageCallsIn(), "no verifier ran")
}

func TestRun_Deep_UngroundedIntegrationDropped(t *testing.T) {
	ungrounded := sampleCandidate()
	ungrounded.Category, ungrounded.Evidence = lensIntegration, "sum.go:4 calls modfile.Parse wrongly"
	grounded := ungrounded
	grounded.LineStart, grounded.LineEnd, grounded.Evidence = 6, 6, "sum.go:6; see "+testModCite
	integration := lensStagePrefix + lensIntegration
	exec := newExecutor(t, deepFixture(), map[string]stageHandler{
		stageGeneralist: answer(t),
		stageRouter:     routeTo(t, lensIntegration),
		integration:     answer(t, ungrounded, grounded),
		stageVerifyC1:   keepVerdict(t),
	})

	res, err := Run(t.Context(), exec, testPaths(t, t.TempDir()), deepRequest())
	require.NoError(t, err)
	require.Len(t, res.Findings, 1)
	assert.Equal(t, []string{integration + "#2"}, res.Findings[0].Finders)
	require.Len(t, res.Summary.Dropped, 1)
	assert.Equal(t, dropUngrounded, res.Summary.Dropped[0].Reason)
}

func TestRun_Deep_RerunReusesVerifierCheckpointsOnlyForSameCluster(t *testing.T) {
	cache := t.TempDir()
	stages := func(c candidateFinding) map[string]stageHandler {
		return map[string]stageHandler{
			stageGeneralist: answer(t, c),
			stageRouter:     routeTo(t),
			stageVerifyC1:   keepVerdict(t),
		}
	}
	first := newExecutor(t, deepFixture(), stages(sampleCandidate()))
	_, err := Run(t.Context(), first, testPaths(t, cache), deepRequest())
	require.NoError(t, err)
	assert.Equal(t, 3, first.stageCallCount())

	same := newExecutor(t, deepFixture(), stages(sampleCandidate()))
	res, err := Run(t.Context(), same, testPaths(t, cache), deepRequest())
	require.NoError(t, err)
	assert.Zero(t, same.stageCallCount())
	assert.Equal(t, []string{stageGeneralist, stageRouter, stageVerifyC1}, res.Summary.CachedStages)

	// A changed generalist answer (its checkpoint removed) changes cluster
	// c1, so the verifier must run again even though its id is the same.
	require.NoError(t, os.Remove(filepath.Join(cache, cacheDirFor(t, cache), stageGeneralist+".json")))
	changed := sampleCandidate()
	changed.Trigger = "Sum([]int{1, 2}) panics"
	rerun := newExecutor(t, deepFixture(), stages(changed))
	res, err = Run(t.Context(), rerun, testPaths(t, cache), deepRequest())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{stageGeneralist, stageVerifyC1}, rerun.stageCallsIn())
	assert.Equal(t, []string{stageRouter}, res.Summary.CachedStages)
}

// cacheDirFor is the single checkpoint directory under cache.
func cacheDirFor(t *testing.T, cache string) string {
	t.Helper()
	entries, err := os.ReadDir(cache)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	return entries[0].Name()
}

func TestRun_References(t *testing.T) {
	fixture := deepFixture()
	fixture.headFiles[testRefFile] = "# API\n"
	exec := newExecutor(t, fixture, map[string]stageHandler{stageGeneralist: answer(t)})
	paths := testPaths(t, t.TempDir())
	req := quickRequest()
	req.References = []string{testRefFile, "https://example.com/spec", "docs/missing.md"}

	res, err := Run(t.Context(), exec, paths, req)
	require.NoError(t, err)
	want := References{
		Files: []string{testRefFile}, MissingFiles: []string{"docs/missing.md"},
		URLs: []string{"https://example.com/spec"},
	}
	var prep Prepared
	require.NoError(t, json.Unmarshal(readTestFile(t, paths.OutHost, prepareFileName), &prep))
	assert.Equal(t, want, prep.References)
	assert.Equal(t, want, res.Summary.References)
	stageContext := string(readTestFile(t, paths.ReviewHost, contextFile))
	for _, ref := range req.References {
		assert.Contains(t, stageContext, ref)
	}
	assert.Contains(t, stageContext, "cannot be read")
	assert.Contains(t, res.ReviewMarkdown, "- References: 1 files, 1 missing, 1 URLs")
}

func TestRun_NoReferences(t *testing.T) {
	exec := newExecutor(t, defaultPrepareFixture(), map[string]stageHandler{stageGeneralist: answer(t)})
	paths := testPaths(t, t.TempDir())

	_, err := Run(t.Context(), exec, paths, quickRequest())
	require.NoError(t, err)
	assert.Contains(t, string(readTestFile(t, paths.OutHost, prepareFileName)),
		`"references": {
    "files": [],
    "missing_files": [],
    "urls": []
  }`)
	assert.Contains(t, string(readTestFile(t, paths.ReviewHost, contextFile)), "No references were given")
}

func TestValidateReferences(t *testing.T) {
	require.NoError(t, validateReferences(nil))
	require.NoError(t, validateReferences([]string{"https://pkg.go.dev/x", "http://example.com/a?b=c", testRefFile}))
	for _, bad := range []string{
		"/abs/ref.md", "../secret.md", "docs/../../x", "ftp://example.com/x", "https://", "file:///etc/passwd",
		"https://example.com/a b", "", "./docs/api.md",
	} {
		require.ErrorIs(t, validateReferences([]string{"docs/ok.md", bad}), ErrInvalidReference, bad)
	}
}

func TestRepairClusters(t *testing.T) {
	cand := func(id, kind string) candidate {
		c := sampleCandidate()
		c.Kind = kind
		return candidate{ID: id, Stage: strings.Split(id, "#")[0], candidateFinding: c}
	}
	a, b, c, d := cand(testCandA, KindDefect), cand(testCandB, KindAdvisory), cand("l#1", KindAdvisory), cand("l#2", KindDefect)
	raw := []rawCluster{
		{Members: []string{"unknown"}, Title: "empty after repair"},
		{Members: []string{testCandB, "l#1", testCandB}, Title: "advisory pair", Path: "x.go", LineStart: 2, LineEnd: 3,
			Kind: KindDefect},
		{Members: []string{"l#1", testCandA}, Title: "takes g#1 only", Path: "/abs.go", LineStart: 1, LineEnd: 1},
	}

	got := repairClusters(raw, []candidate{a, b, c, d})

	require.Len(t, got, 3)
	assert.Equal(t, []string{"c1", "c2", "c3"}, []string{got[0].CID, got[1].CID, got[2].CID})
	assert.Equal(t, []candidate{b, c}, got[0].Members, "repeated id dropped")
	assert.Equal(t, KindAdvisory, got[0].Kind, "kind recomputed from members")
	assert.Equal(t, "x.go", got[0].Path)
	assert.Equal(t, []candidate{a}, got[1].Members, "already-clustered l#1 dropped")
	assert.Equal(t, KindDefect, got[1].Kind)
	assert.Equal(t, testFile, got[1].Path, "invalid path falls back to the first member's location")
	assert.Equal(t, []candidate{d}, got[2].Members, "unclustered candidate becomes a singleton")
	assert.Equal(t, d.Trigger, got[2].Description)
}

func TestRepairClusters_ClusterStageFailed_AllSingletons(t *testing.T) {
	cands := []candidate{
		{ID: testCandA, candidateFinding: sampleCandidate()},
		{ID: testCandB, candidateFinding: sampleCandidate()},
	}
	got := repairClusters(nil, cands)
	require.Len(t, got, 2)
	for i, cl := range got {
		assert.Equal(t, []candidate{cands[i]}, cl.Members)
		assert.Equal(t, cands[i].Title, cl.Title)
	}
}

// citationRoot is a review directory holding head, base, module-cache and
// node_modules files.
func citationRoot(t *testing.T) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{
		"head/" + testFile:                           testSumSource,
		"base/" + testFile:                           "package sum // base\n",
		"head/" + testRefFile:                        "# API\nSum returns the total.\n",
		testModFile:                                  "package modfile\n\nfunc Parse() {}\n",
		"head/node_modules/react/package.json":       `{"version": "18.2.0"}`,
		"head/node_modules/react/index.js":           "module.exports = {};\n",
		"head/node_modules/@types/node/fs.d.ts":      "export {};\n",
		"head/node_modules/@types/node/package.json": `{"version": "20.1.0"}`,
		testEscapedModFile:                           "package toml\n\nfunc Decode() {}\n",
		testFetchedDoc:                               "---\nsource: " + testDocSourceURL + "\n---\n\nParse rejects empty input.\n",
		"head/docs/guide.md":                         "# Guide\nRun it.\n",
	} {
		writeTestFile(t, filepath.Join(dir, name), data)
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestCheckCitations_ResolvesHeadBaseModcache(t *testing.T) {
	report := checkCitations(citationRoot(t),
		"`sum.go:4` (head/sum.go:3-5), base/sum.go:1, "+testModCite+", react@18.2.0/index.js:1, "+
			"@types/node@20.1.0/fs.d.ts:1, docs/api.md:2 and https://go.dev/ref/spec.",
		groundingSources{referenceFiles: []string{testRefFile}})
	assert.ElementsMatch(t, []string{
		"sum.go:4", "head/sum.go:3-5", "base/sum.go:1", testModCite, "react@18.2.0/index.js:1",
		"@types/node@20.1.0/fs.d.ts:1", "docs/api.md:2",
	}, report.Resolved)
	assert.Empty(t, report.Unresolved)
	assert.ElementsMatch(t, []string{testModCite, "react@18.2.0/index.js:1", "@types/node@20.1.0/fs.d.ts:1",
		"docs/api.md:2"}, report.External)
	assert.Equal(t, []string{"https://go.dev/ref/spec"}, report.URLs)
	assert.True(t, report.grounded(nil))
}

func TestCheckCitations_LineBeyondEOFUnresolved(t *testing.T) {
	report := checkCitations(citationRoot(t), "sum.go:8, base/sum.go:2, sum.go:6-9, golang.org/x/mod@v0.41.0/modfile/rule.go:4, "+
		"react@17.0.0/index.js:1, missing.go:1", groundingSources{})
	assert.Empty(t, report.Resolved)
	assert.Len(t, report.Unresolved, 6)
	assert.False(t, report.grounded(nil))
}

func TestCheckCitations_TraversalRejected(t *testing.T) {
	report := checkCitations(citationRoot(t), "../../etc/passwd:1 and head/../../etc/passwd:1 and "+
		"golang.org/x/mod@v0.41.0/../../../head/sum.go:1", groundingSources{})
	assert.Empty(t, report.Resolved)
	assert.Len(t, report.Unresolved, 3)
}

func TestCheckCitations_IgnoresProse(t *testing.T) {
	report := checkCitations(citationRoot(t), "at step:2 the ratio is 3:1; see sum.go:4", groundingSources{})
	assert.Equal(t, []string{"sum.go:4"}, report.Resolved)
	assert.Empty(t, report.Unresolved)
	assert.False(t, report.grounded(nil), "a repository citation does not ground an external claim")
}

func TestDecodeVerdict_RejectsOutOfRange(t *testing.T) {
	for _, raw := range []string{
		`{"verdict":"maybe","reason":"real","confidence":0.5,"severity":1,"evidence":""}`,
		`{"verdict":"keep","reason":"vibes","confidence":0.5,"severity":1,"evidence":""}`,
		`{"verdict":"keep","reason":"real","confidence":1.5,"severity":1,"evidence":""}`,
		`{"verdict":"keep","reason":"real","confidence":0.5,"severity":4,"evidence":""}`,
	} {
		_, err := decodeVerdict(json.RawMessage(raw))
		require.ErrorIs(t, err, ErrMalformedOutput, raw)
	}
}

func TestDecodeRouter_RejectsUnknownLens(t *testing.T) {
	_, err := decodeRouter(json.RawMessage(`{"lenses":["logic","style"],"rationale":""}`))
	require.ErrorIs(t, err, ErrMalformedOutput)
}

func TestSchemas_RouterEnumMatchesLenses(t *testing.T) {
	var schema struct {
		Properties struct {
			Lenses struct {
				Items struct {
					Enum []string `json:"enum"`
				} `json:"items"`
			} `json:"lenses"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(compactSchemas[routerSchema], &schema))
	ids := make([]string, len(lenses))
	for i, l := range lenses {
		ids[i] = l.ID
		assert.NotEmpty(t, readAsset(t, "prompts/"+l.Prompt), l.ID)
		assert.Contains(t, readAsset(t, "prompts/"+routerPrompt), "`"+l.ID+"`")
	}
	assert.Equal(t, ids, schema.Properties.Lenses.Items.Enum)
}

func TestSchemas_VerdictReasonsMatch(t *testing.T) {
	var schema struct {
		Properties struct {
			Reason struct {
				Enum []string `json:"enum"`
			} `json:"reason"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(compactSchemas[verdictSchema], &schema))
	assert.Equal(t, verdictReasons, schema.Properties.Reason.Enum)
	verifier := readAsset(t, "prompts/"+verifierPrompt)
	for _, reason := range verdictReasons {
		assert.Contains(t, verifier, "`"+reason+"`")
	}
}

func TestPrompts_LensIntegrationGrounding(t *testing.T) {
	prompt := readAsset(t, "prompts/lens_integration.md")
	for _, want := range []string{"no web access", "cannot be fetched", "docs/", "source URL", testUntrusted,
		"gomodcache/", "head/node_modules/", "module@version/path:line", "reference", "`integration`"} {
		assert.Contains(t, prompt, want)
	}
	assert.Contains(t, readAsset(t, "prompts/"+routerPrompt), "references")
	assert.Contains(t, readAsset(t, "prompts/"+verifierPrompt), "ungrounded_external_claim")
}

func TestPrompts_DeepStagesNameTheirInputs(t *testing.T) {
	cluster := clusterSpec([]candidate{{ID: testCandA, candidateFinding: sampleCandidate()}}, testCheap)
	assert.Contains(t, stagePrompt("/r", cluster), "REVIEW_DIR/inputs/cluster.json")
	verify := verifySpecs(repairClusters(nil, []candidate{{ID: testCandA, candidateFinding: sampleCandidate()}}), testStrong)
	require.Len(t, verify, 1)
	prompt := stagePrompt("/r", verify[0])
	assert.Contains(t, prompt, "REVIEW_DIR/inputs/verify-c1.json")
	assert.True(t, slices.Contains(verify[0].Reads, contextFile))
	assert.Contains(t, prompt, "/r/prompts/verifier_refute.md")
}

func TestCheckCitations_ResolvesEscapedModuleCachePaths(t *testing.T) {
	for _, cite := range []string{
		"github.com/BurntSushi/toml@v1.3.2/decode.go:3",
		"github.com/!burnt!sushi/toml@v1.3.2/decode.go:3",
		"gomodcache/github.com/!burnt!sushi/toml@v1.3.2/decode.go:1-3",
	} {
		report := checkCitations(citationRoot(t), "see "+cite, groundingSources{})
		assert.Equal(t, []string{cite}, report.Resolved, cite)
		assert.Equal(t, []string{cite}, report.External, cite)
	}
}

func TestCitationReport_OnlyReferenceURLsGround(t *testing.T) {
	report := checkCitations(citationRoot(t), "per "+testRefURL+" and https://pkg.go.dev/made/up", groundingSources{})
	assert.False(t, report.grounded(nil), "a URL from model memory grounds nothing")
	assert.False(t, report.grounded([]string{"https://other.example/doc"}))
	assert.True(t, report.grounded([]string{testRefURL}))
}

func TestScreenCitations_GroundingRuleFollowsTheIntegrationStage(t *testing.T) {
	ungrounded := sampleCandidate()
	ungrounded.Category, ungrounded.Evidence = "api-misuse", "sum.go:4 calls modfile.Parse wrongly"
	fromURL := ungrounded
	fromURL.Evidence = "sum.go:4 contradicts " + testRefURL
	integration := lensStagePrefix + lensIntegration
	generalistOnIntegration := ungrounded
	generalistOnIntegration.Category = lensIntegration
	cands := []candidate{
		{ID: integration + "#1", Stage: integration, candidateFinding: ungrounded},
		{ID: integration + "#2", Stage: integration, candidateFinding: fromURL},
		{ID: testCandidateID, Stage: stageGeneralist, candidateFinding: generalistOnIntegration},
	}

	kept, dropped := screenCitations(citationRoot(t), cands, groundingSources{urls: []string{testRefURL}})
	require.Len(t, dropped, 1)
	assert.Equal(t, dropUngrounded, dropped[0].Reason)
	require.Len(t, kept, 2)
	assert.Equal(t, []string{integration + "#2", testCandidateID}, []string{kept[0].ID, kept[1].ID})
}

func TestCapVerification_KeepsHighestRankedInClusterOrder(t *testing.T) {
	clusters := make([]cluster, verifyBudget+2)
	for i := range clusters {
		c := sampleCandidate()
		c.Title, c.Confidence = fmt.Sprintf("issue %d", i), 0.9
		if i == 0 || i == 5 {
			c.Confidence = 0.2 // the two lowest-ranked clusters
		}
		clusters[i] = cluster{
			CID: fmt.Sprintf("c%d", i+1), Title: c.Title, Path: c.Path, LineStart: c.LineStart, Kind: c.Kind,
			Members: []candidate{{
				ID: fmt.Sprintf("%s#%d", stageGeneralist, i+1), Stage: stageGeneralist, candidateFinding: c,
			}},
		}
	}

	kept, over := capVerification(clusters)
	require.Len(t, kept, verifyBudget)
	assert.Equal(t, "c2", kept[0].CID)
	assert.Equal(t, "c5", kept[3].CID)
	assert.Equal(t, "c7", kept[4].CID)
	require.Len(t, over, 2)
	assert.Equal(t, []string{"issue 0", "issue 5"}, []string{over[0].Title, over[1].Title})
	assert.Equal(t, dropOverBudget, over[0].Reason)
}

func TestCapVerification_WithinBudgetUnchanged(t *testing.T) {
	clusters := []cluster{{CID: "c1", Members: []candidate{{ID: testCandidateID, candidateFinding: sampleCandidate()}}}}
	kept, over := capVerification(clusters)
	assert.Equal(t, clusters, kept)
	assert.Empty(t, over)
}

// fetchedDocSources has testFetchedDoc placed, recording testDocSourceURL.
func fetchedDocSources() groundingSources {
	return groundingSources{docFiles: []string{testFetchedDoc}, urls: []string{testDocSourceURL}}
}

func TestCheckCitations_ResolvesFetchedDocs(t *testing.T) {
	report := checkCitations(citationRoot(t), "per "+testFetchedDoc+":3-5 and "+testFetchedDoc+":40",
		fetchedDocSources())
	assert.Equal(t, []string{testFetchedDoc + ":3-5"}, report.Resolved)
	assert.Equal(t, []string{testFetchedDoc + ":3-5"}, report.External)
	assert.Equal(t, []string{testFetchedDoc + ":40"}, report.Unresolved)
	assert.True(t, report.grounded(nil))
}

func TestCheckCitations_UnplacedDocsPathResolvesToHead(t *testing.T) {
	report := checkCitations(citationRoot(t), "see "+testFetchedDoc+":1", groundingSources{})
	assert.Empty(t, report.Resolved, "a docs/ file that was not placed is looked up in head/")
	assert.Equal(t, []string{testFetchedDoc + ":1"}, report.Unresolved)
}

func TestCheckCitations_RepoDocsStillResolveToHead(t *testing.T) {
	report := checkCitations(citationRoot(t), "see docs/guide.md:2", fetchedDocSources())
	assert.Equal(t, []string{"docs/guide.md:2"}, report.Resolved)
	assert.Empty(t, report.External)
	assert.False(t, report.grounded(nil))
}

func TestCheckCitations_DocsTraversalRejected(t *testing.T) {
	report := checkCitations(citationRoot(t), "docs/../head/sum.go:1 and "+testFetchedDoc+"/../../x:1",
		fetchedDocSources())
	assert.Empty(t, report.Resolved)
	assert.Len(t, report.Unresolved, 2)
}

func TestCitationReport_DocSourceURLsGround(t *testing.T) {
	g := fetchedDocSources()
	assert.True(t, checkCitations(citationRoot(t), "per "+testDocSourceURL, g).grounded(g.urls))
	assert.False(t, checkCitations(citationRoot(t), "per https://pkg.go.dev/made/up", g).grounded(g.urls),
		"a URL no fetched document records grounds nothing")
}

func TestScreenCitations_IntegrationLensKeepsDocCitations(t *testing.T) {
	fromDoc := sampleCandidate()
	fromDoc.Evidence = "sum.go:4 passes empty input, which " + testFetchedDoc + ":5 (" + testDocSourceURL +
		") says Parse rejects"
	fromMemory := fromDoc
	fromMemory.Evidence = "sum.go:4 passes empty input, which https://pkg.go.dev/made/up says Parse rejects"
	integration := lensStagePrefix + lensIntegration
	cands := []candidate{
		{ID: integration + "#1", Stage: integration, candidateFinding: fromDoc},
		{ID: integration + "#2", Stage: integration, candidateFinding: fromMemory},
	}

	kept, dropped := screenCitations(citationRoot(t), cands, fetchedDocSources())
	require.Len(t, kept, 1)
	assert.Equal(t, integration+"#1", kept[0].ID)
	require.Len(t, dropped, 1)
	assert.Equal(t, dropUngrounded, dropped[0].Reason)
}

func TestNewGroundingSources_UnionsReferenceAndDocURLs(t *testing.T) {
	g := newGroundingSources(Prepared{
		References: References{Files: []string{testRefFile}, URLs: []string{testRefURL}},
		Docs: DocsReport{Jobs: []DocJobRecord{
			{Files: []DocFile{
				{Path: testFetchedDoc, Sources: []string{testRefURL, testDocSourceURL}},
				{Path: "docs/docs-1-x-2.md", Sources: []string{testDocSourceURL}},
			}},
			{Status: DocJobFailed},
		}},
	})
	assert.Equal(t, groundingSources{
		referenceFiles: []string{testRefFile},
		docFiles:       []string{testFetchedDoc, "docs/docs-1-x-2.md"},
		urls:           []string{testRefURL, testDocSourceURL},
	}, g)
}
