//go:build integration

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	// Side-effect: register the claude-code agent and the anthropic + mcp proxies.
	_ "github.com/jbeshir/demesne/internal/agents/anthropic"
	"github.com/jbeshir/demesne/internal/mcpproxy"
	_ "github.com/jbeshir/demesne/internal/proxies/anthropic"
	_ "github.com/jbeshir/demesne/internal/proxies/mcp"
	"github.com/jbeshir/demesne/internal/sidecar"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Integration tests drive a real sandbox end-to-end against an OpenSandbox
// instance. Gated behind the `integration` build tag so they are excluded
// from default `go test ./...` runs. Invoke via `make test-integration`,
// which sets the tag and loads OPEN_SANDBOX_* from `.env`.

// integrationRunner builds a Runner from OPEN_SANDBOX_* env vars. If they
// are unset the test fails — silent skips would hide a misconfigured
// integration environment.
func integrationRunner(t *testing.T) *Runner {
	t.Helper()
	domain := os.Getenv("OPEN_SANDBOX_DOMAIN")
	apiKey := os.Getenv("OPEN_SANDBOX_API_KEY")
	require.NotEmpty(t, domain, "OPEN_SANDBOX_DOMAIN is required for integration tests")
	require.NotEmpty(t, apiKey, "OPEN_SANDBOX_API_KEY is required for integration tests")
	return NewRunner(Config{
		AllowedPaths:        []string{t.TempDir()},
		OutputRoot:          t.TempDir(),
		OpenSandboxDomain:   domain,
		OpenSandboxProtocol: envOr("OPEN_SANDBOX_PROTOCOL", "http"),
		OpenSandboxAPIKey:   apiKey,
	})
}

// TestRunner_Integration_OutputMount verifies that anything written under
// /out inside the sandbox is preserved on the host at the returned OutputPath.
func TestRunner_Integration_OutputMount(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Command: "echo hello > /out/x.txt && cat /out/x.txt",
		Image:   "python",
		Egress:  EgressNone,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q", res.Stdout)
	assert.Contains(t, res.Stdout, "hello")

	outFile := filepath.Join(res.OutputPath, "x.txt")
	contents, err := os.ReadFile(outFile) //nolint:gosec // path is under t.TempDir()
	require.NoError(t, err)
	assert.Contains(t, string(contents), "hello")
}

// TestRunner_Integration_GoModuleProxy proves the Go image + sidecar Go
// module proxy: a script with image=go and egress=none fetches an
// external dependency (only reachable via the sidecar's GOPROXY) and
// builds + runs it. If GOPROXY weren't wired through the sidecar, `go
// mod tidy` would fail under egress=none.
func TestRunner_Integration_GoModuleProxy(t *testing.T) {
	runner := integrationRunner(t)

	cmd := `set -e
cd /tmp && mkdir -p probe && cd probe
go mod init example.com/probe
cat > main.go <<'EOF'
package main
import ("fmt"; "github.com/google/uuid")
func main() { fmt.Println("uuid:", uuid.New().String()) }
EOF
go mod tidy
go build -o probe .
./probe
echo BUILD_OK`

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Command: cmd,
		Image:   "go",
		Egress:  EgressNone,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q", res.Stdout)
	assert.Contains(t, res.Stdout, "uuid:", "external dep fetched + built")
	assert.Contains(t, res.Stdout, "BUILD_OK")
}

// TestRunner_Integration_EgressNoneBlocksAll verifies that egress="none"
// denies both DNS lookups and raw-IP egress. The raw-IP assertion requires
// OpenSandbox to be configured with `[egress] mode = "dns+nft"`; with the
// packaged `mode = "dns"` default this test will (correctly) fail, because
// dns-only filtering leaks raw-IP traffic.
func TestRunner_Integration_EgressNoneBlocksAll(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Command: `getent hosts pypi.org >/dev/null 2>&1 && echo DNS_OK || echo DNS_BLOCKED
python3 -c "import socket; s=socket.socket(); s.settimeout(3); s.connect(('1.1.1.1', 443))" 2>/dev/null && echo IP_OK || echo IP_BLOCKED`,
		Image:  "python",
		Egress: EgressNone,
	})
	require.NoError(t, err)
	assert.Contains(t, res.Stdout, "DNS_BLOCKED",
		"DNS lookup of pypi.org was not blocked under egress=none")
	assert.Contains(t, res.Stdout, "IP_BLOCKED",
		"raw-IP egress to 1.1.1.1:443 was not blocked under egress=none. "+
			"If OpenSandbox is using [egress] mode=\"dns\", switch to "+
			"\"dns+nft\" — dns-only filtering does not block raw-IP traffic.")
}

// TestRunner_Integration_EgressPackageManagersAllowsPyPI verifies that
// pypi.org resolves under egress="package-managers". DNS resolution alone
// proves the allow rule applied; we deliberately do not run a full
// `pip install` to keep the test off the public-internet critical path.
func TestRunner_Integration_EgressPackageManagersAllowsPyPI(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Command: "getent hosts pypi.org",
		Image:   "python",
		Egress:  EgressPackageManagers,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode,
		"getent hosts pypi.org under egress=package-managers (stdout=%q)", res.Stdout)
}

// TestRunner_Integration_PersistentLifecycle exercises the full M2 happy
// path: create a persistent sandbox, exec twice, upload a file, exec
// against it, verify /out files on host, download a file, destroy, and
// confirm post-destroy operations error.
func TestRunner_Integration_PersistentLifecycle(t *testing.T) {
	runner := integrationRunner(t)
	ctx := context.Background()

	created, err := runner.Create(ctx, CreateRequest{Image: "python", Egress: EgressNone})
	require.NoError(t, err)
	sandboxID := created.SandboxID
	t.Logf("sandbox_id=%s output_dir=%s", sandboxID, created.OutputPath)
	t.Cleanup(func() {
		_ = runner.Destroy(context.Background(), DestroyRequest{SandboxID: sandboxID})
	})

	mustExec(t, runner, ctx, sandboxID, "echo step1 > /out/a")

	uploadSrc := filepath.Join(runner.cfg.AllowedPaths[0], "in.txt")
	require.NoError(t, os.WriteFile(uploadSrc, []byte("hello-from-host\n"), 0o600))
	require.NoError(t, runner.Upload(ctx, UploadRequest{
		SandboxID: sandboxID, HostSrc: uploadSrc, SandboxDst: "/tmp/in.txt",
	}))

	step2 := mustExec(t, runner, ctx, sandboxID, "cat /tmp/in.txt > /out/b && cat /out/b")
	assert.Contains(t, step2.Stdout, "hello-from-host")

	assertHostOutFiles(t, created.OutputPath, []string{"a", "b"})

	dl, err := runner.Download(ctx, DownloadRequest{SandboxID: sandboxID, SandboxSrc: "/etc/hostname"})
	require.NoError(t, err)
	contents, err := os.ReadFile(dl.HostPath)
	require.NoError(t, err)
	assert.NotEmpty(t, contents, "downloaded /etc/hostname is empty (path=%s)", dl.HostPath)

	require.NoError(t, runner.Destroy(ctx, DestroyRequest{SandboxID: sandboxID}))

	// After destroy, further operations should error — either at attach or
	// at command time. Either is acceptable: the sandbox is gone.
	_, err = runner.Exec(ctx, ExecRequest{SandboxID: sandboxID, Command: "true"})
	assert.Error(t, err, "Exec after Destroy succeeded; expected error")
}

func mustExec(t *testing.T, r *Runner, ctx context.Context, sandboxID SandboxID, cmd string) ExecResult {
	t.Helper()
	res, err := r.Exec(ctx, ExecRequest{SandboxID: sandboxID, Command: cmd})
	require.NoError(t, err, "Exec %q", cmd)
	require.Equal(t, 0, res.ExitCode, "Exec %q stdout=%q", cmd, res.Stdout)
	return res
}

// containerExists reports whether a container named name exists in any
// state, via the same docker-compat CLI the sidecar package uses.
func containerExists(t *testing.T, name string) bool {
	t.Helper()
	out, err := exec.Command("docker", "ps", "-a", "--filter", "name="+name, "--format", "{{.Names}}").Output()
	require.NoError(t, err)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == name {
			return true
		}
	}
	return false
}

// egressSidecarExists reports whether OpenSandbox's egress sidecar for the
// given sandbox still exists.
func egressSidecarExists(t *testing.T, sandboxID string) bool {
	t.Helper()
	out, err := exec.Command("docker", "ps", "-a", "--filter",
		"label="+sidecar.EgressSidecarLabel+"="+sandboxID, "--format", "{{.ID}}").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out)) != ""
}

// TestRunner_Integration_DestroyCleansUpSidecars guards the teardown leak:
// Destroy must remove the demesne sidecar (which shares the egress
// sidecar's namespaces) so OpenSandbox can then remove the egress sidecar.
// Before the fix both leaked, accumulating until new creates failed.
func TestRunner_Integration_DestroyCleansUpSidecars(t *testing.T) {
	runner := integrationRunner(t)
	ctx := context.Background()

	created, err := runner.Create(ctx, CreateRequest{Image: "python", Egress: EgressNone})
	require.NoError(t, err)
	sid := string(created.SandboxID)
	sidecarName := "demesne-sidecar-" + sid
	require.True(t, containerExists(t, sidecarName), "demesne sidecar should run after create")

	require.NoError(t, runner.Destroy(ctx, DestroyRequest{SandboxID: created.SandboxID}))

	// Our sidecar is removed synchronously by Destroy.
	assert.False(t, containerExists(t, sidecarName), "demesne sidecar leaked after destroy")
	// With our dependent gone, OpenSandbox can remove the egress sidecar.
	assert.Eventually(t, func() bool { return !egressSidecarExists(t, sid) },
		20*time.Second, 500*time.Millisecond, "egress sidecar leaked after destroy")
}

func assertHostOutFiles(t *testing.T, outputDir string, names []string) {
	t.Helper()
	for _, name := range names {
		assert.FileExists(t, filepath.Join(outputDir, name))
	}
}

// TestRunner_Integration_AutoRenew confirms that Exec calls Renew, pushing
// ExpiresAt forward. We don't wait the full TTL — a small delta after a
// short sleep is enough signal.
func TestRunner_Integration_AutoRenew(t *testing.T) {
	runner := integrationRunner(t)
	ctx := context.Background()

	created, err := runner.Create(ctx, CreateRequest{Image: "python", Egress: EgressNone})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = runner.Destroy(context.Background(), DestroyRequest{SandboxID: created.SandboxID})
	})

	sb, err := runner.attach(ctx, created.SandboxID)
	require.NoError(t, err)
	before, err := sb.GetInfo(ctx)
	require.NoError(t, err)
	if before.ExpiresAt == nil {
		t.Skip("sandbox created without an ExpiresAt; nothing to renew")
	}
	beforeExpiry := *before.ExpiresAt

	time.Sleep(2 * time.Second)

	_, err = runner.Exec(ctx, ExecRequest{SandboxID: created.SandboxID, Command: "true"})
	require.NoError(t, err)

	sb2, err := runner.attach(ctx, created.SandboxID)
	require.NoError(t, err)
	after, err := sb2.GetInfo(ctx)
	require.NoError(t, err)
	require.NotNil(t, after.ExpiresAt, "ExpiresAt missing after renew")
	assert.True(t, after.ExpiresAt.After(beforeExpiry),
		"ExpiresAt did not advance: before=%s after=%s", beforeExpiry, *after.ExpiresAt)
}

// TestRunner_Integration_Agent exercises the full sandbox_agent path:
// the demesne sidecar image is built (or reused) and started in the
// OpenSandbox egress sidecar's network namespace, the claude-code image
// is built (or reused), and an OAuth-authenticated request to
// api.anthropic.com flows through the per-sandbox proxy.
//
// Slow: the first run on a host builds two images (multi-minute) and
// every run does a real Anthropic API round-trip.
func TestRunner_Integration_Agent(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for agent integration tests")

	runner := agentIntegrationRunner(t, oauthToken)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := runner.Agent(ctx, AgentRequest{
		Prompt: "Reply with the single word PONG and nothing else.",
		Model:  "haiku",
		Egress: EgressNone,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q", res.Stdout)
	assert.Contains(t, res.Stdout, "PONG")
	for _, p := range []string{res.OutputPath, res.WorkspacePath} {
		assert.DirExists(t, p)
	}
	claudemd := filepath.Join(filepath.Dir(res.OutputPath), "config", "CLAUDE.md")
	body, err := os.ReadFile(claudemd) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err)
	assert.Contains(t, string(body), "## Task")
}

func agentIntegrationRunner(t *testing.T, oauthToken string) *Runner {
	t.Helper()
	domain := os.Getenv("OPEN_SANDBOX_DOMAIN")
	apiKey := os.Getenv("OPEN_SANDBOX_API_KEY")
	require.NotEmpty(t, domain, "OPEN_SANDBOX_DOMAIN is required for integration tests")
	require.NotEmpty(t, apiKey, "OPEN_SANDBOX_API_KEY is required for integration tests")
	return NewRunner(Config{
		ClaudeCodeEnabled:   true,
		AllowedPaths:         []string{t.TempDir()},
		OutputRoot:           t.TempDir(),
		OpenSandboxDomain:    domain,
		OpenSandboxProtocol:  envOr("OPEN_SANDBOX_PROTOCOL", "http"),
		OpenSandboxAPIKey:    apiKey,
		ClaudeCodeOAuthToken: oauthToken,
	})
}

// TestRunner_Integration_Research exercises the sandbox_research path:
// a Claude Code instance running in a sandbox with open egress (so it
// can curl the live web). Asserts that:
//   - the agent can reach a public HTTPS endpoint outside Anthropic,
//   - the proxy populated usage.json with a non-zero cost.
//
// Slow: real Anthropic API round-trip plus an outbound HTTPS fetch.
func TestRunner_Integration_Research(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for research integration tests")

	runner := agentIntegrationRunner(t, oauthToken)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := runner.Research(ctx, ResearchRequest{
		Prompt: "Use the Bash tool to run `curl -sSf https://example.com/` " +
			"and reply with just the text inside the page's <title> tag.",
		Model: "haiku",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q", res.Stdout)
	assert.Contains(t, res.Stdout, "Example Domain",
		"expected the agent to fetch example.com and report its <title>")
	assert.Greater(t, res.CostUSD, 0.0, "research run should report non-zero cost")
	assert.FileExists(t, filepath.Join(res.OutputPath, "usage.json"))
}

// TestRunner_Integration_AgentWithMCP proves the host-MCP-proxy path
// end-to-end: a real aggregator (pointed at the host ~/.claude.json)
// exposes the workflowy server's read-only tools, the runner wires
// them into a fresh agent sandbox, and the agent reaches them through
// the per-sandbox MCP tunnel. The sidecar detects the egress
// sidecar's network gateway to reach the aggregator.
//
// Requires a host workflowy MCP server in ~/.claude.json (the default
// allowlist exposes its read tools).
func TestRunner_Integration_AgentWithMCP(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for MCP integration tests")

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	hostConfig := filepath.Join(home, ".claude.json")
	require.FileExists(t, hostConfig, "host MCP config is required for this test")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	agg, err := mcpproxy.NewAggregator(mcpproxy.Config{
		ClaudeMCPConfigPath: hostConfig,
		SocketPath:          filepath.Join(t.TempDir(), "aggregator.sock"),
	})
	require.NoError(t, err)
	require.NoError(t, agg.Start(ctx))
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = agg.Shutdown(shutCtx)
	})

	cat := agg.Catalogue()
	require.Contains(t, cat, "workflowy",
		"host must have a workflowy MCP server configured for this test")

	runner := agentIntegrationRunner(t, oauthToken)
	runner.SetMCPWiring(agg.Servers(), agg.SocketPath(), cat)

	res, err := runner.Agent(ctx, AgentRequest{
		Prompt: "Call the workflowy `search_nodes` tool with the query \"demesne\". " +
			"Then reply with exactly DONE and nothing else.",
		Model:  "haiku",
		Egress: EgressNone,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q", res.Stdout)

	// The generated config (now in the read-only config dir, not the
	// shared workspace) must reflect the wired-in server.
	mcpCfg, err := os.ReadFile( //nolint:gosec // path under t.TempDir()
		filepath.Join(filepath.Dir(res.WorkspacePath), "config", ".demesne-mcp.json"))
	require.NoError(t, err)
	assert.Contains(t, string(mcpCfg), "workflowy")
	assert.Contains(t, string(mcpCfg), "http://127.0.0.1:")
}

// TestRunner_Integration_ChildSandbox proves the M6 in-sandbox demesne
// server end-to-end: an agent calls the demesne `sandbox_script` tool
// to spawn a named child, the child's output lands at
// /out/child/<name> (visible to the parent on the host), and the
// parent's results.json rolls up.
//
// Points discovery at an empty MCP config so the only exposed server
// is demesne (deterministic), making the wiring independent of the
// host's ~/.claude.json.
func TestRunner_Integration_ChildSandbox(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for child-sandbox integration tests")

	emptyConfig := filepath.Join(t.TempDir(), "claude.json")
	require.NoError(t, os.WriteFile(emptyConfig, []byte(`{"mcpServers":{}}`), 0o600))

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	runner := agentIntegrationRunner(t, oauthToken)
	name, tools, handler := runner.ChildMCPServer()
	agg, err := mcpproxy.NewAggregator(mcpproxy.Config{
		ClaudeMCPConfigPath: emptyConfig,
		SocketPath:          filepath.Join(t.TempDir(), "aggregator.sock"),
		ExtraServers:        []mcpproxy.ExtraServer{{Name: name, Tools: tools, Handler: handler}},
	})
	require.NoError(t, err)
	require.NoError(t, agg.Start(ctx))
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = agg.Shutdown(shutCtx)
	})
	require.Equal(t, []string{"demesne"}, agg.Servers())
	runner.SetMCPWiring(agg.Servers(), agg.SocketPath(), agg.Catalogue())

	res, err := runner.Agent(ctx, AgentRequest{
		Prompt: "Use the demesne MCP server's `sandbox_script` tool to spawn a child " +
			"named \"probe\" that runs the command: echo hello-from-child > /out/result.txt. " +
			"Then reply with exactly DONE and nothing else.",
		Model:  "sonnet",
		Egress: EgressNone,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q", res.Stdout)

	// The child's output is nested under the parent's /out.
	childFile := filepath.Join(res.OutputPath, "child", "probe", "result.txt")
	body, err := os.ReadFile(childFile) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err, "child output should exist at /out/child/probe")
	assert.Contains(t, string(body), "hello-from-child")

	// The parent's results.json exists and rolls up (>= own usage).
	results := filepath.Join(res.OutputPath, "results.json")
	assert.FileExists(t, results)
	assert.GreaterOrEqual(t, res.TotalUsageUSD, res.CostUSD)
}

// browserIntegrationRunner builds a Runner like integrationRunner, but also
// includes the testdata/browser-fixture directory in AllowedPaths so the
// sandbox can mount it read-only at /in/browser-fixture.
func browserIntegrationRunner(t *testing.T) *Runner {
	t.Helper()
	domain := os.Getenv("OPEN_SANDBOX_DOMAIN")
	apiKey := os.Getenv("OPEN_SANDBOX_API_KEY")
	require.NotEmpty(t, domain, "OPEN_SANDBOX_DOMAIN is required for integration tests")
	require.NotEmpty(t, apiKey, "OPEN_SANDBOX_API_KEY is required for integration tests")
	fixtureDir, err := filepath.Abs("testdata/browser-fixture")
	require.NoError(t, err)
	return NewRunner(Config{
		AllowedPaths:        []string{t.TempDir(), fixtureDir},
		OutputRoot:          t.TempDir(),
		OpenSandboxDomain:   domain,
		OpenSandboxProtocol: envOr("OPEN_SANDBOX_PROTOCOL", "http"),
		OpenSandboxAPIKey:   apiKey,
	})
}

// TestRunner_Integration_BrowserImageRendersReactWidget proves that the
// browser image ships Chromium, Playwright, and Node, and that headless
// rendering of a React UMD widget works at egress=none against a host
// directory mounted via Directories. The fixture writes /out/render-ok
// (containing "ok") and /out/screenshot.png when rendering succeeds.
// Lazily builds the demesne-browser image on first run (which pulls the
// ~1.6 GB Playwright base and layers the playwright npm package);
// subsequent runs reuse the cached layer.
func TestRunner_Integration_BrowserImageRendersReactWidget(t *testing.T) {
	runner := browserIntegrationRunner(t)

	fixtureDir, err := filepath.Abs("testdata/browser-fixture")
	require.NoError(t, err)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Image:       "browser",
		Egress:      EgressNone,
		Directories: []string{fixtureDir},
		Command:     "node /in/browser-fixture/render.cjs",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)

	renderOK, err := os.ReadFile(filepath.Join(res.OutputPath, "render-ok")) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err)
	assert.Contains(t, string(renderOK), "ok")

	assert.FileExists(t, filepath.Join(res.OutputPath, "screenshot.png"))

	info, err := os.Stat(filepath.Join(res.OutputPath, "screenshot.png")) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))
}

// TestRunner_Integration_ChildBrowserRender proves the browser image is
// usable from a NESTED sandbox: a parent claude-code agent (with the
// fixture mounted at /in/browser-fixture) spawns a child sandbox_script on
// image=browser that renders the React widget. Every sandbox is created
// host-side — even when requested through the in-sandbox tunnel — so the
// host builds and serves the browser image for the nested caller. This is
// the path that enables in-sandbox end-to-end React pipelines.
func TestRunner_Integration_ChildBrowserRender(t *testing.T) {
	oauthToken := os.Getenv("DEMESNE_CLAUDE_CODE_OAUTH_TOKEN")
	require.NotEmpty(t, oauthToken,
		"DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for child-sandbox integration tests")

	domain := os.Getenv("OPEN_SANDBOX_DOMAIN")
	apiKey := os.Getenv("OPEN_SANDBOX_API_KEY")
	require.NotEmpty(t, domain, "OPEN_SANDBOX_DOMAIN is required for integration tests")
	require.NotEmpty(t, apiKey, "OPEN_SANDBOX_API_KEY is required for integration tests")

	fixtureDir, err := filepath.Abs("testdata/browser-fixture")
	require.NoError(t, err)

	emptyConfig := filepath.Join(t.TempDir(), "claude.json")
	require.NoError(t, os.WriteFile(emptyConfig, []byte(`{"mcpServers":{}}`), 0o600))

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	runner := NewRunner(Config{
		ClaudeCodeEnabled:   true,
		AllowedPaths:         []string{t.TempDir(), fixtureDir},
		OutputRoot:           t.TempDir(),
		OpenSandboxDomain:    domain,
		OpenSandboxProtocol:  envOr("OPEN_SANDBOX_PROTOCOL", "http"),
		OpenSandboxAPIKey:    apiKey,
		ClaudeCodeOAuthToken: oauthToken,
	})
	name, tools, handler := runner.ChildMCPServer()
	agg, err := mcpproxy.NewAggregator(mcpproxy.Config{
		ClaudeMCPConfigPath: emptyConfig,
		SocketPath:          filepath.Join(t.TempDir(), "aggregator.sock"),
		ExtraServers:        []mcpproxy.ExtraServer{{Name: name, Tools: tools, Handler: handler}},
	})
	require.NoError(t, err)
	require.NoError(t, agg.Start(ctx))
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = agg.Shutdown(shutCtx)
	})
	runner.SetMCPWiring(agg.Servers(), agg.SocketPath(), agg.Catalogue())

	res, err := runner.Agent(ctx, AgentRequest{
		Model:       "sonnet",
		Egress:      EgressNone,
		Directories: []string{fixtureDir},
		Prompt: "Use the demesne MCP server's `sandbox_script` tool to spawn exactly one child " +
			"named \"render\" with image \"browser\" and egress \"none\", running the command: " +
			"node /in/browser-fixture/render.cjs . " +
			"Then reply with exactly DONE and nothing else.",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)

	// The nested browser child's render output is under the parent's /out.
	childOut := filepath.Join(res.OutputPath, "child", "render")
	renderOK, err := os.ReadFile(filepath.Join(childOut, "render-ok")) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err, "nested browser child should have written render-ok")
	assert.Contains(t, string(renderOK), "ok")

	info, err := os.Stat(filepath.Join(childOut, "screenshot.png")) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))
}

// TestRunner_Integration_MediaImageConvertsFrame proves the media image
// ships ffmpeg + ImageMagick by generating a 1-frame test source, decoding
// it to PNG, and inspecting it with `identify`, all at egress=none with
// no input mounts. Lazily builds the demesne-media image on first run
// (which apt-installs the ffmpeg/ImageMagick/libvips/audio toolbox);
// subsequent runs reuse the cached layer.
func TestRunner_Integration_MediaImageConvertsFrame(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Image:   "media",
		Egress:  EgressNone,
		Command: "ffmpeg -f lavfi -i testsrc=duration=1:size=320x240:rate=1 -frames:v 1 /out/frame.png && identify /out/frame.png && ffmpeg -version",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)

	info, err := os.Stat(filepath.Join(res.OutputPath, "frame.png")) //nolint:gosec // path under t.TempDir()
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))
}

// TestRunner_Integration_TwineImageHasTweego proves the twine image ships
// the Tweego compiler, the Playwright/Node base, and the overlaid current
// story format (Harlowe 3.3.9, not Tweego's stale bundled 3.1.0), all at
// egress=none with no input mounts. Lazily builds the demesne-twine image on
// first run (which pulls the Playwright base and downloads the Tweego release
// + the current format.js); subsequent runs reuse the cached layer. `tweego
// --version` prints its banner but exits non-zero, so the command pipes it
// through grep (which exits 0 on a match) before checking Node and the format.
func TestRunner_Integration_TwineImageHasTweego(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Image:   "twine",
		Egress:  EgressNone,
		Command: `tweego --version 2>&1 | grep -F Tweego && node -v && grep -Fq 3.3.9 "$TWEEGO_PATH/harlowe-3/format.js" && echo HARLOWE_OK`,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)
	assert.Contains(t, res.Stdout, "v", "node -v should print a version")
	assert.Contains(t, res.Stdout, "HARLOWE_OK", "twine image should carry the overlaid Harlowe 3.3.9 format")
}

// TestRunner_Integration_WebgamedevImageHasTemplate proves the webgamedev
// image ships the Playwright/Node base and the warm Phaser + Vite +
// TypeScript template with its node_modules already installed, all at
// egress=none with no input mounts. Lazily builds the demesne-webgamedev
// image on first run (which pulls the Playwright base and runs the
// template's npm install + build); subsequent runs reuse the cached layer.
func TestRunner_Integration_WebgamedevImageHasTemplate(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Image:   "webgamedev",
		Egress:  EgressNone,
		Command: "node -v && test -d /opt/game-template/node_modules && echo template-ok",
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)
	assert.Contains(t, res.Stdout, "template-ok")
}

// TestRunner_Integration_WineVC9ImageBuildsWindowsBinary proves the wine-vc9 image
// can compile, link and run a 32-bit Windows program against the VC9 and SDK
// 7.0 headers and libs, all at egress=none with no input mounts. Lazily
// builds the demesne-wine-vc9 image on first run (which downloads about 2 GB);
// subsequent runs reuse the cached layer.
func TestRunner_Integration_WineVC9ImageBuildsWindowsBinary(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Image:  "wine-vc9",
		Egress: EgressNone,
		Command: `cat > main.cpp <<'SRC'
#include <windows.h>
#include <cstdio>
int main() { printf("pointer=%d tick=%d\n", (int)sizeof(void*), GetTickCount() != 0); return 0; }
SRC
vc='C:\Program Files (x86)\Microsoft Visual Studio 9.0\VC'
sdk='C:\Program Files\Microsoft SDKs\Windows\v7.0'
wine clang-cl.exe -m32 -fms-compatibility-version=15 /Zc:sizedDealloc- /nologo /EHsc /MT /imsvc"$sdk\Include" /imsvc"$vc\include" main.cpp /Femain.exe -fuse-ld=lld \
  /link /LIBPATH:"$sdk\Lib" /LIBPATH:"$vc\lib" && wine main.exe`,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)
	assert.Contains(t, res.Stdout, "pointer=4 tick=1")
}

// TestRunner_Integration_WineImageBuildsWithCMake proves the wine image can
// configure, build and run 64- and 32-bit Windows programs with CMake and
// MinGW-w64 at egress=none. Lazily builds the demesne-wine image on first run.
func TestRunner_Integration_WineImageBuildsWithCMake(t *testing.T) {
	runner := integrationRunner(t)

	res, err := runner.RunScript(context.Background(), ScriptRequest{
		Image:  "wine",
		Egress: EgressNone,
		Command: `set -e
cat > main.cpp <<'SRC'
#include <windows.h>
#include <cstdio>
#include <optional>
int main() { std::optional<int> bits = 8 * sizeof(void*); printf("bits=%d tick=%d\n", *bits, GetTickCount() != 0); }
SRC
cat > CMakeLists.txt <<'CMAKE'
cmake_minimum_required(VERSION 3.20)
project(demo CXX)
set(CMAKE_CXX_STANDARD 17)
add_executable(demo main.cpp)
target_link_options(demo PRIVATE -static)
CMAKE
for arch in x86_64 i686; do
  cmake -G Ninja -B "$arch" -DCMAKE_SYSTEM_NAME=Windows -DCMAKE_CXX_COMPILER="$arch-w64-mingw32-g++" >/dev/null
  cmake --build "$arch" >/dev/null
  wine "$arch/demo.exe"
done`,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode, "stdout=%q stderr=%q", res.Stdout, res.Stderr)
	assert.Contains(t, res.Stdout, "bits=64 tick=1")
	assert.Contains(t, res.Stdout, "bits=32 tick=1")
}
