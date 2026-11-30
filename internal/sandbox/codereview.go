package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/jbeshir/demesne/internal/agents"
	"github.com/jbeshir/demesne/internal/codereview"
	"github.com/jbeshir/demesne/internal/sandbox/reviewimage"
)

const (
	// codeReviewCacheDir is the OutputRoot subdirectory holding review stage
	// checkpoints, so a rerun of the same review in a new job reuses them.
	codeReviewCacheDir = "code-review-cache"
	// reviewDirName is the review directory under the job's private
	// /workspace subdirectory.
	reviewDirName = "review"
	// reviewStagesSandbox is the sandbox-local parent of the stages' working
	// directories. It is outside /workspace, which a child review shares
	// with its parent, so no stray CLAUDE.md or AGENTS.md there applies.
	reviewStagesSandbox = "/tmp/demesne-review-stages"
	// reviewResultLimit caps the REVIEW.md text in a tool result, like
	// stdoutResultLimit caps an agent's answer.
	reviewResultLimit = stdoutResultLimit
)

// BaseDescription describes the base parameter of the host
// sandbox_code_review and in-sandbox code_review tools.
const BaseDescription = "Base revision. Defaults to the merge-base of head with the default branch " +
	"(origin/HEAD, else main, else master); required when none resolves."

// HeadDescription describes the head parameter of the host
// sandbox_code_review and in-sandbox code_review tools.
const HeadDescription = "Head revision. Defaults to HEAD."

// ModeDescription describes the mode parameter of the host
// sandbox_code_review and in-sandbox code_review tools. It is the one place
// that names each provider's cheap and strong tier models.
const ModeDescription = "Review depth: 'quick' (one cheap-tier generalist finder), 'standard' (default; " +
	"strong-tier generalist plus the advisory design finder) or 'deep' (standard plus router-selected " +
	"lenses, clustering and a refute verifier per cluster). Tiers are per provider: claude-code " +
	"sonnet (cheap) / opus (strong), codex gpt-6-luna / gpt-6.1-sol."

// InstructionsDescription describes the instructions parameter of the host
// sandbox_code_review and in-sandbox code_review tools.
const InstructionsDescription = "Optional repo-relative path to review rules (e.g. CLAUDE.md) that finders " +
	"treat as the project's standards."

// DesignDescription describes the design parameter of the host
// sandbox_code_review and in-sandbox code_review tools.
const DesignDescription = "Run the advisory design finder (standard and deep modes). Defaults to true."

// FetchDocsDescription describes the fetch_docs parameter of the host
// sandbox_code_review and in-sandbox code_review tools.
const FetchDocsDescription = "Fetch external docs with isolated research jobs (open egress, no repository " +
	"mounts): the pages of http(s) 'references' and the official docs of dependencies the change bumps or adds in " +
	"go.mod/package.json/package-lock.json or newly imports, with release notes between versions for bumps. Only " +
	"those URLs and dependency names/versions leave the machine, never repository code or diff content; fetched " +
	"text is untrusted input. Runs in deep mode, in standard mode only with URL references or dependency bumps, " +
	"never in quick. Set false when dependency names are sensitive. Defaults to true."

// ReferencesDescription describes the references parameter of the host
// sandbox_code_review and in-sandbox code_review tools.
const ReferencesDescription = "Optional http(s) URLs or repo-relative file paths of documents the change must " +
	"agree with (API docs, specs). Files are read at head; URLs are fetched when docs fetching runs (see " +
	"fetch_docs), and otherwise serve as identifiers."

// ErrRepoNotDirectory is returned when the repository to review is not a
// directory.
var ErrRepoNotDirectory = errors.New("repo must be a directory")

// errMissingExitCode is returned when the sandbox reports no exit code for a
// review command.
var errMissingExitCode = errors.New("sandbox reported no exit code")

// reviewTruncationMarker is appended to a REVIEW.md cut to reviewResultLimit.
var reviewTruncationMarker = fmt.Sprintf(
	"\n[REVIEW.md truncated to first %d bytes; full report in output_dir/REVIEW.md]\n", reviewResultLimit)

// codeReviewSpec is the internal request shape runCodeReview takes.
type codeReviewSpec struct {
	// agent sets the review sandbox up: model, inputs or child spawn,
	// egress and tool label.
	agent internalAgentSpec
	// repoSandbox is the repository's in-sandbox path.
	repoSandbox string
	// repoIdentity is the repository's resolved host path.
	repoIdentity string
	// review is the request without its Agent and Model, which are
	// resolved by prepareAgent.
	review codereview.Request
}

// CodeReview reviews a change in a host repository: one sandbox runs
// every review stage as a one-shot agent CLI call through its vendor
// proxy, and the findings land in the job's /out.
func (r *Runner) CodeReview(ctx context.Context, req CodeReviewRequest) (CodeReviewResult, error) {
	spec, err := r.hostCodeReviewSpec(req)
	if err != nil {
		return CodeReviewResult{}, err
	}
	return r.runCodeReview(ctx, spec)
}

// StartCodeReview validates req and starts the review in the background,
// returning its public JobID handle.
func (r *Runner) StartCodeReview(req CodeReviewRequest, notify TerminalNotifier) (JobID, error) {
	spec, err := r.hostCodeReviewSpec(req)
	if err != nil {
		return "", err
	}
	return r.startCodeReviewJob(spec, "", notify), nil
}

// startCodeReviewJob registers a background review with the JobManager.
// parent is the owning background job, or "" for a root job.
func (r *Runner) startCodeReviewJob(spec codeReviewSpec, parent JobID, notify TerminalNotifier) JobID {
	run := func(ctx context.Context, h JobHooks) (JobOutcome, error) {
		res, err := r.runCodeReview(ctx, codeReviewJobSpec(spec, h))
		if err != nil {
			return JobOutcome{}, err
		}
		return JobOutcome{
			ResultText:    codeReviewSummary(res),
			OutputPath:    res.OutputPath,
			ExitCode:      res.ExitCode,
			CostUSD:       res.CostUSD,
			TotalUsageUSD: res.TotalUsageUSD,
		}, nil
	}
	return r.jobs.Start(parent, ToolSandboxCodeReview, run, notify)
}

// codeReviewJobSpec is spec as the background job h runs it: live Status
// reads its output directory, and its docs research jobs (and anything they
// start) register under h.Self, so they cancel with it.
func codeReviewJobSpec(spec codeReviewSpec, h JobHooks) codeReviewSpec {
	s := spec
	s.agent.onOutputReady = h.OnOutputReady
	s.agent.bgSelf = h.Self
	return s
}

// hostCodeReviewSpec validates a host review request: the request's
// strings, and that repo is a directory inside the allowed mount paths.
// The repository is mounted read-only at /in/<basename>, and the sandbox
// gets package-manager egress for dependency resolution. The review
// sandbox never gets open egress: a repository input plus open egress is
// the exfiltration shape demesne keeps off its surface. Docs research runs
// in separate isolated research sandboxes that receive only reference URLs
// and dependency names and versions.
func (r *Runner) hostCodeReviewSpec(req CodeReviewRequest) (codeReviewSpec, error) {
	review, err := reviewRequest(req)
	if err != nil {
		return codeReviewSpec{}, err
	}
	resolved, err := ValidateMountPath(req.Repo, r.cfg.AllowedPaths)
	if err != nil {
		return codeReviewSpec{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return codeReviewSpec{}, fmt.Errorf("stat %s: %w", req.Repo, err)
	}
	if !info.IsDir() {
		return codeReviewSpec{}, fmt.Errorf("%w: %s", ErrRepoNotDirectory, req.Repo)
	}
	return codeReviewSpec{
		agent: internalAgentSpec{
			model:       req.Model,
			directories: []string{resolved},
			egress:      EgressPackageManagers,
			tool:        ToolSandboxCodeReview,
		},
		repoSandbox:  inputMountPath(resolved),
		repoIdentity: resolved,
		review:       review,
	}, nil
}

// reviewRequest is the engine request for every field of req except Repo:
// the mode normalised, and the revisions, instructions path and
// references validated.
func reviewRequest(req CodeReviewRequest) (codereview.Request, error) {
	mode, err := codereview.ParseMode(string(req.Mode))
	if err != nil {
		return codereview.Request{}, err
	}
	review := codereview.Request{
		Mode: mode, Base: req.Base, Head: req.Head, Instructions: req.Instructions, Design: req.Design,
		References: req.References, FetchDocs: req.FetchDocs,
	}
	if err := review.Validate(); err != nil {
		return codereview.Request{}, err
	}
	return review, nil
}

// runCodeReview launches the review sandbox (no MCP servers, no context
// file and no child registry entry: stages have no demesne tools), runs
// the review engine in it and collects the run's usage. The engine's docs
// research jobs run as isolated research children of the review, at
// /out/child/docs-N, so the collected TotalUsageUSD includes their spend;
// CostUSD is the review sandbox's own.
func (r *Runner) runCodeReview(ctx context.Context, spec codeReviewSpec) (CodeReviewResult, error) {
	prep, err := r.prepareReviewAgent(ctx, spec.agent)
	if err != nil {
		return CodeReviewResult{}, err
	}
	layout, err := r.buildLayout(spec.agent)
	if err != nil {
		return CodeReviewResult{}, err
	}
	if spec.agent.onOutputReady != nil {
		spec.agent.onOutputReady(layout.outHost, layout.resultsHost)
	}

	sb, release, err := r.launchAgentSandbox(ctx, spec.agent, prep, layout, mcpWiring{})
	if err != nil {
		return CodeReviewResult{}, err
	}
	defer release()

	review := spec.review
	review.Agent = prep.agent
	review.Model = generalistModel(spec.agent.model, prep.model)
	review.Docs = reviewDocFetcher{runner: r, review: reviewSpawnContext(layout, spec.agent.bgSelf)}
	res, err := codereview.Run(ctx, sandboxExecutor{sandbox: sb}, reviewPaths(r.cfg.OutputRoot, layout, spec), review)
	if err != nil {
		return CodeReviewResult{}, err
	}

	usage := collectRunUsage(layout, spec.agent.tool, res.ExitCode)
	return CodeReviewResult{
		JobID:          layout.jobID,
		OutputPath:     layout.outHost,
		ExitCode:       res.ExitCode,
		Findings:       res.Findings,
		Summary:        res.Summary,
		Review:         headReview(res.ReviewMarkdown),
		CostUSD:        usage.CostUSD,
		TotalUsageUSD:  usage.TotalUsageUSD,
		PerModelTokens: usage.PerModelTokens,
		UsageSummary:   usage.UsageSummary,
	}, nil
}

// prepareReviewAgent prepares the agent like an agent run, then swaps its
// image for the review image: the agent image plus git and Go.
func (r *Runner) prepareReviewAgent(ctx context.Context, spec internalAgentSpec) (agentPrep, error) {
	prep, err := r.prepareAgent(ctx, spec)
	if err != nil {
		return agentPrep{}, err
	}
	tag, err := reviewimage.Ensure(ctx, string(prep.tag))
	if err != nil {
		return agentPrep{}, fmt.Errorf("build review image: %w", err)
	}
	prep.tag = ImageURI(tag)
	return prep, nil
}

// generalistModel is the generalist finder's model: the resolved model when
// the caller chose one, else empty so the engine uses the mode's tier.
func generalistModel(requested string, resolved agents.ModelName) agents.ModelName {
	if requested == "" {
		return ""
	}
	return resolved
}

// reviewPaths places the review directory in the job's private /workspace
// subdirectory and the stage checkpoints under OutputRoot.
func reviewPaths(outputRoot string, layout sandboxLayout, spec codeReviewSpec) codereview.Paths {
	reviewDir := path.Join(agentCwdSubdir(layout.jobID), reviewDirName)
	return codereview.Paths{
		ReviewSandbox:    path.Join(mountWorkspace, reviewDir),
		ReviewHost:       filepath.Join(layout.workspaceHost, filepath.FromSlash(reviewDir)),
		OutSandbox:       mountOut,
		OutHost:          layout.outHost,
		CacheHost:        filepath.Join(outputRoot, codeReviewCacheDir),
		StageWorkSandbox: reviewStagesSandbox,
		RepoSandbox:      spec.repoSandbox,
		RepoIdentity:     spec.repoIdentity,
	}
}

// codeReviewSummary is a background review's result text: a headline,
// then REVIEW.md.
func codeReviewSummary(res CodeReviewResult) string {
	return fmt.Sprintf("%d findings (%s mode); full results in output_dir/findings.json and REVIEW.md\n---\n%s",
		len(res.Findings), res.Summary.Mode, res.Review)
}

// headReview cuts REVIEW.md to its first reviewResultLimit bytes, where the
// defects are, backing off to a UTF-8 boundary.
func headReview(s string) string {
	if len(s) <= reviewResultLimit {
		return s
	}
	end := reviewResultLimit
	for end > 0 && s[end]&0xC0 == 0x80 {
		end--
	}
	return s[:end] + reviewTruncationMarker
}

// sandboxExecutor runs review commands in a launched review sandbox.
type sandboxExecutor struct {
	sandbox launchedSandbox
}

// Run implements codereview.Executor. Only invocations asking for agent
// credentials carry the agent's environment.
func (e sandboxExecutor) Run(ctx context.Context, inv codereview.Invocation) (int, error) {
	code, err := e.sandbox.runWith(ctx, invocationCommand(inv), inv.AgentCredentials)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return 0, ctxErr
	}
	if err != nil {
		return 0, fmt.Errorf("run in review sandbox: %w", err)
	}
	if code == nil {
		return 0, errMissingExitCode
	}
	return *code, nil
}

// invocationCommand is the shell command for inv: create its directories,
// enter its working directory and run its argv with the streams
// redirected.
func invocationCommand(inv codereview.Invocation) string {
	return fmt.Sprintf("mkdir -p %s && cd %s && %s > %s 2> %s",
		shellQuote([]string{inv.Dir, path.Dir(inv.Stdout), path.Dir(inv.Stderr)}),
		shellQuote([]string{inv.Dir}),
		shellQuote(inv.Argv),
		shellQuote([]string{inv.Stdout}),
		shellQuote([]string{inv.Stderr}))
}
