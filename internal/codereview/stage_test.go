package codereview

import (
	"context"
	"fmt"
	"os"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/agents"
)

var testTiers = agents.ModelTiers{Cheap: testCheap, Strong: testStrong}

func stageModels(specs []stageSpec) map[string]agents.ModelName {
	out := map[string]agents.ModelName{}
	for _, s := range specs {
		out[s.ID] = s.Model
	}
	return out
}

func TestPlanStages_QuickUsesCheapTierAndIgnoresDesign(t *testing.T) {
	specs := planStages(ModeQuick, testTiers, "", true)
	assert.Equal(t, map[string]agents.ModelName{stageGeneralist: testCheap}, stageModels(specs))
	assert.Equal(t, []string{"prompts/_context.md", contextFile, "prompts/finder_generalist.md"}, specs[0].Reads)
	assert.Equal(t, findingsSchema, specs[0].Schema)
}

func TestPlanStages_StandardStrongGeneralistAndDesign(t *testing.T) {
	specs := planStages(ModeStandard, testTiers, "", true)
	assert.Equal(t, map[string]agents.ModelName{stageGeneralist: testStrong, stageDesign: testStrong}, stageModels(specs))
	assert.Equal(t, "prompts/finder_design.md", specs[1].Reads[2])
}

func TestPlanStages_ModelOverridesGeneralistOnly(t *testing.T) {
	const override agents.ModelName = "override"
	assert.Equal(t, map[string]agents.ModelName{stageGeneralist: override},
		stageModels(planStages(ModeQuick, testTiers, override, false)))
	assert.Equal(t, map[string]agents.ModelName{stageGeneralist: override, stageDesign: testStrong},
		stageModels(planStages(ModeStandard, testTiers, override, true)))
}

// newTestRunner builds a stageRunner over exec with fresh directories.
func newTestRunner(t *testing.T, exec Executor) stageRunner {
	t.Helper()
	paths := testPaths(t, t.TempDir())
	dirs, err := openReviewDirs(paths)
	require.NoError(t, err)
	t.Cleanup(dirs.close)
	store, err := openCheckpointStore(paths.CacheHost, "key")
	require.NoError(t, err)
	t.Cleanup(store.close)
	progress, err := openProgressLog(dirs.out)
	require.NoError(t, err)
	t.Cleanup(progress.close)
	return stageRunner{
		exec: exec, agent: fakeAgent{}, paths: paths, review: dirs.review, out: dirs.out, store: store,
		progress: progress, contextDigest: "ctx", slots: make(chan struct{}, maxParallelStages),
	}
}

func TestRunStage_MalformedOutputFailsWithoutCheckpoint(t *testing.T) {
	exec := &fakeExecutor{t: t, stages: map[string]stageHandler{
		stageGeneralist: func(inv Invocation) int {
			writeTestFile(t, inv.Stdout, `{"findings": "not a list"}`)
			return 0
		},
	}}
	runner := newTestRunner(t, exec)
	spec := planStages(ModeQuick, testTiers, "", false)[0]

	outcome := runner.run(t.Context(), spec)
	var stageErr *StageError
	require.ErrorAs(t, outcome.Err, &stageErr)
	assert.Equal(t, stageGeneralist, stageErr.StageID)
	require.ErrorIs(t, outcome.Err, ErrMalformedOutput)
	_, cached := runner.store.load(spec.ID, inputDigest(spec, runner.contextDigest))
	assert.False(t, cached)
}

func TestRunStage_NoStructuredOutputFails(t *testing.T) {
	exec := &fakeExecutor{t: t, stages: map[string]stageHandler{
		stageGeneralist: func(inv Invocation) int {
			writeTestFile(t, inv.Stdout, "plain text")
			return 0
		},
	}}
	outcome := newTestRunner(t, exec).run(t.Context(), planStages(ModeQuick, testTiers, "", false)[0])
	require.ErrorIs(t, outcome.Err, agents.ErrNoStructuredOutput)
}

func TestRunStage_NonZeroExitIsStageExited(t *testing.T) {
	exec := &fakeExecutor{t: t, stages: map[string]stageHandler{stageGeneralist: failStage}}
	outcome := newTestRunner(t, exec).run(t.Context(), planStages(ModeQuick, testTiers, "", false)[0])
	require.ErrorIs(t, outcome.Err, ErrStageExited)
}

func TestRunStage_CancelledWhileWaitingForSlot(t *testing.T) {
	runner := newTestRunner(t, &fakeExecutor{t: t})
	for range maxParallelStages {
		runner.slots <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	outcome := runner.run(ctx, planStages(ModeQuick, testTiers, "", false)[0])
	require.ErrorIs(t, outcome.Err, context.Canceled)
}

// countingExecutor records the peak number of concurrent Run calls.
type countingExecutor struct {
	mu       sync.Mutex
	inFlight int
	peak     int
}

func (c *countingExecutor) Run(_ context.Context, inv Invocation) (int, error) {
	c.mu.Lock()
	c.inFlight++
	c.peak = max(c.peak, c.inFlight)
	c.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	c.mu.Lock()
	c.inFlight--
	c.mu.Unlock()
	if err := os.MkdirAll(path.Dir(inv.Stdout), 0o750); err != nil {
		return 0, err
	}
	return 0, os.WriteFile(inv.Stdout, []byte(`{"findings":[]}`), 0o600)
}

func TestRunAll_ConcurrencyBoundedAndOrdered(t *testing.T) {
	exec := &countingExecutor{}
	runner := newTestRunner(t, exec)
	var specs []stageSpec
	for i := range 3 * maxParallelStages {
		specs = append(specs, finderSpec(fmt.Sprintf("stage-%d", i), testCheap, generalistPrompt))
	}

	outcomes := runner.runAll(t.Context(), specs)

	require.Len(t, outcomes, len(specs))
	for i, o := range outcomes {
		require.NoError(t, o.Err)
		assert.Equal(t, specs[i].ID, o.Spec.ID)
	}
	assert.LessOrEqual(t, exec.peak, maxParallelStages)
	assert.Greater(t, exec.peak, 1)
}
