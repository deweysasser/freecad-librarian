#!/bin/bash
# check-private.sh: refuse a push that would publish private information. As a pre-push hook ("--hook REMOTE URL")
# it reads git's lines on stdin and checks every commit that the remote doesn't have yet, every tag pushed, and the
# names the remote's branches and tags get. "check-private.sh REV..." checks those commits and tags instead.
# Of a commit it checks the author and committer, the message, the names of the files, and every line added; of a
# tag, all of it. A file that isn't text can't be checked, so a commit that adds or changes one is refused. Any
# error refuses the push, as a check that can't run has not passed.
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
export LC_ALL=C.UTF-8

fail() {
	echo "check-private: $*" >&2
	exit 1
}

# search prints what grep finds in the text on stdin, given grep's options and patterns.
search() {
	local rc=0
	grep -a -o -i "$@" || rc=$?
	[ $rc -le 1 ] || fail "grep could not search (status $rc)"
}

file=${PRIVATE_PATTERNS:-$HOME/.config/git/private-patterns}
[ -r "$file" ] || fail "$file is missing, so nothing can be checked. See $0."
patterns=$(tr -d '\r' <"$file" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)
[ -n "$patterns" ] || fail "$file has no patterns."
search -E -f <(printf '%s\n' "$patterns") </dev/null # every pattern can be read

top=$(git rev-parse --show-toplevel)
allow=
if [ -e "$top/.check-private-allow" ]; then
	allow=$(tr -d '\r' <"$top/.check-private-allow" | grep -v '^[[:space:]]*$' || true)
fi

# The names, as one expression: a name with no letter or digit just before it, and none after it but its version.
names=
library=${PRIVATE_LIBRARY:-$(git config --path check-private.library || true)}
if [ -n "$library" ]; then
	[ -d "$library" ] || fail "$library is not a folder."
	list=$(find -L "$library" -iname '*.fcstd' -printf '%f\n' |
		sed -E 's/\.[Ff][Cc][Ss][Tt][Dd]$//; s/[ _-]*[vV][0-9]+([_.][0-9]+)*[A-Za-z]?([ _-].*)?$//' |
		awk 'length($0) >= 5' | sort -fu)
	[ -n "$list" ] || fail "$library has no designs, so their names can't be checked."
	if [ -n "$allow" ]; then
		list=$(grep -v -i -x -F -f <(printf '%s\n' "$allow") <<<"$list" || true)
	fi
	if [ -n "$list" ]; then
		names="(?<![[:alnum:]])(?:$(sed -E 's/[][\.*^$+?(){}|\/-]/\\&/g' <<<"$list" | paste -sd '|' -))(?=[^[:alnum:]]|[vV][0-9]|$)"
		search -P "$names" </dev/null
	fi
fi

# hits prints what is private in the text on stdin, one to a line.
hits() {
	local text found
	text=$(cat)
	found=$(search -E -f <(printf '%s\n' "$patterns") <<<"$text")
	if [ -n "$allow" ] && [ -n "$found" ]; then
		found=$(grep -v -i -x -F -f <(printf '%s\n' "$allow") <<<"$found" || true)
	fi
	if [ -n "$names" ]; then
		found+=$'\n'$(search -P "$names" <<<"$text")
	fi
	grep -v '^$' <<<"$found" | sort -fu || true
}

# report says what is private in the text on stdin, if anything, naming where it is.
found=0
report() {
	local hits
	hits=$(hits)
	if [ -n "$hits" ]; then
		echo "check-private: $1: $(paste -sd ',' - <<<"$hits")" >&2
		found=1
	fi
}

# commit prints what a commit would publish, as text.
commit() {
	local diff
	git log -1 --format='%an <%ae>%n%cn <%ce>%n%B' "$1"
	git -c core.quotePath=false show --format= --name-only --no-renames "$1"
	diff=$(git -c core.quotePath=false show --format= --no-color --no-ext-diff --no-textconv --no-renames -U0 "$1")
	grep -a '^+' <<<"$diff" || true
}

# binary prints the files a commit adds or changes that aren't text.
binary() {
	local stat
	stat=$(git -c core.quotePath=false show --format= --numstat -z --no-renames --no-textconv "$1" | tr '\0' '\n')
	awk -F '\t' '$1 == "-" && $2 == "-" { print $3 }' <<<"$stat"
}

revs=() exclude=()
for public in $(git config --get-all check-private.public || true); do
	exclude+=("--remotes=$public/*")
done
if [ "${1:-}" = --hook ]; then
	exclude+=("--remotes=${2:?the remote}/*")
	while read -r _ local ref remote; do
		[ "$local" = 0000000000000000000000000000000000000000 ] && continue
		report "the name $ref" <<<"$ref"
		revs+=("$local")
		if [ "$remote" != 0000000000000000000000000000000000000000 ] && git cat-file -e "$remote^{commit}" 2>/dev/null; then
			exclude+=("$remote")
		fi
	done
else
	revs=("$@")
fi
[ ${#revs[@]} -gt 0 ] || exit 0

# A tag is published whole, and so is a tag it points to.
for r in "${revs[@]}"; do
	case $r in ^* | -*) continue ;; esac # what is left out, or an option of git rev-list
	o=$(git rev-parse --verify --quiet "$r" || true)
	while [ -n "$o" ] && [ "$(git cat-file -t "$o")" = tag ]; do
		tag=$(git cat-file tag "$o")
		report "tag $(git rev-parse --short "$o")" <<<"$tag"
		o=$(sed -n 's/^object //p;q' <<<"$tag")
	done
	[ -z "$o" ] || [ "$(git cat-file -t "$o")" = commit ] || fail "$r is not a commit, so it can't be checked."
done

commits=$(git rev-list "${revs[@]}" --not "${exclude[@]}" --)
for c in $commits; do
	what=$(git log -1 --format='%h %s' "$c")
	text=$(commit "$c")
	report "$what" <<<"$text"
	other=$(binary "$c")
	if [ -n "$other" ]; then
		echo "check-private: $what: these files aren't text and can't be checked: $(paste -sd ',' - <<<"$other")" >&2
		found=1
	fi
done
[ $found = 0 ] || fail "nothing was pushed. Remove these from the commits, or push with --no-verify if they are not private."
