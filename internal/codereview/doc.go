// Package codereview reviews a git change (base..head) of a repository with
// one-shot, schema-constrained agent CLI stages and writes structured
// findings.
//
// The engine runs entirely through an Executor: a prepare script resolves the
// commits, extracts the head and base trees, writes the diff and resolves
// pinned dependencies inside the review sandbox; the host then reads the
// results through the shared review directory, plans the mode's stages, runs
// them concurrently, and merges, ranks and budgets their candidates into
// findings.json, review.json and REVIEW.md. Stage outputs are checkpointed
// on the host, keyed by repository, commits, mode, provider and prompts, so a
// rerun of the same review skips stages that already completed.
package codereview
