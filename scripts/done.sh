#!/bin/sh
# Ends this session's work: its state becomes done (no color) and the plugin removes the session soon after,
# with its worktree. The conversation stays: `claude --resume` finds it.
# A developer that pushed its work to the default branch (push.sh), or merged its pull request (merge.sh), tells
# the tech lead first, "pushed as <sha>" or "merged as #<pr>" (comment.sh --fyi): the plugin wakes the tech lead with
# it, as with any comment written to it.
#   done.sh "<how it ended, one line>"
set -eu

detail=${1:?how it ended}
me=${CLAUDE_CODE_SESSION_ID:?run it from the session}
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/session-dir.sh
. "$here/session-dir.sh"
for lock in "$team_state"/repos/*/checkout; do
	[ -f "$lock" ] || continue
	[ "$(sed -n 1p "$lock")" != "$me" ] || {
		echo "you still hold the main checkout: checkout-scheduler.sh checkout-release first" >&2
		exit 1
	}
done
# A QA agent ends only with its outcome recorded, or its developer would wait on it forever.
if [ "$(jq -r '.role // ""' "$sessions_dir/$me/status" 2>/dev/null)" = qa ]; then
	issue=$(jq -r '.issue // ""' "$sessions_dir/$me/status")
	repo=$(jq -r '.repo // ""' "$sessions_dir/$me/status" | tr '/' '_')
	case "$(cut -f1 "$team_state/repos/$repo/qa/$issue" 2>/dev/null)" in
	pass | fail) ;;
	*)
		echo "record the outcome first: qa.sh pass $issue or qa.sh fail $issue" >&2
		exit 1
		;;
	esac
fi
if [ "$(jq -r '.role // ""' "$sessions_dir/$me/status" 2>/dev/null)" = dev ]; then
	issue=$(jq -r '.issue // ""' "$sessions_dir/$me/status")
	# The last of the two: each script leaves the other's record out of the status.
	merged=$(jq -r '.merged // ""' "$sessions_dir/$me/status")
	pushed=$(jq -r '.pushed // ""' "$sessions_dir/$me/status")
	how=""
	[ -z "$pushed" ] || how="pushed as ${pushed%"${pushed#???????}"}"
	[ -z "$merged" ] || how="merged as #$merged"
	if [ -n "$issue" ] && [ -n "$how" ]; then
		echo "$how" | sh "$here/comment.sh" "$issue" "tech lead" --fyi >/dev/null ||
			echo "could not tell the tech lead '$how': tell it with comment.sh $issue \"tech lead\" --fyi" >&2
	fi
fi
state_set "$me" done "$(printf '%s' "$detail" | tr '\n' ' ')"
echo "done: this session goes away in a few minutes"
