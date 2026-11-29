package codereview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/jbeshir/demesne/internal/agents"
)

// Invocation is one command run inside the review sandbox.
type Invocation struct {
	// Dir is the in-sandbox working directory; the executor creates it.
	Dir  string
	Argv []string
	// Stdout and Stderr are in-sandbox files receiving the command's
	// streams; the executor creates their parent directories.
	Stdout string
	Stderr string
	// AgentCredentials gives the command the agent's environment (its
	// sandbox token and proxy settings). Only stages, which run the agent
	// CLI, need it; prepare runs without it.
	AgentCredentials bool
}

// Executor runs commands inside the review sandbox. Implementations must be
// safe for concurrent use: stages run in parallel. Run returns the command's
// exit code; err is reserved for failures to run it at all.
type Executor interface {
	Run(ctx context.Context, inv Invocation) (exitCode int, err error)
}

// StageAgent is the provider that runs every stage of a review.
// agents.Agent satisfies it.
type StageAgent interface {
	Name() string
	StructuredCommand(req agents.StructuredRequest) []string
	StructuredOutput(transcript []byte) (json.RawMessage, error)
	ModelTiers() agents.ModelTiers
}

// DocFetcher runs the research jobs that fetch external documentation for a
// review. Fetch runs job to completion and returns the host directory
// mounted at the job's /out; the engine reads the documents from its
// ResearchOutDocs directory. Safe for concurrent use.
type DocFetcher interface {
	Fetch(ctx context.Context, job DocJob) (string, error)
}

// DocJob is one research job. Prompt is built by researchPrompt from a URL
// or a dependency's ecosystem, name and versions only.
type DocJob struct {
	// Name is docs-1, docs-2, ...: unique per review, a valid child name.
	Name string
	// Model is the review provider's cheap tier.
	Model  agents.ModelName
	Prompt string
}

// Paths maps the review's sandbox paths to where the host reads them. The
// review and out directories are bind mounts, so a file written in the
// sandbox at ReviewSandbox/x is visible on the host at ReviewHost/x.
type Paths struct {
	ReviewSandbox string
	ReviewHost    string
	OutSandbox    string
	OutHost       string
	// CacheHost is the host directory holding stage checkpoints across runs.
	CacheHost string
	// StageWorkSandbox is the in-sandbox directory holding each stage's
	// working directory. It must be sandbox-local rather than under a shared
	// mount, so the stage CLI loads no CLAUDE.md or AGENTS.md from its
	// ancestors.
	StageWorkSandbox string
	// RepoSandbox is the repository's in-sandbox path.
	RepoSandbox string
	// RepoIdentity names the repository stably across runs (its resolved
	// host path); it is part of the checkpoint key.
	RepoIdentity string
}

// Request is one review.
type Request struct {
	Mode Mode
	// Base is the base revision; empty selects the merge-base of head with
	// the default branch.
	Base string
	// Head is the head revision; empty selects HEAD.
	Head string
	// Instructions is a repo-relative path to review rules (e.g. CLAUDE.md);
	// empty when the caller gave none.
	Instructions string
	// Design runs the advisory design finder (standard and deep modes).
	Design bool
	// References are http(s) URLs or repo-relative paths of documents the
	// change must agree with (API docs, specs); every finder is told of them.
	References []string
	// Model overrides the generalist finder's model; empty selects the mode's
	// tier.
	Model agents.ModelName
	Agent StageAgent
	// FetchDocs fetches external docs for reference URLs and changed
	// dependencies (standard and deep modes; see planDocs).
	FetchDocs bool
	// Docs runs the docs research jobs; Run requires it when FetchDocs is
	// set (ErrNoDocFetcher).
	Docs DocFetcher
}

// Result is a finished review: exactly what findings.json, review.json and
// REVIEW.md hold.
type Result struct {
	Findings       []Finding
	Summary        Summary
	ReviewMarkdown string
	// ExitCode is 0 when at least one finder stage succeeded, else 1.
	ExitCode int
}

// Output file names in the job's out directory.
const (
	findingsFileName = "findings.json"
	summaryFileName  = "review.json"
	reviewFileName   = "REVIEW.md"
	prepareFileName  = "prepare.json"
	// ProgressLogName is the out-directory file the engine appends one line
	// to per stage event, for live progress.
	ProgressLogName = "progress.log"
)

// ErrNoDocFetcher is returned by Run for a request that fetches docs but
// has no DocFetcher to run the research jobs.
var ErrNoDocFetcher = errors.New("docs fetching requested without a docs fetcher")

// dirPerm and filePerm are the permissions for everything the engine writes.
const (
	dirPerm  = 0o750
	filePerm = 0o600
)

// Run reviews req's change: prepare, plan stages, run them, then build and
// write the outputs. Prepare failures (missing commits, no default branch)
// are returned as errors; stage failures are recorded in the result.
func Run(ctx context.Context, exec Executor, paths Paths, req Request) (Result, error) {
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	if req.FetchDocs && req.Docs == nil {
		return Result{}, ErrNoDocFetcher
	}
	dirs, err := openReviewDirs(paths)
	if err != nil {
		return Result{}, err
	}
	defer dirs.close()

	progress, err := openProgressLog(dirs.out)
	if err != nil {
		return Result{}, err
	}
	defer progress.close()

	prep, store, err := prepareReview(ctx, exec, dirs, paths, req, progress)
	if err != nil {
		return Result{}, err
	}
	defer store.close()

	runner := stageRunner{
		exec: exec, agent: req.Agent, paths: paths, review: dirs.review, out: dirs.out, store: store,
		progress: progress, contextDigest: prep.contextDigest, slots: make(chan struct{}, maxParallelStages),
	}
	tiers := req.Agent.ModelTiers()
	finders := planStages(req.Mode, tiers, req.Model, req.Design)
	var run reviewRun
	if req.Mode == ModeDeep {
		run = runner.deepReview(ctx, finders, tiers, newGroundingSources(prep.Prepared))
	} else {
		run = runner.finderReview(ctx, finders)
	}

	res := Result{
		Findings: run.report.findings,
		Summary:  newSummary(req, prep.Prepared, run.stages, run.report.dropped),
		ExitCode: exitCode(run.finders),
	}
	res.ReviewMarkdown = renderMarkdown(res.Findings, res.Summary)
	if err := writeOutputs(dirs.out, res); err != nil {
		return Result{}, err
	}
	return res, nil
}

// reviewDirs are the host-side roots the engine reads and writes through;
// os.Root keeps every path (including model-supplied ones) inside them.
type reviewDirs struct {
	review *os.Root
	out    *os.Root
}

func openReviewDirs(paths Paths) (reviewDirs, error) {
	review, err := openRootDir(paths.ReviewHost)
	if err != nil {
		return reviewDirs{}, err
	}
	out, err := openRootDir(paths.OutHost)
	if err != nil {
		_ = review.Close()
		return reviewDirs{}, err
	}
	return reviewDirs{review: review, out: out}, nil
}

func (d reviewDirs) close() {
	_ = d.review.Close()
	_ = d.out.Close()
}

// openRootDir creates dir if needed and opens it as an os.Root.
func openRootDir(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	return root, nil
}

// exitCode is 0 when at least one finder stage produced output.
func exitCode(finders []stageOutcome) int {
	for _, o := range finders {
		if o.Err == nil {
			return 0
		}
	}
	return 1
}

func writeOutputs(out *os.Root, res Result) error {
	findings := res.Findings
	if findings == nil {
		findings = []Finding{}
	}
	if err := writeJSON(out, findingsFileName, findings); err != nil {
		return err
	}
	if err := writeJSON(out, summaryFileName, res.Summary); err != nil {
		return err
	}
	if err := out.WriteFile(reviewFileName, []byte(res.ReviewMarkdown), filePerm); err != nil {
		return fmt.Errorf("write %s: %w", reviewFileName, err)
	}
	return nil
}

// writeJSON writes v as indented JSON to name under root.
func writeJSON(root *os.Root, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	if err := root.WriteFile(name, append(data, '\n'), filePerm); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
