package anthropic

import (
	"context"

	"github.com/jbeshir/demesne/internal/agents"
	proxyanthropic "github.com/jbeshir/demesne/internal/proxies/anthropic"
)

// AgentName is the caller-facing identifier for the Claude Code agent.
const AgentName = "claude-code"

// Environment variable names injected into the agent container. These
// are what Claude Code reads to reach the in-sidecar proxy and to
// authenticate. Defined as constants so a name change is compile-checked.
const (
	envOAuthToken = "CLAUDE_CODE_OAUTH_TOKEN" //nolint:gosec // env var name, not a credential value
	envBaseURL    = "ANTHROPIC_BASE_URL"
	envModel      = "ANTHROPIC_MODEL"
	envIsSandbox  = "IS_SANDBOX"
)

// claudeCodeAgent implements agents.Agent for the Claude Code CLI.
type claudeCodeAgent struct{}

// New constructs the claude-code agent; init() registers it under AgentName.
func New() agents.Agent {
	return claudeCodeAgent{}
}

func init() {
	agents.Register(AgentName, New())
}

func (claudeCodeAgent) Name() string { return AgentName }

func (claudeCodeAgent) EnsureImage(ctx context.Context) (string, error) {
	return ensureImage(ctx)
}

func (claudeCodeAgent) GenerateContext(p agents.ContextParams) string {
	return generateContext(p)
}

func (claudeCodeAgent) WriteAgentConfig(configDir string, cfg agents.AgentConfig) error {
	if err := writeMCPConfig(configDir, cfg.MCPServers); err != nil {
		return err
	}
	return writeRetryScript(configDir)
}

func (claudeCodeAgent) ContextFileName() string { return "CLAUDE.md" }

func (claudeCodeAgent) ResolveModel(name string) (ModelName, error) {
	return ResolveModel(name)
}

func (claudeCodeAgent) Models() []ModelName { return Models }

func (claudeCodeAgent) Command(prompt string, model ModelName) []string {
	return printArgs(prompt, model)
}

// printArgs is the argv shared by Command and StructuredCommand: a headless
// claude run through the retry wrapper, streaming its events to stdout.
func printArgs(prompt string, model ModelName) []string {
	return []string{
		// node retryScriptPath claude: the wrapper relaunches claude on quota
		// exhaustion; everything from argv[2] ("claude") on is the command
		// it runs (and re-runs with --resume on a rate-limit reset).
		"node", retryScriptPath, "claude",
		"-p", prompt,
		"--model", string(model),
		// stream-json emits the full NDJSON event stream (messages, tool
		// calls, the final result) on stdout. The runner redirects that
		// to /out so the structured transcript streams to the host live;
		// ResultText parses the final answer back out. --verbose is
		// mandatory: `--print --output-format=stream-json requires
		// --verbose`.
		"--output-format", "stream-json",
		"--verbose",
		"--dangerously-skip-permissions",
		// WriteAgentConfig always writes this file (empty mcpServers
		// when no host servers are wired in); --strict-mcp-config makes
		// it the sole source of MCP servers, so the sandbox never picks
		// up unrelated config.
		"--mcp-config", mcpConfigPath,
		"--strict-mcp-config",
	}
}

func (claudeCodeAgent) EnvVars(oauthToken string, model ModelName) map[string]string {
	return map[string]string{
		envOAuthToken: oauthToken,
		envBaseURL:    proxyanthropic.ListenURL(),
		envModel:      string(model),
		envIsSandbox:  "1",
	}
}

func (claudeCodeAgent) ProxyVendor() agents.ProxyVendor { return agents.ProxyAnthropic }

// claudeCodeCaptureSnippet is the /bin/sh snippet run after claude-code
// exits. It copies the on-disk transcript tree (main session JSONL plus
// any nested subagent JSONLs under */subagents/) into .demesne-attrib
// beneath the agent's private cwd so the host can distill attribution
// records. No-op when the directory is absent. Never changes the exit code.
const claudeCodeCaptureSnippet = `d="${HOME:-/root}/.claude/projects"; if [ -d "$d" ]; then` +
	` mkdir -p .demesne-attrib && cp -a "$d/." .demesne-attrib/ 2>/dev/null || true; fi`

func (claudeCodeAgent) PostRunCapture() string { return claudeCodeCaptureSnippet }
