#!/bin/sh
# Resolves the pinned dependencies of a prepared review directory's head
# tree. It runs without the agent's credentials and executes no code from
# the repository under review. Dependency failures are recorded in
# deps/<ecosystem>.status, not fatal.
# Usage: deps.sh <review-dir>
# Exit codes: 13 the review directory has no head tree.
set -u
R=$1
cd "$R/head" || exit 13
# dep <ecosystem> <marker file> <binary> <command...> records ok, failed or
# skipped (tool missing) in deps/<ecosystem>.status.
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
# godeps downloads the head module graph. The go command may write go.sum,
# so it works on copies of go.mod/go.sum and head/ stays the commit's tree.
# GOWORK=off: -modfile is refused in workspace mode (a committed go.work).
godeps() {
	mkdir -p "$R/deps/gomod" && cp go.mod "$R/deps/gomod/go.mod" &&
		{ [ ! -f go.sum ] || cp go.sum "$R/deps/gomod/go.sum"; } &&
		env GOWORK=off GOMODCACHE="$R/gomodcache" GOFLAGS="-modcacherw -modfile=$R/deps/gomod/go.mod" \
			go mod download
}
# npmdeps installs the lockfile in deps/npm, which holds only package.json
# and package-lock.json, so npm reads no .npmrc from the repository, then
# moves node_modules into head/. Lifecycle scripts are off; git is
# /bin/false because npm runs a git dependency's prepare script even with
# --ignore-scripts; links are not packed (packing runs prepare too).
npmdeps() {
	mkdir -p "$R/deps/npm" && cp package.json package-lock.json "$R/deps/npm/" &&
		(cd "$R/deps/npm" && npm ci --ignore-scripts --no-audit --no-fund --git=/bin/false --install-links=false) &&
		{ [ -e node_modules ] || mv "$R/deps/npm/node_modules" node_modules; }
}
dep go go.mod go godeps
dep npm package-lock.json npm npmdeps
# pnpm and yarn are never run: their repository config (.pnpmfile.cjs,
# .yarnrc yarn-path, .yarnrc.yml yarnPath/plugins) executes repository code.
exit 0
