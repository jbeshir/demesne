#!/bin/sh
# Prepares a review directory: resolves the commits, writes the diff,
# checks out the head and base trees and resolves pinned dependencies.
# It runs without the agent's credentials and executes no code from the
# repository under review.
# Usage: prepare.sh <review-dir> <repo> <base-ref-or-empty> <head-ref>
# Exit codes: 10 head not found, 11 base not found, 12 no default branch,
# 13 not a repository or diff/checkout failure, 14 head and the default
# branch share no history. Dependency failures are recorded, not fatal.
set -u
R=$1 REPO=$2 BASE=$3 HEAD=$4
# g runs hardened git: no hooks, fsmonitor or system/global attributes, and
# no line-ending conversion from the user's config.
g() {
	GIT_ATTR_NOSYSTEM=1 git -c safe.directory='*' -c core.fsmonitor=false -c core.hooksPath=/dev/null \
		-c core.attributesFile=/dev/null -c core.autocrlf=false \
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
	base=$(g merge-base "$head" "$tgt") || exit 14
fi

mkdir -p "$R/head" "$R/base" "$R/meta/empty" "$R/deps" "$R/gomodcache" || exit 13
g diff --no-color --no-ext-diff --no-textconv -M --src-prefix=a/ --dst-prefix=b/ \
	"$base" "$head" > "$R/pr.diff" || exit 13
# checkout <commit> <dir> writes the commit's tree byte for byte. Unlike
# git archive it ignores export-ignore/export-subst, and with the tree's
# .gitattributes files left out of the index (and an empty work tree) no
# in-tree eol, text, ident or filter attribute applies; the .gitattributes
# files themselves are checked out in a second pass.
checkout() {
	idx="$R/meta/$2.index" attrs="$R/meta/$2.attributes"
	co() { GIT_INDEX_FILE="$idx" g --work-tree="$R/meta/empty" "$@"; }
	g ls-tree -r -z --name-only "$1" | grep -z -E '(^|/)\.gitattributes$' > "$attrs"
	co read-tree "$1" &&
		co update-index -z --force-remove --stdin < "$attrs" &&
		co checkout-index -a -f --prefix="$R/$2/" &&
		co read-tree "$1" &&
		co checkout-index -z -f --stdin --prefix="$R/$2/" < "$attrs" &&
		rm -f "$idx" "$attrs"
}
checkout "$head" head || exit 13
checkout "$base" base || exit 13
printf %s "$head" > "$R/meta/head_sha"
printf %s "$base" > "$R/meta/base_sha"
printf %s "$ref" > "$R/meta/base_ref"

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
cd "$R/head" || exit 13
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
