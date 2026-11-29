package codereview

import (
	"fmt"
	"slices"
	"strings"
)

// renderMarkdown renders REVIEW.md: defects, then advisories, then what was
// dropped or failed.
func renderMarkdown(findings []Finding, s Summary) string {
	var b strings.Builder
	b.WriteString("# Code review\n\n")
	fmt.Fprintf(&b, "- Mode: %s (%s)\n", s.Mode, s.Provider)
	fmt.Fprintf(&b, "- Base: `%s` (%s)\n", s.BaseSHA, s.BaseRef)
	fmt.Fprintf(&b, "- Head: `%s`\n", s.HeadSHA)
	stages := make([]string, 0, len(s.Stages))
	for _, st := range s.Stages {
		note := string(st.Model)
		if slices.Contains(s.CachedStages, st.ID) {
			note += ", cached"
		}
		stages = append(stages, fmt.Sprintf("%s (%s)", st.ID, note))
	}
	fmt.Fprintf(&b, "- Stages: %s\n", strings.Join(stages, ", "))
	if s.Instructions != nil {
		fmt.Fprintf(&b, "- Instructions: `%s` (%s)\n", s.Instructions.Path, foundWord(s.Instructions.Found))
	}
	if refs := s.References; len(refs.Files)+len(refs.MissingFiles)+len(refs.URLs) > 0 {
		fmt.Fprintf(&b, "- References: %d files, %d missing, %d URLs\n",
			len(refs.Files), len(refs.MissingFiles), len(refs.URLs))
	}
	for _, d := range s.Dependencies {
		fmt.Fprintf(&b, "- Dependencies (%s): %s\n", d.Ecosystem, d.Status)
	}
	b.WriteString("\n")

	if len(findings) == 0 {
		b.WriteString("No findings.\n\n")
	}
	writeFindingSection(&b, "Defects", findings, KindDefect)
	writeFindingSection(&b, "Advisory", findings, KindAdvisory)
	writeDroppedSection(&b, s.Dropped)
	writeFailedSection(&b, s.FailedStages)
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func foundWord(found bool) string {
	if found {
		return "found"
	}
	return "not found at head"
}

func writeFindingSection(b *strings.Builder, title string, findings []Finding, kind string) {
	header := false
	for _, f := range findings {
		if f.Kind != kind {
			continue
		}
		if !header {
			fmt.Fprintf(b, "## %s\n\n", title)
			header = true
		}
		fmt.Fprintf(b, "### %s · P%d · %s\n\n", f.ID, f.Severity, f.Title)
		fmt.Fprintf(b, "`%s:%d-%d` · %s · confidence %.2f · %s\n\n",
			f.Path, f.LineStart, f.LineEnd, f.Category, f.Confidence, strings.Join(f.Finders, ", "))
		fmt.Fprintf(b, "**Trigger.** %s\n\n**Evidence.** %s\n\n", f.Trigger, f.Evidence)
		if v := f.Verdict; v != nil {
			fmt.Fprintf(b, "**Verifier.** %s (%s, confidence %.2f): %s\n\n",
				v.Verdict, v.Reason, v.Confidence, v.Evidence)
		}
	}
}

func writeDroppedSection(b *strings.Builder, dropped []DroppedFinding) {
	if len(dropped) == 0 {
		return
	}
	b.WriteString("## Dropped\n\n")
	for _, d := range dropped {
		fmt.Fprintf(b, "- %s: %s (`%s:%d`; %s)\n", d.Reason, d.Title, d.Path, d.LineStart, strings.Join(d.Finders, ", "))
		if d.Detail != "" {
			fmt.Fprintf(b, "  %s\n", d.Detail)
		}
	}
	b.WriteString("\n")
}

func writeFailedSection(b *strings.Builder, failed []StageFailure) {
	if len(failed) == 0 {
		return
	}
	b.WriteString("## Failed stages\n\n")
	for _, f := range failed {
		fmt.Fprintf(b, "- %s: %s\n", f.ID, f.Error)
	}
	b.WriteString("\n")
}
