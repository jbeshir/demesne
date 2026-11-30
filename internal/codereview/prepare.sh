#!/bin/sh
# Prepares a review directory: resolves the commits, writes the diff and
# checks out the head and base trees; deps.sh then resolves dependencies.
# It runs without the agent's credentials and executes no code from the
# repository under review.
# Usage: prepare.sh <review-dir> <repo> <base-ref-or-empty> <head-ref>
# Exit codes: 10 head not found, 11 base not found, 12 no default branch,
# 13 not a repository or diff/checkout failure, 14 head and the default
# branch share no history.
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
exit 0
