package anthropic

import (
	"errors"
	"fmt"

	"github.com/jbeshir/demesne/internal/agents"
	proxyanthropic "github.com/jbeshir/demesne/internal/proxies/anthropic"
)

// ModelName is an alias for agents.ModelName so callers in this package
// can write ModelFable/ModelOpus/ModelSonnet/ModelHaiku without an extra import.
type ModelName = agents.ModelName

// Model alias constants for the Claude tiers. Claude Code resolves these
// short aliases to the latest concrete Anthropic model ID on its side.
const (
	ModelFable  ModelName = "fable"
	ModelOpus   ModelName = "opus"
	ModelSonnet ModelName = "sonnet"
	ModelHaiku  ModelName = "haiku"
)

// Models is the Anthropic model allowlist exposed via sandbox_agent's
// `model` parameter. Derived from proxyanthropic.Aliases() so the
// allowlist stays in sync with the pricing catalog automatically.
var Models = func() []ModelName {
	a := proxyanthropic.Aliases()
	out := make([]ModelName, len(a))
	for i, s := range a {
		out[i] = ModelName(s)
	}
	return out
}()

// DefaultModel is the model used when the caller does not specify one.
// This MUST equal the alias at index 0 of proxyanthropic's modelCatalog.
const DefaultModel ModelName = ModelSonnet

// ErrUnknownModel is the sentinel wrapped by ResolveModel when the
// requested model is not in the allowlist. Use errors.Is to distinguish
// this from operational errors without inspecting the text.
var ErrUnknownModel = errors.New("is not in the Anthropic allowlist")

// ResolveModel validates a model name against Models. Empty input
// resolves to DefaultModel.
func ResolveModel(name string) (ModelName, error) {
	if name == "" {
		return DefaultModel, nil
	}
	for _, m := range Models {
		if string(m) == name {
			return m, nil
		}
	}
	return "", fmt.Errorf("model %q %w (%v)", name, ErrUnknownModel, Models)
}

// modelTiers is the cheap/strong pair for multi-stage reviews: sonnet for
// routing, lenses and clustering; opus for the main finder and verifier.
var modelTiers = agents.ModelTiers{Cheap: ModelSonnet, Strong: ModelOpus}

func (claudeCodeAgent) ModelTiers() agents.ModelTiers { return modelTiers }
