#!/bin/sh
# The auto mode rule that lets the developers push their issue's work to the default branch with push.sh, in the
# user settings of the Claude Code account it runs in: ${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json, its
# autoMode.allow. Claude Code's auto mode classifier reads autoMode only there (or in managed settings), never in
# a project's settings, and a plugin cannot set it.
#   automode.sh check
#       prints one line when the account's autoMode.allow lacks the rule and the user was never asked about it
#       for this account, with the rule and what to do; nothing otherwise
#   automode.sh asked yes|no
#       records the user's answer for this account, in the team's state, so it is asked once
#   automode.sh add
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
# The user's answer, one file per account, named after its config folder (as the plan usage, dispatch.sh).
answer_file="$team_state/automode-asked/$(printf '%s' "$config" | tr '/' '_')"
rule="Pushing to the default branch of the repository you are working in with the team plugin's push.sh (scripts/push.sh in the team plugin's folder) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed."

# has_rule: whether the account's autoMode.allow holds the rule. A missing or unreadable file does not.
has_rule() {
	[ -f "$settings" ] &&
		jq -e --arg r "$rule" '(.autoMode.allow // []) | any(.[]; . == $r)' "$settings" >/dev/null 2>&1
}

check() {
	[ ! -s "$answer_file" ] || return 0
	has_rule && return 0
	echo "$settings lacks the auto mode rule that lets the developers push with push.sh: \"$rule\". Ask the user whether to add it, then: automode.sh asked yes|no"
}

asked() {
	case "${1:-}" in yes | no) ;; *)
		echo "usage: automode.sh asked yes|no" >&2
		exit 2
		;;
	esac
	mkdir -p "$(dirname "$answer_file")"
	printf '%s\n' "$1" >"$answer_file.$$"
	mv "$answer_file.$$" "$answer_file"
	echo "auto mode rule, account $config: the user's answer is recorded ($1)"
}

add() {
	if has_rule; then
		echo "$settings already has the auto mode rule for push.sh"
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
		echo "the auto mode rule for push.sh is now in $settings"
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
*)
	echo "usage: automode.sh check | asked yes|no | add" >&2
	exit 2
	;;
esac
