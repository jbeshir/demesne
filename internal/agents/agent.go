// Package agents defines the vendor-neutral provider abstraction used by
// sandbox_agent. Each vendor (Anthropic, OpenAI, …) lives in its own
// subpackage and registers one or more Agent implementations from an init
// function. The top-level binary blank-imports the vendor packages it
// wants available.
//
// Models, auth tokens, container images, and CLI invocation are all
// vendor-specific and stay in the vendor packages. The Agent interface is
// what demesne's runner depends on.
package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/jbeshir/demesne/internal/egress"
)

// ModelName is the validated caller-facing model alias ("fable", "opus",
// "sonnet", "haiku"). Provider packages define the concrete constants; the sandbox
// resolves raw MCP input strings to ModelName before passing to
// Command/EnvVars so those methods never see an unvalidated string.
type ModelName string

// ProxyVendor identifies the credential-holding sidecar proxy an agent's
// CLI talks to. The runner uses it to select which host credential to hand
// the sidecar and which proxy sub-config to populate; providers return a
// constant and never see the real credential themselves.
type ProxyVendor string

const (
	ProxyAnthropic ProxyVendor = "anthropic"
	ProxyOpenAI    ProxyVendor = "openai"
)

// ErrUnknownAgent is the sentinel wrapped by Lookup when the requested
// agent name has no registered provider. Use errors.Is to distinguish
// this from operational (infra) errors without inspecting the text.
var ErrUnknownAgent = errors.New("is not registered")

// ErrUnknownModel is the sentinel wrapped by LookupByModel when no
// registered provider claims the requested model. Use errors.Is to
// distinguish this from operational (infra) errors without inspecting
// the text.
var ErrUnknownModel = errors.New("unknown model")

// ErrNoStructuredOutput is the sentinel StructuredOutput returns when a
// one-shot run's transcript carries no answer that parses as JSON.
var ErrNoStructuredOutput = errors.New("agent produced no structured output")

// ErrAgentRunFailed is the sentinel StructuredOutput wraps when the agent
// CLI itself reported the run as failed (e.g. an auth or turn failure).
var ErrAgentRunFailed = errors.New("agent reported a failed run")

// StructuredRequest describes a one-shot, read-only agent run whose final
// answer must conform to a JSON Schema. Long material belongs in files the
// prompt names; the prompt itself travels on argv.
type StructuredRequest struct {
	Prompt string
	Model  ModelName
	// Schema is the compact JSON Schema document, for CLIs that take it inline.
	Schema json.RawMessage
	// SchemaPath is the in-sandbox path of the same schema, for CLIs that take a file.
	SchemaPath string
}

// ModelTiers is a provider's cheap/strong model pair for multi-stage runs
// that spend the strong model only where it pays.
type ModelTiers struct {
	Cheap  ModelName
	Strong ModelName
}

// OutputContract captures an optional "definition of done" supplied by the caller to scope the
// agent's terminating handoff: where to write the artefact, what shape it should take, and which
// checks must pass. Empty fields are omitted; an entirely-zero contract emits no extra context.
type OutputContract struct {
	Path            string
	Format          string
	SuccessCriteria []string
}

// IsEmpty reports whether every field is empty (so WriteDefinitionOfDone can skip the section).
func (c OutputContract) IsEmpty() bool {
	return c.Path == "" && c.Format == "" && len(c.SuccessCriteria) == 0
}

// ContextParams is the input to GenerateContext: all per-run context the
// provider needs to emit the agent's context file (e.g. CLAUDE.md).
type ContextParams struct {
	Preamble       string
	Prompt         string
	Egress         egress.Mode
	Inputs         []InputInfo
	MCPServers     []MCPServerInfo
	PreviousJobs   []string
	OutputContract OutputContract
}

// InputInfo summarises one /in/<basename> mount for an agent's context
// file generator (e.g. CLAUDE.md, AGENTS.md).
type InputInfo struct {
	Basename string
	IsDir    bool
	Size     int64
}

// MCPToolInfo names one host MCP tool exposed to the agent, with the
// upstream's own description (for CLAUDE.md listing).
type MCPToolInfo struct {
	Name        string
	Description string
}

// MCPServerInfo describes one host MCP server the agent can reach
// through the sidecar tunnel. URL is the sandbox-facing endpoint
// (e.g. http://127.0.0.1:8089/mcp); Tools are the allowlisted tools
// the agent will see under their native names.
type MCPServerInfo struct {
	Name  string
	URL   string
	Tools []MCPToolInfo
}

// AgentConfig carries the data WriteAgentConfig needs to emit the
// agent CLI's MCP configuration into the config directory.
type AgentConfig struct {
	MCPServers []MCPServerInfo
}

// AgentConfigDir is the in-sandbox mount point for an agent run's
// read-only control files (the generated context file and the MCP
// config). The runner bind-mounts each run's private config dir here.
// It lives under /in (not /workspace) so that sibling agents sharing
// a /workspace mount can't clobber each other's control files, and so
// the context file isn't picked up as an ancestor CLAUDE.md by a
// nested working directory.
const AgentConfigDir = "/in/.agent"

// Agent is the provider abstraction for sandbox_agent. Each vendor's
// subpackage supplies one or more implementations.
type Agent interface {
	// Name is the caller-facing provider identifier used in the registry,
	// error messages, and AvailableAgents.
	Name() string

	// EnsureImage ensures the provider's container image is available in
	// the local Docker daemon and returns its tag. Implementations should
	// cache aggressively — repeat callers should not trigger a rebuild.
	EnsureImage(ctx context.Context) (imageTag string, err error)

	// GenerateContext returns the contents of the context file (e.g.
	// CLAUDE.md) that should be written into the sandbox before the agent
	// starts. p bundles all per-run context the provider needs.
	GenerateContext(p ContextParams) string

	// WriteAgentConfig writes whatever CLI configuration the agent needs
	// into configDir before the sandbox starts (e.g. an mcp.json
	// pointing at the per-sandbox MCP tunnel). configDir is bind-mounted
	// read-only at AgentConfigDir inside the sandbox. It is always
	// called, even when cfg has no MCP servers, so providers can no-op
	// cleanly.
	WriteAgentConfig(configDir string, cfg AgentConfig) error

	// ContextFileName is the basename of the context file under the
	// sandbox cwd (e.g. "CLAUDE.md").
	ContextFileName() string

	// ResultText extracts the human-facing result text from the bytes
	// the agent wrote to its transcript output (the runner redirects the
	// agent's stdout to /out and reads it back). The runner uses this to
	// populate the MCP result's stdout. For agents that stream structured
	// events (e.g. claude-code's stream-json), this parses out the final
	// answer; empty input yields an empty string.
	ResultText(transcript []byte) string

	// ResolveModel validates and normalises a caller-supplied model name
	// against the vendor's allowlist. Empty input must resolve to a
	// sensible default.
	ResolveModel(name string) (ModelName, error)

	// Models returns the vendor's model allowlist, in the canonical
	// catalog order. The server uses this to populate the `model`
	// parameter's enum in sandbox_agent / sandbox_research.
	Models() []ModelName

	// Command is the argv the runner should execute inside the sandbox.
	Command(prompt string, model ModelName) []string

	// StructuredCommand is the argv for a one-shot, read-only, web-less run
	// whose final answer conforms to req.Schema. It runs through the same
	// config dir, wrapper and EnvVars as Command.
	StructuredCommand(req StructuredRequest) []string

	// StructuredOutput extracts the schema-conforming JSON answer from the
	// stdout transcript of a StructuredCommand run. It returns an error
	// wrapping ErrAgentRunFailed when the CLI reported failure, or
	// ErrNoStructuredOutput when no JSON answer is present.
	StructuredOutput(transcript []byte) (json.RawMessage, error)

	// ModelTiers is the cheap/strong model pair used by multi-stage reviews.
	// Both models are members of Models.
	ModelTiers() ModelTiers

	// EnvVars are the environment variables to set on the command. Keys
	// are env var names; values are literal values to inject. Each
	// provider knows the URL of its own proxy (via the matching
	// internal/proxies/<vendor> package), so callers don't need to
	// thread proxy URLs through this interface.
	EnvVars(oauthToken string, model ModelName) map[string]string

	// ProxyVendor reports which sidecar credential-proxy this agent's CLI
	// requires. The runner uses it to wire the matching upstream credential.
	ProxyVendor() ProxyVendor

	// PostRunCapture returns a /bin/sh snippet executed AFTER the agent
	// exits, with cwd set to the agent's private workspace subdir. The
	// runner wraps it as: rc=$?; CAPTURE; exit $rc — so the snippet must
	// not change the exit code. Implementations that need no post-run
	// action return ":" (the sh no-op).
	PostRunCapture() string
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Agent{}
)

// Register adds an agent provider to the global registry. Intended to be
// called from a vendor subpackage's init function.
func Register(name string, a Agent) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, exists := registry[name]; exists {
		panic(fmt.Sprintf("agents: %q already registered", name))
	}
	registry[name] = a
}

// Lookup returns the agent registered under the given name. The empty
// string resolves to the static DefaultAgent (currently "codex"); the
// runner resolves the credential-aware default before calling Lookup,
// so this fallback is only used when no Config is available (e.g.
// tests).
func Lookup(name string) (Agent, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	if name == "" {
		name = DefaultAgent
	}
	if a, ok := registry[name]; ok {
		return a, nil
	}
	available := make([]string, 0, len(registry))
	for k := range registry {
		available = append(available, k)
	}
	sort.Strings(available)
	return nil, fmt.Errorf("agent %q %w (available: %v)", name, ErrUnknownAgent, available)
}

// LookupByModel returns the agent registered for the given model alias.
// On a miss it returns ErrUnknownModel with a sorted list of known models.
func LookupByModel(model string) (Agent, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	var known []string
	for _, a := range registry {
		for _, m := range a.Models() {
			known = append(known, string(m))
			if string(m) == model {
				return a, nil
			}
		}
	}
	sort.Strings(known)
	return nil, fmt.Errorf("model %q %w (known: %s)", model, ErrUnknownModel, strings.Join(known, ", "))
}

// DefaultAgent is the name Lookup falls back to when called with an
// empty name AND the runner cannot make a credential-aware choice
// (e.g. tests calling agents.Lookup("") directly without a Config).
// The real default lives in
// `internal/sandbox.resolveDefaultAgent`, which prefers codex when
// its credentials are configured and falls back to claude-code
// otherwise.
const DefaultAgent = "codex"
