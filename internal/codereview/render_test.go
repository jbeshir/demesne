package codereview

import (
	"flag"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

func TestRenderMarkdown_Golden(t *testing.T) {
	findings := []Finding{
		{
			ID: "F1", Title: "Loop skips the first element", Path: testFile, LineStart: 3, LineEnd: 4,
			Severity: 1, Kind: KindDefect, Category: "logic", Trigger: "Sum([]int{1}) returns 0",
			Evidence: "sum.go:3 `i := 1`", Confidence: 0.9, Finders: []string{testCandidateID, "design#2"},
		},
		{
			ID: "F2", Title: "[duplication] Re-implements slices.Max", Path: "max.go", LineStart: 10, LineEnd: 18,
			Severity: 3, Kind: KindAdvisory, Category: "design", Trigger: "Two copies drift",
			Evidence: "stdlib slices.Max", Confidence: 0.6, Finders: []string{"design#1"},
		},
	}
	summary := Summary{
		Mode: ModeStandard, Provider: testProvider, BaseRef: testBaseRef, BaseSHA: testBaseSHA, HeadSHA: testHeadSHA,
		Stages:       []StageRun{{ID: stageGeneralist, Model: testStrong}, {ID: stageDesign, Model: testStrong}},
		CachedStages: []string{stageDesign},
		FailedStages: []StageFailure{},
		Dropped: []DroppedFinding{
			{Title: "Old bug", Path: "old.go", LineStart: 7, Reason: dropNotIntroduced, Finders: []string{"generalist#2"}},
		},
		Dependencies: []DependencyStatus{{Ecosystem: "go", Status: "ok", Log: "deps/go.log"}},
		Instructions: &InstructionsFile{Path: testInstructions, Found: true},
	}

	got := renderMarkdown(findings, summary)

	const golden = "review.golden.md"
	if *updateGolden {
		writeTestFile(t, filepath.Join("testdata", golden), got)
	}
	assert.Equal(t, string(readTestFile(t, "testdata", golden)), got)
}

func TestRenderMarkdown_EmptyAndFailed(t *testing.T) {
	got := renderMarkdown(nil, Summary{
		Mode: ModeQuick, Provider: testProvider,
		Stages:       []StageRun{{ID: stageGeneralist, Model: testCheap}},
		FailedStages: []StageFailure{{ID: stageGeneralist, Error: "stage generalist: boom"}},
	})
	assert.Contains(t, got, "No findings.")
	assert.True(t, strings.HasSuffix(got, "## Failed stages\n\n- generalist: stage generalist: boom\n"))
	assert.NotContains(t, got, "## Defects")
}
