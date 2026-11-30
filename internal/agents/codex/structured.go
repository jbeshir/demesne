package codex

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jbeshir/demesne/internal/agents"
)

// Wrapper options for structured runs (see codex-retry.mjs): codex's own
// read-only sandbox, the schema file for the final answer, and web search
// switched off.
const (
	readOnlySandbox   = "read-only"
	webSearchDisabled = `web_search="disabled"`
)

// StructuredCommand runs codex through the exec wrapper like Command, in
// codex's read-only sandbox with web search disabled and the final answer
// constrained by the schema file at req.SchemaPath.
func (a codexAgent) StructuredCommand(req agents.StructuredRequest) []string {
	return append(a.Command(req.Prompt, req.Model),
		"--sandbox", readOnlySandbox,
		"--output-schema", req.SchemaPath,
		"--config", webSearchDisabled,
	)
}

// StructuredOutput returns the last agent message of a Codex --json
// transcript, which --output-schema makes the schema answer. A turn.failed
// event after that message (or with none at all) is a failed run; the
// wrapper's retry after a usage-limit failure appends a later message that
// supersedes it.
func (codexAgent) StructuredOutput(transcript []byte) (json.RawMessage, error) {
	var message string
	var failure string
	var failed bool
	forEachEvent(transcript, func(evt codexEvent) {
		switch {
		case evt.isAgentMessage():
			message, failure, failed = evt.Item.Text, "", false
		case evt.Type == evtTypeTurnFailed:
			failure, failed = evt.Error.Message, true
		}
	})
	if failed {
		return nil, fmt.Errorf("%w: %s", agents.ErrAgentRunFailed, failure)
	}
	text := []byte(strings.TrimSpace(message))
	if !json.Valid(text) {
		return nil, fmt.Errorf("%w: final agent message is not JSON", agents.ErrNoStructuredOutput)
	}
	return text, nil
}
