package codereview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
)

// Finding kinds.
const (
	KindDefect   = "defect"
	KindAdvisory = "advisory"
)

// maxSeverity is the least severe level (P3); 0 (P0) is the most severe.
const maxSeverity = 3

// defaultDefectBudget is the most defects a review reports; lower-ranked
// defects are dropped as over budget so the report stays actionable.
const defaultDefectBudget = 10

// Reasons a candidate is dropped.
const (
	dropInvalid       = "invalid"
	dropNotIntroduced = "not_introduced"
	dropOverBudget    = "over_budget"
	// dropUnresolvedCitation: every location the evidence cites is missing.
	dropUnresolvedCitation = "unresolved_citation"
	// dropUngrounded: an integration finding cites no URL, dependency source
	// or reference file. The verifier uses the same reason for any claim
	// about external behaviour without a supporting citation.
	dropUngrounded = "ungrounded_external_claim"
)

// Finding is one element of findings.json.
type Finding struct {
	// ID is the finding's rank, "F1" first.
	ID        string `json:"id"`
	Title     string `json:"title"`
	Path      string `json:"path"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
	// Severity is 0 (P0, most severe) to 3 (P3).
	Severity   int     `json:"severity"`
	Kind       string  `json:"kind"`
	Category   string  `json:"category"`
	Trigger    string  `json:"trigger"`
	Evidence   string  `json:"evidence"`
	Confidence float64 `json:"confidence"`
	// Finders are the candidate ids ("<stage>#<n>") merged into the finding.
	Finders []string `json:"finders"`
	// Verdict is the refute verifier's assessment; present only when a
	// verifier ran (deep mode).
	Verdict *Verdict `json:"verdict,omitempty"`
}

// DroppedFinding is a candidate (or merged finding) left out of
// findings.json, and why.
type DroppedFinding struct {
	Title     string `json:"title"`
	Path      string `json:"path"`
	LineStart int    `json:"line_start"`
	Reason    string `json:"reason"`
	// Detail explains the reason where one is known: the unresolved
	// citations, or the verifier's evidence.
	Detail  string   `json:"detail,omitempty"`
	Finders []string `json:"finders"`
}

// candidateFinding is one finding as a finder stage reported it
// (schemas/findings.json).
type candidateFinding struct {
	Title      string  `json:"title"`
	Path       string  `json:"path"`
	LineStart  int     `json:"line_start"`
	LineEnd    int     `json:"line_end"`
	Severity   int     `json:"severity"`
	Kind       string  `json:"kind"`
	Category   string  `json:"category"`
	Trigger    string  `json:"trigger"`
	Evidence   string  `json:"evidence"`
	Introduced bool    `json:"introduced"`
	Confidence float64 `json:"confidence"`
}

type findingsOutput struct {
	Findings []candidateFinding `json:"findings"`
}

func decodeFindings(raw json.RawMessage) (findingsOutput, error) {
	var out findingsOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return findingsOutput{}, fmt.Errorf("%w: %w", ErrMalformedOutput, err)
	}
	return out, nil
}

// candidate is a finder's finding with its id and stage.
type candidate struct {
	ID    string
	Stage string
	candidateFinding
}

// report is the ranked, budgeted findings and everything dropped on the way.
type report struct {
	findings []Finding
	dropped  []DroppedFinding
}

// buildReport turns successful finder outcomes into ranked findings: invalid
// and pre-existing candidates are dropped, duplicates across finders are
// merged, and defects beyond the budget are dropped.
func buildReport(outcomes []stageOutcome, progress *progressLog) report {
	kept, dropped := screenCandidates(outcomes, progress)
	return finishReport(mergeDuplicates(kept), dropped)
}

// screenCandidates lists the successful finders' candidates, dropping
// invalid and pre-existing ones.
func screenCandidates(outcomes []stageOutcome, progress *progressLog) ([]candidate, []DroppedFinding) {
	var kept []candidate
	dropped := []DroppedFinding{}
	for _, c := range collectCandidates(outcomes) {
		switch {
		case !validCandidate(c.candidateFinding):
			progress.logf("%s: dropped invalid candidate %s", c.Stage, c.ID)
			dropped = append(dropped, droppedCandidate(c, dropInvalid, ""))
		case !c.Introduced:
			dropped = append(dropped, droppedCandidate(c, dropNotIntroduced, ""))
		default:
			kept = append(kept, c)
		}
	}
	return kept, dropped
}

// finishReport ranks findings, applies the defect budget and assigns ids;
// dropped is what earlier steps left out.
func finishReport(findings []Finding, dropped []DroppedFinding) report {
	ranked, over := applyDefectBudget(rankFindings(findings), defaultDefectBudget)
	for i := range ranked {
		ranked[i].ID = "F" + strconv.Itoa(i+1)
	}
	return report{findings: ranked, dropped: append(dropped, over...)}
}

// collectCandidates lists every successful finder's findings with ids
// "<stage>#<n>", in stage order.
func collectCandidates(outcomes []stageOutcome) []candidate {
	var out []candidate
	for _, o := range outcomes {
		if o.Err != nil {
			continue
		}
		decoded, err := decodeFindings(o.Output)
		if err != nil {
			continue
		}
		for i, f := range decoded.Findings {
			out = append(out, candidate{ID: o.Spec.ID + "#" + strconv.Itoa(i+1), Stage: o.Spec.ID, candidateFinding: f})
		}
	}
	return out
}

// validCandidate rejects findings that cannot be located or ranked: a path
// outside the repository, an empty or inverted line range, or values
// outside the schema's ranges.
func validCandidate(f candidateFinding) bool {
	return f.Title != "" && isRepoRelativePath(f.Path) &&
		f.LineStart >= 1 && f.LineEnd >= f.LineStart &&
		f.Severity >= 0 && f.Severity <= maxSeverity &&
		(f.Kind == KindDefect || f.Kind == KindAdvisory) &&
		f.Confidence >= 0 && f.Confidence <= 1
}

func droppedCandidate(c candidate, reason, detail string) DroppedFinding {
	return DroppedFinding{
		Title: c.Title, Path: c.Path, LineStart: c.LineStart, Reason: reason, Detail: detail, Finders: []string{c.ID},
	}
}

// mergeDuplicates groups candidates from different stages that report the
// same kind of issue at overlapping lines of the same file. A stage's own
// findings are never merged with each other: it reported them as distinct.
func mergeDuplicates(cands []candidate) []Finding {
	var groups [][]candidate
	for _, c := range cands {
		if i := slices.IndexFunc(groups, func(g []candidate) bool { return joinsGroup(g, c) }); i >= 0 {
			groups[i] = append(groups[i], c)
			continue
		}
		groups = append(groups, []candidate{c})
	}
	findings := make([]Finding, 0, len(groups))
	for _, g := range groups {
		findings = append(findings, mergeGroup(g))
	}
	return findings
}

func joinsGroup(group []candidate, c candidate) bool {
	for _, m := range group {
		if m.Stage == c.Stage || m.Path != c.Path || m.Kind != c.Kind {
			return false
		}
	}
	return slices.ContainsFunc(group, func(m candidate) bool {
		return m.LineStart <= c.LineEnd && c.LineStart <= m.LineEnd
	})
}

// mergeMembers summarises candidates reported as one issue: the
// highest-confidence member as canonical (the earliest wins a tie), the most
// severe member's severity, and every member's id in order. members must be
// non-empty.
func mergeMembers(members []candidate) (canonical candidate, severity int, finders []string) {
	canonical = members[0]
	severity = canonical.Severity
	finders = make([]string, 0, len(members))
	for _, m := range members {
		if m.Confidence > canonical.Confidence {
			canonical = m
		}
		severity = min(severity, m.Severity)
		finders = append(finders, m.ID)
	}
	return canonical, severity, finders
}

// mergeGroup takes the highest-confidence member's report, the most severe
// severity, and every member's id.
func mergeGroup(group []candidate) Finding {
	canonical, severity, finders := mergeMembers(group)
	return Finding{
		Title:      canonical.Title,
		Path:       canonical.Path,
		LineStart:  canonical.LineStart,
		LineEnd:    canonical.LineEnd,
		Severity:   severity,
		Kind:       canonical.Kind,
		Category:   canonical.Category,
		Trigger:    canonical.Trigger,
		Evidence:   canonical.Evidence,
		Confidence: canonical.Confidence,
		Finders:    finders,
	}
}

// rankFindings orders defects before advisories, then by severity (most
// severe first), confidence (highest first), path and line.
func rankFindings(findings []Finding) []Finding {
	ranked := slices.Clone(findings)
	slices.SortStableFunc(ranked, compareFindingRank)
	return ranked
}

// compareFindingRank orders a before b when a ranks higher in a report.
func compareFindingRank(a, b Finding) int {
	return cmp.Or(
		cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)),
		cmp.Compare(a.Severity, b.Severity),
		cmp.Compare(b.Confidence, a.Confidence),
		cmp.Compare(a.Path, b.Path),
		cmp.Compare(a.LineStart, b.LineStart),
	)
}

func kindRank(kind string) int {
	if kind == KindDefect {
		return 0
	}
	return 1
}

// applyDefectBudget keeps the first budget defects of a ranked list (and
// every advisory) and returns the rest as dropped.
func applyDefectBudget(ranked []Finding, budget int) ([]Finding, []DroppedFinding) {
	kept := make([]Finding, 0, len(ranked))
	var over []DroppedFinding
	defects := 0
	for _, f := range ranked {
		if f.Kind == KindDefect {
			defects++
			if defects > budget {
				over = append(over, DroppedFinding{
					Title: f.Title, Path: f.Path, LineStart: f.LineStart, Reason: dropOverBudget, Finders: f.Finders,
				})
				continue
			}
		}
		kept = append(kept, f)
	}
	return kept, over
}
