package codereview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jbeshir/demesne/internal/agents"
)

// maxParallelStages bounds how many stage CLIs run at once in the sandbox.
const maxParallelStages = 6

// Stage ids; each is also the stage's working-directory and out-directory
// name, and the prefix of its candidate ids ("generalist#1"). Lens stages
// are lensStagePrefix + lens id, verifier stages verifyStagePrefix +
// cluster id.
const (
	stageGeneralist   = "generalist"
	stageDesign       = "design"
	stageRouter       = "router"
	stageCluster      = "cluster"
	lensStagePrefix   = "lens-"
	verifyStagePrefix = "verify-"
)

// Stage run files.
const (
	stagesDir          = "stages"
	transcriptFileName = "transcript.jsonl"
	stderrFileName     = "stderr.log"
	outputFileName     = "output.json"
	// inputsDir holds, in the review directory, the input file of each
	// stage that has one (inputs/<stage>.json).
	inputsDir = "inputs"
	// reviewDirToken stands in for the review directory when digesting a
	// stage prompt, so checkpoints don't depend on the job's paths.
	reviewDirToken = "$REVIEW_DIR"
)

var (
	// ErrStageExited is wrapped by a StageError when the stage CLI exits
	// non-zero.
	ErrStageExited = errors.New("stage command exited non-zero")
	// ErrMalformedOutput is wrapped by a StageError when the stage's answer
	// does not decode as its schema's shape.
	ErrMalformedOutput = errors.New("stage output does not match its schema")
)

// StageError is one stage's failure.
type StageError struct {
	StageID string
	Err     error
}

func (e *StageError) Error() string { return fmt.Sprintf("stage %s: %v", e.StageID, e.Err) }

func (e *StageError) Unwrap() error { return e.Err }

// stageSpec is one planned stage run.
type stageSpec struct {
	ID string
	// Reads are the review-directory files the stage reads first, in order:
	// its embedded prompts and meta/context.md.
	Reads []string
	// Task is the instruction that follows the reads in the argv prompt.
	Task   string
	Model  agents.ModelName
	Schema string
	// Input is the stage's input file content, written to
	// inputs/<id>.json; nil for a stage without one.
	Input json.RawMessage
}

// finderSpec is a finder stage: it reads the shared context, then prompts
// in order, and reports findings.
func finderSpec(id string, model agents.ModelName, prompts ...string) stageSpec {
	reads := []string{path.Join(promptsDir, contextPrompt), contextFile}
	for _, p := range prompts {
		reads = append(reads, path.Join(promptsDir, p))
	}
	return stageSpec{
		ID:    id,
		Reads: reads,
		Task: fmt.Sprintf("perform that review of the change in REVIEW_DIR. This is independent review attempt "+
			"%q; work on your own judgement. Return your findings as the structured output.", id),
		Model:  model,
		Schema: findingsSchema,
	}
}

// planStages lists the finders a mode runs before any routing. model
// overrides the generalist's tier when non-empty; design gates the
// advisory design finder (ignored in quick mode).
func planStages(mode Mode, tiers agents.ModelTiers, model agents.ModelName, design bool) []stageSpec {
	generalist := func(tier agents.ModelName) stageSpec {
		if model != "" {
			tier = model
		}
		return finderSpec(stageGeneralist, tier, generalistPrompt)
	}
	switch mode {
	case ModeQuick:
		return []stageSpec{generalist(tiers.Cheap)}
	case ModeStandard, ModeDeep:
		specs := []stageSpec{generalist(tiers.Strong)}
		if design {
			specs = append(specs, finderSpec(stageDesign, tiers.Strong, designPrompt))
		}
		return specs
	}
	return nil
}

// inputPath is the review-directory path of a stage's input file.
func inputPath(id string) string {
	return path.Join(inputsDir, id+".json")
}

// stagePrompt is the short argv prompt; everything else lives in files it
// names.
func stagePrompt(reviewDir string, spec stageSpec) string {
	reads := make([]string, len(spec.Reads))
	for i, f := range spec.Reads {
		reads[i] = reviewDir + "/" + f
	}
	return fmt.Sprintf("REVIEW_DIR=%s\n\nRead %s, and %s", reviewDir, strings.Join(reads, ", then "), spec.Task)
}

// stageOutcome is a finished stage: its schema-checked output, or Err.
type stageOutcome struct {
	Spec   stageSpec
	Output json.RawMessage
	Cached bool
	Err    error
}

// stageRunner runs stages through the executor with bounded parallelism,
// reusing and saving checkpoints.
type stageRunner struct {
	exec          Executor
	agent         StageAgent
	paths         Paths
	review        *os.Root
	out           *os.Root
	store         checkpointStore
	progress      *progressLog
	contextDigest string
	slots         chan struct{}
}

// runAll runs specs concurrently and returns their outcomes in spec order.
func (r stageRunner) runAll(ctx context.Context, specs []stageSpec) []stageOutcome {
	outcomes := make([]stageOutcome, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		wg.Go(func() { outcomes[i] = r.run(ctx, spec) })
	}
	wg.Wait()
	return outcomes
}

// run runs one stage once a parallelism slot is free.
func (r stageRunner) run(ctx context.Context, spec stageSpec) stageOutcome {
	digest := inputDigest(spec, r.contextDigest)
	if output, ok := r.store.load(spec.ID, digest); ok {
		r.progress.logf("%s: reused checkpoint", spec.ID)
		r.recordOutput(spec.ID, output)
		return stageOutcome{Spec: spec, Output: output, Cached: true}
	}
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return r.failed(spec, ctx.Err())
	}
	defer func() { <-r.slots }()

	r.progress.logf("%s: started (model %s)", spec.ID, spec.Model)
	output, err := r.execute(ctx, spec)
	if err != nil {
		return r.failed(spec, err)
	}
	saved := checkpoint{StageID: spec.ID, Model: spec.Model, InputDigest: digest, Output: output}
	if err := r.store.save(saved); err != nil {
		r.progress.logf("%s: checkpoint not saved: %v", spec.ID, err)
	}
	r.recordOutput(spec.ID, output)
	r.progress.logf("%s: finished", spec.ID)
	return stageOutcome{Spec: spec, Output: output}
}

// execute runs the stage CLI and extracts its checked answer.
func (r stageRunner) execute(ctx context.Context, spec stageSpec) (json.RawMessage, error) {
	if err := r.writeInput(spec); err != nil {
		return nil, err
	}
	outDir := path.Join(stagesDir, spec.ID)
	argv := r.agent.StructuredCommand(agents.StructuredRequest{
		Prompt:     stagePrompt(r.paths.ReviewSandbox, spec),
		Model:      spec.Model,
		Schema:     compactSchemas[spec.Schema],
		SchemaPath: path.Join(r.paths.ReviewSandbox, schemasDir, spec.Schema),
	})
	code, err := r.exec.Run(ctx, Invocation{
		Dir:    path.Join(r.paths.StageWorkSandbox, spec.ID),
		Argv:   argv,
		Stdout: path.Join(r.paths.OutSandbox, outDir, transcriptFileName),
		Stderr: path.Join(r.paths.OutSandbox, outDir, stderrFileName),
	})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%w (exit %d; see %s)", ErrStageExited, code, path.Join(outDir, stderrFileName))
	}
	transcript, err := r.out.ReadFile(path.Join(outDir, transcriptFileName))
	if err != nil {
		return nil, fmt.Errorf("read transcript: %w", err)
	}
	output, err := r.agent.StructuredOutput(transcript)
	if err != nil {
		return nil, err
	}
	if err := checkOutput(spec.Schema, output); err != nil {
		return nil, err
	}
	return output, nil
}

// writeInput writes the stage's input file into the review directory, where
// the stage reads it.
func (r stageRunner) writeInput(spec stageSpec) error {
	if spec.Input == nil {
		return nil
	}
	if err := r.review.MkdirAll(inputsDir, dirPerm); err != nil {
		return fmt.Errorf("create %s: %w", inputsDir, err)
	}
	if err := r.review.WriteFile(inputPath(spec.ID), spec.Input, filePerm); err != nil {
		return fmt.Errorf("write stage input: %w", err)
	}
	return nil
}

// checkOutput decodes output as its schema's Go shape (and checks the values
// its enums and ranges allow), so malformed answers fail the stage instead
// of being checkpointed.
func checkOutput(schema string, output json.RawMessage) error {
	var err error
	switch schema {
	case findingsSchema:
		_, err = decodeFindings(output)
	case routerSchema:
		_, err = decodeRouter(output)
	case clusterSchema:
		_, err = decodeClusters(output)
	case verdictSchema:
		_, err = decodeVerdict(output)
	}
	return err
}

func (r stageRunner) failed(spec stageSpec, err error) stageOutcome {
	r.progress.logf("%s: failed: %v", spec.ID, err)
	return stageOutcome{Spec: spec, Err: &StageError{StageID: spec.ID, Err: err}}
}

// recordOutput writes the stage's answer to stages/<id>/output.json in the
// out directory for inspection; failure only costs that copy.
func (r stageRunner) recordOutput(id string, output json.RawMessage) {
	dir := path.Join(stagesDir, id)
	err := r.out.MkdirAll(dir, dirPerm)
	if err == nil {
		err = r.out.WriteFile(path.Join(dir, outputFileName), output, filePerm)
	}
	if err != nil {
		r.progress.logf("%s: output copy not written: %v", id, err)
	}
}

// progressLog appends timestamped stage events to the out directory's
// progress log. Safe for concurrent use.
type progressLog struct {
	mu sync.Mutex
	f  *os.File
}

func openProgressLog(out *os.Root) (*progressLog, error) {
	f, err := out.OpenFile(ProgressLogName, os.O_CREATE|os.O_WRONLY|os.O_APPEND, filePerm)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", ProgressLogName, err)
	}
	return &progressLog{f: f}, nil
}

// logf writes one line; the log is best-effort, so write errors are
// dropped.
func (p *progressLog) logf(format string, args ...any) {
	line := time.Now().UTC().Format(time.RFC3339) + " " + strings.TrimSpace(fmt.Sprintf(format, args...)) + "\n"
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.f.WriteString(line)
}

func (p *progressLog) close() { _ = p.f.Close() }
