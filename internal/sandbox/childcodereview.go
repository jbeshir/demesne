package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/jbeshir/demesne/internal/codereview"
)

const (
	childParamPath         = "path"
	childParamBase         = "base"
	childParamHead         = "head"
	childParamMode         = "mode"
	childParamInstructions = "instructions"
	childParamDesign       = "design"
	childParamReferences   = "references"
	childParamFetchDocs    = "fetch_docs"
)

// ErrReviewPathOutsideWorkspace is returned when code_review's path is not
// an absolute path under the shared /workspace, or leaves it through a
// symlink.
var ErrReviewPathOutsideWorkspace = errors.New("path must be under " + mountWorkspace)

// childCodeReviewTool is the in-sandbox code_review tool definition.
func childCodeReviewTool() mcp.Tool {
	return mcp.NewTool(ToolChildCodeReview,
		mcp.WithDescription(childCodeReviewDescription),
		mcp.WithString(childParamName, mcp.Required(), mcp.Description(childNameDescription)),
		mcp.WithString(childParamPath, mcp.Required(),
			mcp.Description("Directory of the git repository to review: an absolute path under /workspace, "+
				"e.g. /workspace/repo. Paths under /in, and symlinks leaving /workspace, are rejected.")),
		mcp.WithString(childParamBase,
			mcp.Description("Base revision. Defaults to the merge-base of head with the default branch "+
				"(origin/HEAD, else main, else master); required when none resolves.")),
		mcp.WithString(childParamHead, mcp.Description("Head revision. Defaults to HEAD.")),
		mcp.WithString(childParamMode,
			mcp.Description("Review depth: 'quick' (one cheap-tier generalist finder), 'standard' (default; "+
				"strong-tier generalist plus the advisory design finder) or 'deep' (standard plus router-selected "+
				"lenses, clustering and a refute verifier per cluster). Tiers are per provider: claude-code "+
				"sonnet (cheap) / opus (strong), codex gpt-6-luna / gpt-6.1-sol."),
			mcp.Enum(string(codereview.ModeQuick), string(codereview.ModeStandard), string(codereview.ModeDeep)),
		),
		mcp.WithString(childParamModel, mcp.Description(childCodeReviewModelDescription)),
		mcp.WithString(childParamInstructions,
			mcp.Description("Optional repo-relative path to review rules (e.g. CLAUDE.md) that finders treat as "+
				"the project's standards.")),
		mcp.WithBoolean(childParamDesign,
			mcp.Description("Run the advisory design finder (standard and deep modes). Defaults to true."),
			mcp.DefaultBool(true),
		),
		mcp.WithArray(childParamReferences,
			mcp.Description(ReferencesDescription),
			mcp.Items(map[string]any{jsonItemType: jsonStringType}),
		),
		mcp.WithBoolean(childParamFetchDocs, mcp.Description(FetchDocsDescription), mcp.DefaultBool(true)),
		mcp.WithBoolean(childParamBackground, mcp.Description(childBackgroundDescription)),
	)
}

func (r *Runner) handleChildCodeReview(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	defer keepAlive(ctx)()
	parent, name, errResult := r.childSpawnParams(ctx, req)
	if errResult != nil {
		return errResult, nil
	}
	spec, err := childCodeReviewSpec(parent, name, req)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if req.GetBool(childParamBackground, false) {
		jobID := r.startCodeReviewJob(spec, parent.bgJobID, childTerminalNotifier(ctx))
		return mcp.NewToolResultText(fmt.Sprintf(
			"name: %s\njob_id: %s\nstatus: running", name, jobID,
		)), nil
	}
	res, err := r.runCodeReview(ctx, spec)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(formatChildCodeReviewResult(name, res)), nil
}

// childCodeReviewSpec validates a code_review call before anything runs,
// so a bad request is a tool error in background mode too. The review
// sandbox is a non-isolated child: it shares the caller's /workspace,
// where the repository already is, and inherits its /in mounts.
func childCodeReviewSpec(parent *spawnContext, name string, req mcp.CallToolRequest) (codeReviewSpec, error) {
	if err := validateChildName(name); err != nil {
		return codeReviewSpec{}, err
	}
	rawPath, err := req.RequireString(childParamPath)
	if err != nil {
		return codeReviewSpec{}, err
	}
	references, err := childOptionalStringSlice(req, childParamReferences)
	if err != nil {
		return codeReviewSpec{}, err
	}
	review, err := reviewRequest(CodeReviewRequest{
		Base:         req.GetString(childParamBase, ""),
		Head:         req.GetString(childParamHead, ""),
		Mode:         codereview.Mode(req.GetString(childParamMode, "")),
		Instructions: req.GetString(childParamInstructions, ""),
		Design:       req.GetBool(childParamDesign, true),
		References:   references,
		FetchDocs:    req.GetBool(childParamFetchDocs, true),
	})
	if err != nil {
		return codeReviewSpec{}, err
	}
	repoSandbox, repoHost, err := childReviewPath(parent.workspaceHost, rawPath)
	if err != nil {
		return codeReviewSpec{}, err
	}
	return codeReviewSpec{
		agent: internalAgentSpec{
			model:  req.GetString(childParamModel, ""),
			egress: EgressPackageManagers,
			tool:   ToolSandboxCodeReview,
			child:  &childSpawn{name: name, parent: parent},
		},
		repoSandbox:  repoSandbox,
		repoIdentity: repoHost,
		review:       review,
	}, nil
}

// childReviewPath maps p, a directory under the caller's /workspace, to
// its cleaned in-sandbox path and its host path under workspaceHost (the
// shared workspace's host directory). The directory is looked up through
// an os.Root, so a symlink leaving the workspace is rejected.
func childReviewPath(workspaceHost, p string) (sandboxPath, hostPath string, err error) {
	clean := path.Clean(p)
	rel, ok := workspaceRelative(clean)
	if !path.IsAbs(p) || !ok {
		return "", "", fmt.Errorf("%w: %q", ErrReviewPathOutsideWorkspace, p)
	}
	root, err := os.OpenRoot(workspaceHost)
	if err != nil {
		return "", "", fmt.Errorf("open workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(rel)
	if err != nil {
		return "", "", fmt.Errorf("stat %s: %w", p, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("%w: %s", ErrRepoNotDirectory, p)
	}
	return clean, filepath.Join(workspaceHost, filepath.FromSlash(rel)), nil
}

// workspaceRelative returns clean's path relative to /workspace ("." for
// /workspace itself), and whether clean is inside it.
func workspaceRelative(clean string) (string, bool) {
	if clean == mountWorkspace {
		return ".", true
	}
	return strings.CutPrefix(clean, mountWorkspace+"/")
}

// formatChildCodeReviewResult renders a code_review result for the
// in-sandbox surface: the run's headline fields, then REVIEW.md (bounded
// like an agent's answer). The full findings are in
// output_dir/findings.json.
func formatChildCodeReviewResult(name string, res CodeReviewResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\nexit_code: %d\noutput_dir: %s\n", name, res.ExitCode, res.OutputPath)
	fmt.Fprintf(&b, "mode: %s\nbase_sha: %s\nhead_sha: %s\nfindings: %d\n",
		res.Summary.Mode, res.Summary.BaseSHA, res.Summary.HeadSHA, len(res.Findings))
	if len(res.Summary.FailedStages) > 0 {
		ids := make([]string, len(res.Summary.FailedStages))
		for i, f := range res.Summary.FailedStages {
			ids[i] = f.ID
		}
		fmt.Fprintf(&b, "failed_stages: %s\n", strings.Join(ids, ", "))
	}
	fmt.Fprintf(&b, "cost_usd: %.4f\ntotal_usage_usd: %.4f\n---\n%s", res.CostUSD, res.TotalUsageUSD, res.Review)
	return b.String()
}

const childCodeReviewModelDescription = "Selects the provider and overrides the generalist finder's model " +
	"(e.g. 'opus', 'sonnet', 'gpt-6.1-sol'); every stage runs on that provider. When omitted, the default " +
	"provider is used with the mode's tier."

const childCodeReviewDescription = `Review a git change (base..head) in a repository under /workspace.

Use it to review your own branch before committing. The review runs in a
fresh child sandbox that shares this sandbox's /workspace (so it reads the
repository where it is) and inherits its read-only /in; its outputs land at
/out/child/<name>: findings.json (array of findings: path, line_start,
line_end, severity 0-3 with 0 most severe, kind defect|advisory, title,
trigger, evidence, confidence, finders), review.json, REVIEW.md,
prepare.json and progress.log. Every review stage is a one-shot,
read-only agent CLI call; egress is 'package-managers' for dependency
resolution. Same engine and modes as the host's sandbox_code_review.

With fetch_docs (default true), the review also starts isolated research
children at /out/child/<name>/child/docs-N that fetch the reference URLs
and changed dependencies' docs and release notes into the review's docs/.
They receive only those URLs and dependency names/versions, never
repository code or the diff; their cost is in total_usage_usd and they are
cancelled with the review.

Result fields: name, exit_code (0 when at least one finder succeeded),
output_dir, mode, base_sha, head_sha, findings (count), failed_stages
(when any), cost_usd, total_usage_usd, then REVIEW.md (bounded).`
