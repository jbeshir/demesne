# Nested sandboxes reference

When an agent is running inside a `sandbox_agent` or `sandbox_research` sandbox, demesne re-exposes its own tools so the agent can spawn child sandboxes. This page is the reference for the layout and conventions those calls follow.

> **Prerequisites**: rootless podman hosts need the `fs.pipe-user-pages-soft=0` sysctl set — see [requirements.md §Rootless Podman pipe-page cap](requirements.md#rootless-podman-pipe-page-cap). The sandbox fan-out pattern this page describes hits the default cap routinely.

## Available child tools

Inside a `sandbox_agent` or `sandbox_research` sandbox, the following demesne tools are available:

- `sandbox_script` — single-shot child shell command
- `sandbox_agent` — child AI coding agent
- `sandbox_research` — child research agent (open egress, no inputs)
- `code_review` — review a git change in a repository under `/workspace` (see [Reviewing your own branch](#reviewing-your-own-branch-code_review))
- `sandbox_create` — create a persistent child sandbox
- `sandbox_exec` — run a command in a persistent child sandbox
- `sandbox_destroy` — destroy a persistent child sandbox
- `sandbox_status`, `sandbox_wait`, `sandbox_cancel` — job control for background children

`sandbox_upload` and `sandbox_download` are not available to children.

All of the spawning tools except `sandbox_research` inherit the calling sandbox's read-only `/in` (including completed siblings at `/in/previous-jobs/`) and the shared `/workspace`, and write to `/out/child/<name>`. In particular an in-sandbox `sandbox_script` shares `/workspace` — it is not a fresh, isolated shell. None of these child tools take `files`/`directories` host-mount parameters; those exist only on the host-invoked tools, because only the host may mount host paths. `sandbox_research` is the exception: it runs isolated, with no `/in` mounts and a fresh private `/workspace`.

## The `name` parameter

Every child-spawning call requires a `name` parameter. Rules:

- **Lowercase letters, digits, and interior hyphens only.** No underscores, dots, uppercase letters, or spaces.
- **Interior hyphens only** — the name may not start or end with a hyphen.
- **Maximum 40 characters.**
- **Unique within the current sandbox.** Two children of the same parent may not share a name; the second attempt returns an error.

Valid examples: `analyzer`, `build-step`, `test-runner-1`  
Invalid examples: `Analyzer` (uppercase), `build_step` (underscore), `test.runner` (dot), `-leading` (leading hyphen), `a` × 41 (too long)

The name becomes a path segment and also part of an OpenSandbox volume name (`prevjob-<name>`), which must be a valid DNS-1123 label — hence the strict character set.

## Output directory convention

A child sandbox's output goes to:

```
<parent-output-dir>/child/<name>/
```

For example, if the parent's output dir is `~/.demesne/out/<parent-job-id>/out`, a child named `analyzer` writes to:

```
~/.demesne/out/<parent-job-id>/out/child/analyzer/
```

Grandchildren nest further under the child:

```
~/.demesne/out/<parent-job-id>/out/child/analyzer/child/sub-task/
```

Inside the sandbox, the parent sees its own output dir at `/out`. A child named `analyzer` therefore lands at `/out/child/analyzer/` from the parent's perspective.

### The copy-to-`/out` gotcha

A child's `/out/child/<name>` is the **child's** output directory. Files the child writes there are visible to the parent at `/out/child/<name>`, but demesne never merges them into the parent's own `/out` automatically.

So a child's output reaches the parent, but isn't surfaced to whoever called the parent run unless the orchestrating agent copies it across:

```bash
cp /out/child/analyzer/report.txt /out/report.txt
```

The copy can also be a separate `sandbox_script` child:

```json
{
  "name": "sandbox_script",
  "arguments": {
    "name": "collect-results",
    "command": "cp /out/child/analyzer/report.txt /out/final-report.txt"
  }
}
```

A child cannot do this for itself — it can only write its own `/out/child/<name>` subtree — so surfacing a result is always the parent's step. demesne's generated agent context reminds spawned agents of this convention.

## Completed siblings under `/in/previous-jobs`

After a child completes, its output directory is mounted read-only under `/in/previous-jobs/<name>` for all subsequently spawned siblings. This allows sibling agents to read earlier sibling outputs without going through a shared `/out`.

## Depth

Nesting depth is tracked (starting at 0 for the root run) and recorded in `results.json` as the `depth` field. There is no recursion depth cap — but each level adds latency and cost, and deeply nested trees can be hard to reason about.

## Reading child results

Each child agent run writes `results.json` and `usage.json` to its output directory. From the parent's perspective, they are at:

```
/out/child/<name>/results.json
/out/child/<name>/usage.json
```

The root run's `results.json` already sums the whole tree in `total_usage_usd`, so callers rarely need to read children's `results.json` directly. See [`results-json.md`](results-json.md) and [`usage-json.md`](usage-json.md) for the field reference.

## Spawning a verifier/judge child

A common orchestration shape is a second `sandbox_agent` that evaluates a worker's output against explicit criteria, rather than the worker self-critiquing in the same context window. An external judge has a fresh context and cannot rationalise away errors it did not produce.

This serves two distinct ends. In an **implementer–verifier cycle** the judge gates one artefact: it returns `PASS`/`FAIL`, and a `FAIL` drives a capped fix-and-recheck loop. As a **result filter** the judge instead runs over a *set* of candidate findings — typically one judge per finding, prompted to refute it — keeping only the survivors and dropping false positives, without iterating the producer. The call shape below is the cycle flavour; the filter flavour fans the same call out across the findings.

The judge runs as a sibling of the worker. Because it spawns after the worker completes, it sees the worker's output at `/in/previous-jobs/<worker-name>/`, with the full reasoning trace at `/in/previous-jobs/<worker-name>/transcript.jsonl` (see [`transcript-jsonl.md`](transcript-jsonl.md)).

```json
{
  "name": "sandbox_agent",
  "arguments": {
    "name": "judge",
    "preamble": "You are a strict reviewer. Do not modify files.",
    "prompt": "Read /in/previous-jobs/worker/report.md. Does it satisfy the criteria? Write PASS or FAIL followed by one sentence to /out/verdict.txt.",
    "output_path": "/out/verdict.txt",
    "success_criteria": [
      "verdict.txt exists",
      "first word is PASS or FAIL"
    ]
  }
}
```

The `output_path` and `success_criteria` params render as a `## Definition of done` block prepended to the task in the judge's context file.

## Reviewing your own branch (`code_review`)

`code_review` runs the [`sandbox_code_review`](tools/sandbox_code_review.md) engine on a repository in the shared `/workspace`, so an orchestrating agent can review its own branch: commit the work to a branch first, then review it. Only committed revisions (`base..head`) are reviewed; uncommitted changes in the work tree or index are ignored. It takes the same parameters as the host tool, except that `path` replaces `repo` and `name` is required:

| Name | Required | Description |
|------|----------|-------------|
| `name` | yes | Child name, as for every spawning tool. |
| `path` | yes | Absolute path of the repository directory under `/workspace`, e.g. `/workspace/repo`. |
| `base`, `head`, `mode`, `model`, `instructions`, `design`, `references`, `background` | no | As for [`sandbox_code_review`](tools/sandbox_code_review.md#parameters). |
| `fetch_docs` | no | Default `true`. Fetch reference URLs and changed dependencies' docs and release notes with isolated research jobs that receive only those URLs and dependency names/versions; see [Docs fetch](tools/sandbox_code_review.md#docs-fetch). |

Path rules:

- `path` must be absolute and, once cleaned, `/workspace` or below it. `..` that leaves `/workspace` is rejected, as are `/in` paths: copy an input repository into `/workspace` first, including `.git`.
- It must be a directory. Symlinks are resolved inside the workspace only: one pointing outside `/workspace` (absolute targets included) is rejected.
- The request (name format, path, mode, revisions, instructions path, references) is validated before anything runs, so a bad request is a tool error even with `background: true`.

The review runs in a child sandbox that shares your `/workspace` (it reads the repository in place and keeps its review directory under `/workspace/.demesne/<job-id>/review`) and inherits your read-only `/in`. It has no demesne tools, and its egress is always `package-managers`. Its outputs (`findings.json`, `review.json`, `REVIEW.md`, `prepare.json`, `progress.log`, `stages/`, `results.json` with `tool: "sandbox_code_review"`) land at `/out/child/<name>`, and it appears to later siblings under `/in/previous-jobs/<name>`. Its docs research jobs (when `fetch_docs` runs) are isolated research children of the review, at `/out/child/<name>/child/docs-N`: they do not share your `/workspace` or `/in`, their cost is in the review's `total_usage_usd`, and they are cancelled with the review.

The blocking result is plain text:

```
name: self-review
exit_code: 0
output_dir: ...
mode: quick
base_sha: <sha>
head_sha: <sha>
findings: 2
failed_stages: design        (only when a stage failed)
cost_usd: 0.0412
total_usage_usd: 0.0412
---
<REVIEW.md, cut to its first 32 KiB>
```

With `background: true` it returns `name`, `job_id` and `status: running`. When your own run is a background job, the review job is registered under it, so cancelling your job (or an ancestor) cancels the review too; `sandbox_wait` returns the finding count followed by `REVIEW.md`.

## Recommended artefact layout

| Purpose | Path |
|---------|------|
| Plan / in-progress findings | `/workspace/<phase>.md` — shared scratch, visible to all siblings |
| Final artefacts | `/out/<name>` — the parent's output directory; child results are copied here explicitly |
| Sibling outputs | `/in/previous-jobs/<name>/` — read-only mount of a completed sibling |

The available previous-job mounts are listed under `/in/previous-jobs/`:

```bash
ls /in/previous-jobs/
```

Stable, sorted phase names — `phase01-gather`, `phase02-analyse`, `phase03-report` — keep ordering unambiguous when siblings consume one another's results.

## Writing the task prompt

A child call carries up to three layers, mapped onto its parameters:

| Layer | Parameter | Purpose |
|-------|-----------|---------|
| Role | `preamble` | Agent identity, must-not constraints, style rules — prepended verbatim before the auto-generated context. |
| Task | `prompt` | What to do and where to write output. |
| Success criteria | `output_path`, `output_format`, `success_criteria` | Rendered as a `## Definition of done` block before `## Task` in the child's context file. |

The `## Definition of done` block appears before the task body, so the child reads the acceptance bar before the instructions. A call using all three layers looks like:

```json
{
  "name": "sandbox_agent",
  "arguments": {
    "name": "summariser",
    "preamble": "You are a technical writer. Write in plain English. Do not use bullet points.",
    "prompt": "Read /in/data.json and write a one-paragraph summary to /out/summary.txt.",
    "output_path": "/out/summary.txt",
    "output_format": "plain text, one paragraph, ≤ 200 words",
    "success_criteria": [
      "summary.txt exists",
      "word count ≤ 200",
      "no bullet points or headers"
    ]
  }
}
```

## Context management across phases

Work that would fill a single context window can be split into checkpointed phases:

1. The plan and in-progress findings live in `/workspace/<phase>.md`.
2. Each phase is a fresh `sandbox_agent` whose prompt references that checkpoint file.
3. The sequence repeats as needed, so every phase starts with a clean context window.

A fresh window is cheaper than letting one context grow unbounded — token costs scale with context length and model reliability decreases at long contexts.
