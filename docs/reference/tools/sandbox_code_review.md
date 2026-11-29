# `sandbox_code_review`

Review a git change (`base..head`) in a host repository and return ranked, structured findings.

The repository is mounted read-only at `/in/<basename>` of one fresh sandbox. The sandbox image is the selected agent's own image plus git and the Go toolchain (`demesne-review:<hash>`, built locally on first use). Every review stage is a one-shot, headless agent CLI call that answers in a JSON schema. Stages run concurrently (at most six at a time) in that one sandbox, through the same vendor proxy and fake per-sandbox credential as [`sandbox_agent`](sandbox_agent.md), so `cost_usd` and `usage.json` cover every stage. Docs research jobs (see [Docs fetch](#docs-fetch)) run in their own sandboxes: `total_usage_usd` and `results.json` add their cost to the review's. The stages are orchestrated in Go; no agent drives the review.

Pipeline: **prepare (with docs fetch alongside dependency resolution) → finders (parallel) → rank → write outputs**; deep mode adds **router → lenses**, then a **citation screen → cluster → verify** before ranking (see [Deep mode](#deep-mode)).

- **Prepare** (a small shell script in the sandbox) writes `pr.diff` and checks out the head and base trees byte for byte with hardened git (`safe.directory`, no fsmonitor, hooks or external diff drivers). The trees are checked out through a temporary index rather than `git archive`, so in-tree `.gitattributes` (`export-ignore`, `export-subst`, eol, text, ident and filter attributes) cannot hide or rewrite files. Prepare runs without the agent's credentials (no sandbox token, so it cannot spend through the vendor proxy) and executes no code from the repository. It then resolves pinned dependencies so finders can read dependency source at the exact versions: `go mod download` (with `GOWORK=off`) into a review-local module cache, and, when a `package-lock.json` exists, `npm ci --ignore-scripts --no-audit --no-fund`. npm runs in a directory holding only `package.json` and `package-lock.json`, so it reads no repository `.npmrc`; git dependencies are refused (`--git=/bin/false`, because npm runs a git dependency's `prepare` script even with `--ignore-scripts`) and local packages are linked, not packed. A failed dependency step is recorded in `prepare.json` and the review continues. Prepare also lists the external symbols the change touches: Go imports from outside the module (resolved to their module-cache directories), Node packages imported by changed files, changed `go.mod` / `package.json` dependency entries and `package-lock.json` package versions, and the changed lockfiles (`package-lock.json`, `yarn.lock`, `pnpm-lock.yaml`, `go.sum`).
- **pnpm and yarn are not resolved.** Their repository config can execute repository JavaScript before any install (`.pnpmfile.cjs`; yarn classic `.yarnrc` `yarn-path`; yarn berry `.yarnrc.yml` `yarnPath` and `plugins`), and `--ignore-scripts` does not prevent it. A repository with a `pnpm-lock.yaml` or `yarn.lock` gets `{"status": "skipped", "reason": "runs_repository_code"}` for that ecosystem in `prepare.json`, and finders have no `node_modules` source for it.
- **Docs fetch** (when `fetch_docs` is true and the mode triggers it; see [Docs fetch](#docs-fetch)): while dependencies resolve, the host runs isolated research jobs that fetch the reference URLs, the official docs and release notes of dependencies the change bumps or adds, and the docs of dependencies it newly imports. The fetched markdown is placed in the review directory's `docs/` before any finder starts.
- **Finders** read the change with read-only tools only. claude-code stages get `Read`, `Grep` and `Glob`, with no MCP servers; codex stages run in its `read-only` sandbox with web search disabled. They are told to read a dependency's source (and its fetched docs and release notes, when listed) before claiming misuse, and to cite a reference URL, a fetched document `docs/<file>:line` together with its source URL, or `module@version/path:line` for any claim about external behaviour.
- **References**: the optional `references` are listed for every finder in every mode. Repo-relative files are read from the head tree (missing ones are recorded in `prepare.json` and the review continues). URLs are fetched by the docs fetch when it runs; a URL with no fetched copy is an identifier of a document the change must agree with, which finders cite but cannot read.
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
| `references` | array of strings | no | — | Documents the change must agree with (API docs, specs): `http`/`https` URLs or repo-relative file paths. Files are read at `head`; URLs are fetched when the docs fetch runs, and are otherwise identifiers only. |
| `fetch_docs` | boolean | no | `true` | Fetch reference URLs and changed dependencies' docs and release notes with isolated research jobs; see [Docs fetch](#docs-fetch). Runs in `deep` mode, in `standard` mode only when there is a URL reference or a dependency bump, never in `quick`. Set `false` when dependency names are sensitive. |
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

1. **Lenses.** Each lens is a narrow finder for one defect class, reporting at most four candidates with `category` set to its id. The `integration` lens checks the change against external code and documents: calls into libraries, frameworks and services, `go.mod` / `package.json` / lockfile changes, and the `references`. It has no web access, but first reads the fetched docs and release notes under `docs/` for every bumped dependency, checking for breaking changes the code was not updated for. It grounds every claim in a fetched document, dependency source at the pinned version (`gomodcache/`, `head/node_modules/`) or a reference, and must cite `docs/<file>:line` with its source URL, `module@version/path:line`, a reference file `path:line` or a reference URL. The router selects it when the change touches external dependencies or APIs, changes a manifest or lockfile, or references or fetched docs were given.
2. **Citation screen** (deterministic, on the host). Every `path:line`, `base/path:line`, `docs/<file>:line` and `module@version/path:line` in a candidate's `evidence` is resolved against the head and base trees, the placed fetched documents, the module cache and `node_modules`, line range included and without leaving the review directory. A candidate whose cited locations all fail to resolve is dropped (`unresolved_citation`). A candidate from the `integration` lens (whatever `category` it reports) that cites no resolvable dependency location, reference file, fetched document or grounding URL is dropped (`ungrounded_external_claim`). Only URLs given in `references` and the recorded sources of fetched documents count: stages have no web access, so any other URL comes from model memory. A `docs/<file>` citation resolves to a fetched document only when that file was placed; otherwise it resolves against the head tree, so a repository's own `docs/` still works. Module-cache citations may use the escaped form (`github.com/!burnt!sushi/toml@v1.3.2/...`, optionally prefixed `gomodcache/`).
3. **Cluster.** With two or more candidates, a cluster stage groups those describing one underlying issue. Its answer is repaired deterministically: unknown and repeated ids are dropped, clusters left empty are removed, unclustered candidates become singletons, each cluster's `kind` is recomputed from its members, and an unusable location falls back to a member's. If the stage fails, every candidate is a singleton.
4. **Verify.** One refute verifier per cluster, for at most the 20 highest-ranked clusters (twice the defect budget: defects first, then severity and confidence; the rest are dropped as `over_budget`), tries to disprove it from the code (`refuted_by_code`, `not_introduced`, `intended`, `factually_wrong`, `speculative`, `not_actionable`). For a claim about external behaviour it reads the cited dependency source, reference file or fetched document and drops the claim when the source does not support it (`factually_wrong` for a fetched document that does not say what is claimed), or when there is no citation at all (`ungrounded_external_claim`). A refuted cluster is dropped and listed in `review.json` with the verifier's reason and evidence. A kept cluster becomes one finding with the verifier's severity and confidence and a `verdict` object. If a verifier stage fails, the cluster is kept with `verdict: {"verdict": "unverified", "reason": "verifier_failed", ...}`.

Only finder stages (generalist, design, lenses) count towards `exit_code`; a failed router, cluster or verifier stage is listed in `failed_stages` and handled as above. Stage input files (`inputs/cluster.json`, `inputs/verify-<cid>.json`) are written into the review directory, and their content is part of each stage's checkpoint digest, so a rerun reuses a verifier only for an identical cluster.

## Outputs

Everything is written to `output_dir` (the job's `/out`):

| File | Contents |
|------|----------|
| `findings.json` | The findings, as a JSON array (see below). |
| `review.json` | Run metadata: `mode`, `provider`, `base_ref`, `base_sha`, `head_sha`, `stages` (`{id, model}`), `cached_stages`, `failed_stages` (`{id, error}`), `dropped` (`{title, path, line_start, reason, detail?, finders}`; reasons `invalid`, `not_introduced`, `over_budget`, and in deep mode `unresolved_citation`, `ungrounded_external_claim` and the verifier's drop reasons), `dependencies`, `instructions`, `references` and `docs` (see below). |
| `REVIEW.md` | Human-readable report: defects, then advisory findings, dropped candidates and failed stages. |
| `prepare.json` | What prepare resolved: commits, changed files, dependency status per ecosystem (`{ecosystem, status, reason?, log?}`: `status` is `ok`, `failed` or `skipped`; a skip has `reason` `tool_missing` or `runs_repository_code`), the instructions file, the references (`{files, missing_files, urls}`), the external symbols and `docs`. |
| `progress.log` | One timestamped line per stage event, per docs job (`docs-N: started`, `ok`, `cached`, `failed`) and per skipped docs subject (`docs: skipped <subject> (<reason>)`); this is the `sandbox_status` stdout tail for a background review. |
| `stages/<id>/` | Each stage's `transcript.jsonl`, `stderr.log` and parsed `output.json`. |
| `prepare.log`, `prepare.stderr.log` | The prepare script's output. |
| `deps.log`, `deps.stderr.log` | The dependency resolution script's output. |
| `usage.json`, `usage.jsonl`, `results.json` | Usage and cost, as for `sandbox_agent` (`results.json` `tool` is `sandbox_code_review`; its `children` include the docs jobs `docs-N`, and `total_usage_usd` includes their cost). |
| `child/docs-N/` | Each docs research job's own outputs, as for a `sandbox_research` child. |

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

`docs` in `review.json` and `prepare.json` is `{jobs, skipped}`. Each job is `{name, subject, status, error?, files, rejected}`: `status` is `ok`, `cached` or `failed` (with `error`), `files` are the placed documents (`{path, sources, fetched}`) and `rejected` lists files that failed the header check as `name: reason`. Each skipped subject is `{subject, reason}`.

`exit_code` is 0 when at least one finder stage succeeded (fresh or from a checkpoint) and 1 when every finder failed. `findings.json` is written either way, and the failures are listed in `failed_stages`. A missing revision or a prepare failure is a tool error, not an exit code.

## Checkpoints and reruns

Each completed stage is checkpointed on the host under `<DEMESNE_OUTPUT_ROOT>/code-review-cache/<key>/<stage>.json`. The key covers the resolved repository path, the base and head commit SHAs, the mode, the provider and a digest of the embedded prompts and schemas. Each successful docs job is checkpointed there too (`docs-N.json`, keyed on its model and prompt), so a rerun reuses the same documents without fetching again. A rerun of the same review in a new job reuses a stage's checkpoint when its input digest also matches: the model, prompt, schema, and the per-run context (dependency status, instructions file, references, external symbols, and the content of every placed fetched document, so a re-fetched document that differs invalidates the stages) and, for cluster and verifier stages, their input file. Reused stages are listed in `cached_stages`. Checkpoints are small JSON files and are never evicted; delete the directory to reclaim the space.

## Docs fetch

When `fetch_docs` is true (the default), the review fetches external documentation for its finders. It runs in `deep` mode whenever there is something to fetch, in `standard` mode only when there is a URL reference or a dependency bump (then additions are fetched too), and never in `quick` mode.

What is fetched:

- each `http`/`https` URL in `references`, deduplicated, at most 4;
- for each dependency the change bumps or newly adds in `go.mod`, `package.json` or `package-lock.json`: its official documentation at the new version and, for a bump, the release notes or changelog entries between the old and new versions;
- for each Go module or npm package that a changed file newly imports (imported by a changed file at head and by none of them at base) when no manifest change names it: its official documentation at the pinned version (the `go.mod` requirement, else the locked, installed or declared npm version). Go modules replaced by a local directory are not fetched.

Dependencies are ranked bumps first, then additions, then new imports. Within each, direct dependencies come before indirect ones: a `// indirect` go.mod requirement, or a `package-lock.json` package that no package of the repository (the lockfile's root or workspace entries) declares, is indirect. A lockfile's exact versions win over `package.json` ranges, and at most 6 dependencies are fetched; the rest are skipped as `over_cap`. Removed dependencies are not fetched. New imports alone never trigger the fetch in `standard` mode.

Each subject is one research job, `docs-1`, `docs-2`, … (dependencies first, then URLs). The jobs run concurrently on the provider's cheap tier, overlapping dependency resolution, with a 10-minute overall limit. Each job runs in its own isolated research sandbox, like a [`sandbox_research`](sandbox_research.md) child: `open` egress, no `/in` mounts, a fresh private `/workspace`, and nothing from the repository: its prompt is built only from the URL, or from the dependency's ecosystem, name and versions. Its `/out` is a directory inside the review's out directory, which the review sandbox also mounts, but the review sandbox runs no repository code and no stage while the jobs run (`deps.sh` only), and stages read only the documents the host places in `docs/` afterwards. Names and versions must match the registry grammar (Go module paths of at most 256 bytes and semver; npm package names and plain version ranges; versions of at most 128 bytes), and anything else (`file:` and git specifiers, `workspace:*`, lockfile text that is not a version) is skipped as `unpublishable` and never reaches a prompt. Its output lands at `<output_dir>/child/docs-N`.

Each job writes markdown files that must start with a header naming the source URL(s) and the fetch date. The host keeps at most 4 such files per job, cut at a line boundary to 128 KiB, rejects files without a valid header, symlinks (including a `docs` directory that is itself a link) and anything outside the job's `docs/` directory, and copies the rest into the review directory as `docs/docs-N-<slug>.md`. `meta/context.md` lists them with their sources. Stages cite them as `docs/<file>:line` together with the source URL. The fetched text is untrusted web content: every prompt labels it as evidence and never as instructions, and in deep mode the verifier checks a claim against the cited lines.

A failed job (non-zero exit, no usable file, timeout) is recorded in `review.json` `docs.jobs` and never fails the review. Subjects that were not fetched are listed in `docs.skipped` with a reason: `fetch_docs_off`, `quick_mode`, `standard_untriggered`, `over_cap` or `unpublishable`.

Cost: `cost_usd` is the review sandbox's own spend. `total_usage_usd`, and the review's `results.json` (`children` include `docs-N`, `tool: sandbox_research`), add the docs jobs' spend. Cancelling a background review (`sandbox_cancel`) also cancels its running docs jobs.

## Egress and isolation

The review sandbox always uses `package-managers` egress, which npm needs to install dependencies. Go modules come through the built-in Go module proxy at any egress level. There is no `egress` parameter, and the sandbox that holds the repository never gets `open` egress: a repository input plus open egress is the exfiltration shape demesne refuses (see [Trust boundary](../../explanation/trust-boundary.md)). Stages therefore have no web access. A claim about external behaviour must be grounded in dependency source in the sandbox, a reference file or a fetched document, or cite a reference URL.

Only the docs research jobs have `open` egress, and they hold nothing from the repository. What leaves the machine for them is exactly:

- each reference URL, as given;
- for each fetched dependency, its ecosystem (Go or npm), name, old version (for a bump) and new or pinned version;
- fixed instruction text.

Repository code, the diff, file paths, commit SHAs, the repository name and the `instructions` never leave. The research agents then browse the web from those prompts, so the dependency names are disclosed to the sites they search: a private dependency such as `github.com/acme/internal-billing` is visible to them. Set `fetch_docs: false` for repositories whose dependency names or reference URLs are sensitive.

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
| `openWorldHint` | `true` | Calls the model API through the vendor proxy, package registries for dependency resolution and, for the docs fetch, the open web from isolated research sandboxes. |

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
| ``head shares no history with the default branch; pass `base` `` | `base` was omitted and `head` has no merge-base with the default branch (unrelated histories). |
| `head revision not found in repository` / `base revision not found in repository` | A revision does not resolve to a commit. |
| `review prepare failed (exit <n>): <stderr tail>` | `repo` is not a git repository, or the diff or tree checkout failed. |
| `model "<name>" ...`, `DEMESNE_CLAUDE_CODE_OAUTH_TOKEN is required for sandbox_code_review ...`, `DEMESNE_CODEX_AUTH_FILE ... is required for sandbox_code_review ...` | As for [`sandbox_agent`](sandbox_agent.md). |
| `build agent image: <error>` / `build review image: <error>` / `build sidecar image: <error>` | An image could not be built. |

## JSON Schema

See [sandbox_code_review.schema.json](sandbox_code_review.schema.json).
