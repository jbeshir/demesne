package anthropic

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/agents"
)

const testSchema = `{"type":"object","properties":{"findings":{"type":"array"}},"required":["findings"]}`

// flagValue returns the argv element following flag, failing if absent.
func flagValue(t *testing.T, argv []string, flag string) string {
	t.Helper()
	i := slices.Index(argv, flag)
	require.GreaterOrEqual(t, i, 0, "flag %s missing from %v", flag, argv)
	require.Less(t, i+1, len(argv), "flag %s has no value", flag)
	return argv[i+1]
}

func TestStructuredCommand_ReadOnlyToolsAndSchema(t *testing.T) {
	argv := claudeCodeAgent{}.StructuredCommand(agents.StructuredRequest{
		Prompt:     "review the diff",
		Model:      ModelOpus,
		Schema:     json.RawMessage(testSchema),
		SchemaPath: "/workspace/review/schemas/findings.json",
	})

	assert.Equal(t, []string{"node", retryScriptPath, "claude"}, argv[:3])
	assert.Equal(t, "review the diff", flagValue(t, argv, "-p"))
	assert.Equal(t, string(ModelOpus), flagValue(t, argv, "--model"))
	assert.Equal(t, "stream-json", flagValue(t, argv, "--output-format"))
	assert.Contains(t, argv, "--verbose")
	assert.JSONEq(t, testSchema, flagValue(t, argv, "--json-schema"))
	assert.Equal(t, "Read,Grep,Glob", flagValue(t, argv, "--tools"))
	assert.Equal(t, mcpConfigPath, flagValue(t, argv, "--mcp-config"))
	assert.Contains(t, argv, "--strict-mcp-config")
	for _, arg := range argv {
		assert.NotContains(t, arg, "WebFetch")
		assert.NotContains(t, arg, "WebSearch")
		assert.NotContains(t, arg, "Bash")
	}
}

func TestStructuredCommand_SharesCommandPrefix(t *testing.T) {
	a := claudeCodeAgent{}
	command := a.Command("p", ModelSonnet)
	structured := a.StructuredCommand(agents.StructuredRequest{Prompt: "p", Model: ModelSonnet, Schema: json.RawMessage(`{}`)})
	assert.Equal(t, command, structured[:len(command)])
}

func TestStructuredOutput_PrefersStructuredOutput(t *testing.T) {
	transcript, err := os.ReadFile("testdata/structured_result.jsonl")
	require.NoError(t, err)

	got, err := claudeCodeAgent{}.StructuredOutput(transcript)
	require.NoError(t, err)
	assert.JSONEq(t, `{"findings":[{"title":"off-by-one","line_start":3}]}`, string(got))
}

func TestStructuredOutput_FallsBackToFencedResultText(t *testing.T) {
	tests := []struct {
		name   string
		result string
	}{
		{name: "fenced with language", result: "```json\n{\"findings\":[]}\n```"},
		{name: "fenced bare", result: "\n```\n{\"findings\":[]}\n```\n"},
		{name: "unfenced", result: "  {\"findings\":[]}  "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := json.Marshal(tt.result)
			require.NoError(t, err)
			event := `{"type":"result","subtype":"success","is_error":false,"structured_output":null,"result":` +
				string(result) + "}"

			got, err := claudeCodeAgent{}.StructuredOutput([]byte(event))
			require.NoError(t, err)
			assert.JSONEq(t, `{"findings":[]}`, string(got))
		})
	}
}

func TestStructuredOutput_IsErrorReturnsErrAgentRunFailed(t *testing.T) {
	// The CLI reports an auth failure with subtype "success": is_error decides.
	transcript := `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}` + "\n"

	_, err := claudeCodeAgent{}.StructuredOutput([]byte(transcript))
	require.ErrorIs(t, err, agents.ErrAgentRunFailed)
	assert.Contains(t, err.Error(), "Not logged in")
}

func TestStructuredOutput_UsesLastResultEvent(t *testing.T) {
	// A resumed run appends a second result event; the earlier failure is superseded.
	transcript := `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"rate limited"}
{"type":"result","subtype":"success","is_error":false,"result":"","structured_output":{"ok":true}}
`
	got, err := claudeCodeAgent{}.StructuredOutput([]byte(transcript))
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(got))
}

func TestStructuredOutput_NoResultReturnsErrNoStructuredOutput(t *testing.T) {
	tests := []struct {
		name       string
		transcript string
	}{
		{name: "empty", transcript: ""},
		{name: "assistant only", transcript: `{"type":"assistant","message":{"content":[{"type":"text","text":"{}"}]}}` + "\n"},
		{name: "prose result", transcript: `{"type":"result","subtype":"success","is_error":false,"result":"no JSON here"}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := claudeCodeAgent{}.StructuredOutput([]byte(tt.transcript))
			require.ErrorIs(t, err, agents.ErrNoStructuredOutput)
		})
	}
}

func TestModelTiers(t *testing.T) {
	tiers := claudeCodeAgent{}.ModelTiers()
	assert.Contains(t, Models, tiers.Cheap)
	assert.Contains(t, Models, tiers.Strong)
	assert.Equal(t, ModelSonnet, tiers.Cheap)
	assert.Equal(t, ModelOpus, tiers.Strong)
}
