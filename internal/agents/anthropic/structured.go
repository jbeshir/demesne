package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jbeshir/demesne/internal/agents"
)

// readOnlyTools is the built-in tool allowlist for structured runs: the
// agent may read the review material but cannot edit, run commands or
// reach the web.
const readOnlyTools = "Read,Grep,Glob"

// jsonFence is the Markdown code-fence marker a model may wrap a JSON
// answer in when it ignores the schema channel.
const jsonFence = "```"

// StructuredCommand runs claude through the retry wrapper like Command,
// constrained to read-only built-in tools and a JSON Schema for the final
// answer. --strict-mcp-config with the run's MCP config keeps MCP tools to
// whatever the caller wired into it. The session is persisted (there is no
// --no-session-persistence) because the wrapper resumes a usage-limited run
// with --resume <session id>.
func (claudeCodeAgent) StructuredCommand(req agents.StructuredRequest) []string {
	return append(printArgs(req.Prompt, req.Model),
		"--json-schema", string(req.Schema),
		"--tools", readOnlyTools,
	)
}

// StructuredOutput returns the schema answer from the last result event of
// a stream-json transcript. It prefers the event's structured_output and
// falls back to the result text parsed as JSON (one surrounding code fence
// allowed). A result event with is_error set is a failed run, whatever its
// subtype says.
func (claudeCodeAgent) StructuredOutput(transcript []byte) (json.RawMessage, error) {
	var last *streamEvent
	forEachLine(transcript, func(line []byte) {
		var evt streamEvent
		if json.Unmarshal(line, &evt) == nil && evt.Type == evtTypeResult {
			last = &evt
		}
	})
	if last == nil {
		return nil, fmt.Errorf("%w: transcript has no result event", agents.ErrNoStructuredOutput)
	}
	if last.IsError {
		return nil, fmt.Errorf("%w (%s): %s", agents.ErrAgentRunFailed, last.Subtype, last.Result)
	}
	if len(last.StructuredOutput) > 0 && !bytes.Equal(last.StructuredOutput, []byte("null")) {
		return last.StructuredOutput, nil
	}
	text := []byte(stripJSONFence(last.Result))
	if !json.Valid(text) {
		return nil, fmt.Errorf("%w: result text is not JSON", agents.ErrNoStructuredOutput)
	}
	return text, nil
}

// stripJSONFence trims text and removes one surrounding Markdown code fence
// (with or without a language tag) if present.
func stripJSONFence(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, jsonFence) || !strings.HasSuffix(text, jsonFence) {
		return text
	}
	inner := strings.TrimSuffix(text, jsonFence)
	newline := strings.IndexByte(inner, '\n')
	if newline < 0 {
		return text
	}
	return strings.TrimSpace(inner[newline+1:])
}
