package codereview

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readAsset(t *testing.T, name string) string {
	t.Helper()
	data, err := assets.ReadFile(name)
	require.NoError(t, err)
	return string(data)
}

func TestPrompts_GeneralistKeepsAttribution(t *testing.T) {
	assert.Contains(t, readAsset(t, "prompts/finder_generalist.md"),
		"Adapted from the OpenAI Codex review rubric (Apache-2.0, see NOTICE.md).")
}

func TestPrompts_NoticeListsPortedFiles(t *testing.T) {
	notice := readAsset(t, "prompts/NOTICE.md")
	assert.Contains(t, notice, "`finder_generalist.md` adapts the review rubric from OpenAI Codex")
	assert.Contains(t, notice, "Apache License 2.0")
}

func TestPrompts_ContextCarriesGroundingRules(t *testing.T) {
	context := readAsset(t, "prompts/_context.md")
	for _, want := range []string{"gomodcache/", "head/node_modules/", "module@version/path:line", "URL",
		"docs/<file>:line", "source URL", testUntrusted, "meta/context.md", "project instructions file"} {
		assert.Contains(t, context, want)
	}
}

func TestPrompts_FindersReferenceInstructions(t *testing.T) {
	for _, name := range []string{"prompts/finder_generalist.md", "prompts/finder_design.md"} {
		assert.Contains(t, readAsset(t, name), "project instructions file named in `meta/context.md`", name)
	}
}

func TestSchemas_FindingsRequiresEveryProperty(t *testing.T) {
	var schema struct {
		Properties struct {
			Findings struct {
				Items struct {
					Required             []string                   `json:"required"`
					Properties           map[string]json.RawMessage `json:"properties"`
					AdditionalProperties bool                       `json:"additionalProperties"`
				} `json:"items"`
			} `json:"findings"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(compactSchemas[findingsSchema], &schema))
	items := schema.Properties.Findings.Items
	assert.False(t, items.AdditionalProperties)
	assert.Len(t, items.Required, len(items.Properties))
	for _, name := range items.Required {
		assert.Contains(t, items.Properties, name)
	}
}

func TestPrompts_VerifierChecksFetchedDocs(t *testing.T) {
	verifier := readAsset(t, "prompts/"+verifierPrompt)
	for _, want := range []string{"docs/<file>:line", "factually_wrong", testUntrusted, "no fetched copy"} {
		assert.Contains(t, verifier, want)
	}
}
