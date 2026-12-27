#!/bin/bash
# check-private.sh: refuse a push that would publish private information. As a pre-push hook ("--hook REMOTE URL")
# it reads git's lines on stdin and checks every commit that the remote doesn't have yet. "check-private.sh REV..."
# checks those commits instead. It looks at the author and committer, the message, the names of the files, and every
# line added. Any error refuses the push, as a check that can't run has not passed.
#
# What is private is kept outside the repository, since a list of it would publish it:
#   PRIVATE_PATTERNS (default ~/.config/git/private-patterns): extended regular expressions, one per line, case
#       ignored, such as host names, e-mail addresses and home folders. A line that starts with "#" is a comment.
#   PRIVATE_LIBRARY, or else "git config check-private.library" (optional): a folder of FreeCAD designs. The name of
#       each is private too, if it has five letters or more, with or without a version after it.
# And in the repository:
#   .check-private-allow, at its top: words that are not private here, one per line, case ignored, such as a
#       package's name that is also the name of a design.
#   "git config check-private.public REMOTE", once for each: remotes whose commits are published already, such as
#       the template a project started from. Their commits are not checked.
# Without the patterns file nothing can be checked, and the push is refused. "git push --no-verify" skips the check.
set -euo pipefail
shopt -s inherit_errexit

fail() {
	echo "check-private: $*" >&2
	exit 1
}

# matches prints what the extended regular expressions in $1 find in $2, and fails on anything but a match or none.
matches() {
	local rc=0
	grep -a -o -i -E -f <(printf '%s\n' "$1") <<<"$2" || rc=$?
	[ $rc -le 1 ] || fail "grep could not search (status $rc)"
}

file=${PRIVATE_PATTERNS:-$HOME/.config/git/private-patterns}
[ -r "$file" ] || fail "$file is missing, so nothing can be checked. See $0."
patterns=$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "$file" || true)
[ -n "$patterns" ] || fail "$file has no patterns."

library=${PRIVATE_LIBRARY:-$(git config --path check-private.library || true)}
if [ -n "$library" ]; then
	[ -d "$library" ] || fail "$library is not a folder."
	# A name, as a word of its own, or followed by its version: "Rack", "Rack-v2", "Rackv2".
	names=$(find "$library" -iname '*.fcstd' -printf '%f\n' |
		sed -E 's/\.[Ff][Cc][Ss][Tt][Dd]$//; s/[ _-]*[vV][0-9]+([_.][0-9]+)*[A-Za-z]?([ _-].*)?$//' |
		awk 'length($0) >= 5' | sort -u |
		sed -E 's/[][\.*^$+?(){}|/]/\\&/g; s/.*/(^|[^[:alnum:]])&([^[:alnum:]]|[vV][0-9]|$)/')
	[ -z "$names" ] || patterns+=$'\n'$names
fi
matches "$patterns" "" # every pattern is a valid one

allow=$(cat "$(git rev-parse --show-toplevel)/.check-private-allow" 2>/dev/null || true)

revs=() exclude=()
for public in $(git config --get-all check-private.public || true); do
	exclude+=("--remotes=$public/*")
done
if [ "${1:-}" = --hook ]; then
	exclude+=("--remotes=${2:?the remote}/*")
	while read -r _ local _ remote; do
		[ "$local" = 0000000000000000000000000000000000000000 ] && continue
		revs+=("$local")
		if [ "$remote" != 0000000000000000000000000000000000000000 ] && git cat-file -e "$remote^{commit}" 2>/dev/null; then
			exclude+=("$remote")
		fi
	done
else
	revs=("$@")
fi
[ ${#revs[@]} -gt 0 ] || exit 0

# commit prints what a commit would publish.
commit() {
	git log -1 --format='%an <%ae>%n%cn <%ce>%n%B' "$1"
	git show --format= --name-only "$1"
	git show --format= --no-color --no-ext-diff -U0 "$1" | { grep -a '^+' || true; } | { grep -av '^+++' || true; }
}

found=0
commits=$(git rev-list "${revs[@]}" --not "${exclude[@]}" --)
for c in $commits; do
	text=$(commit "$c")
	hits=$(matches "$patterns" "$text" | sed -E 's/^[^[:alnum:]@\/.~]+//; s/[^[:alnum:]]+$//; s/[vV][0-9]$//' | sort -fu)
	if [ -n "$allow" ] && [ -n "$hits" ]; then
		hits=$(grep -v -i -x -F -f <(printf '%s\n' "$allow") <<<"$hits" || true)
	fi
	if [ -n "$hits" ]; then
		echo "check-private: $(git log -1 --format='%h %s' "$c"): $(paste -sd ',' - <<<"$hits")" >&2
		found=1
	fi
done
[ $found = 0 ] || fail "nothing was pushed. Remove these from the commits, or push with --no-verify if they are not private."
