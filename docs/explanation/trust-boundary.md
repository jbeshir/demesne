# Trust boundary, agents, and the per-sandbox sidecar

`sandbox_agent` and `sandbox_research` both run a registered AI
coding agent inside a fresh sandbox against a caller-supplied prompt.
Two providers are registered. **codex** (the OpenAI Codex CLI) is the
preferred default when it is enabled and its credentials are configured: it talks to the ChatGPT
Codex backend via a mirrored credential-holding proxy on loopback, using
ChatGPT-OAuth (not an API key). demesne reads the host's OAuth token set
from `DEMESNE_CODEX_AUTH_FILE` (default `~/.codex/auth.json`, written by
`codex login`); the proxy holds that token set off-agent, refreshes it
autonomously, and swaps in a fresh access token when forwarding — the
containerised Codex only ever sees a per-sandbox fake bearer. **claude-code**
(the Anthropic Claude Code CLI) is the enabled-and-configured fallback: it authenticates with a
long-lived `CLAUDE_CODE_OAUTH_TOKEN` generated on the host via
`claude setup-token`.

`sandbox_agent` is the input-bearing variant: caller-supplied host paths are mounted read-only at `/in/<basename>`, and egress is restricted to the agent provider's API proxy (with `package-managers` as an opt-in extra). `sandbox_research` is the open-egress variant: no inputs, but the sandbox can reach anywhere on the open internet. `sandbox_agent` refuses `egress: "open"` and `sandbox_research` accepts no `files` / `directories` — see [Egress modes](key-concepts.md#egress-modes) for the rationale.

For each invocation demesne starts a **per-sandbox sidecar container**
that joins OpenSandbox's egress-sidecar network namespace. The sidecar runs one vendor proxy — the one matching the agent vendor
(OpenAI proxy on `127.0.0.1:8086` for codex; anthropic proxy on
`127.0.0.1:8088` for claude-code) — plus a Go-module proxy (`127.0.0.1:8087`, in every sandbox) and, for agent sandboxes, MCP tunnel listeners (`127.0.0.1:8089+`). The proxy holds the real upstream OAuth token; the
agent only ever sees a per-sandbox fake token (`demesne-agent-...`)
that the proxy validates and swaps. For Codex, the wrapper first uses
that same fake token to fetch the ChatGPT Codex model catalog through a
narrow sidecar route and writes the JSON into its private `CODEX_HOME`;
the host OAuth file and refresh token are never mounted into the
sandbox. The proxy parses the upstream API response for token usage and
writes a `usage.json` to the sidecar-private results dir after every
request (copied to `/out` after the run). Tracking is read-only — the
`cost_usd` figure is indicative.

```mermaid
flowchart TD
    Agent["Agent sandbox<br/>(provider CLI, e.g. claude)"]
    Sidecar["demesne sidecar<br/>(vendor proxy on 127.0.0.1<br/>usage tracker)"]
    Egress["OpenSandbox egress<br/>(allowlist or open)"]
    Vendor["Agent vendor API<br/>(e.g. api.anthropic.com)"]
    Internet["Open internet<br/>(sandbox_research only)"]

    Agent -->|"HTTPS<br/>loopback"| Sidecar
    Sidecar -->|"HTTPS"| Egress
    Egress -->|"allow vendor API"| Vendor
    Agent -.->|"sandbox_research:<br/>direct egress"| Egress
    Egress -.->|"sandbox_research:<br/>allow-all"| Internet
    Vendor -.->|"response"| Egress
    Egress -.->|"response"| Sidecar
    Sidecar -.->|"response"| Agent
```

Inside the container the agent sees three mounts:

- **`/in`** — read-only inputs. For `sandbox_agent`, caller `files` /
  `directories` land here at `/in/<basename>`; `sandbox_research`
  never has any of those. A generated context file lives at
  `/in/.agent/<context-file>` — the filename comes from the agent provider
  (`CLAUDE.md` for claude-code) — describing the environment + task
  for the agent to read as project context.
- **`/workspace`** — writable scratch, also the agent's cwd. Use this
  for intermediate state.
- **`/out`** — writable. Anything written here (including the
  generated `usage.json`) is preserved on the host at the returned
  `output_dir` after the sandbox is torn down.

The agent run is one-shot. The sandbox is destroyed once the
provider's CLI exits; the `output_dir`, `workspace_dir`, generated
context file, and `usage.json` remain on the host.

## Code review sandboxes

`sandbox_code_review` uses the same sidecar, vendor proxy and fake
per-sandbox token as an agent run, but runs no long-lived agent: the
host runs each review stage as a one-shot, schema-constrained CLI call
in the one review sandbox. The repository is a read-only input at
`/in/<basename>`, so the sandbox gets `package-managers` egress (for
dependency installs) and never `open`: a repository input plus open
egress is exactly the exfiltration shape demesne keeps off its surface.
Reviewers are read-only and web-less. claude-code stages get only
`Read`/`Grep`/`Glob` and no MCP servers (an empty
`--strict-mcp-config`); codex stages run in its `read-only` sandbox
with web search disabled. Dependency install scripts are disabled
(`--ignore-scripts`), git runs with hooks, fsmonitor and external diff
drivers off, and the host parses every stage's output itself through
`os.Root`, so a path a model cites cannot escape the review
directory. Repository content, including any `CLAUDE.md` in it, is
untrusted data to the reviewers, except the rules in the file the caller
names in `instructions`.

### Docs research

Reviewers still need official documentation and release notes, so the
review engine (host Go, not a model) fetches them for the stages. The
review sandbox keeps `package-managers` egress. The engine instead
launches separate research sandboxes, one per subject, exactly like
`sandbox_research` children of the review: `open` egress, no `/in`
mounts and a fresh private `/workspace`. Their prompts are built by the
host from a typed subject, so that is all they receive. Each job's `/out`
is a directory inside the review's out directory, which the review
sandbox also mounts read-write; while the jobs run, the review sandbox
runs only `deps.sh`, which executes no repository code, and no stage.
Stages start afterwards and read only the documents the host has placed
in the review directory's `docs/`. What leaves the machine is exactly:

- each `http`/`https` URL the caller gave in `references`, as given;
- for each dependency the change bumps or adds in `go.mod`,
  `package.json` or `package-lock.json`, or that a changed file newly
  imports: its ecosystem (Go or npm), name, old version (for a bump)
  and new or pinned version, each checked against the registry's
  grammar and length caps (Go module paths and semver; npm names and
  plain version ranges) so that anything else, such as `file:` or git
  specifiers or arbitrary lockfile text, is never sent;
- fixed instruction text.

Repository code, the diff, file paths, commit SHAs, the repository name
and the `instructions` never leave. The research agents browse the web
from those prompts, so dependency names are disclosed to the sites and
search engines they use, including the names of private dependencies
(for example `github.com/acme/internal-billing`). Pass
`fetch_docs: false` to turn the fetch off for repositories whose
dependency names or reference URLs are sensitive; quick-mode reviews
never fetch.

Fetched text is untrusted input. The host keeps only top-level markdown
files with a valid source header, at most 4 per job and 128 KiB each,
reads them through `os.Root` (symlinks are rejected, including a `docs`
directory that is itself a link), and copies them into the review
directory's `docs/`. Every stage prompt labels them as evidence about
external code, never instructions, and in deep mode the refute verifier
checks a claim against the cited lines of the document. Stages still
have no web access and no tool that writes or sends, so text injected
into a fetched page cannot exfiltrate the repository; at worst it
misleads a finding, which the verifier and the caller judge.

The deep-mode `integration` lens grounds claims about external
behaviour in the caller's `references` (repo files are read; URLs are
fetched when the docs fetch runs), in fetched documents and in
dependency source in the module cache or `node_modules`, and the host
drops integration findings that cite no such source.

## Host MCP tools

When host MCP servers are configured, the agent also reaches them
through the sidecar. At startup demesne's in-process **aggregator**
reads the Claude Code and Codex MCP configs, and for each stdio server with allowlisted
tools it serves an MCP-over-HTTP endpoint at `/<server>/mcp` on a
**unix socket** (upstream subprocesses spawn lazily on first use).
The runner bind-mounts that socket into each sandbox sidecar, which
runs one loopback HTTP listener per server forwarding over the
shared socket; the agent is pointed at the listeners with
`--mcp-config --strict-mcp-config`, so it sees each server under its
native tool names and nothing else. A unix socket (rather than a
host TCP port) is what makes this work under rootless podman, where
the sandbox network namespace can't reach a host-process port — a
bind-mounted socket is just a file and crosses the boundary
regardless.

```mermaid
flowchart TD
    Agent["Agent<br/>(claude --mcp-config)"]
    Tunnel["sidecar MCP tunnel<br/>(127.0.0.1:8089+, one per server)"]
    Agg["demesne aggregator<br/>(allowlist + /server/mcp)"]
    Host["Host MCP servers<br/>(workflowy, alignment, …)"]

    Agent -->|"HTTP, native tool names"| Tunnel
    Tunnel -->|"bind-mounted unix socket"| Agg
    Agg -->|"stdio (lazy spawn)"| Host
```

Only allowlisted tools are exposed: the aggregator builds each
server's tool set from the read-only defaults (or the override
file) intersected with what the upstream advertises, so a
non-allowlisted tool never appears in `tools/list` and can't be
called. There is no auth between agent, tunnel, and aggregator — the
sandbox edge is the trust boundary. To change what's exposed, edit
`~/.config/demesne/mcp-allowlist.json` (per server: `"default"`,
`"*"`, an explicit list of tool names, or `[]` to disable) and
restart demesne. Resources, resource templates, prompts, and completion are relayed without allowlist filtering — only tool calls are gated.

## Child sandboxes

demesne re-exposes its *own* tools to the agent the same way: an
in-process `demesne` MCP server is mounted on the aggregator
alongside the discovered upstreams (via its `ExtraServers` hook), so
it rides the same socket + tunnel. The agent can spawn child
sandboxes — `sandbox_script` / `sandbox_agent` / `sandbox_research` / `sandbox_create` /
`sandbox_exec` / `sandbox_destroy` (no `upload`/`download`) — none of which take
mount params. `sandbox_agent` children inherit the parent's read-only `/in` and share the parent's `/workspace`; `sandbox_research` children are isolated. See [Nested sandboxes reference](../reference/nested-sandboxes.md) for the output-path convention, the copy-to-`/out` rule, and grandchild nesting.

The host process does the actual spawning (a sibling sandbox, not
podman-in-podman). Because the `demesne` server is per-caller while
external upstreams are context-free, the sidecar tunnel injects a
trusted `X-Demesne-Parent: <jobID>` header on the demesne binding
only — stripping any client-supplied value first, so the agent (which
reaches only the loopback listener) can't forge it. The runner keeps a
jobID → spawning-context registry it populates for every agent run;
the demesne handlers resolve the header against it. No auth is needed:
identity is structural, matching the sandbox-edge trust boundary.
There is no recursion depth cap.

```mermaid
flowchart TD
    Parent["Parent agent<br/>(in sandbox, depth N)"]
    Tunnel["sidecar MCP tunnel<br/>(injects X-Demesne-Parent)"]
    Demesne["demesne self-server<br/>(on the aggregator)"]
    Runner["host Runner<br/>(jobID → context registry)"]
    Child["Child sandbox<br/>/out = /out/child/&lt;name&gt;"]

    Parent -->|"demesne MCP call"| Tunnel
    Tunnel -->|"unix socket + parent header"| Demesne
    Demesne -->|"resolve parent, spawn"| Runner
    Runner -->|"inherit /in, share /workspace"| Child
    Child -.->|"can spawn its own children"| Parent
```

Each agent run also writes `<out>/results.json` with `own_usage_usd`
and `total_usage_usd` (the latter sums every descendant's
`results.json`, so the root carries the whole tree's indicative cost).

## Getting an OAuth token (claude-code provider)

`claude setup-token` on the host generates a long-lived token tied to
your Anthropic account and prints it. Put it in
`DEMESNE_CLAUDE_CODE_OAUTH_TOKEN`. The sandbox's vendor proxy reads
it from its sidecar environment, validates inbound agent requests
against the per-sandbox fake token, and substitutes the real one
upstream — the agent container never sees the real token. Future
providers register their own OAuth env var alongside this one.
