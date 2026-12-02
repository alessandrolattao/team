# Sourced by push.sh and merge.sh, after repo.sh: what an issue's work needs before it reaches the default branch,
# whichever way it goes there. `refuse <why>`, which stops the script, and `here` are theirs.
# shellcheck shell=sh disable=SC2154 # here and repo_dir come from the script that sources this file

# check_passes <issue> <head>: refuses the head unless
#   - the code review passed it, when the issue carries the label review (review.sh): without it, the work goes
#     with no code review;
#   - the QA passed it, when the issue carries the label qa (qa.sh);
#   - neither was recorded before the issue's latest `## Technical decisions` comment (read only for an issue
#     with one of the two labels).
# The review and QA records are keyed by the issue, with the pushed head of its branch they are about.
check_passes() {
	_issue=$1
	_head=$2
	_review=$(sh "$here/review.sh" needed "$_issue" 2>/dev/null || true)
	case "$_review" in
	yes)
		[ "$(cut -f1 "$repo_dir/review/$_issue" 2>/dev/null || true)" = "$_head" ] ||
			refuse "issue #$_issue carries the label review and the code review has not passed the current head: push it, then review.sh request $_issue"
		;;
	no) ;;
	*) refuse "could not read the labels of #$_issue: try again" ;;
	esac
	_qa=$(sh "$here/qa.sh" needed "$_issue" 2>/dev/null || true)
	case "$_qa" in
	yes | no) ;;
	*) refuse "could not read the labels of #$_issue: try again" ;;
	esac
	# A review or a QA pass recorded before the issue's latest `## Technical decisions` checked older decisions. An
	# issue with neither a code review nor a QA has nothing to check against them: its comments are not read.
	_decided=""
	if [ "$_review" = yes ] || [ "$_qa" = yes ]; then
		_decided=$(gh issue view "$_issue" --json comments \
			--jq '[.comments[] | select(.body | startswith("## Technical decisions")) | .createdAt] | max // empty' 2>/dev/null) ||
			refuse "could not read the comments of #$_issue: try again"
	fi
	if [ "$_review" = yes ] && before_decisions "$(cut -f2 "$repo_dir/review/$_issue")"; then
		refuse "the decisions changed after the code review: review.sh request $_issue"
	fi
	if [ "$_qa" = yes ]; then
		[ "$(cut -f1,2 "$repo_dir/qa/$_issue" 2>/dev/null || true)" = "pass	$_head" ] ||
			refuse "issue #$_issue carries the label qa and the QA has not passed this head: qa.sh request $_issue"
		if before_decisions "$(cut -f3 "$repo_dir/qa/$_issue")"; then
			refuse "the decisions changed after the QA: qa.sh request $_issue"
		fi
	fi
}

# before_decisions <recorded time>: succeeds when the latest decisions ($_decided) are newer than it. The times are
# UTC in GitHub's own format, so they compare as text; a record of an older version, with no time, is older than
# any decision.
before_decisions() {
	[ -n "$_decided" ] || return 1
	case "$1" in
	[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z) ;;
	*) return 0 ;;
	esac
	jq -n -e --arg at "$1" --arg decided "$_decided" '$decided > $at' >/dev/null
}
