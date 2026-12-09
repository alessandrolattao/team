# Sourced by the scripts: the repository they run in (its main checkout or a worktree), the names of its
# sessions, and a few counts.
# shellcheck shell=sh disable=SC2034 # the variables are used by the scripts that source this file

_here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/session-dir.sh
. "${scripts:-$_here}/session-dir.sh"

# When gh cannot resolve it (no network, no login, not a repository), the script stops here, before any state is
# read or written: with no repository its key would be empty, and every path of its state folder repos//...
repo_full=$(gh repo view --json nameWithOwner --jq .nameWithOwner) || repo_full=""
[ -n "$repo_full" ] || {
	echo "${0##*/}: the GitHub repository of $PWD cannot be resolved (gh repo view failed): stopped before reading or writing any state" >&2
	exit 1
}
repo_short=${repo_full#*/}
repo_key=$(printf '%s' "$repo_full" | tr '/' '_')
repo_dir="$team_state/repos/$repo_key"
# The main checkout, from any worktree of it.
root=$(cd "$(git rev-parse --git-common-dir)/.." && pwd)
# The developers' worktrees: beside the main checkout, <parent of the main checkout>/<repo folder>.worktrees/<branch>
# (start-dev.sh), so a tool run in the main checkout that walks its tree never reaches them. Older ones, under the
# main checkout's .claude/worktrees/, stay there until their issue ends.
worktrees="$root.worktrees"
mkdir -p "$repo_dir"

# is_worktree <folder>: whether the folder is a developer's worktree, beside the main checkout or an older one
# under it.
is_worktree() {
	case "$1" in
	"$worktrees/"* | "$root/.claude/worktrees/"*) return 0 ;;
	esac
	return 1
}

# agents_here: the agent list (claude agents --json --all) of the sessions started in the main checkout, an older
# worktree under it included, or in a worktree beside it. --cwd takes one folder, and the CLI matches a session in
# <main checkout>/.claude/worktrees/<x> by the main checkout but any other by its own cwd: the main checkout's
# listing has the older worktrees' sessions, and only the second one has those beside it.
agents_here() {
	{
		claude agents --json --all --cwd "$root" 2>/dev/null || echo '[]'
		claude agents --json --all --cwd "$worktrees" 2>/dev/null || echo '[]'
	} | jq -s 'add // []' 2>/dev/null || echo '[]'
}

# base_branch: the default branch, asked once.
base_branch() {
	[ -s "$repo_dir/base" ] || gh repo view --json defaultBranchRef --jq .defaultBranchRef.name >"$repo_dir/base"
	cat "$repo_dir/base"
}

# repo_of_url <url>: the <owner>/<name> a git remote's URL names, in its SSH (git@<host>:<owner>/<name>,
# ssh://git@<host>/<owner>/<name>) or HTTPS (https://<host>/<owner>/<name>) form, with or without .git.
repo_of_url() {
	printf '%s\n' "$1" | sed -e 's#/*$##' -e 's#\.git$##' -e 's#^.*[:/]\([^:/]*/[^:/]*\)$#\1#'
}

# repo_remote: the name of the git remote whose fetch URL is $repo_full, the repository gh resolves here (its
# default, gh repo set-default), whatever it is called: every fetch, pull and remote branch the scripts, the
# briefs and the hooks module read goes through it. The URL matches on <owner>/<name> alone, so a host from
# ~/.ssh/config does too; the first such remote, when several are. Written in the repository's state folder,
# `remote`, for the hooks module. With none it says which repository and how to add the remote, and fails.
repo_remote() {
	for _r in $(git -C "$root" remote); do
		_url=$(git -C "$root" remote get-url "$_r" 2>/dev/null) || continue
		[ "$(lower "$(repo_of_url "$_url")")" = "$(lower "$repo_full")" ] || continue
		[ "$(cat "$repo_dir/remote" 2>/dev/null)" = "$_r" ] || {
			printf '%s\n' "$_r" >"$repo_dir/remote.$$"
			mv "$repo_dir/remote.$$" "$repo_dir/remote"
		}
		echo "$_r"
		return 0
	done
	rm -f "$repo_dir/remote"
	_web=$(gh repo view --json url --jq .url 2>/dev/null) || _web="https://github.com/$repo_full"
	echo "no git remote of $root points to $repo_full, the repository gh works on here: add it with git -C $root remote add ${repo_full%%/*} $_web.git, then run this again" >&2
	return 1
}

# in_base <commit> [branch]: whether the commit is in the branch, the default branch when none is named, as
# the repository's remote (repo_remote) has it now: <remote>/<branch>, fetched first. Fails when it is not, or
# when the fetch fails. With no such remote it ends the script, saying why: called as a command, never in $(...).
in_base() {
	_branch=${2:-$(base_branch)}
	_remote=$(repo_remote) || exit 1
	git fetch -q "$_remote" "$_branch" 2>/dev/null &&
		git merge-base --is-ancestor "$1" "$_remote/$_branch" 2>/dev/null
}

# read_only: the line that says the user cannot write on $repo_full (gh's viewerPermission is not ADMIN,
# MAINTAIN or WRITE), so nothing of the team's flow (labels, claims, pushes) goes through there; nothing when
# they can.
read_only() {
	_perm=$(gh repo view --json viewerPermission --jq .viewerPermission 2>/dev/null) || return 0
	case "$_perm" in
	ADMIN | MAINTAIN | WRITE) ;;
	*) echo "the user can only read $repo_full here, so the plugin's flow cannot run" ;;
	esac
}

# The names of the sessions, without counters, so an address never goes stale.
# Every name is "<repo> · <role> · <detail>", so the agent list keeps a project's sessions together; a
# developer's, a reviewer's and a QA agent's also say where the issue stands (its stage: in progress, in review).
tech_lead_name() { printf '%s · tech lead' "$repo_short"; }
dev_name() { printf '%s · dev #%s · %s%s' "$repo_short" "$1" "${3:+$3 · }" "$(short_title "$2")"; }
qa_name() { printf '%s · qa #%s · %s%s' "$repo_short" "$1" "${3:+$3 · }" "$(short_title "$2")"; }
review_name() { printf '%s · review #%s · %s%s' "$repo_short" "$1" "${3:+$3 · }" "$(short_title "$2")"; }
spike_name() { printf '%s · spike · %s' "$repo_short" "$1"; }
# short_title <title>: an issue title cut to about 40 characters at a word, without Markdown marks.
short_title() {
	printf '%s\n' "$1" | tr -d '`*_' | awk -v max=40 '{
		if (length($0) <= max) { print; exit }
		s = substr($0, 1, max); sub(/ [^ ]*$/, "", s); print s "…"; exit }'
}

# address_of <session-id>: how comments name the session: "tech lead", "dev #<n>", "review #<n>", "qa #<n>",
# "spike <topic>".
address_of() {
	jq -r 'if .role == "tech-lead" then "tech lead"
		elif .role == "dev" or .role == "review" or .role == "qa" then .role + " #" + (.issue | tostring)
		elif .role == "spike" then "spike " + (.topic // "")
		else "team" end' "$sessions_dir/$1/status" 2>/dev/null || echo team
}

# The main checkout's files (checkout-scheduler.sh), in the repository's state folder:
#   checkout              the lock: holder, since, branch, as-is (an empty line when taken otherwise), its minutes
#   checkout.queue        the waiting ones, one id per line, in the scheduler's order
#   checkout.queue.times  <id> TAB <when it joined> TAB <its minutes>, one line per waiting id
#   checkout.woken        the one the free checkout is kept for, and when it was woken
# The free checkout is kept for the one the scheduler chose for 5 minutes.
kept_s=300
# clock <epoch>: the time of day the checkout's lines show, 14:05.
clock() { date -d "@$1" +%H:%M 2>/dev/null || echo "$1"; }

# holder_shown: the main checkout's holder as `checkout-scheduler.sh checkout-status` and the board show it, "dev #42
# as-is (30m) since 14:05": as-is after its name when it got the checkout as it is, then its minutes (none in a lock of
# the previous version). Nothing when the checkout is free.
holder_shown() {
	_lock="$repo_dir/checkout"
	_id=$(sed -n 1p "$_lock" 2>/dev/null || true)
	[ -n "$_id" ] || return 0
	_shown=$(address_of "$_id")
	[ "$(sed -n 4p "$_lock")" != as-is ] || _shown="$_shown as-is"
	_m=$(sed -n 5p "$_lock")
	[ -z "$_m" ] || _shown="$_shown (${_m}m)"
	printf '%s since %s\n' "$_shown" "$(clock "$(sed -n 2p "$_lock")")"
}

# waiting_shown <session-id>: one waiting in the queue for the main checkout, with its minutes, "qa #3 (5m)"; without
# them for one the previous version queued.
waiting_shown() {
	_m=$(awk -F'\t' -v id="$1" '$1 == id { print $3; exit }' "$repo_dir/checkout.queue.times" 2>/dev/null)
	if [ -n "$_m" ]; then printf '%s (%sm)\n' "$(address_of "$1")" "$_m"; else address_of "$1"; fi
}

# kept_shown: "qa #3 until 14:10", while the free main checkout is kept for the one the scheduler chose; nothing
# otherwise. As checkout-scheduler.sh left it at its last run.
kept_shown() {
	[ -z "$(sed -n 1p "$repo_dir/checkout" 2>/dev/null)" ] || return 0
	_id=$(sed -n 1p "$repo_dir/checkout.woken" 2>/dev/null || true)
	_at=$(sed -n 2p "$repo_dir/checkout.woken" 2>/dev/null || true)
	case "$_at" in "" | *[!0-9]*) return 0 ;; esac
	[ -n "$_id" ] || return 0
	printf '%s until %s\n' "$(address_of "$_id")" "$(clock $((_at + kept_s)))"
}

# sessions_of <role> [issue]: the ids of this repository's sessions with that role (and issue), from
# their status files, alive or not.
sessions_of() {
	for f in "$sessions_dir"/*/status; do
		[ -f "$f" ] || continue
		jq -e --arg r "$1" --arg repo "$repo_full" --arg i "${2:-}" \
			'.role == $r and .repo == $repo and ($i == "" or (.issue | tostring) == $i)' "$f" >/dev/null 2>&1 || continue
		basename "$(dirname "$f")"
	done
}

# issue_of <number> <link>: the issue a comment belongs to. A comment on a pull request carries the pull
# request's number: the issue is the one it closes (remembered).
issue_of() {
	case "$2" in */pull/*) ;; *)
		echo "$1"
		return
		;;
	esac
	known="$repo_dir/pr-issue/$1"
	if [ ! -s "$known" ]; then
		mkdir -p "$repo_dir/pr-issue"
		n=$(gh pr view "$1" --json closingIssuesReferences --jq '.closingIssuesReferences[0].number // empty' 2>/dev/null || true)
		case "$n" in "" | *[!0-9]*) n="" ;; esac
		[ -z "$n" ] || echo "$n" >"$known"
	fi
	cat "$known" 2>/dev/null || echo "$1"
}

# thread_of <issue-or-pr>: the issue a number belongs to: the number itself, or the issue a pull request
# closes.
thread_of() {
	if gh pr view "$1" --json number >/dev/null 2>&1; then
		_closes=$(gh pr view "$1" --json closingIssuesReferences --jq '.closingIssuesReferences[0].number // empty' 2>/dev/null || true)
		[ -z "$_closes" ] || {
			echo "$_closes"
			return
		}
	fi
	echo "$1"
}

# alive <session-id>: its heartbeat (hooks/sessions.tsx, every minute) is at most 3 minutes old.
alive() {
	at=$(cat "$sessions_dir/$1/alive" 2>/dev/null || true)
	case "$at" in "" | *[!0-9]*) return 1 ;; esac
	[ $(($(date +%s) - at)) -le 180 ]
}

# running <session-id>: the agent list (agents_here) shows a process behind the session, idle between turns too. The
# list is read once per script, in $listing, the first time it is needed.
running() {
	[ -n "${listing:-}" ] || listing=$(agents_here)
	[ "$(printf '%s' "$listing" | jq -r --arg s "$1" '[.[] | select(.sessionId == $s and .status != null)] | length')" != 0 ]
}

# live <session-id>: the session is live as the dispatcher counts it: its heartbeat (alive), which an idle session
# can let pass 3 minutes, or a process behind it (running); and it is not done.
live() {
	{ alive "$1" || running "$1"; } && [ "$(jq -r .state "$sessions_dir/$1/status" 2>/dev/null)" != done ]
}

# merge_method [--merge|--rebase|--squash]: the method a merge in this repository uses (merge.sh). The one asked
# for, which the repository's own instructions name; without one, a merge commit when the repository allows it,
# else the method it allows. Fails on anything else.
merge_method() {
	case "${1:-}" in
	--merge | --rebase | --squash) echo "${1#--}" ;;
	"")
		allowed=$(gh api "repos/$repo_full" --jq '[if .allow_merge_commit then "merge" else empty end,
			if .allow_rebase_merge then "rebase" else empty end, if .allow_squash_merge then "squash" else empty end] | join(" ")' 2>/dev/null || true)
		case " $allowed " in
		*" merge "* | "  ") echo merge ;;
		*) echo "${allowed%% *}" ;;
		esac
		;;
	*) return 1 ;;
	esac
}

# checks_not_green <pr>: the pull request's checks that are not green, as "<name>: <state>, ...", nothing when every
# one is. With none reported (none started yet, or none at all) it prints nothing and returns 2. When they cannot
# be read it prints why and fails.
checks_not_green() {
	# gh exits non-zero for pending or failing checks too: only an answer that is not a list, other than "no
	# checks reported", is a failure to read them.
	err=$(mktemp)
	checks=$(gh pr checks "$1" --json state,name 2>"$err") || true
	if ! printf '%s' "$checks" | jq -e 'type == "array"' >/dev/null 2>&1; then
		if grep -qi 'no checks reported' "$err"; then
			rm -f "$err"
			return 2
		fi
		head -1 "$err"
		rm -f "$err"
		return 1
	fi
	rm -f "$err"
	[ "$(printf '%s' "$checks" | jq length)" -gt 0 ] || return 2
	printf '%s' "$checks" | jq -r '[.[] | select(.state != "SUCCESS" and .state != "SKIPPED" and .state != "NEUTRAL") | "\(.name): \(.state)"] | join(", ")'
}

# merge_commit_of <pr> <base> [head]: the commit a pull request was merged as, nothing while it is not merged. The
# one GitHub has; while GitHub has not marked a merge that landed (merge.sh), the commit of the branch it merges
# into whose second parent is the pull request's head: a squash or a rebase leaves none until GitHub marks it.
merge_commit_of() {
	_sha=$(gh pr view "$1" --json mergeCommit --jq '.mergeCommit.oid // empty') || return 1
	if [ -z "$_sha" ]; then
		_head=${3:-$(gh pr view "$1" --json headRefOid --jq .headRefOid 2>/dev/null || true)}
		if [ -n "$_head" ] && in_base "$_head" "$2"; then
			_sha=$(git rev-list --merges --parents "$_head..$(repo_remote)/$2" | awk -v h="$_head" '$3 == h { print $1 }' | tail -n 1)
		fi
	fi
	printf '%s' "$_sha"
}

# delete_branch <remote> <branch> <commit> <into>: deletes an issue's branch on the remote, done with once its work
# is on <into> (the default branch, or the branch a pull request merged into) at <commit> (pushed, or merged); its
# code review and its QA read it there. Through GitHub's REST API (rest, rest.sh: the script sources it), not a
# second git push, so the repository's pre-push hook runs once. The branch's name goes in the URL's path each part
# percent-encoded, its / kept: a # or a % in it (fix#12) never names another ref (fix). When the deletion fails, one
# line says the work is on <into> at <commit>, why it failed, and how to delete the branch.
delete_branch() {
	[ -n "$(git ls-remote "$1" "refs/heads/$2" 2>/dev/null)" ] || return 0
	_ref="repos/$repo_full/git/refs/heads/$(jq -rn --arg b "$2" '$b | split("/") | map(@uri) | join("/")')"
	if _said=$(rest -X DELETE "$_ref" 2>&1 >/dev/null); then
		echo "deleted $2 on $1"
	else
		echo "the work is on $4 at ${3%"${3#???????}"}, but $2 could not be deleted on $1 ($(printf '%s\n' "$_said" | head -1)): delete it with gh api -X DELETE $_ref" >&2
	fi
}

# inbox_dir <owner/name>: the inbox of another repository's tech leads, for what belongs on none of its issues.
inbox_dir() { printf '%s/inbox/%s' "$team_data" "$(printf '%s' "${1:-$repo_full}" | tr '/' '_')"; }

# lower <text>: the text in lower case (owner/name compares without case, as on GitHub).
lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

# is_repo_name <text>: whether the text names a repository as <owner>/<name> and nothing more (the scripts
# write under repos/<owner>/<name>/issues).
is_repo_name() { printf '%s\n' "$1" | grep -Eqx '[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+'; }

# On another repository a tech lead reads and writes issues and comments, never its code (the tech lead skill).
# What it writes there is signed with this repository, `<!-- team · tech lead of <this repository> -->`, so
# that repository's dispatcher wakes its own tech lead with it.
signer_elsewhere="tech lead of $repo_full"
# may_write_elsewhere <session-id> <owner/name>: exits 2, saying why, unless the session is a tech lead and
# the repository is another one, named <owner>/<name> and nothing more (is_repo_name). Called as a command,
# never in $(...): it ends the script.
may_write_elsewhere() {
	is_repo_name "$2" || {
		echo "--repo takes a repository as <owner>/<name>, not '$2'" >&2
		exit 2
	}
	[ "$(jq -r '.role // ""' "$sessions_dir/$1/status" 2>/dev/null || true)" = tech-lead ] || {
		echo "only a tech lead writes on another repository: write to your tech lead on the issue (comment.sh <n> \"tech lead\")" >&2
		exit 2
	}
	[ "$(lower "$2")" != "$(lower "$repo_full")" ] || {
		echo "--repo names another repository: inside $repo_full write without it" >&2
		exit 2
	}
}

# backlog_open: open issues assigned to the user without "ready for development".
backlog_open() {
	gh issue list --assignee @me --state open --limit 500 --search '-label:"ready for development"' --json number --jq length 2>/dev/null || echo 0
}

# questions_list: the user's open issues that wait on an answer (label question), one number per line.
# Through the REST list: a search with a label and an assignee lags behind a label just removed.
questions_list() {
	login=$(gh api user --jq .login 2>/dev/null) || return 0
	gh api --paginate "repos/$repo_full/issues?labels=question&assignee=$login&state=open&per_page=100" \
		--jq '.[] | select(.pull_request == null) | .number' 2>/dev/null || true
}
