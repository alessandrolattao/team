#!/bin/sh
# After a developer pushes (push.sh) or merges (merge.sh): follows the CI and deploy runs of the commit it pushed
# to the default branch, or of its pull request's merge commit, until they finish, so it knows whether its change is
# deployed. It opens nothing and stops nobody: the default branch goes red for many reasons, most of them someone
# else's. When it is red the developer reads the failed runs: its own failure it fixes with a new commit, or
# reverts, and tells the tech lead; anyone else's it tells the tech lead, and its work is over.
#   main-ci.sh <sha> [--wait]   the runs of the pushed commit; --wait: until they all end (45 min)
#   main-ci.sh <pr> [--wait]    the runs of the pull request's merge commit, the same way. A number of up to 6
#                               digits is a pull request, anything else a commit
# Its answer: GREEN or NO CI (exit 0), RED (exit 1); without --wait, PENDING while runs still go (exit 0).
# With --wait, exit 0 comes only with an answer that ends the developer's wait. When it stops before the runs
# end it says so, and the developer runs it again: PENDING at its time limit (exit 3), INTERRUPTED when a
# signal stops it, as a restart of the session or a kill (exit 4).
# Every answer names the branch, and everything below is about it: the default branch, or the one the pull request
# merged into (the default branch when it cannot be read). In the developer's session it also goes into its state,
# which the board shows ("pushed abc1234 to main, its run green", "merged #50 to main, its run green"); an
# INTERRUPTED one does not.
# Every workflow that runs on the commit counts; a cancelled one (superseded by a newer push) does not, and
# when all of them were, the newest commit of the branch, which holds the change, is followed instead, with or
# without --wait: the answer is then that commit's (PENDING while its runs go). A commit whose runs were all
# cancelled is never GREEN.
# A repository with no workflow that runs on a push gets NO CI at once, without waiting: the work ends with the
# push or the merge, as with GREEN. With --wait, so does a commit with no run 5 minutes after the push or the
# merge, whatever the workflow files say (a push trigger whose filters leave this push out): none will start. The
# same holds for the newest commit it follows once every run of the commit was cancelled, 5 minutes after it
# started following it, even when that is near or past the end of the wait: each switch moves the end to 5 minutes
# after it when that is later.
# While GitHub has not marked a merge that landed (merge.sh says so), the merge commit is the branch's commit
# whose second parent is the pull request's head. A squash or a rebase leaves none: not merged, until GitHub
# marks it.
set -eu

what=${1:?the pushed commit, or the pull request merged}
case "$what" in
*[!0-9]* | ???????*) pr="" ;;
*) pr=$what ;;
esac
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/repo.sh
. "$here/repo.sh"
# The default branch is read from the repository's remote: with none, it stops here.
remote=$(repo_remote) || exit 1
me=${CLAUDE_CODE_SESSION_ID:-}
# first: the commit the runs of are followed; at: when it reached the branch, in seconds, so the 5 minutes never
# start before. way and its: how it reached it, as the answers say it.
if [ -n "$pr" ]; then
	base=$(gh pr view "$pr" --json baseRefName --jq '.baseRefName // empty' 2>/dev/null || true)
	[ -n "$base" ] || base=$(base_branch)
	first=$(merge_commit_of "$pr" "$base")
	[ -n "$first" ] || {
		echo "#$pr is not merged"
		exit 1
	}
	# GitHub's mergedAt, or, for a merge it has not marked, the merge commit's own date; now when neither can be read.
	at=$(gh pr view "$pr" --json mergedAt --jq '.mergedAt // empty | fromdate' 2>/dev/null || true)
	[ -n "$at" ] || at=$(git log -1 --format=%ct "$first" 2>/dev/null || true)
	way=merge its="#$pr" did="merged #$pr to $base" whole="$pr"
	fix="fix it with a new commit, or revert it, through a new pull request, and tell the tech lead"
else
	base=$(base_branch)
	first=""
	! in_base "$what" "$base" || first=$(git rev-parse --verify -q "$what^{commit}" || true)
	[ -n "$first" ] || {
		echo "$what is not on $base"
		exit 1
	}
	# As push.sh recorded it in this session's status; now when it recorded none for the commit.
	at=$(jq -r --arg s "$first" 'select(.pushed == $s) | .pushed_at // empty' "$sessions_dir/${me:-none}/status" 2>/dev/null || true)
	way=push its="your push" did="pushed ${first%"${first#???????}"} to $base" whole="$first"
	fix="fix it with a new commit, or revert it, and tell the tech lead"
fi
case "$at" in "" | *[!0-9]*) at=$(date +%s) ;; esac
sha=$first
short=${sha%"${sha#???????}"}
# said <how its run went>: the developer's state says it, after the commit pushed or the pull request merged;
# outside a session, nothing.
said() {
	[ -n "$me" ] && [ -f "$sessions_dir/$me/status" ] || return 0
	state_set "$me" working "$did, $1"
}

# runs: the runs of the commit followed; [] and a failure when they cannot be read.
runs() {
	gh run list --commit "$sha" --limit 50 --json status,conclusion,workflowName,url 2>/dev/null && return 0
	echo '[]'
	return 1
}
# push_trigger: whether the workflow file on stdin runs on a push. It prints "no" when its top-level on: surely
# has no push trigger, "push" otherwise: a push trigger, whatever its branch, tag and path filters (they are not
# interpreted), or a file it cannot read, so that NO CI comes only from knowing there is none. It reads on: in
# its three forms, on its own line or under it: a name (on: push), a list (on: [push, pull_request], or one item
# per line) and a map (on: with a push: key under it), comments and quotes left out. An event it cannot read as
# a name (an alias, a tag, a nested list) it cannot tell, so push. POSIX awk, with no extension of one awk.
push_trigger() {
	awk '
	BEGIN {
		q = sprintf("%c", 39)
		on = "^(on|\"on\"|" q "on" q ")[ \t]*:"
	}
	# bare: the text without its comment and its quotes.
	function bare(t, c) {
		if (substr(t, 1, 1) == "#") t = ""
		else if (match(t, /[ \t]#/)) t = substr(t, 1, RSTART - 1)
		sub(/^[ \t]+/, "", t)
		sub(/[ \t]+$/, "", t)
		c = substr(t, 1, 1)
		if (length(t) >= 2 && c == substr(t, length(t)) && (c == "\"" || c == q)) t = substr(t, 2, length(t) - 2)
		return t
	}
	# opens: whether t starts a list or a map in brackets.
	function opens(t, c) {
		c = substr(t, 1, 1)
		return c == "[" || c == "{"
	}
	# count: how many times the character ch is in t.
	function count(t, ch, n, i) {
		n = 0
		while ((i = index(t, ch)) > 0) {
			n++
			t = substr(t, i + 1)
		}
		return n
	}
	# flow: whether push is in the list or the map in brackets that starts with t, on line at, read over the
	# lines after it up to its closing bracket.
	function flow(t, at, o, c) {
		o = substr(t, 1, 1)
		c = (o == "[") ? "]" : "}"
		while (count(t, o) > count(t, c) && at < lines) t = t " " bare(line[++at])
		return match(" " t " ", /[^A-Za-z0-9_]push[^A-Za-z0-9_]/) ? "push" : "no"
	}
	# event: whether this event, read as a name, is push or one it cannot tell.
	function event(e) {
		return e == "push" || e !~ /^[a-z_]+$/
	}
	# trigger: the answer for the first top-level on: of the file; push with none.
	function trigger(at, r, v, i, child, item, depth, indent, listed, events, push, e) {
		for (at = 1; at <= lines; at++) {
			r = line[at]
			sub(/[ \t]+$/, "", r)
			if (!match(r, on)) continue
			v = substr(r, RLENGTH + 1)
			if (v != "" && v !~ /^[ \t]/) continue
			v = bare(v)
			if (opens(v)) return flow(v, at)
			if (v != "") return event(v) ? "push" : "no"
			# Under on:, a list or a map in brackets, or, at its first indentation, the items of a list or the
			# keys of a map, as its first line says. In a map, a list written there, at the indentation of its key
			# (schedule: then - cron: ...), belongs to that key: its items are not events.
			indent = -1
			events = 0
			push = 0
			for (i = at + 1; i <= lines; i++) {
				child = line[i]
				item = bare(child)
				if (item == "") continue
				if (child !~ /^[ \t]/ && substr(child, 1, 1) != "-") break
				r = child
				sub(/^[ \t]+/, "", r)
				depth = length(child) - length(r)
				if (indent < 0) {
					indent = depth
					listed = substr(item, 1, 1) == "-"
					if (opens(item)) return flow(item, i)
				}
				if (depth != indent || (substr(item, 1, 1) == "-") != listed) continue
				if (listed) e = bare(substr(item, 2))
				else {
					e = item
					sub(/:.*/, "", e)
					e = bare(e)
				}
				events++
				if (event(e)) push = 1
			}
			return (events == 0 || push) ? "push" : "no"
		}
		return "push"
	}
	# The lines of the file, as YAML reads them: a CR ends one too, alone or before the LF.
	{
		r = $0
		sub(/\r$/, "", r)
		while ((i = index(r, "\r")) > 0) {
			line[++lines] = substr(r, 1, i - 1)
			r = substr(r, i + 1)
		}
		line[++lines] = r
	}
	END { print trigger() }
	'
}
# push_workflow: whether an active workflow file of the repository (.github/workflows/*) runs on a push: its
# on: on the branch has a push trigger, whatever its filters (push_trigger). GitHub's dynamic
# workflows (Pages build, CodeQL default setup, Dependabot, Copilot) have no file and do not count. A read
# that fails counts as such a workflow: NO CI comes only from knowing there is none.
push_workflow() {
	workflows=$(gh workflow list --limit 1000 --json id,path,state 2>/dev/null) || return 0
	ids=$(printf '%s' "$workflows" | jq -r '.[] | select(.state == "active" and (.path | startswith(".github/workflows/"))) | .id' 2>/dev/null) || return 0
	for id in $ids; do
		yaml=$(gh workflow view "$id" --yaml --ref "$base" 2>/dev/null) || return 0
		[ "$(printf '%s\n' "$yaml" | push_trigger 2>/dev/null)" = no ] || return 0
	done
	return 1
}
superseded() {
	[ "$(printf '%s' "$1" | jq '[.[] | select(.conclusion != "cancelled")] | length')" -eq 0 ] &&
		[ "$(printf '%s' "$1" | jq length)" -gt 0 ]
}
# no_run, with --wait: NO CI, and the end, when the runs of the commit followed were read ($seen, $list) and
# there are none 5 minutes after $since: none will start. Runs that cannot be read are not known to be none.
no_run() {
	[ -n "$seen" ] && [ "$(printf '%s' "$list" | jq length)" -eq 0 ] && [ "$(date +%s)" -ge $((since + 300)) ] || return 0
	if [ "$sha" = "$first" ]; then
		echo "NO CI $base ${sha%"${sha#???????}"}: no workflow run started for this $way"
	else
		echo "NO CI $base ${sha%"${sha#???????}"}: the $way's runs were cancelled and the newest commit started none"
	fi
	said "no CI"
	exit 0
}

# The wait's own pause, a sleep in the background so that a signal stops it at once; stopped with the wait.
nap=""
pause() {
	sleep 60 &
	nap=$!
	wait "$nap" || true
	nap=""
}
interrupted() {
	[ -z "$nap" ] || kill "$nap" 2>/dev/null || true
	echo "INTERRUPTED $base ${sha%"${sha#???????}"}: run main-ci.sh $whole --wait again"
	exit 4
}
[ "${2:-}" != --wait ] || trap interrupted HUP INT TERM

if ! push_workflow; then
	echo "NO CI $base $short: no workflow runs on $base"
	said "no CI"
	exit 0
fi

if [ "${2:-}" = --wait ]; then
	minutes=${MAIN_CI_WAIT:-45}
	end=$(($(date +%s) + minutes * 60))
	# since: when the 5 minutes for a first run of the commit followed start: the push or the merge for the
	# commit it brought, the moment it starts following it for a newer one.
	since=$at
	while [ "$(date +%s)" -lt "$end" ]; do
		seen=yes
		list=$(runs) || seen=""
		if superseded "$list"; then
			newest=$(git ls-remote "$remote" "refs/heads/$base" | cut -f1)
			if [ "$newest" != "$sha" ]; then
				since=$(date +%s)
				# Its 5 minutes may end past the limit: the wait goes on until they do.
				[ $((since + 300)) -le "$end" ] || end=$((since + 300))
			fi
			sha=$newest
			pause
			continue
		fi
		total=$(printf '%s' "$list" | jq length)
		pending=$(printf '%s' "$list" | jq '[.[] | select(.status != "completed")] | length')
		# Runs may take a moment to appear; once a minute, to spare the API.
		[ "$total" -gt 0 ] && [ "$pending" -eq 0 ] && break
		no_run
		pause
	done
fi

seen=yes
list=$(runs) || seen=""
# Without --wait, a commit whose runs were all cancelled is answered for by the newest commit of the branch, as
# the wait follows it.
if [ "${2:-}" != --wait ] && superseded "$list"; then
	newest=$(git ls-remote "$remote" "refs/heads/$base" | cut -f1)
	if [ -n "$newest" ] && [ "$newest" != "$sha" ]; then
		sha=$newest
		list=$(runs) || seen=""
	fi
fi
[ "${2:-}" != --wait ] || no_run
short=${sha%"${sha#???????}"}
failed=$(printf '%s' "$list" | jq -r '[.[] | select(.status == "completed" and (.conclusion | IN("failure", "timed_out", "startup_failure", "action_required")))]')
if [ "$(printf '%s' "$failed" | jq length)" -gt 0 ]; then
	if [ -n "$pr" ]; then of="#$pr"; else of=${first%"${first#???????}"}; fi
	echo "RED $base $short (the $way of $of, or a newer commit holding it)"
	printf '%s' "$failed" | jq -r '.[] | "  \(.workflowName): \(.conclusion) \(.url)"'
	echo "Read the failed runs: when the failure is your change's, $fix;"
	echo "when it is not, tell the tech lead what fails (comment.sh <issue> \"tech lead\"), and your work is over."
	said "its run red"
	exit 1
fi
pending=$(printf '%s' "$list" | jq '[.[] | select(.status != "completed")] | length')
# None run, or every one cancelled: nothing passed yet.
if [ "$pending" -gt 0 ] || [ "$(printf '%s' "$list" | jq '[.[] | select(.conclusion != "cancelled")] | length')" -eq 0 ]; then
	said "its run still going"
	if [ "${2:-}" = --wait ]; then
		echo "PENDING $base $short: $pending run(s) still going after $minutes minutes: run main-ci.sh $whole --wait again"
		exit 3
	fi
	echo "PENDING $base $short: $pending run(s) still going"
	exit 0
fi
echo "GREEN $base $short: the CI and deploy runs of $its passed, your change is deployed"
said "its run green"
