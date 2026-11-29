package codereview

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jbeshir/demesne/internal/agents"
)

// Verifier verdicts. verdictUnverified marks a finding kept because its
// verifier stage failed.
const (
	verdictKeep       = "keep"
	verdictDrop       = "drop"
	verdictUnverified = "unverified"
)

// reasonVerifierFailed is the Verdict reason of an unverified finding.
const reasonVerifierFailed = "verifier_failed"

// verdictReasons are schemas/verdict.json's reason enum.
var verdictReasons = []string{
	"real", "refuted_by_code", "not_introduced", "intended", "factually_wrong", "speculative",
	"not_actionable", dropUngrounded,
}

// Verdict is the refute verifier's assessment of a finding (deep mode).
type Verdict struct {
	// Verdict is keep, or unverified when the verifier stage failed.
	Verdict  string `json:"verdict"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence"`
}

// verdictOutput is a verifier stage's answer (schemas/verdict.json).
type verdictOutput struct {
	Verdict    string  `json:"verdict"`
	Reason     string  `json:"reason"`
	Confidence float64 `json:"confidence"`
	Severity   int     `json:"severity"`
	Evidence   string  `json:"evidence"`
}

func decodeVerdict(raw json.RawMessage) (verdictOutput, error) {
	var out verdictOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return verdictOutput{}, fmt.Errorf("%w: %w", ErrMalformedOutput, err)
	}
	if (out.Verdict != verdictKeep && out.Verdict != verdictDrop) || !slices.Contains(verdictReasons, out.Reason) ||
		out.Severity < 0 || out.Severity > maxSeverity || out.Confidence < 0 || out.Confidence > 1 {
		return verdictOutput{}, fmt.Errorf("%w: verdict %q, reason %q, severity %d, confidence %v out of range",
			ErrMalformedOutput, out.Verdict, out.Reason, out.Severity, out.Confidence)
	}
	return out, nil
}

// verifyFinding is a verifier stage's input: the cluster and every member
// report.
type verifyFinding struct {
	Title       string         `json:"title"`
	Path        string         `json:"path"`
	Lines       [2]int         `json:"lines"`
	Kind        string         `json:"kind"`
	Description string         `json:"description"`
	Reports     []verifyReport `json:"reports"`
}

type verifyReport struct {
	Title    string `json:"title"`
	Path     string `json:"path"`
	Lines    [2]int `json:"lines"`
	Category string `json:"category"`
	Trigger  string `json:"trigger"`
	Evidence string `json:"evidence"`
}

// verifySpecs are one refute verifier per cluster, in cluster order.
func verifySpecs(clusters []cluster, model agents.ModelName) []stageSpec {
	specs := make([]stageSpec, len(clusters))
	for i, cl := range clusters {
		id := verifyStagePrefix + cl.CID
		specs[i] = stageSpec{
			ID:    id,
			Reads: []string{promptsDir + "/" + contextPrompt, contextFile, promptsDir + "/" + verifierPrompt},
			Task: "follow it to assess the finding in REVIEW_DIR/" + inputPath(id) +
				" (as reported, possibly by several reviewers). Return your verdict as the structured output.",
			Model:  model,
			Schema: verdictSchema,
			Input:  mustJSON(verifyInput(cl)),
		}
	}
	return specs
}

func verifyInput(cl cluster) verifyFinding {
	reports := make([]verifyReport, len(cl.Members))
	for i, m := range cl.Members {
		reports[i] = verifyReport{
			Title: m.Title, Path: m.Path, Lines: [2]int{m.LineStart, m.LineEnd},
			Category: m.Category, Trigger: m.Trigger, Evidence: m.Evidence,
		}
	}
	return verifyFinding{
		Title: cl.Title, Path: cl.Path, Lines: [2]int{cl.LineStart, cl.LineEnd}, Kind: cl.Kind,
		Description: cl.Description, Reports: reports,
	}
}

// applyVerdicts turns verified clusters into findings. verdicts[i] is
// clusters[i]'s verifier outcome. A refuted cluster is dropped with the
// verifier's reason; a kept one takes the verifier's severity and
// confidence; a cluster whose verifier failed is kept as unverified with
// its canonical member's.
func applyVerdicts(clusters []cluster, verdicts []stageOutcome) ([]Finding, []DroppedFinding) {
	var findings []Finding
	var dropped []DroppedFinding
	for i, cl := range clusters {
		f := clusterFinding(cl)
		v, err := verdictOf(verdicts[i])
		if err != nil {
			f.Verdict = &Verdict{
				Verdict: verdictUnverified, Reason: reasonVerifierFailed, Evidence: err.Error(),
			}
			findings = append(findings, f)
			continue
		}
		if v.Verdict == verdictDrop {
			dropped = append(dropped, DroppedFinding{
				Title: f.Title, Path: f.Path, LineStart: f.LineStart, Reason: v.Reason, Detail: v.Evidence,
				Finders: f.Finders,
			})
			continue
		}
		f.Severity, f.Confidence = v.Severity, v.Confidence
		f.Verdict = &Verdict{Verdict: v.Verdict, Reason: v.Reason, Evidence: v.Evidence}
		findings = append(findings, f)
	}
	return findings, dropped
}

// clusterFinding is the cluster as a finding: its canonical location,
// title and description, with the highest-confidence member's category,
// evidence and confidence and the most severe member's severity.
func clusterFinding(cl cluster) Finding {
	canonical := cl.Members[0]
	severity := canonical.Severity
	finders := make([]string, 0, len(cl.Members))
	for _, m := range cl.Members {
		if m.Confidence > canonical.Confidence {
			canonical = m
		}
		severity = min(severity, m.Severity)
		finders = append(finders, m.ID)
	}
	return Finding{
		Title: cl.Title, Path: cl.Path, LineStart: cl.LineStart, LineEnd: cl.LineEnd,
		Severity: severity, Kind: cl.Kind, Category: canonical.Category, Trigger: cl.Description,
		Evidence: canonical.Evidence, Confidence: canonical.Confidence, Finders: finders,
	}
}

// verdictOf is a verifier outcome's verdict, or why there is none.
func verdictOf(o stageOutcome) (verdictOutput, error) {
	if o.Err != nil {
		return verdictOutput{}, o.Err
	}
	return decodeVerdict(o.Output)
}

// verifyBudget is the most clusters deep mode verifies: twice the defect
// budget, so refutations still leave a full report while one strong-tier
// verifier per candidate (e.g. after a failed cluster stage) stays bounded.
const verifyBudget = 2 * defaultDefectBudget

// capVerification keeps the verifyBudget clusters that rank highest as
// findings (defects first, then severity and confidence), in cluster
// order, and drops the rest as over budget.
func capVerification(clusters []cluster) ([]cluster, []DroppedFinding) {
	if len(clusters) <= verifyBudget {
		return clusters, nil
	}
	order := make([]int, len(clusters))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return compareFindingRank(clusterFinding(clusters[a]), clusterFinding(clusters[b]))
	})
	verified := slices.Sorted(slices.Values(order[:verifyBudget]))
	kept := make([]cluster, len(verified))
	for i, idx := range verified {
		kept[i] = clusters[idx]
	}
	var over []DroppedFinding
	for _, idx := range order[verifyBudget:] {
		f := clusterFinding(clusters[idx])
		over = append(over, DroppedFinding{
			Title: f.Title, Path: f.Path, LineStart: f.LineStart, Reason: dropOverBudget,
			Detail: "beyond the verification budget", Finders: f.Finders,
		})
	}
	return kept, over
}
