#!/bin/sh
# The checkout scheduler. The main checkout is one, and only one stack (sst dev and the like) runs on it: an agent
# that needs it to test requests it here, the others wait their turn.
#   checkout-scheduler.sh checkout-request --minutes N   puts the main checkout on your pushed branch (detached) and
#                      holds it for you (GRANTED); N is your estimate of how long you hold it, in minutes. When another
#                      agent holds it, or it is kept for the one chosen next, you join the queue (QUEUED, exit 3): the
#                      plugin wakes you when it is yours. A git command still holding the index there (a
#                      checkout-release finishing) is waited for, a few seconds.
#   checkout-scheduler.sh checkout-request --as-is --minutes N   holds it the same way, without changing what is
#                      checked out there: to try what already runs in it (your change, pushed, on a stack running on
#                      the default branch)
#   checkout-scheduler.sh checkout-release   stop what you started there first: the checkout goes back to the default
#                      branch and the next one is chosen
#   checkout-scheduler.sh checkout-status    who holds it (with as-is after its name when it got it as-is), its
#                      minutes, since when; or whom the free checkout is kept for; then who waits, in the order they
#                      would be chosen now
#   checkout-scheduler.sh checkout-schedule  the dispatcher: lets the time the checkout is kept for the chosen one run
#                      out, and chooses
# The queue's order is Highest Response Ratio Next: when the checkout is free, of the waiting ones still usable the
# next is the one with the highest (minutes waited + its minutes) / its minutes, on a tie the one that joined first.
# It is woken, and the checkout is kept for it 5 minutes; not granted by then, or no longer usable, it leaves the
# queue and the next is chosen.
set -eu

action=${1:?checkout-request, checkout-release, checkout-status or checkout-schedule}
# checkout-request [--as-is] --minutes N: N is a whole number of at least 1. Anything else after checkout-request is
# refused, so a mistyped option never moves the checkout.
as_is="" minutes=""
misused() {
	echo "usage: checkout-scheduler.sh checkout-request [--as-is] --minutes N" >&2
	exit 2
}
if [ "$action" = checkout-request ]; then
	shift
	while [ $# -gt 0 ]; do
		case "$1" in
		--as-is) [ -z "$as_is" ] || misused; as_is=1 ;;
		--minutes) [ $# -gt 1 ] || misused; minutes=$2; shift ;;
		*) misused ;;
		esac
		shift
	done
	# Leading zeros go, so 05 is 5.
	minutes=${minutes#"${minutes%%[!0]*}"}
	case "$minutes" in "" | *[!0-9]*)
		echo "checkout-scheduler.sh checkout-request needs --minutes N, N your estimate of how long you hold the checkout: a whole number of minutes, at least 1" >&2
		exit 2
		;;
	esac
fi
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/repo.sh
. "$here/repo.sh"
me=${CLAUDE_CODE_SESSION_ID:-}
# A checkout-request of a branch fetches it from the repository's remote: with none, it stops before the lock, the
# queue or the checkout change. A checkout-release pulls the default branch from it, and with none gives the checkout
# back all the same, without the pull, as checkout-request --as-is holds it without one: a checkout held as-is is
# never left locked.
remote=""
case "$action" in
checkout-request) [ -n "$as_is" ] || remote=$(repo_remote) || exit 1 ;;
checkout-release) remote=$(repo_remote 2>/dev/null) || remote="" ;;
esac
# The files are described in repo.sh, beside the helpers that show them.
lock="$repo_dir/checkout"
queue="$repo_dir/checkout.queue"
times="$repo_dir/checkout.queue.times"
mutex="$repo_dir/checkout.mutex"
woken="$repo_dir/checkout.woken"
mkdir -p "$repo_dir"

# One script at a time reads and changes the lock and the queue. A mutex left by a killed run is dropped
# after two minutes.
n=0
until mkdir "$mutex" 2>/dev/null; do
	if [ -n "$(find "$mutex" -maxdepth 0 -mmin +2 2>/dev/null)" ]; then
		rmdir "$mutex" 2>/dev/null || true
		continue
	fi
	n=$((n + 1))
	[ "$n" -lt 120 ] || {
		echo "the checkout lock is busy, try again" >&2
		exit 1
	}
	sleep 1
done
trap 'rmdir "$mutex" 2>/dev/null || true' EXIT INT TERM
touch "$queue" "$times"

# usable <session-id>: not done, with a heartbeat from the last 10 minutes, so a session restarted (a
# plugin update, a resume) keeps its place in the checkout and in the queue.
usable() {
	[ -f "$sessions_dir/$1/status" ] || return 1
	[ "$(jq -r '.state // ""' "$sessions_dir/$1/status" 2>/dev/null)" != done ] || return 1
	t=$(cat "$sessions_dir/$1/alive" 2>/dev/null || true)
	case "$t" in "" | *[!0-9]*) return 1 ;; esac
	[ $(($(date +%s) - t)) -le 600 ]
}

# held_by <session-id>: the holder as comments name it, with as-is after its name when it took the checkout
# as it is (the lock's fourth line).
held_by() {
	printf '%s%s\n' "$(address_of "$1")" "$([ "$(sed -n 4p "$lock" 2>/dev/null)" != as-is ] || echo " as-is")"
}

# waits <session-id>: it is in the queue.
waits() { grep -qxF "$1" "$queue"; }

# leave <session-id>: it leaves the queue, and its line of times with it.
leave() {
	grep -vxF "$1" "$queue" >"$queue.tmp" || true
	mv "$queue.tmp" "$queue"
	awk -F'\t' -v id="$1" '$1 != id' "$times" >"$times.tmp"
	mv "$times.tmp" "$times"
}

# ordered: the queue's ids in the order the scheduler would choose them now. The one the checkout is kept for
# first; then the ones that waited forever (queued by the previous version: no line of times, or joined at 0 once they
# requested again), in their order; then the highest (minutes waited + its minutes) / its minutes, which orders as
# minutes waited / its minutes, on a tie the one that joined first.
ordered() {
	awk -F'\t' -v now="$(date +%s)" -v kept="$kept" -v timesfile="$times" '
		function before(a, b) {
			if (rank[a] != rank[b]) return rank[a] < rank[b]
			if (key[a] != key[b]) return key[a] > key[b]
			return joined[a] < joined[b]
		}
		FILENAME == timesfile {
			if ($2 ~ /^[0-9]+$/ && $3 ~ /^[1-9][0-9]*$/) { at[$1] = $2; mins[$1] = $3 }
			next
		}
		$1 == "" || ($1 in seen) { next }
		{
			seen[$1] = 1
			n++
			id[n] = $1
			rank[n] = 1; key[n] = 0; joined[n] = 0
			if ($1 == kept) rank[n] = 0
			else if (($1 in mins) && at[$1] > 0) {
				waited = now - at[$1]
				if (waited < 0) waited = 0
				rank[n] = 2; key[n] = waited / (60 * mins[$1]); joined[n] = at[$1] + 0
			}
		}
		END {
			for (i = 1; i <= n; i++) o[i] = i
			for (i = 2; i <= n; i++) {
				x = o[i]
				for (j = i - 1; j >= 1 && before(x, o[j]); j--) o[j + 1] = o[j]
				o[j + 1] = x
			}
			for (i = 1; i <= n; i++) print id[o[i]]
		}
	' "$times" "$queue"
}

# keep: the free checkout stays kept for the one chosen, while it is in the queue, usable, and woken less than 5
# minutes ago. Otherwise it leaves the queue, so do the ones gone or done, and of the ones left the scheduler chooses
# the next: it is woken, and the checkout is kept for it. Sets kept and kept_until (when that ends), empty with none.
keep() {
	kept=$(sed -n 1p "$woken" 2>/dev/null || true)
	at=$(sed -n 2p "$woken" 2>/dev/null || true)
	case "$at" in "" | *[!0-9]*) at=0 ;; esac
	kept_until=$((at + kept_s))
	if [ -n "$kept" ] && waits "$kept" && usable "$kept" && [ "$(date +%s)" -lt "$kept_until" ]; then
		return 0
	fi
	[ -z "$kept" ] || leave "$kept"
	kept=""
	rm -f "$woken"
	for waiting in $(cat "$queue"); do
		usable "$waiting" || leave "$waiting"
	done
	next=$(ordered | head -1)
	[ -n "$next" ] || return 0
	printf '%s\tcheckout\tthe main checkout is free: take it now with checkout-scheduler.sh checkout-request --minutes N\t\n' "$(date +%s)" >>"$sessions_dir/$next/wake"
	at=$(date +%s)
	printf '%s\n%s\n' "$next" "$at" >"$woken"
	kept=$next kept_until=$((at + kept_s))
}

# join: this session waits in the queue, with its minutes. One already there keeps when it joined (none known, for
# one the previous version queued: it waited forever).
join() {
	joined=$(awk -F'\t' -v id="$me" '$1 == id { print $2; exit }' "$times")
	if [ -z "$joined" ]; then
		if waits "$me"; then joined=0; else joined=$(date +%s); fi
	fi
	waits "$me" || echo "$me" >>"$queue"
	awk -F'\t' -v id="$me" '$1 != id' "$times" >"$times.tmp"
	printf '%s\t%s\t%s\n' "$me" "$joined" "$minutes" >>"$times.tmp"
	mv "$times.tmp" "$times"
	reorder
}

# reorder: the queue written in the scheduler's order, which its readers (the board, the developer's pane, the
# resumes) read as it is.
reorder() {
	ordered >"$queue.tmp"
	mv "$queue.tmp" "$queue"
}

holder=$(sed -n 1p "$lock" 2>/dev/null || true)
# A holder that is gone, or done, holds nothing any more.
if [ -n "$holder" ] && [ "$holder" != "$me" ] && ! usable "$holder"; then
	holder=""
	rm -f "$lock"
fi
# Free: kept for the one chosen, or the next chosen now.
kept="" kept_until=""
[ -n "$holder" ] || keep
reorder

case "$action" in
checkout-status)
	if [ -n "$holder" ]; then
		echo "held by $(holder_shown), on $(sed -n 3p "$lock")"
	elif [ -n "$kept" ]; then
		echo "free, kept for $(address_of "$kept") until $(clock "$kept_until"), on $(git -C "$root" rev-parse --abbrev-ref HEAD)"
	else
		echo "free, on $(git -C "$root" rev-parse --abbrev-ref HEAD)"
	fi
	while read -r waiting; do
		[ -n "$waiting" ] && echo "waiting: $(waiting_shown "$waiting")"
	done <"$queue"
	;;
checkout-schedule)
	# What it does, every run does: the time kept for the chosen one runs out, the next is chosen.
	;;
checkout-request)
	[ -n "$me" ] || {
		echo "run it from an agent's session" >&2
		exit 2
	}
	if [ -n "$holder" ] && [ "$holder" != "$me" ]; then
		join
		state_set "$me" others "queued for the checkout (held by $(held_by "$holder"))"
		echo "QUEUED: $(held_by "$holder") holds the checkout; you are in the queue and the plugin wakes you when it is yours"
		exit 3
	fi
	if [ -z "$holder" ] && [ -n "$kept" ] && [ "$kept" != "$me" ]; then
		join
		state_set "$me" others "queued for the checkout (kept for $(address_of "$kept"))"
		echo "QUEUED: the checkout is kept for $(address_of "$kept") until $(clock "$kept_until"); you are in the queue and the plugin wakes you when it is yours"
		exit 3
	fi
	if [ -z "$as_is" ]; then
		branch=$(jq -r '.branch // ""' "$sessions_dir/$me/status")
		[ -n "$branch" ] || {
			echo "no branch recorded for this session" >&2
			exit 1
		}
	fi
	if [ "$holder" != "$me" ] && [ -n "$(git -C "$root" status --porcelain --untracked-files=no)" ]; then
		echo "the main checkout has local changes: they are not yours, ask the tech lead (comment.sh <issue> \"tech lead\")" >&2
		exit 1
	fi
	if [ -z "$as_is" ]; then
		git -C "$root" fetch -q "$remote" "$branch"
		# Another git command on the main checkout (a checkout-release still finishing) may hold git's index.lock: tried again
		# for a few seconds. Any other failure, or a lock that stays, is git's own.
		tries=0
		until out=$(git -C "$root" switch -q --detach FETCH_HEAD 2>&1); do
			tries=$((tries + 1))
			case "$out" in *index.lock*)
				[ "$tries" -gt 5 ] || {
					sleep 1
					continue
				}
				;;
			esac
			printf '%s\n' "$out" >&2
			exit 1
		done
	else
		# As it is: what is checked out there stays, and the lock says so on its fourth line.
		branch=$(git -C "$root" rev-parse --abbrev-ref HEAD)
	fi
	tested=$(git -C "$root" rev-parse HEAD)
	# The fourth line is as-is or empty, the fifth the holder's minutes.
	as_line=""
	[ -z "$as_is" ] || as_line=as-is
	printf '%s\n%s\n%s\n%s\n%s\n' "$me" "$(date +%s)" "$branch" "$as_line" "$minutes" >"$lock"
	leave "$me"
	rm -f "$woken"
	# What QA passes or fails is the head tested here (qa.sh), not whatever the branch has by then.
	status_set "$me" --arg p checkout --arg h "$tested" '.place = $p | .tested_head = $h'
	state_set "$me" working "testing in the checkout"
	if [ -z "$as_is" ]; then
		echo "GRANTED: the main checkout $root is on $branch at $(git -C "$root" rev-parse --short HEAD), detached; test there, then checkout-scheduler.sh checkout-release"
	else
		echo "GRANTED as-is: the main checkout $root stays on $branch at $(git -C "$root" rev-parse --short HEAD); test there, then checkout-scheduler.sh checkout-release"
	fi
	;;
checkout-release)
	[ -n "$me" ] && [ "$holder" = "$me" ] || {
		echo "you do not hold the checkout" >&2
		exit 1
	}
	if [ -n "$(git -C "$root" status --porcelain --untracked-files=no)" ]; then
		echo "the main checkout has local changes: commit and push them on your branch, or drop them, then give it back" >&2
		exit 1
	fi
	base=$(base_branch)
	git -C "$root" switch -q "$base"
	[ -z "$remote" ] || git -C "$root" pull -q --ff-only "$remote" "$base" || true
	rm -f "$lock"
	cwd=$(cat "$sessions_dir/$me/cwd" 2>/dev/null || true)
	if is_worktree "$cwd"; then
		status_set "$me" --arg p "worktree $(basename "$cwd" | cut -d- -f1)" '.place = $p'
	else
		status_set "$me" '.place = ""'
	fi
	state_set "$me" working "gave the checkout back"
	keep
	reorder
	echo "given back: the checkout is on $base${kept:+, $(address_of "$kept") is next}"
	;;
*)
	echo "usage: checkout-scheduler.sh checkout-request [--as-is] --minutes N|checkout-release|checkout-status|checkout-schedule" >&2
	exit 2
	;;
esac
