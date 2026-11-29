package codex

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/agents"
)

func TestStructuredCommand_PassesWrapperOptions(t *testing.T) {
	got := codexAgent{}.StructuredCommand(agents.StructuredRequest{
		Prompt:     "review the diff",
		Model:      ModelGPT6Luna,
		Schema:     json.RawMessage(`{"type":"object"}`),
		SchemaPath: "/workspace/review/schemas/findings.json",
	})

	assert.Equal(t, []string{
		nodeBinary, wrapperScriptPath, "gpt-6-luna", "review the diff",
		"--sandbox", "read-only",
		"--output-schema", "/workspace/review/schemas/findings.json",
		"--config", `web_search="disabled"`,
	}, got)
}

func TestStructuredOutput_LastAgentMessageJSON(t *testing.T) {
	transcript := `{"type":"thread.started","thread_id":"T"}
{"type":"item.completed","item":{"type":"agent_message","text":"working on it"}}
{"type":"item.completed","item":{"type":"command_execution","text":"{\"not\":\"this\"}"}}
{"type":"item.completed","item":{"type":"agent_message","text":" {\"findings\":[]}\n"}}
{"type":"turn.completed","usage":{"input_tokens":1}}
`
	got, err := codexAgent{}.StructuredOutput([]byte(transcript))
	require.NoError(t, err)
	assert.JSONEq(t, `{"findings":[]}`, string(got))
}

func TestStructuredOutput_ResumeSupersedesUsageLimitFailure(t *testing.T) {
	transcript := `{"type":"thread.started","thread_id":"T"}
{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again at 1:00 AM."}}
{"type":"item.completed","item":{"type":"agent_message","text":"{\"ok\":true}"}}
`
	got, err := codexAgent{}.StructuredOutput([]byte(transcript))
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(got))
}

func TestStructuredOutput_TurnFailed(t *testing.T) {
	transcript := `{"type":"thread.started","thread_id":"T"}
{"type":"item.completed","item":{"type":"agent_message","text":"{\"partial\":true}"}}
{"type":"turn.failed","error":{"message":"stream disconnected"}}
`
	_, err := codexAgent{}.StructuredOutput([]byte(transcript))
	require.ErrorIs(t, err, agents.ErrAgentRunFailed)
	assert.Contains(t, err.Error(), "stream disconnected")
}

func TestStructuredOutput_NonJSONMessage(t *testing.T) {
	tests := []struct {
		name       string
		transcript string
	}{
		{name: "empty", transcript: ""},
		{name: "prose", transcript: `{"type":"item.completed","item":{"type":"agent_message","text":"looks fine"}}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := codexAgent{}.StructuredOutput([]byte(tt.transcript))
			require.ErrorIs(t, err, agents.ErrNoStructuredOutput)
		})
	}
}

func TestModelTiers(t *testing.T) {
	tiers := codexAgent{}.ModelTiers()
	assert.Contains(t, Models, tiers.Cheap)
	assert.Contains(t, Models, tiers.Strong)
	assert.Equal(t, ModelGPT6Luna, tiers.Cheap)
	assert.Equal(t, DefaultModel, tiers.Strong)
}
