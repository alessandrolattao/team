#!/bin/sh
# How the issues of this repository reach its default branch: the repository's default, chosen with /team:mode
# and kept on the tech lead's machine, in the repository's state folder (`mode`: trunk or pr). The label `pr`
# decides for each issue: the tech lead adds it, following the default, when it prepares the issue.
#   mode.sh              the repository's default, or "not chosen", then the two options
#   mode.sh trunk|pr     records it
#   mode.sh of <issue>   prints pr when the issue carries the label pr, trunk otherwise
set -eu

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/repo.sh
. "$here/repo.sh"
file="$repo_dir/mode"
usage() {
	echo "usage: mode.sh [trunk|pr] | mode.sh of <issue>" >&2
	exit 2
}
# The options' names, as hooks/sessions.tsx writes them on the board.
name_of() {
	case "$1" in
	trunk) echo "Trunk-based with short-lived branches" ;;
	pr) echo "GitHub Flow" ;;
	esac
}
current() {
	_mode=$(cat "$file" 2>/dev/null || true)
	_name=$(name_of "$_mode")
	if [ -n "$_name" ]; then echo "$repo_full: $_name ($_mode)"; else echo "$repo_full: not chosen"; fi
}

case "${1:-}" in
"")
	current
	echo "trunk: $(name_of trunk): the issue's branch is rebased and pushed straight to main, no pull request"
	echo "pr: $(name_of pr): the issue's branch reaches main through a pull request, merged once its checks pass"
	;;
trunk | pr)
	printf '%s\n' "$1" >"$file.$$"
	mv "$file.$$" "$file"
	current
	;;
of)
	issue=${2:-}
	[ -n "$issue" ] || usage
	gh issue view "$issue" --json labels --jq 'if any(.labels[]; .name == "pr") then "pr" else "trunk" end'
	;;
*) usage ;;
esac
