#!/bin/sh
# The developer merges the pull request of its issue, one that carries the label pr, once everything holds for its
# current head:
#   - the code review and the QA its issue's labels ask for passed it, neither recorded before the issue's latest
#     `## Technical decisions` (check_passes, passes.sh);
#   - every check of the pull request is green. Checks take a moment to start: with none reported yet it waits for
#     them, looking again every 10 seconds for up to 5 minutes (MERGE_CHECKS_WAIT, in minutes), and only a pull
#     request on which no check starts by then counts as having none, so a merge in its first seconds never skips
#     them.
# An issue without the label pr is refused: it is pushed to the default branch (push.sh).
# The method is the one the repository's own instructions ask for (--rebase, --squash); without one, a merge
# commit when the repository allows it, else the method it allows.
# When gh pr merge fails, the merge may have landed all the same (GitHub failing to answer during an incident):
# its merge commit says so (merge_commit_of, repo.sh), and it goes on as after a merge. With none it fails, with
# gh's error. Once merged, the pull request's branch is deleted on the remote, through GitHub's API (delete_branch,
# repo.sh), only when the pull request comes from this repository (isCrossRepository false): a fork's branch is the
# fork's, and a branch of ours with its name is not the one merged. When the deletion fails, one line says the work
# is on the branch it merged into at the merge commit, and how to delete the branch.
# The session's status keeps the pull request merged: done.sh tells the tech lead, main-ci.sh says how its run went.
# Then run main-ci.sh <pr> --wait in the background: it follows the CI and deploy of the merge commit.
#   merge.sh <pr> [--merge|--rebase|--squash] [--tag <name>]
#   --tag <name>   tags the merge commit <name> right after the merge (a release's v<version>, when the repository's
#                  instructions ask for one) and pushes the tag, through the repository's pre-push hook. The tag is
#                  annotated, its message its name, and signed where the account's git signs tags. One that exists
#                  already refuses the merge; one that cannot be pushed leaves the merge, and says how to push it.
set -eu

usage() {
	echo "usage: merge.sh <pr> [--merge|--rebase|--squash] [--tag <name>]" >&2
	exit 2
}
pr=${1:?pull request number}
case "$pr" in *[!0-9]*) usage ;; esac
shift
asked=""
tag=""
while [ $# -gt 0 ]; do
	case "$1" in
	--merge | --rebase | --squash)
		asked=$1
		shift
		;;
	--tag)
		tag=${2:?name of the tag}
		shift 2
		;;
	*) usage ;;
	esac
done
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/repo.sh
. "$here/repo.sh"
# shellcheck source=scripts/passes.sh
. "$here/passes.sh"
# shellcheck source=scripts/rest.sh
. "$here/rest.sh"
me=${CLAUDE_CODE_SESSION_ID:-}
refuse() {
	echo "NOT MERGED: $1" >&2
	exit 1
}
short() { printf '%s' "${1%"${1#???????}"}"; }

remote=$(repo_remote) || exit 1
method=$(merge_method "$asked")

info=$(gh pr view "$pr" --json headRefOid,headRefName,baseRefName,state,mergeable,closingIssuesReferences,isCrossRepository)
[ "$(printf '%s' "$info" | jq -r .state)" = OPEN ] || refuse "#$pr is not open"
head=$(printf '%s' "$info" | jq -r .headRefOid)
branch=$(printf '%s' "$info" | jq -r .headRefName)
base=$(printf '%s' "$info" | jq -r .baseRefName)
issue=$(printf '%s' "$info" | jq -r '.closingIssuesReferences[0].number // empty')
[ -n "$issue" ] || issue=$(jq -r '.issue // empty' "$sessions_dir/${me:-none}/status" 2>/dev/null || true)
[ -n "$issue" ] || refuse "#$pr closes no issue and this session has none: write Closes #<issue> in its description"

case "$(sh "$here/mode.sh" of "$issue" 2>/dev/null || true)" in
pr) ;;
trunk) refuse "issue #$issue does not carry the label pr: push it to $base with push.sh $issue" ;;
*) refuse "could not read the labels of #$issue: try again" ;;
esac
check_passes "$issue" "$head"
[ "$(printf '%s' "$info" | jq -r .mergeable)" != CONFLICTING ] ||
	refuse "#$pr conflicts with $base: bring $base into your branch the way the repository's instructions say (a merge when they say nothing, a rebase with a force push of your own branch only where they ask for it), push, and start over: the new head needs its code review and its QA again, where the issue carries them"
[ -z "$tag" ] || [ -z "$(git ls-remote "$remote" "refs/tags/$tag" 2>/dev/null)$(git tag -l "$tag")" ] ||
	refuse "the tag $tag exists already"
# With no check reported yet, they may not have started: looked at again until some are, for up to 5 minutes.
minutes=${MERGE_CHECKS_WAIT:-5}
end=$(($(date +%s) + minutes * 60))
told=""
while :; do
	got=0
	bad=$(checks_not_green "$pr") || got=$?
	[ "$got" -eq 2 ] && [ "$(date +%s)" -lt "$end" ] || break
	[ -n "$told" ] || echo "no checks reported on #$pr yet: waiting for them to start, up to $minutes minutes"
	told=1
	sleep 10 || true
done
case "$got" in
0) [ -z "$bad" ] || refuse "checks not green: $bad" ;;
2) echo "no check started on #$pr in $minutes minutes: it has none" ;;
*) refuse "could not read the checks of #$pr: ${bad:-no answer}" ;;
esac

# Only the head that was reviewed and checked: a push in between makes GitHub refuse the merge.
failed=0
gh pr merge "$pr" "--$method" --match-head-commit "$head" || failed=$?
unread=""
sha=$(merge_commit_of "$pr" "$base" "$head") || unread=yes
if [ -z "$sha" ]; then
	[ "$failed" -eq 0 ] || exit "$failed"
	# A merge queue, or GitHub failing to say how the merge went.
	what="GitHub has not merged #$pr"
	[ -z "$unread" ] || what="the merge commit of #$pr could not be read"
	refuse "gh pr merge answered, but $what: look at it there, and once it is merged delete its branch${tag:+, tag its merge commit $tag, push the tag} and go on with main-ci.sh $pr --wait"
fi
if [ "$failed" -eq 0 ]; then
	echo "merged #$pr to $base ($method)"
else
	echo "merged #$pr to $base ($method): gh pr merge failed, but the merge landed"
fi
if [ -n "$me" ]; then
	status_set "$me" --argjson pr "$pr" '.merged = $pr | del(.pushed) | del(.pushed_at)'
	state_set "$me" working "merged #$pr to $base, waits for its run"
fi
code=0
if [ -n "$tag" ]; then
	git fetch -q "$remote" "$base" || true
	if ! git tag -m "$tag" "$tag" "$sha"; then
		echo "#$pr is merged, but its merge commit $sha is not tagged $tag: git says why above; tag it and push the tag yourself" >&2
		code=1
	elif git push -q "$remote" "refs/tags/$tag"; then
		echo "tagged $(short "$sha") $tag on $remote"
	else
		echo "#$pr is merged, but its tag $tag is not pushed: git says why above; push it with git push $remote refs/tags/$tag" >&2
		code=1
	fi
fi
[ "$(printf '%s' "$info" | jq -r .isCrossRepository)" != false ] || delete_branch "$remote" "$branch" "$sha" "$base"
echo "next: sh \"$here/main-ci.sh\" $pr --wait, in the background"
exit "$code"
