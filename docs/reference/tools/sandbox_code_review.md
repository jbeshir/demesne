| ``head shares no history with the default branch; pass `base` `` | `base` was omitted and `head` has no merge-base with the default branch (unrelated histories). |
# `sandbox_code_review`

Review a git change (`base..head`) in a host repository and return ranked, structured findings.

The repository is mounted read-only at `/in/<basename>` of one fresh sandbox. The sandbox image is the selected agent's own image plus git and the Go toolchain (`demesne-review:<hash>`, built locally on first use). Every review stage is a one-shot, headless agent CLI call that answers in a JSON schema. Stages run concurrently (at most six at a time) in that one sandbox, through the same vendor proxy and fake per-sandbox credential as [`sandbox_agent`](sandbox_agent.md), so `cost_usd` and `usage.json` cover the whole review. The stages are orchestrated in Go; no agent drives the review.

Pipeline: **prepare → finders (parallel) → rank → write outputs**; deep mode adds **router → lenses**, then a **citation screen → cluster → verify** before ranking (see [Deep mode](#deep-mode)).

- **Prepare** (a small shell script in the sandbox) writes `pr.diff` and checks out the head and base trees byte for byte with hardened git (`safe.directory`, no fsmonitor, hooks or external diff drivers). The trees are checked out through a temporary index rather than `git archive`, so in-tree `.gitattributes` (`export-ignore`, `export-subst`, eol, text, ident and filter attributes) cannot hide or rewrite files. Prepare runs without the agent's credentials (no sandbox token, so it cannot spend through the vendor proxy) and executes no code from the repository. It then resolves pinned dependencies so finders can read dependency source at the exact versions: `go mod download` (with `GOWORK=off`) into a review-local module cache, and, when a `package-lock.json` exists, `npm ci --ignore-scripts --no-audit --no-fund`. npm runs in a directory holding only `package.json` and `package-lock.json`, so it reads no repository `.npmrc`; git dependencies are refused (`--git=/bin/false`, because npm runs a git dependency's `prepare` script even with `--ignore-scripts`) and local packages are linked, not packed. A failed dependency step is recorded in `prepare.json` and the review continues. Prepare also lists the external symbols the change touches: Go imports from outside the module (resolved to their module-cache directories), Node packages imported by changed files, changed `go.mod` / `package.json` dependency entries and `package-lock.json` package versions, and the changed lockfiles (`package-lock.json`, `yarn.lock`, `pnpm-lock.yaml`, `go.sum`).
- **pnpm and yarn are not resolved.** Their repository config can execute repository JavaScript before any install (`.pnpmfile.cjs`; yarn classic `.yarnrc` `yarn-path`; yarn berry `.yarnrc.yml` `yarnPath` and `plugins`), and `--ignore-scripts` does not prevent it. A repository with a `pnpm-lock.yaml` or `yarn.lock` gets `{"status": "skipped", "reason": "runs_repository_code"}` for that ecosystem in `prepare.json`, and finders have no `node_modules` source for it.
- **Finders** read the change with read-only tools only. claude-code stages get `Read`, `Grep` and `Glob`, with no MCP servers; codex stages run in its `read-only` sandbox with web search disabled. They are told to read a dependency's source before claiming misuse, and to cite either a reference URL or `module@version/path:line` for any claim about external behaviour.
- **References**: the optional `references` are listed for every finder in every mode. Repo-relative files are read from the head tree (missing ones are recorded in `prepare.json` and the review continues); URLs cannot be fetched, because stages have no web access, so finders treat them as identifiers of documents the change must agree with and cite them.
- **Rank** drops invalid candidates and ones about lines the change did not introduce, merges duplicates across finders and ranks defects first, then by severity and confidence. At most 10 defects are kept. The excess is listed in `review.json` as dropped (`over_budget`).

## Parameters

| Name | Type | Required | Default | Description |
|------|------|----------|---------|-------------|
| `repo` | string | yes | — | Host directory of the git repository to review. Must be absolute and inside one of the configured mount roots (`DEMESNE_ALLOWED_PATHS`); mounted read-only. |
| `base` | string | no | merge-base | Base revision. An explicit base is used as given. When omitted, it is the merge-base of `head` with the default branch: `origin/HEAD`'s target, else `main`, else `master`. If none resolves, the call fails and asks for `base`. |
| `head` | string | no | `HEAD` | Head revision. |
| `mode` | string | no | `standard` | `quick`, `standard` or `deep`; see [Modes](#modes). |
| `model` | string | no | credential-aware | Selects the provider (as for `sandbox_agent`) and overrides the generalist finder's model. Every stage of a review runs on the same provider. When omitted, the default provider is used with the mode's tier. |
| `instructions` | string | no | — | Repo-relative path to review rules, e.g. `CLAUDE.md`. When the file exists at `head`, every finder treats its rules as the project's documented standards; when it is missing the review continues and records it. |
| `design` | boolean | no | `true` | Run the advisory design finder (standard and deep modes; ignored in quick). |
| `references` | array of strings | no | — | Documents the change must agree with (API docs, specs): `http`/`https` URLs or repo-relative file paths. Files are read at `head`; URLs are identifiers only (no web access). |
| `background` | boolean | no | `false` | When `true`, returns immediately with `{job_id, status: "running"}`; poll with `sandbox_status` / `sandbox_wait`, cancel with `sandbox_cancel`. |

Revisions starting with `-`, or containing whitespace or control characters, are rejected before anything runs. So is an `instructions` path that is absolute, unclean or leaves the repository, and a `references` entry that is neither an `http`/`https` URL with a host nor such a clean repo-relative path.

## Modes

Each provider has a cheap and a strong tier: claude-code `sonnet` / `opus`, codex `gpt-6-luna` / `gpt-6.1-sol`.

| Mode | Stages |
|------|--------|
| `quick` | One generalist finder on the cheap tier. |
| `standard` (default) | The generalist finder on the strong tier, plus the design finder on the strong tier when `design` is true. Design findings are `kind: "advisory"` (maintainability: duplication, misplaced logic, broken conventions; at most five). |
| `deep` | The standard finders (generalist on the strong tier, design when `design` is true) and a router on the cheap tier, all at once. As soon as the router answers, the lenses it selects run on the cheap tier: `logic`, `error-handling`, `concurrency`, `security`, `contract`, `resources`, `integration`. If the router fails, all seven run. Then a cheap-tier cluster stage and one strong-tier refute verifier per cluster (at most 20); see [Deep mode](#deep-mode). |

`model` replaces the generalist's tier in every mode; no other stage is affected.

## Deep mode

1. **Lenses.** Each lens is a narrow finder for one defect class, reporting at most four candidates with `category` set to its id. The `integration` lens checks the change against external code and documents: calls into libraries, frameworks and services, `go.mod` / `package.json` / lockfile changes, and the `references`. With no web access it grounds every claim in dependency source at the pinned version (`gomodcache/`, `head/node_modules/`) or a reference, and must cite `module@version/path:line`, a reference file `path:line` or a reference URL. The router selects it when the change touches external dependencies or APIs, changes a manifest or lockfile, or references were given.
2. **Citation screen** (deterministic, on the host). Every `path:line`, `base/path:line` and `module@version/path:line` in a candidate's `evidence` is resolved against the head and base trees, the module cache and `node_modules`, line range included and without leaving the review directory. A candidate whose cited locations all fail to resolve is dropped (`unresolved_citation`). A candidate from the `integration` lens (whatever `category` it reports) that cites no resolvable dependency location, reference file or reference URL is dropped (`ungrounded_external_claim`). Only URLs given in `references` count: stages have no web access, so any other URL comes from model memory. Module-cache citations may use the escaped form (`github.com/!burnt!sushi/toml@v1.3.2/...`, optionally prefixed `gomodcache/`).
3. **Cluster.** With two or more candidates, a cluster stage groups those describing one underlying issue. Its answer is repaired deterministically: unknown and repeated ids are dropped, clusters left empty are removed, unclustered candidates become singletons, each cluster's `kind` is recomputed from its members, and an unusable location falls back to a member's. If the stage fails, every candidate is a singleton.
4. **Verify.** One refute verifier per cluster, for at most the 20 highest-ranked clusters (twice the defect budget: defects first, then severity and confidence; the rest are dropped as `over_budget`), tries to disprove it from the code (`refuted_by_code`, `not_introduced`, `intended`, `factually_wrong`, `speculative`, `not_actionable`). For a claim about external behaviour it reads the cited dependency source or reference file and drops the claim when the source does not support it, or when there is no citation at all (`ungrounded_external_claim`). A refuted cluster is dropped and listed in `review.json` with the verifier's reason and evidence. A kept cluster becomes one finding with the verifier's severity and confidence and a `verdict` object. If a verifier stage fails, the cluster is kept with `verdict: {"verdict": "unverified", "reason": "verifier_failed", ...}`.

Only finder stages (generalist, design, lenses) count towards `exit_code`; a failed router, cluster or verifier stage is listed in `failed_stages` and handled as above. Stage input files (`inputs/cluster.json`, `inputs/verify-<cid>.json`) are written into the review directory, and their content is part of each stage's checkpoint digest, so a rerun reuses a verifier only for an identical cluster.

## Outputs

Everything is written to `output_dir` (the job's `/out`):

| File | Contents |
|------|----------|
| `findings.json` | The findings, as a JSON array (see below). |
| `review.json` | Run metadata: `mode`, `provider`, `base_ref`, `base_sha`, `head_sha`, `stages` (`{id, model}`), `cached_stages`, `failed_stages` (`{id, error}`), `dropped` (`{title, path, line_start, reason, detail?, finders}`; reasons `invalid`, `not_introduced`, `over_budget`, and in deep mode `unresolved_citation`, `ungrounded_external_claim` and the verifier's drop reasons), `dependencies`, `instructions` and `references`. |
| `REVIEW.md` | Human-readable report: defects, then advisory findings, dropped candidates and failed stages. |
| `prepare.json` | What prepare resolved: commits, changed files, dependency status per ecosystem (`{ecosystem, status, reason?, log?}`: `status` is `ok`, `failed` or `skipped`; a skip has `reason` `tool_missing` or `runs_repository_code`), the instructions file, the references (`{files, missing_files, urls}`) and the external symbols. |
| `progress.log` | One timestamped line per stage event; this is the `sandbox_status` stdout tail for a background review. |
| `stages/<id>/` | Each stage's `transcript.jsonl`, `stderr.log` and parsed `output.json`. |
| `prepare.log`, `prepare.stderr.log` | The prepare script's output. |
| `deps.log`, `deps.stderr.log` | The dependency resolution script's output. |
| `usage.json`, `usage.jsonl`, `results.json` | Usage and cost, as for `sandbox_agent` (`results.json` `tool` is `sandbox_code_review`). |

Each element of `findings.json`:

| Field | Type | Description |
|-------|------|-------------|
| `id` | string | Rank, `F1` first. |
| `title` | string | One-line summary. |
| `path` | string | Repo-relative file. |
| `line_start`, `line_end` | integer | Line range in the head version (≥ 1). |
| `severity` | integer | 0 (P0, most severe) to 3 (P3). |
| `kind` | string | `defect` or `advisory`. |
| `category` | string | e.g. `logic`, `error-handling`, `concurrency`, `security`, `design`. |
| `trigger` | string | The input or state that makes it go wrong. |
| `evidence` | string | Code (and, for external behaviour, the cited source) supporting it. |
| `confidence` | number | 0 to 1. |
| `finders` | array of strings | Candidate ids merged into this finding (`<stage>#<n>`). |
| `verdict` | object | Deep mode only: `{verdict, reason, evidence}` from the refute verifier (its confidence and severity are the finding's). `verdict` is `keep`, or `unverified` when the verifier stage failed. Absent in other modes. |

`exit_code` is 0 when at least one finder stage succeeded (fresh or from a checkpoint) and 1 when every finder failed. `findings.json` is written either way, and the failures are listed in `failed_stages`. A missing revision or a prepare failure is a tool error, not an exit code.

## Checkpoints and reruns

Each completed stage is checkpointed on the host under `<DEMESNE_OUTPUT_ROOT>/code-review-cache/<key>/<stage>.json`. The key covers the resolved repository path, the base and head commit SHAs, the mode, the provider and a digest of the embedded prompts and schemas. A rerun of the same review in a new job reuses a stage's checkpoint when its input digest also matches: the model, prompt, schema, and the per-run context (dependency status, instructions file, references, external symbols) and, for cluster and verifier stages, their input file. Reused stages are listed in `cached_stages`. Checkpoints are small JSON files and are never evicted; delete the directory to reclaim the space.

## Egress and isolation

The review sandbox always uses `package-managers` egress, which npm needs to install dependencies. Go modules come through the built-in Go module proxy at any egress level. There is no `egress` parameter and `open` is never used: a repository input plus open egress is the exfiltration shape demesne refuses (see [Trust boundary](../../explanation/trust-boundary.md)). Stages therefore have no web access. A claim about external behaviour must be grounded in dependency source in the sandbox or a reference file, or cite a reference URL (which no stage can fetch). In particular the deep-mode `integration` lens has no web access to official docs or release notes; it works only from `references` and dependency source.

Stage working directories are sandbox-local (`/tmp/demesne-review-stages/<stage>`), outside `/workspace`, so no stray `CLAUDE.md` / `AGENTS.md` above them is loaded. Repository content is treated as untrusted data, except the rules in the named `instructions` file.

## Async usage

With `background: true` the call returns `{job_id, status: "running"}`. `sandbox_status` reports live cost and, with `include_stdout_tail: true`, the tail of `progress.log`. `sandbox_wait` returns a `result_text` with the finding count followed by `REVIEW.md`; the full findings are in `<output_path>/findings.json`. Request validation (repository path, mode, revisions, instructions path, references) happens before the job starts, so a bad request is a tool error even in background mode.

## From inside a sandbox

An agent running in a `sandbox_agent` or `sandbox_research` sandbox reviews its own branch with the child tool `code_review`. It takes `name` and a `path` under `/workspace` instead of `repo`, plus the same other parameters, and runs this engine in a child sandbox that shares the caller's `/workspace`, with outputs at `/out/child/<name>` and a plain-text result. See [Nested sandboxes](../nested-sandboxes.md#reviewing-your-own-branch-code_review).

## Annotations

| Hint | Value | Rationale |
|------|-------|-----------|
| `readOnlyHint` | `false` | Creates a sandbox and writes the review to `/out` and the checkpoint cache. |
| `destructiveHint` | `false` | The repository is mounted read-only; nothing of the caller's is modified. |
| `idempotentHint` | `false` | LLM stages are non-deterministic (checkpoints make reruns cheaper, not identical across prompt changes). |
| `openWorldHint` | `true` | Calls the model API through the vendor proxy and package registries for dependency resolution. |

## Sample request

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "sandbox_code_review",
    "arguments": {
      "repo": "/home/me/src/sum",
      "mode": "quick",
      "instructions": "CLAUDE.md"
    }
  }
}
```

## Sample result

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "result": {
    "content": [
      {
        "type": "text",
        "text": "exit_code: 0\noutput_dir: /var/demesne/out/a1b2c3d4-.../out\njob_id: a1b2c3d4-...\nmode: quick\nbase_sha: 2222...\nhead_sha: 1111...\nfindings: 1\ncost_usd: 0.0410\ntotal_usage_usd: 0.0410\n---\n# Code review\n..."
      }
    ],
    "structuredContent": {
      "exit_code": 0,
      "output_dir": "/var/demesne/out/a1b2c3d4-.../out",
      "job_id": "a1b2c3d4-...",
      "mode": "quick",
      "base_sha": "2222222222222222222222222222222222222222",
      "head_sha": "1111111111111111111111111111111111111111",
      "findings": [
        {
          "id": "F1",
          "title": "Loop skips the first element and indexes past the end",
          "path": "sum.go",
          "line_start": 4,
          "line_end": 4,
          "severity": 0,
          "kind": "defect",
          "category": "logic",
          "trigger": "Sum([]int{1, 2}) panics with index out of range",
          "evidence": "sum.go:4 `for i := 1; i <= len(xs); i++`",
          "confidence": 0.95,
          "finders": ["generalist#1"]
        }
      ],
      "failed_stages": [],
      "review": "# Code review\n...",
      "cost_usd": 0.041,
      "total_usage_usd": 0.041
    },
    "isError": false
  }
}
```

`review` is `REVIEW.md`, cut to its first 32 KiB; the file in `output_dir` is always complete.

## Errors

| Error | When it occurs |
|-------|----------------|
| `repo is required` | `repo` is missing or empty. |
| `mount path <repo> is not within DEMESNE_ALLOWED_PATHS` | `repo` resolves outside the configured mount roots. |
| `repo must be a directory: <repo>` | `repo` is a file. |
| `unknown review mode "<mode>" (want quick, standard or deep)` | `mode` is not a supported mode. |
| `invalid revision: "<rev>"` | `base` or `head` starts with `-` or contains whitespace or control characters. |
| `instructions must be a clean repo-relative path without '..': "<path>"` | `instructions` is absolute, unclean or leaves the repository. |
| `reference must be an http(s) URL or a clean repo-relative path without '..': "<ref>"` | A `references` entry is neither. |
| `references must be an array of strings` / `references[<i>] is not a string` | `references` has the wrong type. |
| ``no default branch (origin/HEAD, main, master) resolves; pass `base` `` | `base` was omitted and no default branch exists to take the merge-base with. |
| `head revision not found in repository` / `base revision not found in repository` | A revision does not resolve to a commit. |
| `review prepare failed (exit <n>): <stderr tail>` | `repo` is not a git repository, or the diff or tree checkout failed. |
| `model "<name>" ...`, `DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for sandbox_code_review ...`, `DEMESNE_CODEX_AUTH_FILE ... is required for sandbox_code_review ...` | As for [`sandbox_agent`](sandbox_agent.md). |
| `build agent image: <error>` / `build review image: <error>` / `build sidecar image: <error>` | An image could not be built. |

## JSON Schema

See [sandbox_code_review.schema.json](sandbox_code_review.schema.json).
