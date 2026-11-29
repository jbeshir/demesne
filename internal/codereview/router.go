package codereview

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jbeshir/demesne/internal/agents"
)

// lensIntegration is the lens that checks the change against its external
// dependencies and references.
const lensIntegration = "integration"

// lens is one narrow defect class a deep review can run a finder for.
type lens struct {
	ID     string
	Prompt string
}

// lenses are every lens the router chooses from, in the order they run;
// the ids match schemas/router.json's enum.
var lenses = []lens{
	{"logic", "lens_logic.md"},
	{"error-handling", "lens_errors.md"},
	{"concurrency", "lens_concurrency.md"},
	{"security", "lens_security.md"},
	{"contract", "lens_contract.md"},
	{"resources", "lens_resources.md"},
	{lensIntegration, "lens_integration.md"},
}

// routerOutput is the router stage's answer (schemas/router.json).
type routerOutput struct {
	Lenses    []string `json:"lenses"`
	Rationale string   `json:"rationale"`
}

func decodeRouter(raw json.RawMessage) (routerOutput, error) {
	var out routerOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return routerOutput{}, fmt.Errorf("%w: %w", ErrMalformedOutput, err)
	}
	for _, id := range out.Lenses {
		if !slices.ContainsFunc(lenses, func(l lens) bool { return l.ID == id }) {
			return routerOutput{}, fmt.Errorf("%w: unknown lens %q", ErrMalformedOutput, id)
		}
	}
	return out, nil
}

// routerSpec is the stage that picks the lenses worth running on the
// change from the diff and the review context.
func routerSpec(model agents.ModelName) stageSpec {
	return stageSpec{
		ID:     stageRouter,
		Reads:  []string{promptsDir + "/" + routerPrompt},
		Task:   "follow it. Return the lenses to run as the structured output.",
		Model:  model,
		Schema: routerSchema,
	}
}

// routedLensSpecs are the lens finders the router selected, in lens order.
// A failed router selects every lens.
func routedLensSpecs(router stageOutcome, model agents.ModelName, progress *progressLog) []stageSpec {
	selected := func(lens) bool { return true }
	if router.Err != nil {
		progress.logf("%s: running every lens", stageRouter)
	} else if out, err := decodeRouter(router.Output); err == nil {
		progress.logf("%s: selected %v: %s", stageRouter, out.Lenses, out.Rationale)
		selected = func(l lens) bool { return slices.Contains(out.Lenses, l.ID) }
	}
	var specs []stageSpec
	for _, l := range lenses {
		if selected(l) {
			specs = append(specs, finderSpec(lensStagePrefix+l.ID, model, lensPrompt, l.Prompt))
		}
	}
	return specs
}
