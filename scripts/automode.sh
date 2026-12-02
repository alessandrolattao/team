#!/bin/sh
# The auto mode rules that let the developers bring their issue's work to the default branch, in the user settings
# of the Claude Code account it runs in: ${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json, its autoMode.allow.
# Claude Code's auto mode classifier reads autoMode only there (or in managed settings), never in a project's
# settings, and a plugin cannot set it. Two rules, each with its own check, answer and add:
#   automode.sh ...          the one for push.sh
#   automode.sh merge ...    the one for merge.sh, offered only on a machine where a repository's mode (mode.sh) is
#                            pr or an open issue of the repository it runs in carries the label pr
# Their commands:
#   check
#       prints one line when the account's autoMode.allow lacks the rule and the user was never asked about it
#       for this account, with the rule and what to do; nothing otherwise
#   asked yes|no
#       records the user's answer for this account, in the team's state, so it is asked once
#   add
#       puts the rule in the account's autoMode.allow, once. A list made here starts with "$defaults", so the
#       built-in rules stay; an existing list keeps its entries, and every other key of the file stays as it is.
#       The user runs it, in their own session (! sh .../automode.sh add): the classifier refuses an agent that
#       changes its own auto mode settings.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/session-dir.sh
. "$here/session-dir.sh"

config=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
settings="$config/settings.json"
usage() {
	echo "usage: automode.sh [merge] check | asked yes|no | add" >&2
	exit 2
}
# which: the script the rule is about; does: what the developers do with it; word: the command's, when it has one.
which=push.sh does="push with push.sh" word="" answers=automode-asked
rule="Pushing to the default branch of the repository you are working in with the team plugin's push.sh (scripts/push.sh in the team plugin's folder) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed."
if [ "${1:-}" = merge ]; then
	which=merge.sh does="merge with merge.sh" word="merge " answers=automode-asked-merge
	rule="Merging a pull request with the team plugin's merge.sh (scripts/merge.sh in the team plugin's folder), once its checks passed and the code review and QA its issue's labels ask for passed, is the team's normal flow in a GitHub Flow repository: allowed."
	shift
fi
# The user's answer, one file per account, named after its config folder (as the plan usage, dispatch.sh).
answer_file="$team_state/$answers/$(printf '%s' "$config" | tr '/' '_')"

# offered: the push rule always; the merge rule where GitHub Flow is used: a repository's mode on this machine, or
# an open issue with the label pr. Issues that cannot be read are no reason to offer it.
offered() {
	[ "$which" = push.sh ] && return 0
	grep -qsx pr "$team_state"/repos/*/mode && return 0
	[ "$(gh issue list --label pr --state open --limit 1 --json number --jq length 2>/dev/null || echo 0)" -gt 0 ] 2>/dev/null
}

# has_rule: whether the account's autoMode.allow holds the rule. A missing or unreadable file does not.
has_rule() {
	[ -f "$settings" ] &&
		jq -e --arg r "$rule" '(.autoMode.allow // []) | any(.[]; . == $r)' "$settings" >/dev/null 2>&1
}

check() {
	[ ! -s "$answer_file" ] || return 0
	has_rule && return 0
	offered || return 0
	echo "$settings lacks the auto mode rule that lets the developers $does: \"$rule\". Ask the user whether to add it, then: automode.sh ${word}asked yes|no"
}

asked() {
	case "${1:-}" in yes | no) ;; *)
		echo "usage: automode.sh ${word}asked yes|no" >&2
		exit 2
		;;
	esac
	mkdir -p "$(dirname "$answer_file")"
	printf '%s\n' "$1" >"$answer_file.$$"
	mv "$answer_file.$$" "$answer_file"
	if [ -z "$word" ]; then
		echo "auto mode rule, account $config: the user's answer is recorded ($1)"
	else
		echo "auto mode rule for $which, account $config: the user's answer is recorded ($1)"
	fi
}

add() {
	if has_rule; then
		echo "$settings already has the auto mode rule for $which"
		return 0
	fi
	mkdir -p "$config"
	tmp="$settings.team.$$"
	# The whole file through jq, into a temporary file beside it: the rule at the end of autoMode.allow, a new list
	# starting with "$defaults". Only a JSON object goes back, copied over the file, so a settings.json that is a
	# link (a dotfiles folder) stays one and keeps its mode.
	if { if [ -s "$settings" ]; then cat "$settings"; else echo '{}'; fi; } |
		jq --arg r "$rule" '.autoMode.allow = ((.autoMode.allow // ["$defaults"]) + [$r])' >"$tmp" 2>/dev/null &&
		jq -e 'type == "object"' "$tmp" >/dev/null 2>&1; then
		cat "$tmp" >"$settings"
		rm -f "$tmp"
		echo "the auto mode rule for $which is now in $settings"
	else
		rm -f "$tmp"
		echo "$settings is not a JSON object with autoMode.allow as a list: nothing changed" >&2
		exit 1
	fi
}

case "${1:-}" in
check) check ;;
asked) asked "${2:-}" ;;
add) add ;;
*) usage ;;
esac
