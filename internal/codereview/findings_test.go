package codereview

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func cand(id, stage string, f candidateFinding) candidate {
	return candidate{ID: id, Stage: stage, candidateFinding: f}
}

func TestValidCandidate(t *testing.T) {
	ok := sampleCandidate()
	assert.True(t, validCandidate(ok))
	cases := map[string]func(*candidateFinding){
		"empty path":     func(f *candidateFinding) { f.Path = "" },
		"absolute path":  func(f *candidateFinding) { f.Path = "/etc/passwd" },
		"traversal":      func(f *candidateFinding) { f.Path = "../../etc/passwd" },
		"inner dotdot":   func(f *candidateFinding) { f.Path = "a/../../b" },
		"zero line":      func(f *candidateFinding) { f.LineStart = 0 },
		"inverted range": func(f *candidateFinding) { f.LineEnd = f.LineStart - 1 },
		"severity high":  func(f *candidateFinding) { f.Severity = 4 },
		"severity low":   func(f *candidateFinding) { f.Severity = -1 },
		"unknown kind":   func(f *candidateFinding) { f.Kind = "nit" },
		"confidence":     func(f *candidateFinding) { f.Confidence = 1.5 },
		"empty title":    func(f *candidateFinding) { f.Title = "" },
	}
	for name, edit := range cases {
		f := ok
		edit(&f)
		assert.False(t, validCandidate(f), name)
	}
}

func TestMergeDuplicates_OverlapAcrossStagesMerges(t *testing.T) {
	a := sampleCandidate()
	b := sampleCandidate()
	b.LineStart, b.LineEnd, b.Severity, b.Confidence, b.Title = 4, 6, 0, 0.95, "Off by one"
	got := mergeDuplicates([]candidate{cand(testCandidateID, stageGeneralist, a), cand("design#1", stageDesign, b)})

	assert.Equal(t, []Finding{{
		Title: "Off by one", Path: a.Path, LineStart: 4, LineEnd: 6, Severity: 0, Kind: KindDefect,
		Category: a.Category, Trigger: a.Trigger, Evidence: a.Evidence, Confidence: 0.95,
		Finders: []string{testCandidateID, "design#1"},
	}}, got)
}

func TestMergeDuplicates_DistinctKept(t *testing.T) {
	base := sampleCandidate()
	disjoint := base
	disjoint.LineStart, disjoint.LineEnd = 20, 21
	otherKind := base
	otherKind.Kind = KindAdvisory
	otherFile := base
	otherFile.Path = "other.go"
	sameStage := base

	got := mergeDuplicates([]candidate{
		cand(testCandidateID, stageGeneralist, base),
		cand("generalist#2", stageGeneralist, sameStage),
		cand("design#1", stageDesign, disjoint),
		cand("design#2", stageDesign, otherKind),
		cand("design#3", stageDesign, otherFile),
	})
	assert.Len(t, got, 5)
}

func TestMergeMembers_TieKeepsEarliest(t *testing.T) {
	members := []candidate{
		cand("a#1", "a", candidateFinding{Title: "first", Severity: 2, Confidence: 0.8}),
		cand("b#1", "b", candidateFinding{Title: "second", Severity: 1, Confidence: 0.8}),
		cand("c#1", "c", candidateFinding{Title: "low", Severity: 3, Confidence: 0.5}),
	}
	canonical, severity, finders := mergeMembers(members)
	assert.Equal(t, "first", canonical.Title)
	assert.Equal(t, 1, severity)
	assert.Equal(t, []string{"a#1", "b#1", "c#1"}, finders)
}

func TestRankFindings_Order(t *testing.T) {
	in := []Finding{
		{Title: "advisory", Kind: KindAdvisory, Severity: 0, Confidence: 1},
		{Title: "p2", Kind: KindDefect, Severity: 2, Confidence: 0.9},
		{Title: "p1 low", Kind: KindDefect, Severity: 1, Confidence: 0.5},
		{Title: "p1 high b", Kind: KindDefect, Severity: 1, Confidence: 0.8, Path: "b.go"},
		{Title: "p1 high a", Kind: KindDefect, Severity: 1, Confidence: 0.8, Path: "a.go"},
	}
	var titles []string
	for _, f := range rankFindings(in) {
		titles = append(titles, f.Title)
	}
	assert.Equal(t, []string{"p1 high a", "p1 high b", "p1 low", "p2", "advisory"}, titles)
	assert.Equal(t, "advisory", in[0].Title, "input is not reordered")
}

func TestApplyDefectBudget_KeepsAdvisories(t *testing.T) {
	ranked := []Finding{
		{Title: "d1", Kind: KindDefect}, {Title: "d2", Kind: KindDefect}, {Title: "d3", Kind: KindDefect, Finders: []string{"g#3"}},
		{Title: "a1", Kind: KindAdvisory},
	}
	kept, over := applyDefectBudget(ranked, 2)
	assert.Equal(t, []Finding{ranked[0], ranked[1], ranked[3]}, kept)
	assert.Equal(t, []DroppedFinding{{Title: "d3", Reason: dropOverBudget, Finders: []string{"g#3"}}}, over)
}

func TestBuildReport_DropsNotIntroducedAndInvalid(t *testing.T) {
	old := sampleCandidate()
	old.Introduced = false
	bad := sampleCandidate()
	bad.Path = "../outside.go"
	kept := sampleCandidate()
	kept.Path = "kept.go"
	runner := newTestRunner(t, &fakeExecutor{t: t})

	out := []stageOutcome{
		{Spec: stageSpec{ID: stageGeneralist}, Output: mustFindingsJSON(t, old, bad, kept)},
		{Spec: stageSpec{ID: stageDesign}, Err: &StageError{StageID: stageDesign, Err: ErrStageExited}},
	}
	got := buildReport(out, runner.progress)

	assert.Len(t, got.findings, 1)
	assert.Equal(t, "F1", got.findings[0].ID)
	assert.Equal(t, []string{"generalist#3"}, got.findings[0].Finders)
	assert.Equal(t, []DroppedFinding{
		{Title: old.Title, Path: old.Path, LineStart: old.LineStart, Reason: dropNotIntroduced, Finders: []string{testCandidateID}},
		{Title: bad.Title, Path: bad.Path, LineStart: bad.LineStart, Reason: dropInvalid, Finders: []string{"generalist#2"}},
	}, got.dropped)
}
