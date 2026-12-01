#!/bin/sh
# The developer pushes its issue's work to the default branch, from its worktree, once everything holds for
# its current head (the worktree's HEAD):
#   - the code review passed, when the issue carries the label review (review.sh): without it, the work goes
#     with no code review;
#   - the QA passed, when the issue carries the label qa (qa.sh);
#   - neither was recorded before the issue's latest `## Technical decisions` comment (read only for an issue
#     with one of the two labels).
# The review and QA records are keyed by the issue, with the pushed head of its branch they are about.
# Then it fetches the default branch and rebases the issue's branch on it:
#   - a rebase with no conflict keeps the passes: they go with the rebased head, and it is pushed to the default
#     branch (HEAD:<default branch>), a fast-forward that goes through the repository's pre-push hook;
#   - a rebase with a conflict is aborted, and it stops: the developer rebases and resolves it, which gives a new
#     head that needs its code review and its QA again;
#   - a push refused because the default branch moved is fetched, rebased and pushed again; any other refusal
#     (the pre-push hook, a rule of the remote) stops it, with git's own words;
#   - once pushed, it deletes the issue's branch on the remote.
# A red default branch stops nobody: it is red for many reasons, most of them someone else's.
# The session's status keeps the commit pushed and when (pushed, pushed_at): done.sh tells the tech lead, the
# developer's pane shows it, main-ci.sh starts its 5 minutes from it.
# Then run main-ci.sh <sha> --wait in the background: it follows the runs of the pushed commit.
#   push.sh <issue> [--tag <name>]
#   --tag <name>   after its rebase, tags the head it pushes <name> (a release's v<version>, when the repository's
#                  instructions ask for one) and pushes the default branch and the tag in one atomic push: both
#                  land or neither does, so the default branch never names a tag that does not exist. The tag is
#                  annotated, its message its name, and signed where the account's git signs tags (tag.gpgSign):
#                  no editor opens. A push that does not land takes the tag away; when the default branch moved,
#                  the head rebased on it is tagged again. A tag that exists already stops it, as git tag says.
set -eu

issue=${1:?issue number}
shift
tag=""
while [ $# -gt 0 ]; do
	case "$1" in
	--tag)
		tag=${2:?name of the tag}
		shift 2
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
me=${CLAUDE_CODE_SESSION_ID:-}
refuse() {
	echo "NOT PUSHED: $1" >&2
	exit 1
}
short() { printf '%s' "${1%"${1#???????}"}"; }

remote=$(repo_remote) || exit 1
base=$(base_branch)
branch=$(git rev-parse --abbrev-ref HEAD)
case "$branch" in
HEAD) refuse "no branch is checked out here: run it in your worktree, on your issue's branch" ;;
"$base") refuse "this is $base: run it in your worktree, on your issue's branch" ;;
esac
[ -z "$(git status --porcelain --untracked-files=no)" ] ||
	refuse "$branch has uncommitted changes: commit them, or drop them, first"
head=$(git rev-parse HEAD)

review_needed=$(sh "$here/review.sh" needed "$issue" 2>/dev/null || true)
case "$review_needed" in
yes)
	[ "$(cut -f1 "$repo_dir/review/$issue" 2>/dev/null || true)" = "$head" ] ||
		refuse "issue #$issue carries the label review and the code review has not passed the current head: push it, then review.sh request $issue"
	;;
no) ;;
*) refuse "could not read the labels of #$issue: try again" ;;
esac
needed=$(sh "$here/qa.sh" needed "$issue" 2>/dev/null || true)
case "$needed" in
yes | no) ;;
*) refuse "could not read the labels of #$issue: try again" ;;
esac
# A review or a QA pass recorded before the issue's latest `## Technical decisions` checked older decisions. The
# times are UTC in GitHub's own format, so they compare as text; a record of an older version, with no time,
# is older than any decision. An issue with neither a code review nor a QA has nothing to check against them:
# its comments are not read.
decided=""
if [ "$review_needed" = yes ] || [ "$needed" = yes ]; then
	decided=$(gh issue view "$issue" --json comments \
		--jq '[.comments[] | select(.body | startswith("## Technical decisions")) | .createdAt] | max // empty' 2>/dev/null) ||
		refuse "could not read the comments of #$issue: try again"
fi
# before_decisions <recorded time>: succeeds when the latest decisions are newer than it.
before_decisions() {
	[ -n "$decided" ] || return 1
	case "$1" in
	[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z) ;;
	*) return 0 ;;
	esac
	jq -n -e --arg at "$1" --arg decided "$decided" '$decided > $at' >/dev/null
}
if [ "$review_needed" = yes ] && before_decisions "$(cut -f2 "$repo_dir/review/$issue")"; then
	refuse "the decisions changed after the code review: review.sh request $issue"
fi
if [ "$needed" = yes ]; then
	[ "$(cut -f1,2 "$repo_dir/qa/$issue" 2>/dev/null || true)" = "pass	$head" ] ||
		refuse "issue #$issue carries the label qa and the QA has not passed this head: qa.sh request $issue"
	if before_decisions "$(cut -f3 "$repo_dir/qa/$issue")"; then
		refuse "the decisions changed after the QA: qa.sh request $issue"
	fi
fi

# carry <old> <new>: a rebase with no conflict keeps the passes: the code review's and the QA's of <old>, the
# head before it, go with <new>, the rebased one, with their time and summary.
carry() {
	[ "$1" != "$2" ] || return 0
	_r="$repo_dir/review/$issue"
	[ "$(cut -f1 "$_r" 2>/dev/null || true)" != "$1" ] || sed -i "1s/^$1\t/$2\t/" "$_r"
	_q="$repo_dir/qa/$issue"
	[ "$(cut -f1,2 "$_q" 2>/dev/null || true)" != "pass	$1" ] || sed -i "1s/^pass\t$1\t/pass\t$2\t/" "$_q"
}
# rebase: the branch on the default branch as the remote has it now. A conflict aborts it and stops.
rebase() {
	git fetch -q "$remote" "$base" || refuse "could not fetch $base from $remote: try again"
	_before=$(git rev-parse HEAD)
	if ! _said=$(git rebase -q "$remote/$base" 2>&1); then
		_files=$(git diff --name-only --diff-filter=U 2>/dev/null | paste -sd, - | sed 's/,/, /g')
		git rebase --abort >/dev/null 2>&1 || true
		[ -n "$_files" ] || refuse "the rebase of $branch on $remote/$base failed, and it is undone: $_said"
		refuse "$branch conflicts with $base ($_files): the rebase is undone. Rebase it yourself (git rebase $remote/$base), resolve the conflicts and push your branch (git push --force-with-lease $remote $branch); the new head needs its code review and its QA again, where the issue carries them; then push.sh $issue again"
	fi
	carry "$_before" "$(git rev-parse HEAD)"
}

while :; do
	rebase
	pushed=$(git rev-parse HEAD)
	[ "$pushed" != "$(git rev-parse "$remote/$base")" ] || refuse "nothing to push: $base already has every commit of $branch"
	if [ -z "$tag" ]; then
		git push -q "$remote" "HEAD:$base" && break
	else
		_said=$(git tag -m "$tag" "$tag" HEAD 2>&1) || refuse "could not tag $(short "$pushed") $tag: $_said"
		git push -q --atomic "$remote" "HEAD:$base" "refs/tags/$tag" && break
		# Neither landed: the tag goes with the push it was made for.
		git tag -d "$tag" >/dev/null
	fi
	# Refused: when the default branch moved, rebased on it and pushed again; for anything else git said why.
	git fetch -q "$remote" "$base" || refuse "the push to $base was refused, and $base could not be fetched: try again"
	if git merge-base --is-ancestor "$remote/$base" HEAD; then
		refuse "the push to $base was refused: git says why above"
	fi
	echo "$base moved: $branch rebased on it again, and pushed again"
done
at=$(date +%s)
if [ -n "$me" ]; then
	status_set "$me" --arg p "$pushed" --argjson at "$at" '.pushed = $p | .pushed_at = $at'
	state_set "$me" working "pushed $(short "$pushed") to $base, waits for its run"
fi
echo "pushed $(short "$pushed") to $base"
[ -z "$tag" ] || echo "tagged $(short "$pushed") $tag on $remote"
# The issue's branch, done with: its code review and QA read it on the remote.
if [ -n "$(git ls-remote "$remote" "refs/heads/$branch" 2>/dev/null)" ]; then
	if git push -q "$remote" --delete "$branch"; then
		echo "deleted $branch on $remote"
	else
		echo "could not delete $branch on $remote: delete it with git push $remote --delete $branch" >&2
	fi
fi
echo "next: sh \"$here/main-ci.sh\" $pushed --wait, in the background"
