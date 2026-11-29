#!/bin/sh
# Prepares a review directory: resolves the commits, writes the diff,
# extracts the head and base trees and resolves pinned dependencies.
# Usage: prepare.sh <review-dir> <repo> <base-ref-or-empty> <head-ref>
# Exit codes: 10 head not found, 11 base not found, 12 no default branch,
# 13 not a repository or diff/archive failure. Dependency failures are
# recorded, not fatal.
set -u
R=$1 REPO=$2 BASE=$3 HEAD=$4
g() {
	git -c safe.directory='*' -c core.fsmonitor=false -c core.hooksPath=/dev/null \
		--no-optional-locks -C "$REPO" "$@"
}
commit() { g rev-parse --verify -q "$1^{commit}"; }

g rev-parse --git-dir > /dev/null || exit 13
head=$(commit "$HEAD") || exit 10
if [ -n "$BASE" ]; then
	ref=$BASE
	base=$(commit "$BASE") || exit 11
else
	tgt=
	for ref in refs/remotes/origin/HEAD refs/heads/main refs/heads/master; do
		tgt=$(commit "$ref") && break
		tgt=
	done
	[ -n "$tgt" ] || exit 12
	base=$(g merge-base "$head" "$tgt") || exit 12
fi

mkdir -p "$R/head" "$R/base" "$R/meta" "$R/deps" "$R/gomodcache" || exit 13
g diff --no-color --no-ext-diff --no-textconv -M --src-prefix=a/ --dst-prefix=b/ \
	"$base" "$head" > "$R/pr.diff" || exit 13
extract() { # extract <commit> <dir>
	g archive --format=tar -o "$R/$2.tar" "$1" && tar -x -f "$R/$2.tar" -C "$R/$2" && rm -f "$R/$2.tar"
}
extract "$head" head || exit 13
extract "$base" base || exit 13
printf %s "$head" > "$R/meta/head_sha"
printf %s "$base" > "$R/meta/base_sha"
printf %s "$ref" > "$R/meta/base_ref"

# dep <ecosystem> <marker file> <binary> <command...>
dep() {
	eco=$1 marker=$2 bin=$3
	shift 3
	[ -f "$marker" ] || return 0
	if ! command -v "$bin" > /dev/null 2>&1; then
		echo skipped > "$R/deps/$eco.status"
		return 0
	fi
	if "$@" > "$R/deps/$eco.log" 2>&1; then echo ok; else echo failed; fi > "$R/deps/$eco.status"
}
cd "$R/head" || exit 13
# godeps downloads the head module graph. The go command may write go.sum,
# so it works on copies of go.mod/go.sum and head/ stays the commit's tree.
godeps() {
	mkdir -p "$R/deps/gomod" && cp go.mod "$R/deps/gomod/go.mod" &&
		{ [ ! -f go.sum ] || cp go.sum "$R/deps/gomod/go.sum"; } &&
		env GOMODCACHE="$R/gomodcache" GOFLAGS="-modcacherw -modfile=$R/deps/gomod/go.mod" go mod download
}
dep go go.mod go godeps
dep npm package-lock.json npm npm ci --ignore-scripts
dep pnpm pnpm-lock.yaml pnpm pnpm install --frozen-lockfile --ignore-scripts
dep yarn yarn.lock yarn yarn install --frozen-lockfile --ignore-scripts
exit 0
