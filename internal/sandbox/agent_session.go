package sandbox

import (
	"context"
	"fmt"
	"log"

	opensandbox "github.com/alibaba/OpenSandbox/sdks/sandbox/go"

	"github.com/jbeshir/demesne/internal/agents"
	"github.com/jbeshir/demesne/internal/proxies"
	"github.com/jbeshir/demesne/internal/sidecar"
)

// launchedSandbox is an agent sandbox whose sidecar proxy is running.
// env is the agent's environment (agents.Agent.EnvVars with the sandbox's
// fake token), which agent commands carry so their model calls go through
// the vendor proxy and count towards the run's usage.
type launchedSandbox struct {
	sb  *opensandbox.Sandbox
	env map[string]string
}

// run runs command with the agent's environment; see runWith.
func (s launchedSandbox) run(ctx context.Context, command string) (*int, error) {
	return s.runWith(ctx, command, true)
}

// runWith runs command with /bin/sh -c from /workspace, carrying the
// agent's environment only when agentEnv is set, and returns its exit
// code, which is nil when the sandbox reported none. Safe for concurrent
// use.
func (s launchedSandbox) runWith(ctx context.Context, command string, agentEnv bool) (*int, error) {
	exec, err := s.sb.RunCommandWithOpts(ctx, opensandbox.RunCommandRequest{
		Command: command,
		Cwd:     mountWorkspace,
		Envs:    s.envFor(agentEnv),
		// Timeout is in milliseconds per SDK api/execd/gen.go; sibling
		// SandboxCreateOptions.TimeoutSeconds is seconds (units differ).
		Timeout: commandTimeout.Milliseconds(),
	}, nil)
	if err != nil {
		return nil, err
	}
	return exec.ExitCode, nil
}

// envFor is a command's environment: the agent's, or nothing beyond the
// sandbox's own.
func (s launchedSandbox) envFor(agentEnv bool) map[string]string {
	if !agentEnv {
		return nil
	}
	return s.env
}

// launchAgentSandbox writes the agent CLI config, creates the sandbox from
// the layout's mounts, records the child sibling and starts the sidecar
// with the vendor proxy (holding the real credential) and wiring's MCP
// tunnel. The returned release tears both down; the caller must call it
// once the sandbox is no longer needed.
func (r *Runner) launchAgentSandbox(
	ctx context.Context, spec internalAgentSpec, prep agentPrep, layout sandboxLayout, wiring mcpWiring,
) (launchedSandbox, func(), error) {
	sidecarImage, err := sidecar.EnsureImage(ctx)
	if err != nil {
		return launchedSandbox{}, nil, fmt.Errorf("build sidecar image: %w", err)
	}
	// Per-sandbox fake credential. The agent never sees the real
	// upstream OAuth token; the vendor proxy validates this value on
	// every inbound request and substitutes the real token before
	// forwarding.
	agentToken, err := generateAgentToken()
	if err != nil {
		return launchedSandbox{}, nil, fmt.Errorf("generate agent token: %w", err)
	}
	policy, err := BuildNetworkPolicy(spec.egress, proxies.EgressHostStrings())
	if err != nil {
		return launchedSandbox{}, nil, err
	}
	agentConfig := agents.AgentConfig{MCPServers: wiring.agentServers}
	if err := prep.agent.WriteAgentConfig(layout.configDir, agentConfig); err != nil {
		return launchedSandbox{}, nil, fmt.Errorf("write agent config: %w", err)
	}
	sb, err := r.launchSandbox(ctx, prep.tag, agentSandboxMounts(layout), policy,
		oneShotSandboxTTLSeconds, layout.jobID, spec.tool)
	if err != nil {
		return launchedSandbox{}, nil, err
	}
	recordChildSibling(spec, layout)

	release := func() {
		// sidecar.Remove is idempotent by deterministic name and retries
		// on transient docker errors. It MUST run before killSandbox: our
		// sidecar shares the egress container's network/PID namespace, so
		// podman refuses to remove the egress while ours still exists,
		// leaking both containers. See internal/sidecar/runtime.go.
		if err := sidecar.Remove(context.WithoutCancel(ctx), sb.ID()); err != nil {
			log.Printf("%s: sidecar cleanup failed: %v", spec.tool, err)
		}
		killSandbox(ctx, sb)
	}
	if _, err := sidecar.Start(ctx, sb.ID(), sidecarImage, r.sidecarConfig(prep, agentToken, layout, wiring)); err != nil {
		release()
		return launchedSandbox{}, nil, fmt.Errorf("start sidecar: %w", err)
	}
	return launchedSandbox{sb: sb, env: prep.agent.EnvVars(agentToken, prep.model)}, release, nil
}

// sidecarConfig is the agent's vendor proxy config plus wiring's MCP
// tunnel, when there is one.
func (r *Runner) sidecarConfig(
	prep agentPrep, agentToken string, layout sandboxLayout, wiring mcpWiring,
) sidecar.ProxyConfig {
	cfg := r.buildProxyConfig(prep.agent, agentToken, layout.resultsHost, prep.codexTokens)
	if len(wiring.sidecarUpstreams) > 0 {
		cfg.MCP = &sidecar.MCPTunnelConfig{
			Upstreams:  wiring.sidecarUpstreams,
			SocketHost: r.cfg.MCPSocketPath,
		}
	}
	return cfg
}

// agentSandboxMounts is every mount of an agent sandbox: the /in inputs,
// the /in/previous-jobs sibling outputs, then the agent's own volumes.
func agentSandboxMounts(layout sandboxLayout) []opensandbox.Volume {
	prevVols := previousJobVolumes(layout.previousJobs)
	agentVols := agentVolumes(layout)
	mounts := make([]opensandbox.Volume, 0, len(layout.inputVolumes)+len(prevVols)+len(agentVols))
	mounts = append(mounts, layout.inputVolumes...)
	mounts = append(mounts, prevVols...)
	return append(mounts, agentVols...)
}

// recordChildSibling records a child run as a sibling of its parent's
// later children. It is called only after a successful sandbox create, so
// a failed spawn never poisons later siblings' /in/previous-jobs mounts.
func recordChildSibling(spec internalAgentSpec, layout sandboxLayout) {
	if spec.child != nil {
		spec.child.parent.recordSibling(spec.child.name, layout.outHost)
	}
}

// runUsage is a finished run's accounting.
type runUsage struct {
	// CostUSD is the run's own indicative spend through its vendor proxy.
	CostUSD float64
	// TotalUsageUSD adds the spend of every descendant run.
	TotalUsageUSD  float64
	PerModelTokens map[string]TokenTotals
	UsageSummary   string
}

// collectRunUsage reads the proxy's usage snapshot, copies usage.json and
// usage.jsonl into /out, writes results.json and summarises the per-model
// token use. Any attribution.jsonl must already be in /out, since the
// summary reads it.
func collectRunUsage(layout sandboxLayout, tool string, exitCode int) runUsage {
	usage := readUsageSnapshot(layout.resultsHost)
	copyUsageToOut(layout.resultsHost, layout.outHost)
	total, perModel := writeResults(layout, tool, exitCode, usage.CostUSD)
	return runUsage{
		CostUSD:        usage.CostUSD,
		TotalUsageUSD:  total,
		PerModelTokens: perModel,
		UsageSummary:   buildUsageSummary(perModel, layout.outHost),
	}
}
