#!/bin/bash
# check-private.sh: refuse a push that would publish private information. As a pre-push hook ("--hook REMOTE URL")
# it reads git's lines on stdin; "check-private.sh REV..." checks those commits instead. It looks at every commit that no remote has yet:
# the author and committer, the message, the names of the files, and every line added.
#
# What is private is kept outside the repository, since a list of it would publish it:
#   PRIVATE_PATTERNS (default ~/.config/git/private-patterns): extended regular expressions, one per line, case
#       ignored, such as host names, e-mail addresses and home folders. A line that starts with "#" is a comment.
#   PRIVATE_LIBRARY, or else "git config check-private.library" (optional): a folder of FreeCAD designs. The name of each, without its version, is private too,
#       if it has five letters or more.
#   .check-private-allow, at the top of the repository: words that are not private here, one per line, case ignored,
#       such as a package's name that is also the name of a design.
# Without the patterns file nothing can be checked, and the push is refused. "git push --no-verify" skips the check.
set -euo pipefail

file=${PRIVATE_PATTERNS:-$HOME/.config/git/private-patterns}
if [ ! -r "$file" ]; then
	echo "check-private: $file is missing, so nothing can be checked. See $0." >&2
	exit 1
fi
patterns=$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "$file" || true)
words=
library=${PRIVATE_LIBRARY:-$(git config --path check-private.library || true)}
if [ -n "$library" ]; then
	[ -d "$library" ] || { echo "check-private: $library is not a folder." >&2; exit 1; }
	words=$(find "$library" -iname '*.fcstd' -printf '%f\n' |
		sed -E 's/\.[Ff][Cc][Ss][Tt][Dd]$//; s/[ _-]*[vV][0-9]+([_.][0-9]+)*[A-Za-z]?([ _-].*)?$//' |
		awk 'length($0) >= 5' | sort -u)
fi

allow=$(cat "$(git rev-parse --show-toplevel)/.check-private-allow" 2>/dev/null || true)

revs=()
if [ "${1:-}" = --hook ]; then
	while read -r _ local _ _; do
		[ "$local" = 0000000000000000000000000000000000000000 ] || revs+=("$local")
	done
else
	revs=("$@")
fi
[ ${#revs[@]} -gt 0 ] || exit 0

# commit prints what a commit would publish.
commit() {
	git log -1 --format='%an <%ae>%n%cn <%ce>%n%B' "$1"
	git show --format= --name-only "$1"
	git show --format= --no-color --no-ext-diff -U0 "$1" | grep -a '^+' | grep -av '^+++' || true
}

found=0
commits=$(git rev-list "${revs[@]}" --not --remotes) # and a mistake ends it here
for c in $commits; do
	text=$(commit "$c")
	hits=$({
		[ -z "$patterns" ] || grep -a -o -i -E -f <(printf '%s\n' "$patterns") <<<"$text" || true
		[ -z "$words" ] || grep -a -o -i -w -F -f <(printf '%s\n' "$words") <<<"$text" || true
	} | sort -u | { [ -z "$allow" ] && cat || grep -v -i -x -F -f <(printf '%s\n' "$allow") || true; } | paste -sd ',' -)
	if [ -n "$hits" ]; then
		echo "check-private: $(git log -1 --format='%h %s' "$c"): $hits" >&2
		found=1
	fi
done
if [ $found = 1 ]; then
	echo "check-private: nothing was pushed. Remove these from the commits, or push with --no-verify if they are not private." >&2
fi
exit $found
