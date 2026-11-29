package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/jbeshir/demesne/internal/codereview"
	"github.com/jbeshir/demesne/internal/sandbox"
	"github.com/mark3labs/mcp-go/mcp"
)

const codeReviewToolDescription = `Review a git change (base..head) in a host repository and return structured findings.

The repository is mounted read-only at /in/<basename> of one fresh sandbox,
built from the agent's image plus git and Go. Every review stage is a
one-shot agent CLI call with read-only tools (no writes, no web) that
answers in a JSON schema; stages run concurrently in that sandbox through
the same vendor proxy as sandbox_agent. cost_usd is the review sandbox's
spend; total_usage_usd adds the docs research jobs (results.json children
docs-N).

Prepare checks out the head and base trees and the diff, resolves pinned
dependencies (go mod download; npm ci with scripts disabled when a
package-lock.json exists; failures are recorded, not fatal) so finders can
read dependency source at the exact versions, and lists the external symbols
the change touches. Prepare runs no repository code and holds no agent
credentials: pnpm and yarn are never run (their repository config can
execute repository code), so their lockfiles are recorded as skipped.

Modes:
  quick     one generalist finder on the provider's cheap tier (tiers are
            per provider: claude-code sonnet / opus, codex gpt-6-luna /
            gpt-6.1-sol)
  standard  (default) the generalist on the strong tier, plus an advisory
            design finder when 'design' is true (the default)
  deep      the standard finders, plus cheap-tier lenses (logic,
            error-handling, concurrency, security, contract, resources,
            integration) that a router picks for the change; candidates
            are screened for citations that do not resolve, clustered,
            and each cluster is checked by a strong-tier refute verifier,
            which drops the ones it disproves

'references' lists URLs or repo-relative files the change must agree with
(API docs, specs). Files are read from the head tree.

Docs fetch ('fetch_docs', default true): while dependencies resolve, the
host launches isolated research sandboxes (open egress, no repository
mounts, cheap tier) that fetch the reference URLs and the official docs of
dependencies the change bumps or adds in go.mod/package.json/package-lock.json
or newly imports, with the release notes between the two versions for a
bump. Only those URLs and dependency names and versions leave the machine,
never repository code or diff content; set fetch_docs false when
dependency names are sensitive. It runs in deep mode, in standard mode only
when there is a URL reference or a dependency bump, never in quick mode.
The fetched text is untrusted input: it is size-capped, header-checked and
placed in the review's docs/ directory, and stages cite it as
docs/<file>:line with its source URL. A failed fetch is recorded in
review.json 'docs' and never fails the review. In deep mode the integration
lens grounds external claims in references, fetched docs and dependency
source only; other URLs ground nothing.

The review sandbox's egress is always 'package-managers' (for dependency
resolution); stages have no web access, and 'open' is never given to the
sandbox holding the repository, since a repository input plus open egress
is the exfiltration shape demesne refuses.

Outputs in output_dir: findings.json (array of findings: path, line_start,
line_end, severity 0-3 with 0 most severe, kind defect|advisory, title,
trigger, evidence, confidence, finders; in deep mode also the verifier's
verdict), review.json (run metadata, including what was dropped and why),
REVIEW.md, prepare.json, progress.log and stages/<id>/. At most 10 defects
are reported, ranked by severity then confidence. Completed stages are
checkpointed under the output root, so rerunning the same review (same
repository, commits, mode and provider) skips them.

The result carries the findings, the commits reviewed, any failed stages,
REVIEW.md and the cost summary. exit_code is 0 when at least one finder
succeeded, else 1.`

// codeReviewTool is the sandbox_code_review tool definition.
func codeReviewTool(modelOpt mcp.ToolOption, allowed []string) mcp.Tool {
	return mcp.NewTool(sandbox.ToolSandboxCodeReview,
		mcp.WithDescription(codeReviewToolDescription),
		mcp.WithOutputSchema[codeReviewOutput](),
		mcp.WithString(paramRepo,
			mcp.Required(),
			mcp.Description("Host directory of the git repository to review, mounted read-only. "+
				allowedPathsClause(allowed)),
		),
		mcp.WithString(paramBase,
			mcp.Description("Base revision. Defaults to the merge-base of head with the default branch "+
				"(origin/HEAD, else main, else master); required when none resolves."),
		),
		mcp.WithString(paramHead, mcp.Description("Head revision. Defaults to HEAD.")),
		mcp.WithString(paramMode,
			mcp.Description("Review depth: 'quick' (one cheap-tier generalist finder), 'standard' (default; "+
				"strong-tier generalist plus the advisory design finder) or 'deep' (standard plus router-selected "+
				"lenses, clustering and a refute verifier per cluster). Tiers are per provider: claude-code "+
				"sonnet (cheap) / opus (strong), codex gpt-6-luna / gpt-6.1-sol."),
			mcp.Enum(string(codereview.ModeQuick), string(codereview.ModeStandard), string(codereview.ModeDeep)),
		),
		modelOpt,
		mcp.WithString(paramInstructions,
			mcp.Description("Optional repo-relative path to review rules (e.g. CLAUDE.md) that finders treat as "+
				"the project's standards."),
		),
		mcp.WithBoolean(paramDesign,
			mcp.Description("Run the advisory design finder (standard and deep modes). Defaults to true."),
			mcp.DefaultBool(true),
		),
		mcp.WithArray(paramReferences,
			mcp.Description(sandbox.ReferencesDescription),
			mcp.Items(stringArrayItems()),
		),
		mcp.WithBoolean(paramFetchDocs, mcp.Description(sandbox.FetchDocsDescription), mcp.DefaultBool(true)),
		mcp.WithBoolean(paramBackground, mcp.Description(backgroundParamDescription)),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
	)
}

func (s *Server) handleSandboxCodeReview(
	ctx context.Context,
	request mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	repo, errRes := requireNonEmpty(request, paramRepo)
	if errRes != nil {
		return errRes, nil
	}
	reviewReq, err := codeReviewRequestFrom(request, repo)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if request.GetBool(paramBackground, false) {
		jobID, err := s.runner.StartCodeReview(reviewReq, s.terminalNotifier(ctx))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return formatJobStarted(jobID), nil
	}
	res, err := s.runner.CodeReview(ctx, reviewReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return formatCodeReviewResult(res), nil
}

// codeReviewRequestFrom maps the tool arguments onto a review request.
func codeReviewRequestFrom(request mcp.CallToolRequest, repo string) (sandbox.CodeReviewRequest, error) {
	mode, err := codereview.ParseMode(request.GetString(paramMode, ""))
	if err != nil {
		return sandbox.CodeReviewRequest{}, err
	}
	references, err := optionalStringSlice(request, paramReferences)
	if err != nil {
		return sandbox.CodeReviewRequest{}, err
	}
	return sandbox.CodeReviewRequest{
		Repo:         repo,
		Base:         request.GetString(paramBase, ""),
		Head:         request.GetString(paramHead, ""),
		Mode:         mode,
		Model:        request.GetString(paramModel, ""),
		Instructions: request.GetString(paramInstructions, ""),
		Design:       request.GetBool(paramDesign, true),
		References:   references,
		FetchDocs:    request.GetBool(paramFetchDocs, true),
	}, nil
}

// codeReviewOutput is sandbox_code_review's structuredContent. It carries
// the full findings, since clients show the model only this object.
type codeReviewOutput struct {
	ExitCode       int                          `json:"exit_code"`
	OutputDir      string                       `json:"output_dir"`
	JobID          string                       `json:"job_id"`
	Mode           string                       `json:"mode"`
	BaseSHA        string                       `json:"base_sha"`
	HeadSHA        string                       `json:"head_sha"`
	Findings       []codereview.Finding         `json:"findings"`
	FailedStages   []codereview.StageFailure    `json:"failed_stages"`
	Review         string                       `json:"review"`
	CostUSD        float64                      `json:"cost_usd"`
	TotalUsageUSD  float64                      `json:"total_usage_usd"`
	PerModelTokens map[string]tokenTotalsOutput `json:"per_model_tokens,omitempty"`
	UsageSummary   string                       `json:"usage_summary,omitempty"`
}

func formatCodeReviewResult(res sandbox.CodeReviewResult) *mcp.CallToolResult {
	findings := res.Findings
	if findings == nil {
		findings = []codereview.Finding{}
	}
	var b strings.Builder
	fmt.Fprintf(&b,
		"exit_code: %d\noutput_dir: %s\njob_id: %s\nmode: %s\nbase_sha: %s\nhead_sha: %s\nfindings: %d\n"+
			"cost_usd: %.4f\ntotal_usage_usd: %.4f\n",
		res.ExitCode, res.OutputPath, res.JobID, res.Summary.Mode, res.Summary.BaseSHA, res.Summary.HeadSHA,
		len(findings), res.CostUSD, res.TotalUsageUSD,
	)
	if res.UsageSummary != "" {
		fmt.Fprintf(&b, "usage_summary: %s\n", res.UsageSummary)
	}
	fmt.Fprintf(&b, "---\n%s", res.Review)
	return mcp.NewToolResultStructured(codeReviewOutput{
		ExitCode:       res.ExitCode,
		OutputDir:      res.OutputPath,
		JobID:          string(res.JobID),
		Mode:           string(res.Summary.Mode),
		BaseSHA:        res.Summary.BaseSHA,
		HeadSHA:        res.Summary.HeadSHA,
		Findings:       findings,
		FailedStages:   res.Summary.FailedStages,
		Review:         res.Review,
		CostUSD:        res.CostUSD,
		TotalUsageUSD:  res.TotalUsageUSD,
		PerModelTokens: toTokenTotalsOutput(res.PerModelTokens),
		UsageSummary:   res.UsageSummary,
	}, b.String())
}
