#!/bin/sh
# A comment for the record, written to nobody in particular: an issue's `## Technical decisions`, findings, what
# was settled. It goes out with the user's GitHub account, as every comment of the team, so a hidden last line
# signs it (`<!-- team · <address> -->`): the plugin then knows it is not the user's, wakes nobody for its
# author, and tells the developer, the reviewer and the QA agent of that issue. The session's `commented` records it
# (session-dir.sh commented_on): a wake for a comment written on that thread before is not delivered, unless the
# tech lead wrote it, always delivered to the other sessions; in a tech lead, only for one of the user's.
#   note.sh <issue-or-pr> [--repo <owner/name>] <<'EOF'
#   ## Technical decisions
#   ...
#   EOF
#   --repo <owner/name>   on ANOTHER repository, from a tech lead only: signed `<!-- team · tech lead of <this
#                         repository> -->`, so its dispatcher wakes its tech lead with it. Never a `## Technical
#                         decisions` there: that repository's technical analysis is its own tech lead's.
#   --close               then closes the issue as completed: a developer's last note, what was tried, once the
#                         run of its push on the default branch is GREEN or NO CI (main-ci.sh). Not with --repo.
# Prints the comment's link, then `closed #<issue>`.
set -eu

target=${1:?issue or pull request number}
shift
elsewhere=""
close=""
while [ $# -gt 0 ]; do
	case "$1" in
	--repo)
		elsewhere=${2:?owner/name of the other repository}
		shift 2
		;;
	--close)
		close=1
		shift
		;;
	*)
		echo "unknown option '$1'" >&2
		exit 2
		;;
	esac
done
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/repo.sh
. "$here/repo.sh"
# shellcheck source=scripts/rest.sh
. "$here/rest.sh"
body=$(cat)
[ -n "$body" ] || {
	echo "the comment comes on stdin" >&2
	exit 2
}
me=${CLAUDE_CODE_SESSION_ID:-}
if [ -n "$elsewhere" ]; then
	[ -z "$close" ] || {
		echo "--close closes an issue of this repository: not with --repo" >&2
		exit 2
	}
	may_write_elsewhere "$me" "$elsewhere"
	printf '%s\n\n<!-- team · %s -->\n' "$body" "$signer_elsewhere" |
		rest_body "repos/$elsewhere/issues/$target/comments" --jq .html_url
	exit 0
fi
printf '%s\n\n<!-- team · %s -->\n' "$body" "$(address_of "$me")" |
	rest_body "repos/$repo_full/issues/$target/comments" --jq .html_url
commented_on "$me" "$(thread_of "$target")"
[ -n "$close" ] || exit 0
rest -X PATCH "repos/$repo_full/issues/$target" -f state=closed -f state_reason=completed >/dev/null || {
	echo "the note is posted, but #$target is still open: close it with gh issue close $target --reason completed" >&2
	exit 1
}
echo "closed #$target"
