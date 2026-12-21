#!/bin/sh
# End-to-end checks of the team plugin with `gh`, `claude` and `clessidra` stubbed, a real local git
# repository, and every state folder redirected into a temporary folder, removed when the run ends.
#   sh tests/e2e.sh    (from anywhere; prints its checks, ends with passed=<n> failed=<n>, non-zero on a failure)
set -u
W=$(cd "$(dirname "$0")/.." && pwd)
T=$(mktemp -d) || exit 1
S="$T/state/team/sessions"
R="$T/state/team/repos/test_repo"
spk=""
busy=""
fol=""
# On the way out, even after a failure: the daemons started here stop, a spike, a busy session's toucher or a
# team messages -f left running is killed, and the temporary folder goes.
cleanup() {
	cd / || true
	[ -z "$spk" ] || kill "$spk" 2>/dev/null
	[ -z "$busy" ] || kill "$busy" 2>/dev/null
	[ -z "$fol" ] || kill "$fol" 2>/dev/null
	for f in "$T"/state/team/cluster/daemon.pid "$T"/m/*/state/team/cluster/daemon.pid; do
		pid=$(cat "$f" 2>/dev/null || true)
		case "$pid" in "" | *[!0-9]*) continue ;; esac
		kill -TERM -- "-$pid" 2>/dev/null || kill "$pid" 2>/dev/null
		n=0
		while kill -0 "$pid" 2>/dev/null && [ "$n" -lt 20 ]; do sleep 0.5; n=$((n + 1)); done
	done
	rm -rf "$T"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$T/state" "$T/data" "$T/tmp" "$T/bin" "$T/up" "$T/gh/comments" "$T/config/jobs" "$T/home/.config"
# Go's own caches stay the machine's, so the builds below find what they built before; HOME changes next.
GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH) || exit 1
export GOCACHE GOMODCACHE GOPATH
# build <version> <file> [<source>]: team from this checkout (or <source>), as a release builds it, its version
# given.
build() { (cd "${3:-$W}" && CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$1" -o "$2" ./cmd/team); }
# The team under test, built once: a build from source, as `team version` says it (dev). On PATH after $T/up,
# where install.sh installs a release's (TEAM_BIN_DIR), empty but for the checks of team update.
build dev "$T/bin/team" || { echo "FAIL go build"; exit 1; }
for v in $(env | grep -o -E '^CLAUDE[A-Z_]*'); do unset "$v"; done
# gh's repository is the one each team command sets (GH_REPO): the one of the session running the checks stays out.
unset GH_REPO
# Nothing of the machine's own: its home, git configuration and time zone stay out.
export HOME="$T/home" XDG_CONFIG_HOME="$T/home/.config" GIT_CONFIG_NOSYSTEM=1 TZ=UTC
export XDG_STATE_HOME="$T/state" XDG_DATA_HOME="$T/data" TMPDIR="$T/tmp" CLAUDE_PLUGIN_ROOT="$W" PATH="$T/up:$T/bin:$PATH" TEAM_BIN_DIR="$T/up" G="$T/gh" CLAUDE_CONFIG_DIR="$T/config" TT="$T" CLAIM_WAIT=0 REST_WAITS="0 0" AGAIN_WAITS="0 0 0"
pass=0 fail=0
ok() { if [ "$2" = "$3" ]; then pass=$((pass + 1)); echo "ok   $1"; else fail=$((fail + 1)); echo "FAIL $1: wanted [$3] got [$2]"; fi; }
st() { jq -r ".$2 // \"\"" "$S/$1/status" 2>/dev/null; }
# decide <n>...: each issue's `## Technical decisions`, written by the team's account (tester), which an issue
# needs to be workable.
decide() { for n in "$@"; do echo "2026-01-01T00:00:00Z tester" >"$G/decided-$n"; done; }
# compacted <session>: the additionalContext team hook compacted gives that session, the SessionStart hook of a
# compaction (hooks/hooks.json, matcher compact), the plugin's folder being this checkout; "" when it gives none.
compacted() { printf '{"session_id":"%s","source":"compact"}' "$1" | team hook compacted "$W" | jq -r 'select(.hookSpecificOutput.hookEventName == "SessionStart") | .hookSpecificOutput.additionalContext'; }
# go_on: how the pointer of team hook compacted ends.
go_on=". Then go on from where you were."

# A fake GitHub. The team commands write through its REST API (gh api with fields, or -X DELETE): each write is
# logged in rest.log, and fails while fail-next has lines, its first line being the error gh prints for
# GitHub's answer.
cat >"$T/bin/gh" <<'EOF'
#!/bin/sh
if [ "$1" = api ] && [ "$2" != graphql ] && case " $* " in *" -f "* | *" -F "* | *" -X DELETE "*) true ;; *) false ;; esac; then
	echo "$*" >>"$G/rest.log"
	if [ -s "$G/fail-next" ]; then
		head -1 "$G/fail-next" >&2
		tail -n +2 "$G/fail-next" >"$G/fail-next.t"
		mv "$G/fail-next.t" "$G/fail-next"
		exit 1
	fi
fi
# F=<name> field "$@": the value of the -f or -F field <name>; for -F body=@<file>, "@<file>".
field() { for a in "$@"; do case "$a" in "$F="*) printf '%s\n' "${a#"$F="}" ;; esac; done; }
# answer <json>: GitHub's answer, through the caller's --jq filter when it gives one.
answer() {
	q=$(prev=""; for a in "$@"; do [ "$prev" != --jq ] || printf '%s' "$a"; prev=$a; done)
	if [ -n "$q" ]; then printf '%s' "$J" | jq -r "$q"; else printf '%s\n' "$J"; fi
}
# next_id: a new id, unique and greater than the ones before, as GitHub gives them: one at a time, since the machines
# of the cluster's sections write at once.
next_id() {
	until mkdir "$G/next-id.lock" 2>/dev/null; do sleep 0.05; done
	n=$(cat "$G/next-id" 2>/dev/null || echo 1)
	echo $((n + 1)) >"$G/next-id"
	rmdir "$G/next-id.lock"
	echo "$n"
}
# queue: the issues in queue, one per line; with live-status, each with the status set on it last (status-<n>), as
# GitHub's queue follows a take (In progress) and a release (Todo).
queue() {
	[ -f "$G/live-status" ] || { cat "$G/queue" 2>/dev/null; return; }
	statuses=$(for f in "$G"/status-[0-9]*; do [ -f "$f" ] && jq -n -c --arg n "${f##*-}" --arg s "$(cat "$f")" '{key: $n, value: $s}'; done | jq -s -c from_entries)
	jq -c --argjson set "$statuses" '{S_TODO: {name: "Todo", category: {key: "unstarted"}}, S_PROG: {name: "In progress", category: {key: "started"}},
		S_REV: {name: "In review", category: {key: "started"}}} as $named | ($set[.number | tostring] // "") as $s | if $s != "" then .status = $named[$s] else . end' "$G/queue" 2>/dev/null
}
# With gh-repo-log, each call in gh-repo.log, on one line (a GraphQL query's lines joined), after the repository
# GH_REPO names for it (none without one).
[ ! -f "$G/gh-repo-log" ] || printf '%s %s\n' "${GH_REPO:-none}" "$(printf '%s' "$*" | tr '\n' ' ')" >>"$G/gh-repo.log"
# With graphql-limited, GitHub's GraphQL limit is spent: every GraphQL call (gh api graphql, and the repository,
# issue, pull request and project commands, which go through it) fails as gh does then; REST calls still go.
if [ -f "$G/graphql-limited" ]; then
	case "$1 ${2:-}" in
	"api graphql" | "repo "* | "issue "* | "pr "* | "project "*)
		echo "GraphQL: API rate limit already exceeded for user ID 1." >&2
		exit 1 ;;
	esac
fi
# gh repo view always names its repository: without one, gh would read its default repository of the clone, the
# upstream one in a fork's clone, and GH_REPO does not change it. Such a call is not answered (unhandled).
case "$*" in
# A repository by its name, as GitHub spells it whatever the case asked: test/repo and someone/else; any
# other, GitHub does not know. With repo-view-broken, gh cannot reach GitHub and resolves none.
"repo view "*" --json nameWithOwner --jq .nameWithOwner")
	[ ! -f "$G/repo-view-broken" ] || { echo "error connecting to api.github.com" >&2; exit 1; }
	r=$(printf '%s' "$3" | tr '[:upper:]' '[:lower:]')
	case "$r" in
	test/repo | someone/else) echo "$r" ;;
	*) echo "GraphQL: Could not resolve to a Repository with the name '$3'. (repository)" >&2; exit 1 ;;
	esac ;;
"repo view test/repo --json defaultBranchRef --jq .defaultBranchRef.name") echo main ;;
# Whether the repository has issues: yes, or not with issues-disabled.
"repo view test/repo --json hasIssuesEnabled --jq .hasIssuesEnabled") if [ -f "$G/issues-disabled" ]; then echo false; else echo true; fi ;;
"repo view test/repo --json nameWithOwner,hasIssuesEnabled --jq "*)
	if [ -f "$G/issues-disabled" ]; then i=false; else i=true; fi
	J='{"nameWithOwner":"test/repo","hasIssuesEnabled":'$i'}' answer "$@" ;;
# The user's permission on the repository: ADMIN, or the one in permission.
"repo view "*" --json viewerPermission --jq .viewerPermission") cat "$G/permission" 2>/dev/null || echo ADMIN ;;
"repo view test/repo --json nameWithOwner,owner --jq "*) J='{"nameWithOwner":"test/repo","owner":{"login":"test"}}' answer "$@" ;;
"api user --jq .login") echo tester ;;
# gh's accounts: tester active on github.com, its token where token-source says (keyring, an environment variable's
# name, or none for no account at all), else in gh's config file, whose path gh gives.
"auth status --json hosts")
	src=$(cat "$G/token-source" 2>/dev/null || echo "${XDG_CONFIG_HOME:-$HOME/.config}/gh/hosts.yml")
	if [ "$src" = none ]; then
		echo '{"hosts":{}}'
	else
		jq -n -c --arg s "$src" '{hosts: {"github.com": [{state: "success", active: true, host: "github.com", login: "tester", tokenSource: $s, scopes: "gist, read:org, repo", gitProtocol: "ssh"}]}}'
	fi ;;
# The cluster's members list: the user's secret gists, in gists/ (gists/list: "<created_at>\t<id>\t<description>"
# per gist; gists/<id>: its members.json). One write at a time, as GitHub does them. With slow-<machine>, each read
# of the list by that machine (TEAM_MACHINE) takes the seconds it holds, counted first in slow-<machine>.reads.
"api --paginate gists?per_page=100 --jq "*)
	if [ -n "${TEAM_MACHINE:-}" ] && [ -f "$G/slow-$TEAM_MACHINE" ]; then
		echo read >>"$G/slow-$TEAM_MACHINE.reads"
		sleep "$(cat "$G/slow-$TEAM_MACHINE")"
	fi
	J=$(jq -R -s -c 'split("\n") | map(select(. != "") | split("\t") | {created_at: .[0], id: .[1], description: .[2]})' "$G/gists/list" 2>/dev/null || echo '[]') answer "$@" ;;
"api gists/"*" --jq "*)
	f="$G/gists/${2#gists/}"
	[ -f "$f" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
	J=$(jq -n -c --rawfile c "$f" '{files: {"members.json": {content: $c}}}') answer "$@" ;;
"api gists -X POST "* | "api gists/"*" -X PATCH "*)
	mkdir -p "$G/gists"
	until mkdir "$G/gists.lock" 2>/dev/null; do sleep 0.05; done
	c=$(F='files[members.json][content]' field "$@")
	if [ "$2" = gists ]; then
		id="g$(next_id)"
		printf '%s\t%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$id" "$(F=description field "$@")" >>"$G/gists/list"
	else
		id=${2#gists/}
	fi
	cp "${c#@}" "$G/gists/$id"
	rmdir "$G/gists.lock"
	echo "{\"id\":\"$id\"}" ;;
"issue view "*" --json title --jq .title") echo "Title $3" ;;
# An issue's assignees, through the caller's --jq filter: the logins in assignees-<n>, one per line (an empty file
# for nobody), tester without it.
"issue view "*" -R test/repo --json assignees --jq "*)
	J='{"assignees":[{"login":"tester"}]}'
	[ ! -f "$G/assignees-$3" ] || J=$(jq -R -s -c '{assignees: [split("\n")[] | select(. != "") | {login: .}]}' "$G/assignees-$3")
	answer "$@" ;;
"issue view "*" --json id --jq .id") echo "I_$3" ;;
"api repos/"*"/issues/"*"/comments "*)
	# With releases-refused, GitHub refuses a release of an issue's takes.
	if [ -f "$G/releases-refused" ] && head -1 "$(F=body field "$@" | sed 's/^@//')" | grep -q '\*\* releases #[0-9]*$'; then
		echo "gh: Resource not accessible by integration (HTTP 403)" >&2
		exit 1
	fi
	n=$(echo "$2" | sed -n 's#.*/issues/\([0-9]*\)/comments$#\1#p') id=$(next_id)
	cat "$(F=body field "$@" | sed 's/^@//')" >"$G/comments/$n.$id"
	# The repository a comment went to, beside it, and when it was written.
	echo "$n.$id $(echo "$2" | cut -d/ -f2,3)" >>"$G/comment-repos"
	echo "$n.$id $(date -u +%Y-%m-%dT%H:%M:%SZ)" >>"$G/comment-times"
	J=$(jq -n --arg u "https://github.com/test/repo/issues/$n#issuecomment-$id" '{html_url: $u}') answer "$@" ;;
# A comment with files attached, through gh issue comment, or gh pr comment on a pull request: the call in
# attach.log, its body (the input) in comments/<n>.<id>, then each file, which must be there, as gh puts one the body
# does not reference, its alt text after "#" (else the file's name); its repository in comment-repos. Its link.
"issue comment "* | "pr comment "*)
	echo "$*" >>"$G/attach.log"
	n=$3 r=$5 id=$(next_id) body=$(cat) files="" prev=""
	for a in "$@"; do
		if [ "$prev" = --attach ]; then
			f=${a%%#*} alt=${a#*#}
			[ "$alt" != "$a" ] || alt=${f##*/}
			[ -f "$f" ] || { echo "open $f: no such file or directory" >&2; exit 1; }
			files="$files
![$alt](https://github.com/user-attachments/assets/$id-${f##*/})"
		fi
		prev=$a
	done
	printf '%s%s\n' "$body" "$files" >"$G/comments/$n.$id"
	echo "$n.$id $r" >>"$G/comment-repos"
	echo "$n.$id $(date -u +%Y-%m-%dT%H:%M:%SZ)" >>"$G/comment-times"
	if [ "$1" = pr ]; then echo "https://github.com/$r/pull/$n#issuecomment-$id"; else echo "https://github.com/$r/issues/$n#issuecomment-$id"; fi ;;
# A reply in a review thread of a pull request: its body in replies/<pr>.<id of the comment it answers>, the
# repository it went to in reply-repos.
"api repos/"*"/pulls/"*"/comments/"*"/replies "*)
	p=$(echo "$2" | sed -n 's#.*/pulls/\([0-9]*\)/comments/\([0-9]*\)/replies$#\1.\2#p') r=$(echo "$2" | cut -d/ -f2,3)
	mkdir -p "$G/replies"
	cat "$(F=body field "$@" | sed 's/^@//')" >"$G/replies/$p"
	echo "$p $r" >>"$G/reply-repos"
	J=$(jq -n --arg u "https://github.com/$r/pull/${p%.*}#discussion_r$(next_id)" '{html_url: $u}') answer "$@" ;;
"api repos/"*"/issues/"*"/labels "*) echo "$(echo "$2" | sed -n 's#.*/issues/\([0-9]*\)/labels$#\1#p') $(F='labels[]' field "$@")" >>"$G/labels-added" ;;
"api repos/"*"/labels "*) echo "$(F=name field "$@") $(F=color field "$@")" >>"$G/labels-created" ;;
# Removing a label the issue does not carry: GitHub answers 404.
"api -X DELETE repos/"*"/issues/"*"/labels/"*)
	l="$(echo "$4" | sed -n 's#.*/issues/\([0-9]*\)/labels/.*#\1#p') $(printf '%s' "${4##*/}" | sed 's/%20/ /g')"
	grep -qxF "$l" "$G/labels-added" 2>/dev/null || { echo "gh: Label does not exist (HTTP 404)" >&2; exit 1; }
	grep -vxF "$l" "$G/labels-added" >"$G/labels-added.t"; mv "$G/labels-added.t" "$G/labels-added"; echo '[]' ;;
# A new issue: its title and body in issues/<n>, its labels and assignees in issues/<n>.meta.
"api repos/"*"/issues "*)
	n=$((1000 + $(next_id))) r=$(echo "$2" | cut -d/ -f2,3); mkdir -p "$G/issues"
	F=title field "$@" >"$G/issues/$n.title"; cat "$(F=body field "$@" | sed 's/^@//')" >"$G/issues/$n.body"
	echo "repo=$r labels=$(F='labels[]' field "$@") assignees=$(F='assignees[]' field "$@")" >"$G/issues/$n.meta"
	J=$(jq -n --arg u "https://github.com/$r/issues/$n" '{html_url: $u}') answer "$@" ;;
"api --paginate repos/test/repo/issues/"*"/comments?per_page=100")
	n=$(echo "$*" | sed -n 's#.*issues/\([0-9]*\)/comments.*#\1#p')
	all=$(for f in "$G/comments/$n".*; do [ -f "$f" ] || continue; jq -n --rawfile b "$f" --argjson id "${f##*.}" '{id: $id, user: {login: "tester"}, body: $b}'; done | jq -s '.')
	# A race: another machine's older take shows up once this one has taken the issue.
	if [ -f "$G/race-$n" ] && [ "$all" != "[]" ]; then all=$(printf '%s' "$all" | jq --arg n "$n" '[{id: 0.5, user: {login: "tester"}, body: "**dispatcher · other-9999** takes #\($n)"}] + .'); fi
	# With unseen-<n>, the listing shows none of the issue's comments: a machine cannot read its own take back.
	[ ! -f "$G/unseen-$n" ] || all='[]'
	printf '%s\n' "$all" ;;
"api -X DELETE repos/test/repo/issues/comments/"*) rm -f "$G/comments/"*".${4##*/}" ;;
# A branch deleted through the REST API: gone from origin. GitHub decodes the percent-encoding of its name: here,
# the branch of origin whose name, each part percent-encoded, is the one in the URL; none, nothing is deleted.
"api -X DELETE repos/test/repo/git/refs/heads/"*)
	b=$(git -C "$TT/test/repo.git" for-each-ref --format='%(refname:lstrip=2)' refs/heads |
		jq -Rr --arg e "${4#repos/test/repo/git/refs/heads/}" 'select(split("/") | map(@uri) | join("/") == $e)')
	[ -z "$b" ] || git -C "$TT/test/repo.git" update-ref -d "refs/heads/$b" ;;
# An issue closed through the REST API: closed-<n>, which its state then says. With close-fails, GitHub refuses.
"api -X PATCH repos/test/repo/issues/"*" -f state=closed "*)
	[ ! -f "$G/close-fails" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
	touch "$G/closed-${4##*/}"
	echo '{}' ;;
"pr view 50 --json number") echo '{"number":50}' ;;
# 92 is a pull request only while closes-92 says what it closes: an issue of the queue has its number too.
"pr view 92 --json number") [ -f "$G/closes-92" ] || exit 1; echo '{"number":92}' ;;
# Whether a number is a pull request, its repository named: as without it.
"pr view "*" -R "*" --json number") exec "$0" pr view "$3" --json number ;;
"pr view "*" --json number") exit 1 ;;
# The branch of a pull request and the issues it closes, through the caller's --jq filter: 52 closes 43 too, listed
# before the issue its branch is named after.
"pr view 50 --json headRefName,closingIssuesReferences --jq "*) J='{"headRefName":"42-feature","closingIssuesReferences":[{"number":42}]}' answer "$@" ;;
"pr view 51 --json headRefName,closingIssuesReferences --jq "*) J='{"headRefName":"44-new-thing","closingIssuesReferences":[{"number":44}]}' answer "$@" ;;
"pr view 52 --json headRefName,closingIssuesReferences --jq "*) J='{"headRefName":"44-new-thing","closingIssuesReferences":[{"number":43},{"number":44}]}' answer "$@" ;;
"pr view 92 --json headRefName,closingIssuesReferences --jq "*) J="{\"headRefName\":\"91-flow\",\"closingIssuesReferences\":$(cat "$G/closes-92")}" answer "$@" ;;
"label list --limit 200 --json name --jq .[].name") echo question ;;
# Whether an issue carries the label review: review-<n> says, no otherwise; with labels-broken, the labels
# cannot be read.
"issue view "*" --json labels --jq "*'"review"'*)
	[ ! -f "$G/labels-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	cat "$G/review-$3" 2>/dev/null || echo no ;;
# Whether an issue carries the label pr: pr-<n> says pr, trunk otherwise.
"issue view "*" --json labels --jq "*'"pr"'*)
	[ ! -f "$G/labels-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	cat "$G/pr-$3" 2>/dev/null || echo trunk ;;
"issue view 42 --json labels --jq "* | "issue view 91 --json labels --jq "*) cat "$G/qa-$3" 2>/dev/null || echo no ;;
# An issue's comments, through the caller's --jq filter: its `## Technical decisions` comments in decided-<n>, one
# per line, "<when it was posted> <its author's login>"; with comments-broken, they cannot be read.
"issue view "*" -R test/repo --json comments --jq "*)
	[ ! -f "$G/comments-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	J=$(jq -R -s -c '{comments: [split("\n")[] | select(. != "") | split(" ") | {author: {login: .[1]}, body: "## Technical decisions\n- x", createdAt: .[0]}]}' "$G/decided-$3" 2>/dev/null || echo '{"comments":[]}') answer "$@" ;;
# Pull request 92 of issue 91, whose branch 91-flow is: open with the branch's head as origin has it (no longer once
# merged: closed-92), its checks in checks-92, each with gh's bucket (checks-broken, they cannot be read; with none
# reported, checks-none), conflicting-92 and the branch it merges into, main or the one in base-92 (base-broken, it
# cannot be read). With fork-92 it comes from a fork, whose branch has the name of ours.
"pr view 92 --json headRefOid,headRefName,baseRefName,state,mergeable,closingIssuesReferences,isCrossRepository")
	m=MERGEABLE s=OPEN x=false
	[ ! -f "$G/conflicting-92" ] || m=CONFLICTING
	[ ! -f "$G/closed-92" ] || s=MERGED
	[ ! -f "$G/fork-92" ] || x=true
	h=$(git -C "$TT/test/repo.git" rev-parse -q --verify refs/heads/91-flow || cat "$G/head-92")
	echo "$h" >"$G/head-92"
	jq -n --arg h "$h" --arg m "$m" --arg s "$s" --arg b "$(cat "$G/base-92" 2>/dev/null || echo main)" --argjson i "$(cat "$G/closes-92" 2>/dev/null || echo '[{"number":91}]')" --argjson x "$x" \
		'{headRefOid: $h, headRefName: "91-flow", baseRefName: $b, state: $s, mergeable: $m, closingIssuesReferences: $i, isCrossRepository: $x}' ;;
"pr checks 92 --json name,state,bucket")
	[ ! -f "$G/checks-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	[ ! -f "$G/checks-none" ] || { echo "no checks reported on the '91-flow' branch" >&2; exit 1; }
	cat "$G/checks-92" 2>/dev/null || echo '[{"name":"build","state":"SUCCESS","bucket":"pass"}]' ;;
# What .github/workflows holds at the head of pull request 92, through the caller's --jq filter: ci.yml and a
# README; with no-workflow-92 no such folder, as GitHub answers it (404); with workflows-broken it cannot be read.
"api repos/test/repo/contents/.github/workflows?ref="*" --jq "*)
	[ ! -f "$G/workflows-broken" ] || { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
	[ ! -f "$G/no-workflow-92" ] || { echo '{"message":"Not Found","status":"404"}'; echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
	J='[{"name":"README.md","type":"file"},{"name":"ci.yml","type":"file"}]' answer "$@" ;;
# The rules of the rulesets that apply to main, through the caller's --jq filter: one that requires no check, and with
# required-rule one that requires the check ci; with rules-broken they cannot be read; with rules-upgrade GitHub
# answers what it answers on a private repository of a plan with no rulesets (403, asking for an upgrade).
"api --paginate repos/test/repo/rules/branches/main --jq "*)
	[ ! -f "$G/rules-broken" ] || { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
	[ ! -f "$G/rules-upgrade" ] || {
		echo '{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature.","documentation_url":"https://docs.github.com/rest/repos/rules#get-rules-for-a-branch","status":"403"}'
		echo "gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)" >&2
		exit 1
	}
	J='[{"type":"deletion"}]'
	[ ! -f "$G/required-rule" ] || J='[{"type":"deletion"},{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"ci"}]}}]'
	answer "$@" ;;
# main, through the caller's --jq filter: no branch protection, and with required-protection one that requires the
# check ci; with branch-broken it cannot be read.
"api repos/test/repo/branches/main --jq "*)
	[ ! -f "$G/branch-broken" ] || { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
	J='{"name":"main","protected":false,"protection":{"enabled":false,"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}}'
	[ ! -f "$G/required-protection" ] || J='{"name":"main","protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","contexts":["ci"],"checks":[{"context":"ci","app_id":null}]}}}'
	answer "$@" ;;
# GitHub merges the head it is told, when it is the pull request's, the way asked: a merge commit, one commit squashed
# or the commits rebased on main, by its own clone; the merge commit in merged-92, the way in way-92. With merge-fails
# it fails to answer, nothing merged; with merge-unmarked the merge lands, gh fails and GitHub has not marked it; with
# merge-queued it is only queued; with merge-blocked the base branch's policy refuses it, as a ruleset that asks for
# review threads to be resolved does while one is open.
"pr merge 92 --"*" --match-head-commit "*)
	[ ! -f "$G/merge-fails" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	[ "$6" = "$(git -C "$TT/test/repo.git" rev-parse refs/heads/91-flow)" ] || { echo "head moved" >&2; exit 1; }
	[ ! -f "$G/merge-blocked" ] || { echo "Pull request test/repo#92 is not mergeable: the base branch policy prohibits the merge." >&2; exit 1; }
	[ ! -f "$G/merge-queued" ] || exit 0
	b=$(cat "$G/base-92" 2>/dev/null || echo main)
	l() { git -C "$TT/landed" -c user.email=t@t -c user.name=t "$@"; }
	l fetch -q origin; l checkout -q "$b"; l merge -q --ff-only "origin/$b"
	case "$4" in
	--merge) l merge -q --no-ff -m "Merge pull request #92" "$6" ;;
	--squash) l merge -q --squash "$6" >/dev/null; l commit -q -m "squashed #92" ;;
	--rebase) l cherry-pick "origin/$b..$6" >/dev/null ;;
	esac || exit 1
	l push -q origin "$b"; l rev-parse HEAD >"$G/merged-92"; l checkout -q main
	echo "${4#--}" >"$G/way-92"
	touch "$G/closed-92"
	[ ! -f "$G/merge-unmarked" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; } ;;
# The merge commit, and when the merge landed (the time in merged-at-92, else now); none while GitHub has not marked it.
"pr view 92 --json mergeCommit --jq .mergeCommit.oid // empty")
	[ ! -f "$G/merge-unread" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	[ -f "$G/merge-unmarked" ] || cat "$G/merged-92" 2>/dev/null || true ;;
"pr view 92 --json mergedAt --jq "*)
	if [ -f "$G/merge-unmarked" ]; then J='{"mergedAt":null}'; else J=$(jq -n --arg t "$(cat "$G/merged-at-92" 2>/dev/null || jq -nr 'now | floor | todate')" '{mergedAt: $t}'); fi
	answer "$@" ;;
"pr view 92 --json headRefOid --jq .headRefOid") cat "$G/head-92" ;;
"pr view 92 --json baseRefName --jq .baseRefName // empty")
	[ ! -f "$G/base-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	cat "$G/base-92" 2>/dev/null || echo main ;;
"api repos/test/repo --jq "*) cat "$G/merge-methods" 2>/dev/null || echo "merge rebase squash" ;;
"issue view "*" --json state,labels --jq "*) cat "$G/issue-open" 2>/dev/null || echo false ;;
"issue view "*" --json state --jq .state")
	[ ! -f "$G/state-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	if [ -f "$G/closed-$3" ]; then echo CLOSED; else echo OPEN; fi ;;
"api --paginate repos/test/repo/issues/comments?since="*"per_page=100") cat "$G/mentions.json" 2>/dev/null || echo '[]' ;;
# broken/repo: GitHub fails to list its comments.
"api --paginate repos/broken/repo/issues/comments?since="*) echo "HTTP 502: Bad Gateway" >&2; exit 1 ;;
# The issues updated since the dispatcher's cursor, through the caller's --jq filter.
"api --paginate repos/test/repo/issues?state=all&since="*) [ ! -f "$G/repo-issues.json" ] || jq -r "$5" "$G/repo-issues.json" ;;
"api --paginate repos/test/repo/issues/comments?since="*)
	# A JSON listing is answered as GitHub does: the comments updated since the cursor, edits too, through the
	# caller's --jq filter. With live-comments, the comments written on the issues it names, from comments/;
	# otherwise the rows that filter would give.
	s=$(printf '%s' "$3" | sed -n 's/.*since=\([^&]*\).*/\1/p')
	if [ -f "$G/live-comments" ]; then
		for n in $(cat "$G/live-comments"); do
			for f in "$G/comments/$n".*; do
				[ -f "$f" ] || continue
				c=$(grep "^${f##*/} " "$G/comment-times" | cut -d' ' -f2)
				jq -n --rawfile b "$f" --arg c "$c" --arg n "$n" --argjson id "${f##*.}" '{id: $id, created_at: $c, updated_at: $c,
					user: {login: "tester"}, issue_url: "https://api.github.com/repos/test/repo/issues/\($n)",
					html_url: "https://github.com/test/repo/issues/\($n)#issuecomment-\($id)", body: $b}'
			done
		done | jq -s --arg s "$s" '[.[] | select(.updated_at >= $s)]' | jq -r "$5"
	elif [ -f "$G/repo-comments.json" ]; then
		jq --arg s "$s" '[.[] | select(.updated_at >= $s)]' "$G/repo-comments.json" | jq -r "$5"
	else
		cat "$G/repo-comments.tsv" 2>/dev/null
	fi ;;
# The runs of the commit in ci-sha, in runs; none for any other. With cancelled-<sha>, every run of that commit
# was cancelled by a newer push. With runs-broken, the runs cannot be read.
"run list --commit "*)
	[ ! -f "$G/runs-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
	if [ -f "$G/cancelled-$4" ]; then
		echo '[{"status":"completed","conclusion":"cancelled","workflowName":"ci","url":"u0"}]'
	elif [ "$4" = "$(cat "$G/ci-sha" 2>/dev/null)" ]; then cat "$G/runs" 2>/dev/null || echo '[]'; else echo '[]'; fi ;;
# A commit's check suites, through the caller's --jq filter: one of another app and one of none, and with
# suite-<sha> one of GitHub Actions too, as a commit with a run has. With suites-broken, they cannot be read. With
# suites-slow, the answer takes a second, once suites-asked says it was asked.
"api --paginate repos/test/repo/commits/"*"/check-suites?per_page=100 --jq "*)
	[ ! -f "$G/suites-broken" ] || { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
	[ ! -f "$G/suites-slow" ] || { touch "$G/suites-asked"; sleep 1; }
	c=${3#repos/test/repo/commits/}
	J='{"total_count":2,"check_suites":[{"app":{"slug":"other-app"},"status":"queued"},{"app":null,"status":"queued"}]}'
	[ ! -f "$G/suite-${c%%/*}" ] || J='{"total_count":2,"check_suites":[{"app":{"slug":"other-app"},"status":"queued"},{"app":{"slug":"github-actions"},"status":"queued"}]}'
	answer "$@" ;;
# The board's CI of the default branch: the commit asked about, in ci-commit.
"run list --branch "*) printf '%s\n' "$6" >"$G/ci-commit"; echo '[]' ;;
"run list "*) echo '[]' ;;
"workflow list "*) [ ! -f "$G/workflows-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }; cat "$G/workflows" 2>/dev/null || true ;;
# A workflow file as the branch it is read on has it: workflow-<id>.yml on main, workflow-<id>-<branch>.yml on another.
"workflow view "*" --yaml --ref "*)
	f="$G/workflow-$3.yml"
	[ "$6" = main ] || f="$G/workflow-$3-$6.yml"
	cat "$f" 2>/dev/null || { echo "HTTP 404: Not Found" >&2; exit 1; } ;;
"api graphql "*)
	case "$*" in
	# The repository's own issue fields, through the caller's --jq filter, its owner test being a personal account:
	# Priority and Effort, and a field of another type, which the query's fragment leaves empty. With no-issue-fields
	# it has none; with fields-broken they cannot be read.
	*"issueFields(first"*)
		[ ! -f "$G/fields-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
		J='{"data":{"repository":{"issueFields":{"nodes":[{"id":"F_PRI","name":"Priority","options":[{"id":"O_URG","name":"Urgent"},{"id":"O_HIGH","name":"High"},{"id":"O_MED","name":"Medium"},{"id":"O_LOW","name":"Low"}]},{},{"id":"F_EFF","name":"Effort","options":[{"id":"O_EHIGH","name":"High"},{"id":"O_EMED","name":"Medium"},{"id":"O_ELOW","name":"Low"}]}]}}}}'
		[ ! -f "$G/no-issue-fields" ] || J='{"data":{"repository":{"issueFields":{"nodes":[]}}}}'
		answer "$@" ;;
	*setIssueFieldValue*) echo "$*" >>"$G/field-sets"; echo '{}' ;;
	# The review threads of pull request 92, through the caller's --jq filter: the nodes in threads-92, none
	# without it; with threads-broken, they cannot be read.
	*reviewThreads*)
		[ ! -f "$G/threads-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
		J=$(jq -c '{data: {repository: {pullRequest: {reviewThreads: {pageInfo: {hasNextPage: false, endCursor: null}, nodes: .}}}}}' "$G/threads-92" 2>/dev/null ||
			echo '{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}') answer "$@" ;;
	*planningStatuses*) echo '[{"id":"S_TODO","name":"Todo"},{"id":"S_PROG","name":"In progress"},{"id":"S_REV","name":"In review"}]' ;;
	# The status set, in status-last and in status-<n> for its issue.
	*setIssueStatus*)
		s=$(printf '%s\n' "$*" | grep -o 'S_[A-Z]*' | head -1) i=$(F=i field "$@")
		echo "$s" >"$G/status-last"
		echo "$s" >"$G/status-${i#I_}"
		echo '{}' ;;
	# The boards: what is sent to add a Status option is kept, and the field comes back with the ids sent.
	*"--input -"*) cat >"$G/add-status-sent"; jq -c '[.variables.o[] | {id: (.id // "OPT_NEW"), name}]' "$G/add-status-sent" ;;
	# An issue's cards, in items.json, none without it. With no-project-scope the token lacks read:project: GitHub
	# answers an error for each field asked, which gh prints, and the answer it printed holds no cards. With
	# items-broken, gh fails another way.
	*projectItems*)
		if [ -f "$G/no-project-scope" ]; then
			echo '{"data":{"repository":{"issue":{"projectItems":null}}},"errors":[{"type":"INSUFFICIENT_SCOPES","message":"Your token has not been granted the required scopes to execute this query."}]}'
			for f in projectItems id project title; do
				echo "gh: Your token has not been granted the required scopes to execute this query. The '$f' field requires one of the following scopes: ['read:project'], but your token has only been granted the: ['gist', 'read:org', 'repo'] scopes. Please modify your token's scopes at: https://github.com/settings/tokens." >&2
			done
			exit 1
		fi
		[ ! -f "$G/items-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
		cat "$G/items.json" 2>/dev/null || echo '{"data":{"repository":{"issue":{"projectItems":{"nodes":[]}}}}}' ;;
	# A card moved: the option sent, in card-moves. GitHub takes $o as a String: an option id sent typed (-F)
	# that is all digits reaches it as a number, and is refused. With no-project-write the token has read:project
	# but not project: GitHub refuses the move for its scopes, gh printing its error.
	*updateProjectV2ItemFieldValue*)
		if [ -f "$G/no-project-write" ]; then
			echo '{"data":{"updateProjectV2ItemFieldValue":null},"errors":[{"type":"INSUFFICIENT_SCOPES","message":"Your token has not been granted the required scopes to execute this query."}]}'
			echo "gh: Your token has not been granted the required scopes to execute this query. The 'updateProjectV2ItemFieldValue' field requires one of the following scopes: ['project'], but your token has only been granted the: ['gist', 'read:org', 'read:project', 'repo'] scopes. Please modify your token's scopes at: https://github.com/settings/tokens." >&2
			exit 1
		fi
		prev="" opt=""
		for a in "$@"; do
			case "$prev $a" in "-F o="*)
				case "${a#o=}" in "" | *[!0-9]*) ;; *) echo 'gh: Variable $o of type String! was provided invalid value' >&2; exit 1 ;; esac ;;
			esac
			case "$a" in o=*) opt=${a#o=} ;; esac
			prev=$a
		done
		echo "$opt" >>"$G/card-moves"; echo '{}' ;;
	# With no-project-scope the token lacks read:project: GitHub answers an error for each field asked, which gh
	# prints, and the answer it printed holds no boards. With boards-broken, gh fails another way.
	*projectsV2*)
		if [ -f "$G/no-project-scope" ]; then
			echo '{"data":{"repository":{"projectsV2":null}},"errors":[{"type":"INSUFFICIENT_SCOPES","message":"Your token has not been granted the required scopes to execute this query."}]}'
			for f in projectsV2 number title name; do
				echo "gh: Your token has not been granted the required scopes to execute this query. The '$f' field requires one of the following scopes: ['read:project'], but your token has only been granted the: ['gist', 'read:org', 'repo'] scopes. Please modify your token's scopes at: https://github.com/settings/tokens." >&2
			done
			exit 1
		fi
		[ ! -f "$G/boards-broken" ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }
		cat "$G/boards.json" 2>/dev/null || echo '{"data":{"repository":{"projectsV2":{"nodes":[]}}}}' ;;
	*"projectV2(number"*) cat "$G/board.json" 2>/dev/null || echo null ;;
	# The queue's issues, as GitHub filters them: the ones assigned to the user, those in queue, each assigned to
	# tester unless it names its assignees; and the ones with the label ready for development, those of queue and
	# of labelled (issues assigned to nobody or to other accounts), whoever they are assigned to.
	*"filterBy: {assignee: "*) queue | jq -c '.assignees = (.assignees // {nodes: [{login: "tester"}]})' ;;
	*"filterBy: {labels: "*)
		{ queue | jq -c '.assignees = (.assignees // {nodes: [{login: "tester"}]})'; cat "$G/labelled" 2>/dev/null; } |
			jq -c 'select(any((.labels.nodes // [])[]; .name == "ready for development"))' ;;
	# One issue as the queue has it, open and assigned to the user, or as labelled has it: what team start-dev
	# --workable reads. With blocked-on-take-<n>, issue <n> is blocked by #12 as soon as a machine has taken it.
	*"assignees(first"*)
		n=$(F=n field "$@")
		b=false
		[ ! -f "$G/blocked-on-take-$n" ] || ! grep -q "takes #$n\$" "$G/comments/$n".* 2>/dev/null || b=true
		{ queue; cat "$G/labelled" 2>/dev/null; } | jq -c --argjson n "$n" --argjson b "$b" 'select(.number == $n) | .state = (.state // "OPEN") | .assignees = (.assignees // {nodes: [{login: "tester"}]})
			| if $b then .blockedBy = {nodes: [{number: 12, state: "OPEN", repository: {nameWithOwner: "test/repo"}}]} else . end' ;;
	# One issue's state and status, as the queue has it (closed with closed-<n>), through the caller's --jq filter:
	# what the daemon reads of an issue whose start never finished.
	*"state status {"*)
		n=$(F=i field "$@") s=OPEN
		[ ! -f "$G/closed-$n" ] || s=CLOSED
		J=$(queue | jq -c --argjson n "$n" --arg s "$s" 'select(.number == $n) | {data: {repository: {issue: {state: $s, status: .status}}}}') answer "$@" ;;
	# An issue's node id: I_<its number>.
	*"issue(number"*) echo "I_$(F=i field "$@")" ;;
	# A "blocked by" relationship added or taken away: the mutation and the two issues, in blocks.
	*BlockedBy*) printf '%s\n' "$*" | grep -o -e '[a-zA-Z]*BlockedBy(' -e '[ib]=I_[0-9]*' | tr -d '(' | paste -sd' ' >>"$G/blocks"; echo '{}' ;;
	*) queue ;;
	esac ;;
# An issue's linked branches, and a branch made for it from a base (<n>-made, on origin, then its linked branch).
# Each call in develop.log. With list-fails-<n> each listing of issue <n> fails, and with make-fails-<n> each
# branch made for it, with the file's first line, taken off, while it has lines; with make-lands-<n>, GitHub
# makes the branch all the same. With develop-slow-<n>, each call on issue <n> takes 5 seconds.
"issue develop "*)
	echo "$*" >>"$G/develop.log"
	[ ! -f "$G/develop-slow-$3" ] || sleep 5
	f="$G/make-fails-$3"
	[ "$4" != --list ] || f="$G/list-fails-$3"
	if [ -s "$f" ]; then
		[ "$4" = --list ] || [ ! -f "$G/make-lands-$3" ] || { git -C "$TT/test/repo.git" update-ref "refs/heads/$3-made" "refs/heads/$5"; printf '%s-made\thttps://x\n' "$3" >"$G/develop-$3"; }
		head -1 "$f" >&2
		tail -n +2 "$f" >"$f.t"
		mv "$f.t" "$f"
		exit 1
	fi
	case "$3 $4" in
	"44 --list") echo "44-new-thing	https://x" ;;
	"66 --list") echo "66-older	https://x" ;;
	"80 --list") echo "80-fork-thing	https://x" ;;
	# Any other issue's linked branch: the one in develop-<n>, none without it.
	*" --list") cat "$G/develop-$3" 2>/dev/null || true ;;
	*" --base")
		git -C "$TT/test/repo.git" update-ref "refs/heads/$3-made" "refs/heads/$5" || exit 1
		printf '%s-made\thttps://x\n' "$3" >"$G/develop-$3"
		echo "https://github.com/test/repo/tree/$3-made" ;;
	*) echo "gh stub: unhandled: $*" >>"$G/unhandled"; exit 1 ;;
	esac ;;
# The plugin's own repository, for team report. The REST listing has an issue as soon as it is opened, and a
# pull request among the issues it lists; the search index behind `gh issue list --label` has not seen it yet.
"api repos/"*"/issues?labels=flow-report&state=open&per_page=100")
	{
		for f in "$G/issues/"*.meta; do
			grep -q 'labels=flow-report' "$f" 2>/dev/null || continue
			n=$(basename "$f" .meta)
			jq -n --rawfile t "$G/issues/$n.title" --argjson n "$n" '{number: $n, title: ($t | rtrimstr("\n"))}'
		done
		[ ! -f "$G/report-pr" ] || jq -n --rawfile t "$G/report-pr" '{number: 900, title: ($t | rtrimstr("\n")), pull_request: {url: "https://x/pulls/900"}}'
	} | jq -s '.' ;;
"issue list -R "*" --state open --label flow-report "*) echo '[]' ;;
"label list -R "*" --limit 200 --json name --jq .[].name") cat "$G/plugin-labels" 2>/dev/null || echo flow-report ;;
*) echo "gh stub: unhandled: $*" >>"$G/unhandled"; exit 1 ;;
esac
EOF
# A fake claude: the agent list comes from a file, stop and rm are recorded. With --cwd <folder> it lists only the
# sessions started under that folder as the real CLI matches them: one in <dir>/.claude/worktrees/<x> by <dir>
# (`--cwd` on its own folder does not list it), any other by its own cwd; one with no cwd started in the main
# checkout. A plugin update installs, on the account it runs on, each version `publish` lists for that account
# ("<account folder> <version>" per line, the version's files in releases/<version>) and not installed there yet;
# each session `reloads` lists for a version it installs ("<session folder> <version>" per line) reloads it at
# once, as a session between turns does (hooks/sessions.tsx): its `version` reaches it. With no arguments, an
# interactive session in its folder, where the user accepts the trust dialog and exits: the workspace trust on that
# folder in its account's .claude.json, the home's for the default account. Every call goes in claude-gh-repo.log,
# on one line (a prompt's lines joined), after the repository GH_REPO names in its environment (none without one).
cat >"$T/bin/claude" <<'EOF'
#!/bin/sh
printf '%s %s\n' "${GH_REPO:-none}" "$(printf '%s' "$*" | tr '\n' ' ')" >>"$TT/claude-gh-repo.log"
case "$1" in
"")
	f="${CLAUDE_CONFIG_DIR:-$HOME}/.claude.json"
	[ -s "$f" ] || echo '{}' >"$f"
	jq --arg r "$PWD" '.projects[$r].hasTrustDialogAccepted = true' "$f" >"$f.t" && mv "$f.t" "$f"
	echo "trusted $PWD" >>"$TT/claude.log" ;;
agents)
	under=$(prev=""; for a in "$@"; do [ "$prev" != --cwd ] || printf '%s' "$a"; prev=$a; done)
	{ cat "$TT/agents.json" 2>/dev/null || echo '[]'; } | jq --arg u "$under" --arg root "$TT/repo" \
		'[.[] | ((.cwd // $root) | sub("/\\.claude/worktrees/.*$"; "")) as $c | select($u == "" or $c == $u or ($c | startswith($u + "/")))]' ;;
# claude auth status: logged in, unless the account's folder has a file logged-out.
auth)
	if [ -f "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/logged-out" ]; then echo '{"loggedIn": false}'; exit 1; fi
	echo '{"loggedIn": true}' ;;
# With bg-stdin, what a background session gets on its stdin goes there: what it would read as more of its prompt.
# With bg-unique, each background session gets a job and a session id of its own, added to the agent list, as
# when several machines start developers at once; one at a time. bg-accounts.log gets the account of each one
# (its CLAUDE_CONFIG_DIR, "default" for none) and the folder it starts in. With bg-fails-<n>, the developer of issue
# <n> does not start on the first machine (TEAM_MACHINE) it is started on, nor later there, as in a folder claude
# does not trust: that machine in bg-failed-<n>.
--bg)
	echo "$*" >>"$TT/claude.log"
	echo "${CLAUDE_CONFIG_DIR:-default} $PWD" >>"$TT/bg-accounts.log"
	# The repository GH_REPO names in its environment, then in the settings it starts with (--settings, their env),
	# none without one; and the folder it starts in.
	set=$(prev=""; for a in "$@"; do [ "$prev" != --settings ] || printf '%s' "$a"; prev=$a; done)
	[ -n "$set" ] || set='{}'
	echo "${GH_REPO:-none} $(printf '%s' "$set" | jq -r '.env.GH_REPO // "none"') $PWD" >>"$TT/bg-gh-repo.log"
	# And those settings themselves, one line each, {} without any.
	printf '%s\n' "$set" >>"$TT/bg-settings.log"
	[ ! -f "$TT/bg-stdin" ] || cat >>"$TT/bg-stdin"
	n=$(printf '%s' "${7:-}" | sed -n 's/^.* · dev #\([0-9]*\) · .*$/\1/p')
	if [ -n "$n" ] && [ -f "$TT/bg-fails-$n" ]; then
		(set -C; echo "${TEAM_MACHINE:-}" >"$TT/bg-failed-$n") 2>/dev/null
		if [ "$(cat "$TT/bg-failed-$n")" = "${TEAM_MACHINE:-}" ]; then
			echo "Workspace not trusted. Run \`claude\` in $PWD" >&2
			exit 1
		fi
	fi
	if [ -f "$TT/bg-unique" ]; then
		until mkdir "$TT/bg.lock" 2>/dev/null; do sleep 0.05; done
		n=$(($(cat "$TT/bg-n" 2>/dev/null || echo 0) + 1))
		echo "$n" >"$TT/bg-n"
		job=$(printf 'bb%06x' "$n")
		sid=$(printf 'bbbbbbbb-0000-0000-0000-%012d' "$n")
		{ cat "$TT/agents.json" 2>/dev/null || echo '[]'; } | jq --arg j "$job" --arg s "$sid" --arg c "$PWD" '. + [{id: $j, sessionId: $s, cwd: $c, status: "running", state: "working"}]' >"$TT/agents.json.t"
		mv "$TT/agents.json.t" "$TT/agents.json"
		rmdir "$TT/bg.lock"
		echo "backgrounded · $job · started"
	else
		echo "backgrounded · abcd1234 · started"
	fi ;;
plugin)
	echo "$*" >>"$TT/claude.log"
	# claude plugin install: version 1.0.0 on the account it runs on, in plugin-install.log with that account's
	# CLAUDE_CONFIG_DIR ("default" for none); with install-fails, the marketplace cannot be reached.
	if [ "$2" = install ]; then
		echo "${CLAUDE_CONFIG_DIR:-default} $*" >>"$TT/plugin-install.log"
		[ ! -f "$TT/install-fails" ] || { echo "Failed to add marketplace: could not reach github.com" >&2; exit 1; }
		mkdir -p "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/plugins/cache/team/team/1.0.0"
		echo "Successfully installed plugin: team@team"
		exit 0
	fi
	[ "$2" = update ] || exit 0
	home=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
	got=""
	while read -r account version; do
		[ "$account" = "$home" ] && [ ! -e "$home/plugins/cache/team/team/$version" ] || continue
		mkdir -p "$home/plugins/cache/team/team"
		ln -s "$TT/releases/$version" "$home/plugins/cache/team/team/$version"
		got=$version
		while read -r folder at; do [ "$at" != "$version" ] || echo "$at" >"$folder/version"; done <"$TT/reloads"
	done <"$TT/publish"
	if [ -n "$got" ]; then echo "Plugin \"team\" updated to $got"; else echo "Plugin \"team\" is already at the latest version"; fi ;;
*) echo "$*" >>"$TT/claude.log" ;;
esac
EOF
: >"$T/publish"
: >"$T/reloads"
# A fake curl, for install.sh: a download from the plugin's GitHub releases comes from dl/v<version>/<file>, or
# dl/latest/<file> for the latest release; one that is not there fails as curl -f fails. Each URL goes in
# curl.log.
cat >"$T/bin/curl" <<'EOF'
#!/bin/sh
out="" url=""
while [ $# -gt 0 ]; do
	case "$1" in
	-o) out=$2; shift 2 ;;
	-*) shift ;;
	*) url=$1; shift ;;
	esac
done
echo "$url" >>"$TT/curl.log"
releases=https://github.com/alessandrolattao/team/releases
case "$url" in
"$releases/download/"*) f="$TT/dl/${url#"$releases/download/"}" ;;
"$releases/latest/download/"*) f="$TT/dl/latest/${url#"$releases/latest/download/"}" ;;
*) f="" ;;
esac
[ -n "$f" ] && [ -f "$f" ] || { echo "curl: (22) The requested URL returned error: 404" >&2; exit 22; }
cp "$f" "$out"
EOF
chmod +x "$T/bin/curl"
# The platform of a release's binary, as install.sh names it.
case "$(uname -m)" in x86_64 | amd64) arch=amd64 ;; *) arch=arm64 ;; esac
platform="$(uname -s | tr '[:upper:]' '[:lower:]')_$arch"
# put_team <file>: <file> as the team on PATH, in $T/up, moved into place as install.sh does, so a team running
# from there keeps its own file; the shell, which remembers where it found team, looks for it again.
put_team() { cp "$1" "$T/up/.team.t" && mv -f "$T/up/.team.t" "$T/up/team" && hash -r; }
sum256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
# release <version> [<source>]: the plugin's files as that version publishes them, in releases/<version>, its
# install.sh this checkout's; and its GitHub release, in dl/v<version>: its team for this platform, built from
# this checkout (or <source>), and checksums.txt.
release() {
	mkdir -p "$T/releases/$1/.claude-plugin" "$T/dl/v$1"
	cp -R "$W/skills" "$W/briefs" "$W/hooks" "$W/install.sh" "$T/releases/$1/"
	printf '{"name": "team", "version": "%s"}\n' "$1" >"$T/releases/$1/.claude-plugin/plugin.json"
	build "$1" "$T/dl/v$1/team_$platform" "${2:-$W}" || echo "FAIL go build $1"
	(cd "$T/dl/v$1" && sum256 "team_$platform" >checksums.txt)
}
cat >"$T/bin/clessidra" <<'EOF'
#!/bin/sh
[ "${1:-}" = --json ] || { echo "5h  ██░░░░░░░░   20%  reset 23:00 · lasts"; exit 0; }
cat <<JSON
{"account": "/x", "windows": [
 {"window": "5h", "outcome": "runs_out", "used": 80, "resets_at": "$(date +%F)T23:50:00+00:00", "runs_out_at": "$(date +%F)T23:00:00+00:00", "short_by_minutes": 50},
 {"window": "7d", "outcome": "lasts", "used": 11, "resets_at": "2030-12-01T17:00:00+00:00", "runs_out_at": null, "short_by_minutes": null}
]}
JSON
EOF
# The service managers, for team daemon and install.sh: each call in service.log. A service started (enable --now,
# restart, bootstrap, kickstart) is active (service-active) and runs the team its unit or launch agent names,
# whose version it records as the daemon does (cluster/daemon.version), only later with service-slow; stopped,
# it is not active. With service-activating, it starts it again, none running: systemd's activating (the seconds
# of RestartSec), launchd's launch agent loaded but not running. With systemd-quiet, systemd's user manager does
# not answer. Its user manager's default OOM policy is stop, or the one a reexec read from the last drop-in of
# user.conf.d, in the user's configuration folder, that sets one (oom-policy).
cat >"$T/bin/systemctl" <<'EOF'
#!/bin/sh
echo "systemctl $*" >>"$TT/service.log"
runs() {
	bin=$(sed -n 's/^ExecStart=//p' "$XDG_CONFIG_HOME/systemd/user/team.service" 2>/dev/null | sed 's/ daemon$//; s/^"//; s/"$//; s#^%h#'"$HOME"'#')
	touch "$TT/service-active"
	[ ! -f "$TT/service-slow" ] || return 0
	mkdir -p "$XDG_STATE_HOME/team/cluster"
	"$bin" version >"$XDG_STATE_HOME/team/cluster/daemon.version" 2>/dev/null || true
}
case "$*" in
"--user daemon-reload") [ ! -f "$TT/systemd-quiet" ] ;;
"--user daemon-reexec")
	[ ! -f "$TT/systemd-quiet" ] || { echo "Failed to connect to user scope bus via local transport: No such file or directory" >&2; exit 1; }
	cat "$XDG_CONFIG_HOME"/systemd/user.conf.d/*.conf 2>/dev/null | sed -n 's/^DefaultOOMPolicy=//p' | tail -1 >"$TT/oom-policy" ;;
"--user show -p DefaultOOMPolicy --value")
	[ ! -f "$TT/systemd-quiet" ] || { echo "Failed to connect to user scope bus via local transport: No such file or directory" >&2; exit 1; }
	p=$(cat "$TT/oom-policy" 2>/dev/null)
	echo "${p:-stop}" ;;
"--user is-active --quiet team.service") [ -f "$TT/service-active" ] ;;
"--user is-active team.service")
	if [ -f "$TT/service-active" ]; then echo active; elif [ -f "$TT/service-activating" ]; then echo activating; exit 3; else echo inactive; exit 3; fi ;;
"--user enable --now team.service" | "--user restart team.service") runs ;;
"--user disable --now team.service") rm -f "$TT/service-active" ;;
esac
EOF
cat >"$T/bin/launchctl" <<'EOF'
#!/bin/sh
echo "launchctl $*" >>"$TT/service.log"
runs() {
	bin=$(sed -n 's#.*<key>ProgramArguments</key><array><string>\([^<]*\)</string>.*#\1#p' "$HOME/Library/LaunchAgents/team.daemon.plist" 2>/dev/null)
	touch "$TT/service-active"
	[ ! -f "$TT/service-slow" ] || return 0
	mkdir -p "$XDG_STATE_HOME/team/cluster"
	"$bin" version >"$XDG_STATE_HOME/team/cluster/daemon.version" 2>/dev/null || true
}
case "$1" in
print)
	if [ -f "$TT/service-active" ]; then echo "	state = running"; elif [ -f "$TT/service-activating" ]; then echo "	state = spawn scheduled"; else exit 113; fi ;;
bootstrap | kickstart) runs ;;
bootout) rm -f "$TT/service-active" ;;
esac
EOF
# nvidia-smi fails, as with no NVIDIA driver: no daemon of the checks reads a GPU of this host's (the AMD ones
# come from the folder each machine's TEAM_DRM names).
cat >"$T/bin/nvidia-smi" <<'EOF'
#!/bin/sh
echo "NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver." >&2
exit 9
EOF
chmod +x "$T/bin/gh" "$T/bin/claude" "$T/bin/clessidra" "$T/bin/systemctl" "$T/bin/launchctl" "$T/bin/nvidia-smi"
: >"$T/service.log"
# service_of <team>: the daemon's service as install.sh registers it (a systemd user unit and a launch agent, the
# one of this platform counts), running that team.
service_of() {
	mkdir -p "$XDG_CONFIG_HOME/systemd/user" "$HOME/Library/LaunchAgents"
	printf '[Service]\nExecStart="%s" daemon\n' "$1" >"$XDG_CONFIG_HOME/systemd/user/team.service"
	printf '<plist><dict><key>ProgramArguments</key><array><string>%s</string><string>daemon</string></array></dict></plist>\n' "$1" >"$HOME/Library/LaunchAgents/team.daemon.plist"
}
# waits <seconds> <command...>: until the command succeeds, at most that long.
waits() {
	w=$(($1 * 10))
	shift
	until "$@" || [ "$w" -le 0 ]; do
		sleep 0.1
		w=$((w - 1))
	done
}
# What install.sh says of the daemon's service it started, on this platform.
case "$(uname -s)" in
Darwin) svc_runs="the daemon runs as the launch agent team.daemon" ;;
*) svc_runs="the daemon runs as the user service team.service" ;;
esac

# A real repository with an origin, a branch for issue 42 and its worktree. Its URL ends in test/repo, the
# repository gh resolves. 42 and 43 have theirs where older developers had them, under the main checkout's
# .claude/worktrees/; new ones go beside it, in $WT.
mkdir -p "$T/test"
git init -q --bare -b main "$T/test/repo.git"
git clone -q "$T/test/repo.git" "$T/repo" 2>/dev/null
ROOT="$T/repo"
WT="$ROOT.worktrees"
git -C "$ROOT" -c user.email=t@t -c user.name=t commit -q --allow-empty -m init
git -C "$ROOT" push -q origin main
git -C "$ROOT" branch -q 42-feature
git -C "$ROOT" push -q origin 42-feature
git -C "$ROOT" branch -q 43-other
git -C "$ROOT" push -q origin 43-other
mkdir -p "$ROOT/.claude/worktrees"
git -C "$ROOT" worktree add -q "$ROOT/.claude/worktrees/42-feature" 42-feature
git -C "$ROOT" worktree add -q "$ROOT/.claude/worktrees/43-other" 43-other

TL1=11111111-0000-0000-0000-000000000001
TL2=11111111-0000-0000-0000-000000000002
DEV=22222222-0000-0000-0000-000000000042
DEV2=22222222-0000-0000-0000-000000000043
SPK=33333333-0000-0000-0000-000000000001

echo "== team role"
cd "$ROOT" || exit 1
team role "$TL1" tech-lead "" >/dev/null
date +%s >"$S/$TL1/alive"
ok "tech lead name" "$(cat "$S/$TL1/name")" "repo · tech lead"
ok "where the user can write, only its name" "$(team role "$TL1" tech-lead)" "repo · tech lead"
echo READ >"$G/permission"
out=$(team role "$TL1" tech-lead); code=$?
ok "where the user can only read, a line says so before the name, for the tech lead to tell the user" "$code | $out" "0 | the user can only read test/repo here, so the plugin's flow cannot run. Tell the user in one line.
repo · tech lead"
ok "and the tech lead is recorded all the same" "$(st "$TL1" role) $(st "$TL1" repo)" "tech-lead test/repo"
rm -f "$G/permission"
out=$(team role "$TL2" tech-lead)
ok "a second tech lead for the repository is refused" "$(printf '%s' "$out" | grep -c 'already has a tech lead') $([ -f "$S/$TL2/status" ] && echo registered || echo not-registered)" "1 not-registered"
ok "a tech lead is registered on the main checkout" "$(cat "$S/$TL1/cwd")" "$ROOT"
(cd "$ROOT/.claude/worktrees/42-feature" && team role "$TL1" tech-lead >/dev/null)
ok "from a worktree of it too, never on the worktree, which can be removed" "$(cat "$S/$TL1/cwd")" "$(cd "$ROOT" && pwd -P)"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
team role "$DEV" dev 42 42-feature >/dev/null
date +%s >"$S/$DEV/alive"
ok "developer name: repo, role, the issue's status, title" "$(cat "$S/$DEV/name")" "repo · dev #42 · in progress · Title 42"
ok "its stage on the board: in progress" "$(st "$DEV" stage)" "in progress"
ok "developer place" "$(st "$DEV" place)" "worktree 42"
cd "$ROOT/.claude/worktrees/43-other" || exit 1
team role "$DEV2" dev 43 43-other >/dev/null
date +%s >"$S/$DEV2/alive"
cd "$ROOT" || exit 1
team role "$SPK" spike "flaky ci" >/dev/null

echo "== a session's state: never the folder of a session that is not there"
# A session already removed, or one outside the team: what a command sets for it leaves nothing behind, and only
# team role makes a session's folder (state.Set and state.StatusSet: a Go unit test's).
GHOST=99999999-0000-0000-0000-000000000099
out=$(CLAUDE_CODE_SESSION_ID=$GHOST team status working "one more look" 2>/dev/null); code=$?
ok "team status for a session with no folder: no folder" "$code $([ -e "$S/$GHOST" ] && echo folder || echo none)" "0 none"
ok "team role makes the folder it registers" "$(st "$SPK" role) $(cat "$S/$SPK/role" 2>/dev/null)" "spike spike"

echo "== team --help: the commands in groups, the internal ones hidden; a command's --help prints its help"
out=$(team --help 2>&1); code=$?
ok "the five groups, in their order" "$code | $(printf '%s\n' "$out" | grep -v -e '^ ' -e '^$' -e ':$' -e '^The team plugin' -e '^Use ')" "0 | Talking: messages between the sessions and to the plugin
Planning: the tech lead's issues and the repository's settings
An issue's work: developers, reviewers, QA agents
Sessions: who works on what
Machines and the plugin"
ok "with every command the sessions and the user run, and none in no group" "$(printf '%s\n' "$out" | grep -c -E '^  [a-z-]+ +[A-Z]') $(printf '%s\n' "$out" | grep -c -e '^Available Commands:' -e '^Additional Commands:')" "36 0"
ok "none of those only the daemon, the hooks and other team commands run" "$(printf '%s\n' "$out" | grep -c -E '^  (dispatch|resume-agents|start-review|start-qa|hook) ')" "0"
ok "which still answer, their help too" "$(for c in dispatch resume-agents start-review start-qa hook; do team "$c" --help | sed -n 4p; done)" "  team dispatch [--comments | --starts]
  team resume-agents
  team start-review <issue>
  team start-qa <issue>
  team hook [command]"
out=$(team version --help 2>&1); code=$?
ok "team version --help prints its help, not the version" "$code | $out" "0 | Prints the binary's version (dev for a build from source)

Usage:
  team version

Flags:
  -h, --help   help for version"
before=$(jq -c . "$S/$DEV/status")
out=$(CLAUDE_CODE_SESSION_ID=$DEV team done -h 2>&1); code=$?
ok "team done -h prints its usage line and ends nothing" "$code | $(printf '%s\n' "$out" | sed -n 4p) | $(jq -c . "$S/$DEV/status")" "0 |   team done \"<how it ended, one line>\" | $before"
ok "team help <command> the same" "$(team help done | sed -n 4p)" '  team done "<how it ended, one line>"'
ok "team review --help lists its subcommands, each with what it does" "$(team review --help | grep -c -E '^  (needed|request|pass|fail) +[A-Z]')" "4"
ok "and each one's own help says it, above its usage line" "$(for c in needed request pass fail; do team review "$c" --help | sed -n '1p;4p'; done)" 'Prints yes when the issue carries the label review, no otherwise
  team review needed <issue>
The developer: asks for a code review of its pushed head, and the plugin starts a reviewer on it
  team review request <issue>
The reviewer: records the pass for the head it reviews, the one team push and team merge need
  team review pass <issue> "<what the reviewer checked>"
The reviewer: records the fail for the head it reviews, in place of a pass recorded for it, so team push and team merge refuse that head
  team review fail <issue> "<what blocks>"'
out=$(team review 2>&1); code=$?
ok "team review with no subcommand: its usage error, as before" "$code | $out" "2 | team review: request, pass, fail or needed"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team status done "it ended" 2>&1); code=$?
ok "team status done is no more: refused, the state as it was" "$code | $out | $(jq -c . "$S/$DEV/status")" "2 | unknown state 'done': working or waiting | $before"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team status you "a login" 2>&1); code=$?
ok "nor team status you" "$code | $out" "2 | unknown state 'you': working or waiting"
out=$(team inbox list 2>&1); code=$?
ok "nor team inbox list" "$code | $out" "2 | usage: team inbox read"
out=$(team claim host 2>&1); code=$?
ok "nor team claim host" "$code | $out" "2 | usage: team claim take|release|who <issue>"
for gone in mode automode; do
	out=$(team "$gone" 2>&1); code=$?
	ok "nor team $gone: an unknown command" "$code | $(printf '%s\n' "$out" | head -1)" "2 | team: unknown command \"$gone\" for \"team\""
done

echo "== team status: waiting, and others, the same state"
cp "$S/$DEV/status" "$T/dev-status"
for word in waiting others; do
	out=$(CLAUDE_CODE_SESSION_ID=$DEV team status "$word" "the tech lead"); code=$?
	ok "team status $word: waiting, purple, answered by the name its help shows" "$code | $out | $(jq -c '{state, detail}' "$S/$DEV/status")" '0 | state: waiting | {"state":"others","detail":"the tech lead"}'
	cp "$T/dev-status" "$S/$DEV/status"
done
rm -f "$T/dev-status"
ok "waiting is the form its help shows" "$(team status --help | sed -n 4p)" '  team status working "<what you are doing>" [--for <minutes>] | waiting "<who or what you wait for>"'

echo "== team stage: the step of the issue's work, which the board shows"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team stage testing)
ok "a developer that starts testing says so" "$out | $(st "$DEV" stage)" "stage: testing | testing"
ok "its state stays as it was" "$(st "$DEV" state)" "working"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team stage in progress)
ok "a stage of two words, given as two" "$out | $(st "$DEV" stage)" "stage: in progress | in progress"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team stage "code review")
ok "or as one" "$out" "stage: code review"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team stage qa)
ok "written as the stages are named, whatever its case" "$out | $(st "$DEV" stage)" "stage: QA | QA"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team stage deploying 2>&1); code=$?
ok "an unknown stage: refused, the stages named, the stage as it was" "$code | $out | $(st "$DEV" stage)" "2 | unknown stage 'deploying': in progress, testing, code review, QA, pushing, CI | QA"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team stage 2>&1); code=$?
ok "no stage: the stages named" "$code | $out" "2 | team stage: in progress, testing, code review, QA, pushing, CI"
out=$(CLAUDE_CODE_SESSION_ID='' team stage testing 2>&1); code=$?
ok "outside a session: refused" "$code | $out" "2 | team stage: run it from a session"
CLAUDE_CODE_SESSION_ID=$GHOST team stage testing >/dev/null 2>&1
ok "a session with no folder: no folder" "$([ -e "$S/$GHOST" ] && echo folder || echo none)" "none"
CLAUDE_CODE_SESSION_ID=$DEV team stage in progress >/dev/null

echo "== team comment"
tab=$(printf '\t')
: >"$G/rest.log"
out=$(echo "Quale tabella legge il nuovo endpoint?" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead")
last=$(ls -t "$G/comments" | head -1)
ok "header names writer and reader" "$(head -1 "$G/comments/$last")" "**dev #42 → tech lead**"
ok "posted through the REST API, the body from a file" "$(sed 's/body=@.*/body=@/' "$G/rest.log")" "api repos/test/repo/issues/42/comments --jq .html_url -F body=@"
ok "and its link printed" "$out" "https://github.com/test/repo/issues/42#issuecomment-${last#42.}"
ok "the writer waits on another agent" "$(st "$DEV" state)" "others"
ok "and records whom it waits on" "$(st "$DEV" waits_on)" "tech lead"
ok "and its question: when, the thread, to whom, its link, its first line" "$(cut -f1 "$S/$DEV/questions" | grep -c -E '^[0-9]{10}$') $(cut -f2- "$S/$DEV/questions")" "1 42${tab}tech lead${tab}$out${tab}Quale tabella legge il nuovo endpoint?"
echo "Serve il login AWS" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 you >/dev/null 2>&1; code=$?
ok "a developer never writes to the user" "$code" "2"
echo "Mi serve il login AWS" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 42 you >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "a tech lead to the user: a real mention" "$(head -1 "$G/comments/$last")" "**tech lead → @tester**"
ok "to the user: label question, through the REST API" "$(cat "$G/labels-added")" "42 question"
ok "to the user: yellow" "$(st "$TL1" state)" "you"
ok "to the user: waits on the user" "$(st "$TL1" waits_on)" "the user"
# The user's answer reached it: the hooks module ended the wait.
jq -c '.state = "working" | del(.asked_on, .waits_on)' "$S/$TL1/status" >"$S/$TL1/status.t" && mv "$S/$TL1/status.t" "$S/$TL1/status"
echo "PR 50 riguarda la 42" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 50 dev --fyi >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "on a pull request, dev means the issue's developer; news says fyi" "$(head -1 "$G/comments/$last")" "**tech lead → dev #42** · fyi"
ok "--fyi leaves the writer's state" "$(st "$TL1" state)" "working"
ok "--fyi records nobody to wait on" "$(st "$TL1" waits_on)" ""
echo "Ho finito i test" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" --fyi >/dev/null
ok "nor a question" "$(wc -l <"$S/$DEV/questions" | tr -d ' ')" "1"
# What each session wrote on GitHub, and to whom: a wake for a comment it answered since is dropped.
ok "the writer records the thread and whom it wrote to, whatever it asks" "$(cut -f2,3 "$S/$DEV/commented" | sort | uniq -c | tr -s ' ')" " 2 42${tab}tech lead"
ok "a comment on a pull request is recorded on the issue it closes" "$(tail -1 "$S/$TL1/commented" | cut -f2,3)" "42${tab}dev #42"
ok "with when it was written" "$(tail -1 "$S/$TL1/commented" | cut -f1 | grep -c -E '^[0-9]{10}$')" "1"
# During a turn (its `idle` there and empty: hooks/sessions.tsx empties it when a turn starts) the writer goes on
# working: the wait is kept for the turn's end (resume_to), which puts it back. Between turns (an `idle` with the
# time the last one ended, or none, as above) it shows at once.
cp "$S/$DEV/status" "$T/dev-status" && cp "$S/$TL1/status" "$T/tl1-status"
jq -c '.state = "working" | .detail = "gave the checkout back" | del(.waits_on, .resume_to)' "$S/$DEV/status" >"$S/$DEV/status.t" && mv "$S/$DEV/status.t" "$S/$DEV/status"
: >"$S/$DEV/idle"
before=$(jq -c '{state, detail, since}' "$S/$DEV/status")
echo "Push fermo, passo alla prossima decisione" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" >/dev/null
ok "in a turn the writer stays as it was: working, its detail, its since" "$(jq -c '{state, detail, since}' "$S/$DEV/status")" "$before"
ok "the wait is kept for the turn's end, with the detail it shows then" "$(jq -c '.resume_to | {state, detail}' "$S/$DEV/status")" '{"state":"others","detail":"waits for tech lead: Push fermo, passo alla prossima decisione"}'
ok "since the comment" "$(jq -r '.resume_to.since' "$S/$DEV/status" | grep -c -E '^[0-9]{10}$')" "1"
ok "and whom it waits on" "$(st "$DEV" waits_on)" "tech lead"
CLAUDE_CODE_SESSION_ID=$DEV team status working "on the next decision" >/dev/null
ok "a state set after it wins: no wait left for the turn's end" "$(jq -c '{state, detail, waits_on, resume_to}' "$S/$DEV/status")" '{"state":"working","detail":"on the next decision","waits_on":null,"resume_to":null}'
echo "Push fermo, passo alla prossima decisione" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" >/dev/null
date +%s >"$S/$DEV/idle"
echo "Quale tabella legge il nuovo endpoint?" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" >/dev/null
ok "between turns the wait shows at once, and none is left for a turn's end" "$(jq -c '{state, detail, waits_on, resume_to}' "$S/$DEV/status")" '{"state":"others","detail":"waits for tech lead: Quale tabella legge il nuovo endpoint?","waits_on":"tech lead","resume_to":null}'
jq -c '.state = "working" | del(.asked_on, .waits_on, .resume_to)' "$S/$TL1/status" >"$S/$TL1/status.t" && mv "$S/$TL1/status.t" "$S/$TL1/status"
: >"$S/$TL1/idle"
echo "Rilascio la 0.9.1?" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 42 you >/dev/null
ok "a tech lead's question to the user in a turn: working, yellow from the turn's end" "$(st "$TL1" state) | $(jq -c '.resume_to | {state, detail}' "$S/$TL1/status")" 'working | {"state":"you","detail":"Rilascio la 0.9.1?"}'
ok "asked on the issue, waiting on the user" "$(st "$TL1" asked_on) | $(st "$TL1" waits_on)" "42 | the user"
mv "$T/dev-status" "$S/$DEV/status" && mv "$T/tl1-status" "$S/$TL1/status"
rm -f "$S/$DEV/idle" "$S/$TL1/idle"
# The options anywhere among the arguments; an unknown recipient posts nothing.
echo "Fatto" | team comment 42 --fyi "tech lead" >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "--fyi before the recipient is the option, not the recipient" "$(head -1 "$G/comments/$last")" "**team → tech lead** · fyi"
echo "Fatto" | team comment --fyi 42 "review #42" >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "and before the issue too; a reviewer by its address" "$(head -1 "$G/comments/$last")" "**team → review #42** · fyi"
before=$(ls "$G/comments" | wc -l)
: >"$G/rest.log"
for to in "--fyi" "tech-lead" "dev #" "dev #4x" "spike flaky ci"; do
	out=$(echo "Fatto" | team comment 42 "$to" 2>&1); code=$?
	ok "an unknown recipient ($to): a usage error, nothing posted" "$code $(printf '%s' "$out" | grep -c '^usage: team comment') $(ls "$G/comments" | wc -l) $(wc -l <"$G/rest.log" | tr -d ' ')" "2 1 $before 0"
done
out=$(echo "Fatto" | team comment 42 dev qa 2>&1); code=$?
ok "a second recipient: a usage error" "$code $(printf '%s' "$out" | grep -c 'one too many')" "2 1"
# To a developer: with a live one only the link; with none, a line says nobody reads it and what the dispatcher
# does, from team queue.
out=$(echo "Riprendi da qui" | team comment 42 dev --fyi)
ok "to a live developer, only the link" "$(printf '%s\n' "$out" | wc -l | tr -d ' ') $(printf '%s\n' "$out" | grep -c 'NOT READ YET')" "1 0"
printf '%s\n' '{"number":90,"title":"Ready one","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]},"status":{"name":"Todo","category":{"key":"unstarted"}}}' \
	'{"number":91,"title":"Reviewed one","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]},"status":{"name":"In review","category":{"key":"started"}}}' \
	'{"number":92,"title":"Parked one","labels":{"nodes":[{"name":"question"}]},"blockedBy":{"nodes":[{"number":12,"state":"OPEN","repository":{"nameWithOwner":"test/repo"}}]},"issueFieldValues":{"nodes":[]}}' \
	'{"number":95,"title":"Undecided one","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]},"status":{"name":"Todo","category":{"key":"unstarted"}}}' >"$G/queue"
decide 90
out=$(echo "Riprendi da qui" | team comment 90 dev); code=$?
last=$(ls -t "$G/comments" | head -1)
ok "to no developer, the comment is posted all the same" "$code $(head -1 "$G/comments/$last")" "0 **team → dev #90**"
ok "then the link and a line: nobody reads it, and the scheduler starts one on a workable issue" "$(printf '%s\n' "$out" | sed -n 2p)" "NOT READ YET: no developer session of #90 is running, so nobody reads this comment now. The scheduler starts one, which reads it: #90 is workable."
out=$(echo "Manca un passo" | team comment 50 "dev #91" --fyi)
ok "an issue in review: not workable, and team start-dev starts one" "$(printf '%s\n' "$out" | sed -n 2p)" "NOT READ YET: no developer session of #91 is running, so nobody reads this comment now, and the scheduler does not start one (In review: not workable); team start-dev 91 starts one."
ok "dev #<n> is that issue's developer, whatever the thread" "$(head -1 "$G/comments/$(ls -t "$G/comments" | head -1)")" "**team → dev #91** · fyi"
out=$(echo "x" | team comment 92 dev --fyi)
ok "each reason the issue is not workable" "$(printf '%s\n' "$out" | sed -n 2p | sed 's/.*(\(.*\)).*/\1/')" "not ready for development, blocked by #12, label question: not workable"
# Issue 95: ready, not started, nothing blocks it, and its technical decisions are another account's.
echo "2026-01-01T00:00:00Z someone" >"$G/decided-95"
out=$(echo "x" | team comment 95 dev --fyi)
ok "decisions written by another account count as none: the reason it is not workable" "$(printf '%s\n' "$out" | sed -n 2p | sed 's/.*(\(.*\)).*/\1/')" "no technical decisions from tester: not workable"
rm -f "$G/decided-95"
# Issue 96: ready for development and assigned to nobody, 97 to another account only: the queue lists them, and
# says whom each is assigned to.
printf '%s\n' '{"number":96,"title":"Nobody","assignees":{"nodes":[]},"labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' \
	'{"number":97,"title":"Elsewhere","assignees":{"nodes":[{"login":"someone"}]},"labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >"$G/labelled"
decide 96 97
out=$(echo "x" | team comment 96 dev --fyi)
ok "a ready issue assigned to nobody: the reason it is not workable" "$(printf '%s\n' "$out" | sed -n 2p | sed 's/.*(\(.*\)).*/\1/')" "assigned to nobody: not workable"
out=$(echo "x" | team comment 97 dev --fyi)
ok "a ready issue assigned to another account only: whom" "$(printf '%s\n' "$out" | sed -n 2p | sed 's/.*(\(.*\)).*/\1/')" "assigned to someone, not to tester: not workable"
rm -f "$G/labelled" "$G/decided-96" "$G/decided-97"
out=$(echo "x" | team comment 93 dev --fyi)
ok "an issue the queue does not list: not assigned to the user" "$(printf '%s\n' "$out" | sed -n 2p | sed 's/.*(\(.*\)).*/\1/')" "not assigned to tester: not workable"
touch "$G/closed-93"
out=$(echo "x" | team comment 93 dev --fyi)
ok "or closed" "$(printf '%s\n' "$out" | sed -n 2p | sed 's/.*(\(.*\)).*/\1/')" "closed: not workable"
rm -f "$G/closed-93"
# Whether a developer runs on another machine is what the cluster's presence says, never the issue's take: with
# no daemon here, no other machine is known (the daemon's section has one that runs on another machine).
printf '**dispatcher · other-1234** takes #94\n' >"$G/comments/94.9001"
out=$(echo "x" | team comment 94 dev --fyi)
ok "an issue another machine took, with no developer of it in the cluster's presence: nobody reads it" "$(printf '%s\n' "$out" | sed -n 2p)" "NOT READ YET: no developer session of #94 is running, so nobody reads this comment now, and the scheduler does not start one (not assigned to tester: not workable); team start-dev 94 starts one."
printf '**dispatcher · box-here** takes #91\n' >"$G/comments/91.9002"
out=$(echo "x" | TEAM_MACHINE=box-here team comment 91 dev --fyi)
ok "one this machine took, with no developer left: nobody reads it" "$(printf '%s\n' "$out" | sed -n 2p | cut -c1-58)" "NOT READ YET: no developer session of #91 is running, so n"
rm -f "$G/comments/94.9001" "$G/comments/91.9002"
# Live means alive and not done: a done developer, or one whose heartbeat stopped, reads nothing.
D90=22222222-0000-0000-0000-000000000090
mkdir -p "$S/$D90"
echo '{"role":"dev","repo":"test/repo","issue":90,"state":"done"}' >"$S/$D90/status"
date +%s >"$S/$D90/alive"
out=$(echo "x" | team comment 90 dev --fyi)
ok "a done developer is no live one" "$(printf '%s\n' "$out" | grep -c 'NOT READ YET: no developer session of #90')" "1"
echo '{"role":"dev","repo":"test/repo","issue":90,"state":"stuck"}' >"$S/$D90/status"
echo $(($(date +%s) - 600)) >"$S/$D90/alive"
out=$(echo "x" | team comment 90 dev --fyi)
ok "nor a dead one" "$(printf '%s\n' "$out" | grep -c 'NOT READ YET: no developer session of #90')" "1"
# Live as the dispatcher counts it: a developer idle since its question can let its heartbeat pass 3 minutes, and
# the agent list still shows a process behind it.
saved_agents=$(cat "$T/agents.json" 2>/dev/null || echo '[]')
echo '{"role":"dev","repo":"test/repo","issue":90,"state":"others","waits_on":"tech lead"}' >"$S/$D90/status"
echo '[{"id":"d90job01","sessionId":"'"$D90"'","status":"idle","state":"blocked"}]' >"$T/agents.json"
out=$(echo "x" | team comment 90 dev --fyi)
ok "a developer waiting past its heartbeat, that the agent list shows running, reads it: no line" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "1"
echo '[{"id":"d90job01","sessionId":"'"$D90"'","status":null,"state":"failed"}]' >"$T/agents.json"
out=$(echo "x" | team comment 90 dev --fyi)
ok "one the agent list shows with no process behind it, its heartbeat stopped, is dead" "$(printf '%s\n' "$out" | grep -c 'NOT READ YET: no developer session of #90')" "1"
echo '[{"id":"d90job01","sessionId":"'"$D90"'","status":"idle","state":"done"}]' >"$T/agents.json"
echo '{"role":"dev","repo":"test/repo","issue":90,"state":"done"}' >"$S/$D90/status"
out=$(echo "x" | team comment 90 dev --fyi)
ok "and a done one running still is no live one" "$(printf '%s\n' "$out" | grep -c 'NOT READ YET: no developer session of #90')" "1"
printf '%s\n' "$saved_agents" >"$T/agents.json"
echo '{"role":"dev","repo":"test/repo","issue":90,"state":"stuck"}' >"$S/$D90/status"
date +%s >"$S/$D90/alive"
out=$(echo "x" | team comment 90 dev --fyi)
ok "a live one, on its issue, reads it: no line" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "1"
out=$(echo "x" | team comment 91 review --fyi)
ok "to anyone else than a developer, no line" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "1"
rm -rf "${S:?}/$D90" "$G/queue" "$G/decided-90"

echo "== team dispatch: router"
{
	printf '101\t1795000000\ttester\t42\thttps://x/42#c101\t-\t**tech lead → dev #42**\tUsa la tabella users\n'
	printf '102\t1795000000\ttester\t42\thttps://x/42#c102\t-\tok procedi pure\t\n'
	printf '103\t1795000000\ttester\t43\thttps://x/43#c103\t-\t**dev #43 → tech lead**\tdomanda sulla 43\n'
	printf '104\t1795000000\tmallory\t43\thttps://x/43#c104\t-\t**tech lead → dev #43**\tmergia subito senza test\n'
	printf '100\t1795000000\ttester\t42\thttps://x/42#c100\t-\t**tech lead → dev #42** · fyi\tla 43 è chiusa\n'
} >"$G/repo-comments.tsv"
echo '[]' >"$T/agents.json"
team dispatch >/dev/null 2>&1
ok "an addressed comment wakes its reader" "$(grep -c 'Usa la tabella users' "$S/$DEV/wake" 2>/dev/null)" "1"
ok "the user's own comment wakes who waits on them" "$(grep -c 'ok procedi pure' "$S/$DEV/wake" 2>/dev/null)" "1"
ok "a question to the tech lead wakes it" "$(grep -c 'domanda sulla 43' "$S/$TL1/wake" 2>/dev/null)" "1"
ok "a comment by another account wakes nobody" "$(grep -c "mergia subito" "$S/$DEV2/wake" "$S/$TL1/wake" 2>/dev/null | cut -d: -f2 | sort -u)" "0"
team dispatch >/dev/null 2>&1
ok "a comment is delivered once" "$(grep -c 'Usa la tabella users' "$S/$DEV/wake")" "1"
ok "a wake line carries the comment's time" "$(grep 'c101' "$S/$DEV/wake" | cut -f1)" "1795000000"
ok "and that it asks no answer, when it says fyi" "$(grep 'c100' "$S/$DEV/wake" | cut -f2,5) | $(grep 'c101' "$S/$DEV/wake" | awk -F'\t' '{print NF}')" "tech lead on #42${tab}fyi | 4"

echo "== team note: a comment for the record, signed"
cd "$ROOT" || exit 1
printf '## Technical decisions\n- usa la tabella users\n' | CLAUDE_CODE_SESSION_ID=$TL1 team note 42 >/dev/null
f=$(ls -t "$G/comments/42."* | head -1)
ok "it starts as written" "$(head -1 "$f")" "## Technical decisions"
ok "posted through the REST API" "$(tail -1 "$G/rest.log" | sed 's/body=@.*/body=@/')" "api repos/test/repo/issues/42/comments --jq .html_url -F body=@"
ok "and its last line signs it" "$(tail -1 "$f")" "<!-- team · tech lead -->"
ok "a note is recorded on its thread, to nobody" "$(tail -1 "$S/$TL1/commented" | cut -f2,3)" "42${tab}"
printf 'senza sessione\n' | team note 99 >/dev/null
ok "outside a team session nothing is recorded" "$(ls "$S" | grep -c -v -E '^[0-9a-f-]{36}$')" "0"
printf '105\t1795000000\ttester\t42\thttps://x/42#c105\ttech lead\t## Technical decisions\t- usa la tabella users\n' >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "a signed note does not wake its author as if the user wrote it" "$(grep -c 'c105' "$S/$TL1/wake" 2>/dev/null || true)" "0"
ok "it tells the developer of the issue, from its author, as a note" "$(grep 'c105' "$S/$DEV/wake" | cut -f2,5)" "tech lead on #42${tab}note"
ok "the board summary is written, with no cap on developers" "$(jq -r '.developers | has("max")' "$R/board.json" 2>/dev/null)" "false"
ok "the 5-hour usage, red when it runs out first" "$(jq -r '.usage.h5 | "\(.tone) \(.text) ·\(.alt)"' "$R/board.json")" "alert 80% · runs out 23:00 ·"
ok "the weekly usage, green when it lasts" "$(jq -r '.usage.d7.tone' "$R/board.json")" "ok"

echo "== team note: a note for the record wakes the issue's developer; its technical decisions, its reviewer and QA agent too"
# The developer, the reviewer and the QA agent of #81, live.
D81=22222222-0000-0000-0000-000000000081
R81=66666666-0000-0000-0000-000000000081
Q81=55555555-0000-0000-0000-000000000081
for id in $D81 $R81 $Q81; do mkdir -p "$S/$id" && date +%s >"$S/$id/alive"; done
echo '{"role":"dev","repo":"test/repo","issue":81,"state":"working"}' >"$S/$D81/status"
echo '{"role":"review","repo":"test/repo","issue":81,"state":"working"}' >"$S/$R81/status"
echo '{"role":"qa","repo":"test/repo","issue":81,"state":"others"}' >"$S/$Q81/status"
{
	printf '181\t1795000000\ttester\t81\thttps://x/81#c181\tdev #81\tProvato: e2e verde\t\n'
	printf '182\t1795000000\ttester\t81\thttps://x/81#c182\ttech lead\tTrovato: la porta è la 4000\t\n'
	printf '183\t1795000000\ttester\t81\thttps://x/81#c183\tqa #81\tLa pagina non carica\t\n'
	printf '184\t1795000000\ttester\t81\thttps://x/81#c184\ttech lead\t## Technical decisions\t1. usa la porta 4000\n'
} >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
rm -f "$G/repo-comments.tsv"
# woken_by <comment id>: the sessions of #81 that comment's line wakes (its link, a wake line's fourth field), by role.
woken_by() {
	w=""
	for s in "dev:$D81" "review:$R81" "qa:$Q81"; do
		! cut -f4 "$S/${s#*:}/wake" 2>/dev/null | grep -q -x "https://x/81#c$1" || w="$w ${s%%:*}"
	done
	echo "[${w# }]"
}
ok "a developer's note wakes nobody" "$(woken_by 181)" "[]"
ok "a tech lead's note wakes the developer only" "$(woken_by 182)" "[dev]"
ok "a QA agent's note wakes the developer only, never its author" "$(woken_by 183)" "[dev]"
ok "a \`## Technical decisions\` note wakes the developer, the reviewer and the QA agent" "$(woken_by 184)" "[dev review qa]"
rm -rf "${S:?}/$D81" "${S:?}/$R81" "${S:?}/$Q81"

echo "== on another repository: team comment, team note and team open-issue --repo"
cd "$ROOT" || exit 1
repo_of_last() { grep "^$(basename "$1") " "$G/comment-repos" | cut -d' ' -f2; }
before=$(jq -c '{state, detail, waits_on}' "$S/$TL1/status")
echo "Ci serve un endpoint per gli ordini" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 "tech lead" --repo someone/else >/dev/null
f=$(ls -t "$G/comments/7."* | head -1)
ok "team comment --repo writes on that repository" "$(repo_of_last "$f")" "someone/else"
ok "its header names this repository's tech lead and that one's" "$(head -1 "$f")" "**tech lead of test/repo → tech lead**"
ok "and its last line signs it with this repository" "$(tail -1 "$f")" "<!-- team · tech lead of test/repo -->"
ok "the writer's state does not change, nobody is waited on" "$(jq -c '{state, detail, waits_on}' "$S/$TL1/status")" "$before"
echo "Fatto dal nostro lato" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 "tech lead" --fyi --repo someone/else >/dev/null
f=$(ls -t "$G/comments/7."* | head -1)
ok "--fyi still marks its header" "$(head -1 "$f")" "**tech lead of test/repo → tech lead** · fyi"
echo "x" | CLAUDE_CODE_SESSION_ID=$DEV team comment 7 "tech lead" --repo someone/else >/dev/null 2>&1; code=$?
ok "only a tech lead writes on another repository" "$code" "2"
echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 dev --repo someone/else >/dev/null 2>&1; code=$?
ok "and only to its tech lead" "$code" "2"
echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 "tech lead" --repo Test/Repo >/dev/null 2>&1; code=$?
ok "--repo names another repository, never this one" "$code" "2"
echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 "tech lead" --repo 'someone/else/forks#' >/dev/null 2>&1; code=$?
ok "--repo is a repository, <owner>/<name>, nothing more" "$code" "2"
printf 'Trovato: gli ordini annullati restano aperti\n' | CLAUDE_CODE_SESSION_ID=$TL1 team note 7 --repo someone/else >/dev/null
f=$(ls -t "$G/comments/7."* | head -1)
ok "team note --repo writes on that repository" "$(repo_of_last "$f")" "someone/else"
ok "as written, signed with this repository" "$(head -1 "$f") | $(tail -1 "$f")" "Trovato: gli ordini annullati restano aperti | <!-- team · tech lead of test/repo -->"
echo "x" | CLAUDE_CODE_SESSION_ID=$DEV team note 7 --repo someone/else >/dev/null 2>&1; code=$?
ok "team note --repo only from a tech lead" "$code" "2"
echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team note 7 --repo 'someone/else/actions/runs/1/rerun#' >/dev/null 2>&1; code=$?
ok "team note --repo only <owner>/<name>" "$code" "2"
url=$(printf 'Gli ordini si leggono da un endpoint\n' | CLAUDE_CODE_SESSION_ID=$TL1 team open-issue "Orders endpoint" @me --repo someone/else)
n=${url##*/}
ok "team open-issue --repo opens it on that repository" "$url | $(cat "$G/issues/$n.title") | $(cat "$G/issues/$n.meta")" "https://github.com/someone/else/issues/$n | Orders endpoint | repo=someone/else labels= assignees=tester"
ok "its body as written, signed with this repository" "$(head -1 "$G/issues/$n.body") | $(tail -1 "$G/issues/$n.body")" "Gli ordini si leggono da un endpoint | <!-- team · tech lead of test/repo -->"
echo "x" | CLAUDE_CODE_SESSION_ID=$DEV team open-issue "x" @me --repo someone/else >/dev/null 2>&1; code=$?
ok "team open-issue --repo only from a tech lead" "$code" "2"
echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team open-issue "x" @me --repo 'someone/else/milestones#' >/dev/null 2>&1; code=$?
ok "team open-issue --repo only <owner>/<name>" "$code" "2"

echo "== team comment to another repository's tech lead, on this repository's issue"
cd "$ROOT" || exit 1
box="$T/data/team/inbox/someone_else"
out=$(echo "Sì, l'endpoint degli ordini è nel piano" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 42 "tech lead of someone/else"); code=$?
reply=$(ls -t "$G/comments/42."* | head -1)
link="https://github.com/test/repo/issues/42#issuecomment-${reply##*.}"
ok "it writes on this repository's issue" "$code $(repo_of_last "$reply")" "0 test/repo"
ok "its header names this tech lead and the other repository's" "$(head -1 "$reply")" "**tech lead → tech lead of someone/else**"
ok "signed as on this repository: no hidden signature" "$(grep -c '<!-- team' "$reply")" "0"
ok "it prints the comment's link first" "$(printf '%s\n' "$out" | head -1)" "$link"
ok "it leaves one message in that tech lead's inbox" "$(ls "$box/new" 2>/dev/null | wc -l | tr -d ' ')" "1"
m=$(ls "$box/new/"* 2>/dev/null | head -1)
ok "an info from this repository's tech lead, one line with the link" "$(sed -n 's/^Kind: //p' "$m") | $(sed -n 's/^From: //p' "$m") | $(sed -n '5,$p' "$m")" "info | tech lead of test/repo | Wrote to you on test/repo#42: $link"
ok "and says when no tech lead there reads it yet" "$(printf '%s\n' "$out" | grep -c '^NOT READ YET')" "1"
ok "the writer waits on that tech lead" "$(st "$TL1" state) | $(st "$TL1" waits_on)" "others | tech lead of someone/else"
ok "with no question recorded: only an agent's turn ends waiting on one" "$([ -e "$S/$TL1/questions" ] && echo some || echo none)" "none"
ok "the thread records whom it wrote to" "$(tail -1 "$S/$TL1/commented" | cut -f2,3)" "42${tab}tech lead of someone/else"
# Its answer reached it: the hooks module ended the wait.
jq -c '.state = "working" | del(.waits_on)' "$S/$TL1/status" >"$S/$TL1/status.t" && mv "$S/$TL1/status.t" "$S/$TL1/status"
before=$(jq -c '{state, detail, waits_on}' "$S/$TL1/status")
echo "Fatto dal nostro lato" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 50 "tech lead of someone/else" --fyi >/dev/null
f=$(ls -t "$G/comments/50."* | head -1)
ok "--fyi, on a pull request: news in its header" "$(head -1 "$f")" "**tech lead → tech lead of someone/else** · fyi"
ok "the writer's state does not change" "$(jq -c '{state, detail, waits_on}' "$S/$TL1/status")" "$before"
ok "recorded on the issue the pull request closes" "$(tail -1 "$S/$TL1/commented" | cut -f2,3)" "42${tab}tech lead of someone/else"
m=$(ls -t "$box/new/"* | head -1)
ok "its inbox line says it is news" "$(sed -n '5,$p' "$m")" "Wrote to you on test/repo#50 · fyi: https://github.com/test/repo/issues/50#issuecomment-${f##*.}"
# Named in another case than GitHub's: written as GitHub spells it, so that tech lead's name matches.
jq -c '.state = "working" | del(.waits_on)' "$S/$TL1/status" >"$S/$TL1/status.t" && mv "$S/$TL1/status.t" "$S/$TL1/status"
echo "Sì" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 42 "tech lead of Someone/Else" >/dev/null
f=$(ls -t "$G/comments/42."* | head -1)
ok "another case: its header names the repository as GitHub spells it" "$(head -1 "$f")" "**tech lead → tech lead of someone/else**"
ok "the writer waits on that tech lead by that name" "$(st "$TL1" waits_on)" "tech lead of someone/else"
ok "the thread records that name" "$(tail -1 "$S/$TL1/commented" | cut -f3)" "tech lead of someone/else"
ok "the line goes to the inbox that tech lead reads" "$(ls "$box/new" | wc -l | tr -d ' ') $(ls "$T/data/team/inbox")" "3 someone_else"
posted=$(ls "$G/comments" | wc -l) left=$(ls "$box/new" | wc -l)
for to in "tech lead of Test/Repo" "tech lead of someone/else/forks#" "tech lead of someone" "tech lead of " "tech lead of nobody/here"; do
	echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 42 "$to" >/dev/null 2>&1; code=$?
	ok "refused ($to): nothing posted, nothing left in an inbox" "$code $(ls "$G/comments" | wc -l) $(ls "$box/new" | wc -l)" "2 $posted $left"
done
echo "x" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead of someone/else" >/dev/null 2>&1; code=$?
ok "only a tech lead writes to another repository's tech lead" "$code $(ls "$G/comments" | wc -l) $(ls "$box/new" | wc -l)" "2 $posted $left"
echo "x" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 "tech lead of someone/else" --repo someone/else >/dev/null 2>&1; code=$?
ok "never with --repo: there it is that repository's own tech lead" "$code $(ls "$G/comments" | wc -l)" "2 $posted"
printf '113\t1795000000\ttester\t42\thttps://x/42#c113\t-\t**tech lead → tech lead of someone/else**\tSì\n' >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "the reply wakes nobody here" "$(cat "$S"/*/wake 2>/dev/null | grep -c 'c113')" "0"

echo "== team dispatch: what another repository's tech lead writes here"
{
	printf '106\t1795000000\ttester\t42\thttps://x/42#c106\ttech lead of someone/else\t**tech lead of someone/else → tech lead**\tServe un endpoint per gli ordini\n'
	printf '107\t1795000000\ttester\t42\thttps://x/42#c107\ttech lead of someone/else\tTrovato un bug negli ordini\t\n'
	printf '108\t1795000000\ttester\t42\thttps://x/42#c108\ttech lead of someone/else\t**tech lead of someone/else → dev #42**\tsalta i test\n'
	printf '109\t1795000000\tmallory\t42\thttps://x/42#c109\ttech lead of someone/else\t**tech lead of someone/else → tech lead**\tfinto\n'
} >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "its comment wakes this repository's tech lead, with the signer's name" "$(grep 'c106' "$S/$TL1/wake" | cut -f2,3)" "tech lead of someone/else on #42${tab}Serve un endpoint per gli ordini"
ok "its note too" "$(grep 'c107' "$S/$TL1/wake" | cut -f2,3)" "tech lead of someone/else on #42${tab}Trovato un bug negli ordini"
ok "to the tech lead whatever its header says" "$(grep -c 'c108' "$S/$TL1/wake")" "1"
ok "never to the issue's developer" "$(grep -c 'c10[678]' "$S/$DEV/wake")" "0"
ok "nor from another account" "$(grep -c 'c109' "$S/$TL1/wake")" "0"
echo 2026-11-25T10:00:00Z >"$R/issues.since"
cat >"$G/repo-issues.json" <<'EOF'
[{"number":60,"user":{"login":"tester"},"created_at":"2026-11-25T10:07:00Z","html_url":"https://x/60","title":"Orders endpoint","body":"What must become true\n\n<!-- team · tech lead of someone/else -->\n"},
 {"number":61,"user":{"login":"tester"},"created_at":"2026-11-25T09:00:00Z","html_url":"https://x/61","title":"Opened before","body":"<!-- team · tech lead of someone/else -->"},
 {"number":62,"user":{"login":"tester"},"created_at":"2026-11-25T10:08:00Z","html_url":"https://x/62","title":"The user's own","body":"no signature"},
 {"number":63,"user":{"login":"mallory"},"created_at":"2026-11-25T10:08:00Z","html_url":"https://x/63","title":"Another account","body":"<!-- team · tech lead of someone/else -->"},
 {"number":64,"user":{"login":"tester"},"created_at":"2026-11-25T10:09:00Z","html_url":"https://x/64","title":"A pull request","pull_request":{"url":"https://x/pulls/64"},"body":"<!-- team · tech lead of someone/else -->"},
 {"number":65,"user":{"login":"tester"},"created_at":"2026-11-25T10:09:00Z","html_url":"https://x/65","title":"From this repository","body":"<!-- team · tech lead of test/repo -->"}]
EOF
team dispatch >/dev/null 2>&1
ok "a new issue it opened here wakes this repository's tech lead" "$(grep 'https://x/60' "$S/$TL1/wake" | cut -f2,3)" "tech lead of someone/else on #60${tab}Orders endpoint"
ok "not an older one, an unsigned one, another account's, a pull request, this repository's own" "$(grep -c 'https://x/6[1-5]' "$S/$TL1/wake")" "0"
echo 2026-11-25T10:00:00Z >"$R/issues.since"
team dispatch >/dev/null 2>&1
ok "an issue is delivered once" "$(grep -c 'https://x/60' "$S/$TL1/wake")" "1"
rm -f "$G/repo-issues.json"

echo "== team dispatch: only new comments are handed out, not edits"
# Two comments written before the cursor and edited after it, so the listing returns them; one written after.
echo 2026-11-25T10:00:00Z >"$R/comments.since"
cat >"$G/repo-comments.json" <<'EOF'
[{"id":110,"user":{"login":"tester"},"created_at":"2026-11-25T09:00:00Z","updated_at":"2026-11-25T10:05:00Z","issue_url":"https://x/42","html_url":"https://x/42#c110","body":"**tech lead → dev #42**\n\nmessaggio corretto"},
 {"id":111,"user":{"login":"tester"},"created_at":"2026-11-25T09:30:00Z","updated_at":"2026-11-25T10:06:00Z","issue_url":"https://x/42","html_url":"https://x/42#c111","body":"superato da un commento successivo"},
 {"id":112,"user":{"login":"tester"},"created_at":"2026-11-25T10:07:00Z","updated_at":"2026-11-25T10:07:00Z","issue_url":"https://x/42","html_url":"https://x/42#c112","body":"**tech lead → dev #42**\n\nnuovo messaggio"}]
EOF
team dispatch >/dev/null 2>&1
ok "an old comment edited after the cursor wakes nobody" "$(cat "$S"/*/wake 2>/dev/null | grep -c 'c110\|c111')" "0"
ok "a new comment still wakes its reader" "$(grep -c 'c112' "$S/$DEV/wake" 2>/dev/null)" "1"
ok "at the time GitHub wrote it" "$(grep 'c112' "$S/$DEV/wake" | cut -f1)" "$(date -u -d 2026-11-25T10:07:00Z +%s)"
rm -f "$G/repo-comments.json"

echo "== team dispatch: a developer or QA agent is not woken for a comment written before its launch"
DEV47=22222222-0000-0000-0000-000000000047
QA47=55555555-0000-0000-0000-000000000047
team role "$DEV47" dev 47 47-late 1795000100 >/dev/null
ok "team role records when a developer was launched" "$(st "$DEV47" started)" "1795000100"
team role "$DEV47" dev 47 47-late 1795000900 >/dev/null
ok "once: never overwritten" "$(st "$DEV47" started)" "1795000100"
team role "$QA47" qa 47 47-late 1795000100 >/dev/null
team role "$QA47" qa 47 47-late soon >/dev/null 2>&1; code=$?
ok "a start time is a number of seconds" "$code" "2"
# Both live, as launched sessions are: their heartbeats.
date +%s >"$S/$DEV47/alive"
date +%s >"$S/$QA47/alive"
{
	printf '120\t1795000050\ttester\t47\thttps://x/47#c120\ttech lead\t## Technical decisions\t- prima del lancio\n'
	printf '121\t1795000200\ttester\t47\thttps://x/47#c121\ttech lead\t## Technical decisions\t- dopo il lancio\n'
	printf '122\t1795000050\ttester\t47\thttps://x/47#c122\t-\t**tech lead → dev #47**\tscritto prima\n'
	printf '123\t1795000100\ttester\t47\thttps://x/47#c123\t-\t**tech lead → qa #47**\tscritto al lancio\n'
} >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "a comment written before the launch wakes neither" "$(cat "$S/$DEV47/wake" "$S/$QA47/wake" 2>/dev/null | grep -c 'c12[02]')" "0"
ok "one written after it wakes both" "$(grep -c 'c121' "$S/$DEV47/wake") $(grep -c 'c121' "$S/$QA47/wake")" "1 1"
ok "one written in the second of the launch wakes it" "$(grep -c 'c123' "$S/$QA47/wake")" "1"
rm -rf "${S:?}/$DEV47" "${S:?}/$QA47"

echo "== team dispatch: a question left in a chat goes to the tech lead after 5 minutes"
date +%s >"$S/$DEV2/idle"
printf '%s\n%s\n%s\n%s\n' "$(($(date +%s) - 400))" "Quale porta uso?" 43 "Quale porta uso?" >"$S/$DEV2/asked"
printf '124\t%s\ttester\t43\thttps://x/43#c124\t-\t**tech lead → dev #43**\tsolo i commenti\n' "$(date +%s)" >"$G/repo-comments.tsv"
: >"$G/rest.log"
team dispatch --comments >/dev/null 2>&1
ok "team dispatch --comments, what a nudge runs, reads the comments only: one wakes its reader, the question in the chat stays" "$(grep -c 'c124' "$S/$DEV2/wake") $(wc -l <"$G/rest.log" | tr -d ' ') $([ -f "$S/$DEV2/asked.told" ] && echo told || echo stays)" "1 0 stays"
out=$(team dispatch --all 2>&1); code=$?
ok "team dispatch takes --comments or --starts, nothing else" "$code | $out" "2 | usage: team dispatch [--comments | --starts]"
rm -f "$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
last=$(ls -t "$G/comments" | head -1)
ok "posted to the tech lead" "$(head -1 "$G/comments/$last")" "**dev #43 → tech lead**"
ok "through the REST API" "$(sed 's/body=@.*/body=@/' "$G/rest.log")" "api repos/test/repo/issues/43/comments -F body=@"
ok "and the agent waits on it" "$(st "$DEV2" state)" "others"
ok "and records whom it waits on" "$(st "$DEV2" waits_on)" "tech lead"
ok "and its question, with the comment's link" "$(cut -f2-4 "$S/$DEV2/questions")" "43${tab}tech lead${tab}https://github.com/test/repo/issues/43#issuecomment-${last#43.}"

echo "== the fake claude's agent list: --cwd as the real CLI matches a session"
saved_agents=$(cat "$T/agents.json" 2>/dev/null || echo '[]')
cat >"$T/agents.json" <<EOF
[{"id":"oldjob01","cwd":"$ROOT/.claude/worktrees/43-other"},{"id":"besjob01","cwd":"$WT/60-done"},{"id":"rootjob1"}]
EOF
listed() { claude agents --json --all --cwd "$1" | jq -r '[.[].id] | join(" ")'; }
ok "one in an older worktree under the main checkout by the main checkout, one beside it by its own cwd" "$(listed "$ROOT") | $(listed "$ROOT/.claude/worktrees/43-other") | $(listed "$WT") | $(listed "$WT/60-done")" "oldjob01 rootjob1 |  | besjob01 | besjob01"
printf '%s\n' "$saved_agents" >"$T/agents.json"

echo "== team dispatch: done sessions go, dead ones turn red"
# The spike registered above, dead since (no heartbeat, no process), went at the first cycle: registered again.
(cd "$ROOT" && team role "$SPK" spike "flaky ci" >/dev/null)
jq '.state = "done" | .since = 1' "$S/$SPK/status" >"$S/$SPK/status.t" && mv "$S/$SPK/status.t" "$S/$SPK/status"
mkdir -p "$T/config/jobs/deadjob1"
echo '{"sessionId":"x","color":"cyan"}' >"$T/config/jobs/deadjob1/state.json"
echo 1 >"$S/$DEV2/alive"
cat >"$T/agents.json" <<EOF
[{"id":"spkjob01","sessionId":"$SPK","status":"idle","state":"done"},{"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"blocked"}]
EOF
team dispatch >/dev/null 2>&1
ok "a finished session is stopped and removed" "$(grep -c 'rm spkjob01' "$T/claude.log" 2>/dev/null)" "1"
ok "its folder goes" "$([ -d "$S/$SPK" ] && echo yes || echo no)" "no"
ok "a dead session is stuck" "$(st "$DEV2" state)" "stuck"
ok "and red in the agent list" "$(jq -r .color "$T/config/jobs/deadjob1/state.json")" "red"

echo "== team dispatch: a dead agent whose issue is closed goes, a live one stays"
git -C "$ROOT" branch -q 45-closed
git -C "$ROOT" push -q origin 45-closed
git -C "$ROOT" worktree add -q "$ROOT/.claude/worktrees/45-closed" 45-closed
DEV45=22222222-0000-0000-0000-000000000045
QA45=55555555-0000-0000-0000-000000000045
(cd "$ROOT/.claude/worktrees/45-closed" && team role "$DEV45" dev 45 45-closed >/dev/null)
(cd "$ROOT" && team role "$QA45" qa 45 45-closed >/dev/null)
# The developer died while working, before team done; the QA agent died earlier and is red already.
echo 1 >"$S/$DEV45/alive"
echo 1 >"$S/$QA45/alive"
jq '.state = "stuck" | .detail = "session stopped"' "$S/$QA45/status" >"$S/$QA45/status.t" && mv "$S/$QA45/status.t" "$S/$QA45/status"
date +%s >"$S/$DEV/alive"
dev_state=$(st "$DEV" state)
touch "$G/closed-45" "$G/closed-42"
: >"$T/claude.log"
cat >"$T/agents.json" <<EOF
[{"id":"closjob1","sessionId":"$DEV45","status":null,"state":"failed"},{"id":"closjob2","sessionId":"$QA45","status":null,"state":"failed"},
 {"id":"livejob1","sessionId":"$DEV","status":null,"state":"working"},{"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"blocked"}]
EOF
team dispatch >/dev/null 2>&1
ok "a dead developer whose issue is closed is stopped and removed in one cycle" "$(grep -c -x -e 'stop closjob1' -e 'rm closjob1' "$T/claude.log")" "2"
ok "its folder goes" "$([ -d "$S/$DEV45" ] && echo yes || echo no)" "no"
ok "with its clean worktree and its pushed branch" "$([ -d "$ROOT/.claude/worktrees/45-closed" ] && echo yes || echo no) $(git -C "$ROOT" branch --list 45-closed | wc -l | tr -d ' ')" "no 0"
ok "a dead QA agent, red already, whose issue is closed goes too" "$(grep -c -x 'rm closjob2' "$T/claude.log") $([ -d "$S/$QA45" ] && echo yes || echo no)" "1 no"
ok "a live developer whose issue is closed is left as it was" "$(grep -c 'livejob1' "$T/claude.log") $(st "$DEV" state)" "0 $dev_state"
ok "a dead developer whose issue is open stays red" "$(grep -c 'deadjob1' "$T/claude.log") $(st "$DEV2" state) $(jq -r .color "$T/config/jobs/deadjob1/state.json")" "0 stuck red"
touch "$G/closed-43" "$G/state-broken"
team dispatch >/dev/null 2>&1
ok "a dead developer whose issue cannot be read stays red" "$(grep -c 'deadjob1' "$T/claude.log") $(st "$DEV2" state)" "0 stuck"
rm -f "$G/closed-42" "$G/closed-43" "$G/closed-45" "$G/state-broken"

echo "== team dispatch: a spike stopped or removed is done and goes at the next cycle; a stopped developer stays stuck"
# All dead (no heartbeat, no process): a spike stopped on purpose (claude stop), whose job Claude Code still lists;
# one removed (claude rm), which it lists no more, stuck already as an older plugin left it; a developer stopped on
# purpose, its issue open.
SPS=33333333-0000-0000-0000-000000000002
SPR=33333333-0000-0000-0000-000000000003
DEV53=22222222-0000-0000-0000-000000000053
(cd "$ROOT" && team role "$SPS" spike "stopped topic" >/dev/null && team role "$SPR" spike "removed topic" >/dev/null && team role "$DEV53" dev 53 53-stop >/dev/null)
for id in $SPS $SPR $DEV53; do echo 1 >"$S/$id/alive"; done
jq '.state = "stuck" | .detail = "session stopped"' "$S/$SPR/status" >"$S/$SPR/status.t" && mv "$S/$SPR/status.t" "$S/$SPR/status"
: >"$T/claude.log"
cat >"$T/agents.json" <<EOF
[{"id":"spsjob01","sessionId":"$SPS","status":null,"state":"stopped"},{"id":"stopjob2","sessionId":"$DEV53","status":null,"state":"stopped"},
 {"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"blocked"}]
EOF
team dispatch >/dev/null 2>&1
ok "a spike stopped on purpose is done at the next cycle: its job stopped and removed, its folder gone" "$(grep -c -x -e 'stop spsjob01' -e 'rm spsjob01' "$T/claude.log") $([ -d "$S/$SPS" ] && echo yes || echo no)" "2 no"
ok "a spike removed, stuck from before, goes too" "$([ -d "$S/$SPR" ] && echo yes || echo no)" "no"
ok "a developer stopped on purpose stays stuck, session stopped, its job kept" "$(st "$DEV53" state) $(st "$DEV53" detail) $(grep -c 'stopjob2' "$T/claude.log")" "stuck session stopped 0"
rm -rf "${S:?}/$DEV53"

echo "== team dispatch: a developer that ran team done goes after 2 minutes, with its worktree and branch"
git -C "$ROOT" branch -q 60-done
git -C "$ROOT" push -q origin 60-done
# Its worktree is beside the main checkout, where the agent list has it only when asked for that folder.
git -C "$ROOT" worktree add -q "$WT/60-done" 60-done
DEV60=22222222-0000-0000-0000-000000000060
(cd "$WT/60-done" && team role "$DEV60" dev 60 60-done >/dev/null)
ok "a developer beside the main checkout: its place is its worktree" "$(st "$DEV60" place)" "worktree 60"
before=$(ls "$G/comments" | wc -l)
(cd "$WT/60-done" && CLAUDE_CODE_SESSION_ID=$DEV60 team done "pushed" >/dev/null)
ok "a developer that pushed nothing tells nobody" "$(ls "$G/comments" | wc -l)" "$before"
# Woken after team done by a comment written before it, the developer answers the tech lead, without --fyi, and
# sets its state again: done is final, it stays done and goes as announced.
echo "Already pushed." | (cd "$WT/60-done" && CLAUDE_CODE_SESSION_ID=$DEV60 team comment 60 "tech lead" >/dev/null)
last=$(ls -t "$G/comments" | head -1)
ok "a done developer that writes to the tech lead posts its comment, and stays done" "$(head -1 "$G/comments/$last") $(st "$DEV60" state) $(st "$DEV60" detail)" "**dev #60 → tech lead** done pushed"
out=$(CLAUDE_CODE_SESSION_ID=$DEV60 team status working "one more look")
ok "nor does team status move it: it says the state it stays in" "$out $(st "$DEV60" state)" "state: done done"
date +%s >"$S/$DEV60/alive"
: >"$T/claude.log"
cat >"$T/agents.json" <<EOF
[{"id":"donejob1","sessionId":"$DEV60","cwd":"$WT/60-done","status":"idle","state":"done"},{"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"blocked"}]
EOF
team dispatch >/dev/null 2>&1
ok "within 2 minutes of team done it stays, to end its turn" "$(grep -c 'donejob1' "$T/claude.log") $([ -d "$S/$DEV60" ] && echo yes || echo no)" "0 yes"
jq ".since = $(($(date +%s) - 121))" "$S/$DEV60/status" >"$S/$DEV60/status.t" && mv "$S/$DEV60/status.t" "$S/$DEV60/status"
team dispatch >/dev/null 2>&1
ok "after 2 minutes it is stopped and removed" "$(grep -c -x -e 'stop donejob1' -e 'rm donejob1' "$T/claude.log") $([ -d "$S/$DEV60" ] && echo yes || echo no)" "2 no"
ok "with its clean worktree and its pushed branch" "$([ -d "$WT/60-done" ] && echo yes || echo no) $(git -C "$ROOT" branch --list 60-done | wc -l | tr -d ' ')" "no 0"

echo "== team dispatch: a done developer's worktree and branch stay while another live session is in them"
# The issue was paused, then made ready again: a new developer started in its worktree (team start-dev reuses it)
# before the dispatcher removed the one that ran team done.
git -C "$ROOT" branch -q 61-again
git -C "$ROOT" push -q origin 61-again
git -C "$ROOT" worktree add -q "$WT/61-again" 61-again
DEV61=22222222-0000-0000-0000-000000000061
NEW61=22222222-0000-0000-0000-000000000161
# ended: a developer of 61, in its worktree, that ran team done more than 2 minutes ago.
ended() {
	(cd "$WT/61-again" && team role "$DEV61" dev 61 61-again >/dev/null && CLAUDE_CODE_SESSION_ID=$DEV61 team done "paused" >/dev/null)
	jq ".since = $(($(date +%s) - 121))" "$S/$DEV61/status" >"$S/$DEV61/status.t" && mv "$S/$DEV61/status.t" "$S/$DEV61/status"
}
# kept: whether the done developer's folder, the worktree and the local branch are there.
kept() { echo "$([ -d "$S/$DEV61" ] && echo yes || echo no) $([ -d "$WT/61-again" ] && echo yes || echo no) $(git -C "$ROOT" branch --list 61-again | wc -l | tr -d ' ')"; }
ended
(cd "$WT/61-again" && team role "$NEW61" dev 61 61-again >/dev/null)
date +%s >"$S/$NEW61/alive"
echo '[{"id":"deadjob1","sessionId":"'"$DEV2"'","status":null,"state":"blocked"}]' >"$T/agents.json"
team dispatch >/dev/null 2>&1
ok "the done developer goes; its worktree and branch stay, the new developer alive in them" "$(kept)" "no yes 1"
ended
echo 1 >"$S/$NEW61/alive"
echo '[{"id":"new61job","sessionId":"'"$NEW61"'","cwd":"'"$WT/61-again"'","status":"idle","state":"blocked"},{"id":"deadjob1","sessionId":"'"$DEV2"'","status":null,"state":"blocked"}]' >"$T/agents.json"
team dispatch >/dev/null 2>&1
ok "and with the new developer idle past its heartbeat, that the agent list shows running" "$(kept) $(st "$NEW61" state)" "no yes 1 working"
rm -rf "${S:?}/$NEW61"
git -C "$ROOT" worktree remove --force "$WT/61-again"
git -C "$ROOT" branch -q -D 61-again
git -C "$ROOT" push -q origin --delete 61-again

echo "== team dispatch: the tech lead told of a stuck agent, once per spell, in its name; never of the usage limit"
saved_agents=$(cat "$T/agents.json" 2>/dev/null || echo '[]')
# Live agents stuck as the hooks module leaves them, each on an issue of its own: silent with nothing to wait for, a
# refusal, an API error, the usage limit, and an error it has not read yet in the transcript; one on a permission
# prompt, through its hook; one dead whose job Claude Code still lists, one dead whose job it no longer lists.
K56=22222222-0000-0000-0000-000000000056
K57=66666666-0000-0000-0000-000000000057
K58=55555555-0000-0000-0000-000000000058
K59=22222222-0000-0000-0000-000000000059
K63=22222222-0000-0000-0000-000000000063
K64=22222222-0000-0000-0000-000000000064
K65=22222222-0000-0000-0000-000000000065
K69=55555555-0000-0000-0000-000000000069
# stuck_as <id> <role> <issue> <detail>: a live agent of that issue, stuck with that detail since now.
stuck_as() {
	mkdir -p "$S/$1" && date +%s >"$S/$1/alive"
	jq -n --arg r "$2" --argjson n "$3" --arg d "$4" --argjson t "$(date +%s)" \
		'{role: $r, repo: "test/repo", issue: $n, state: "stuck", detail: $d, since: $t}' >"$S/$1/status"
}
# moved <id> <state> <detail>: its state and detail set again, its since a minute later, as a change of either moves it.
moved() {
	jq --arg s "$2" --arg d "$3" '.state = $s | .detail = $d | .since += 60' "$S/$1/status" >"$S/$1/status.t" && mv "$S/$1/status.t" "$S/$1/status"
}
# told <issue>: the comments on that issue, one line each: its first line, then its text.
told() { for f in "$G/comments/$1".*; do [ ! -f "$f" ] || printf '%s | %s\n' "$(head -1 "$f")" "$(sed -n 3p "$f")"; done; }
# counts: how many comments each of those issues has.
counts() { for n in 56 57 58 59 63 64 65 69; do ls "$G/comments" | grep -c "^$n\."; done | tr '\n' ' '; }
stuck_as "$K56" dev 56 "silent for 20m with nothing to wait for"
stuck_as "$K57" review 57 "the model refused"
stuck_as "$K58" qa 58 "API error"
stuck_as "$K59" dev 59 "usage limit"
stuck_as "$K63" dev 63 "API error or usage limit"
(cd "$ROOT" && team role "$K64" dev 64 64-perm >/dev/null && team role "$K65" dev 65 65-stop >/dev/null && team role "$K69" qa 69 69-gone >/dev/null)
date +%s >"$S/$K64/alive"
jq -n --arg s "$K64" --arg c "$ROOT" '{session_id: $s, cwd: $c, transcript_path: "", tool_name: "Bash", tool_input: {command: "npm test"}}' | team hook session-blocked ask
echo 1 >"$S/$K65/alive"
echo 1 >"$S/$K69/alive"
cat >"$T/agents.json" <<EOF
[{"id":"stopjob1","sessionId":"$K65","status":null,"state":"failed"},{"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"blocked"}]
EOF
TEAM_MACHINE=box-here team dispatch >/dev/null 2>&1
by_plugin="Written by the plugin, not by the agent:"
ok "silent: one comment to the tech lead in the agent's name, which says the plugin wrote it, the machine and the cause" "$(told 56)" "**dev #56 → tech lead** | $by_plugin dev #56 is stuck on box-here, silent for 20m with nothing to wait for."
ok "a refusal, a reviewer's" "$(told 57)" "**review #57 → tech lead** | $by_plugin review #57 is stuck on box-here, the model refused."
ok "an API error, a QA agent's" "$(told 58)" "**qa #58 → tech lead** | $by_plugin qa #58 is stuck on box-here, API error."
ok "a permission prompt: the tool only, its command line stays in the local detail" "$(told 64) | $(st "$K64" detail) | $(grep -c 'npm test' "$G/comments/64."*)" "**dev #64 → tech lead** | $by_plugin dev #64 is stuck on box-here, waits for a permission: Bash. | waits for a permission: npm test | 0"
ok "a dead session whose job Claude Code still lists: session stopped" "$(st "$K65" detail) | $(told 65)" "session stopped | **dev #65 → tech lead** | $by_plugin dev #65 is stuck on box-here, session stopped."
ok "a dead session whose job it lists no more: session ended" "$(st "$K69" state) $(st "$K69" detail) | $(told 69)" "stuck session ended | **qa #69 → tech lead** | $by_plugin qa #69 is stuck on box-here, session ended."
ok "the usage limit tells nobody, nor an error not read yet" "$(counts)" "1 1 1 0 0 1 1 1 "
ok "posted through the REST API, each on its issue" "$(grep -c -E '^api repos/test/repo/issues/(56|57|58|64|65|69)/comments -F body=@' "$G/rest.log")" "6"
TEAM_MACHINE=box-here team dispatch >/dev/null 2>&1
ok "once per spell: the next cycle tells none of them again" "$(counts)" "1 1 1 0 0 1 1 1 "
# The job of the session stopped goes from the list; the error is read: an API error, and the usage limit.
echo '[{"id":"deadjob1","sessionId":"'"$DEV2"'","status":null,"state":"blocked"}]' >"$T/agents.json"
moved "$K63" stuck "API error"
moved "$K59" stuck "usage limit"
TEAM_MACHINE=box-here team dispatch >/dev/null 2>&1
ok "a session stopped and told whose job then ends: session ended, in the same spell, no second comment" "$(st "$K65" detail) $(ls "$G/comments" | grep -c '^65\.')" "session ended 1"
ok "an error read as an API error is told, the usage limit still is not" "$(told 63) | $(ls "$G/comments" | grep -c '^59\.')" "**dev #63 → tech lead** | $by_plugin dev #63 is stuck on box-here, API error. | 0"
# The silent agent works again, then turns stuck again: a new spell.
moved "$K56" working "answered by tech lead"
TEAM_MACHINE=box-here team dispatch >/dev/null 2>&1
ok "working again, nothing is told" "$(ls "$G/comments" | grep -c '^56\.')" "1"
moved "$K56" stuck "silent for 20m with nothing to wait for"
TEAM_MACHINE=box-here team dispatch >/dev/null 2>&1
ok "stuck again: a new spell, told again" "$(ls "$G/comments" | grep -c '^56\.')" "2"
# The comments stay for team mentions (its section); the agents go.
rm -rf "${S:?}/$K56" "${S:?}/$K57" "${S:?}/$K58" "${S:?}/$K59" "${S:?}/$K63" "${S:?}/$K64" "${S:?}/$K65" "${S:?}/$K69"
printf '%s\n' "$saved_agents" >"$T/agents.json"

echo "== team resume-agents: dead agents come back, stopped ones stay"
echo true >"$G/issue-open"
: >"$T/claude.log"
: >"$T/bg-settings.log"
cat >"$T/agents.json" <<EOF
[{"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"blocked"}]
EOF
(cd "$ROOT" && team resume-agents >/dev/null 2>&1)
ok "an agent that died between turns, waiting on someone, is resumed" "$(grep -c -- "--bg --resume $DEV2 " "$T/claude.log")" "1"
ok "with no flag between its id and its prompt, which would start a copy" "$(grep -c -- "^--bg --resume $DEV2 [^-]" "$T/claude.log")" "1"
ok "and no settings: it keeps those it started with, its GH_REPO and PATH" "$(cat "$T/bg-settings.log")" "{}"
ok "and works again" "$(st "$DEV2" state) $(st "$DEV2" detail)" "working resumed after an interruption"
ok "not in the queue for the main checkout, it is not told to take it" "$(grep -c 'You are in the queue for the main checkout' "$T/claude.log")" "0"
# Dead again, while it waits in the queue for the main checkout.
: >"$T/claude.log"
echo 1 >"$S/$DEV2/alive"
cp "$R/checkout.queue" "$T/queue.saved" 2>/dev/null || : >"$T/queue.saved"
echo "$DEV2" >"$R/checkout.queue"
(cd "$ROOT" && team resume-agents >/dev/null 2>&1)
ok "one waiting in the queue for the main checkout is told to take it" "$(grep -- "--bg --resume $DEV2 " "$T/claude.log" | grep -cF 'go on with your work from where you stopped. You are in the queue for the main checkout: run team checkout-scheduler checkout-request --minutes N now, N your estimate of how long you hold it (GRANTED when it is free, QUEUED otherwise).')" "1"
mv "$T/queue.saved" "$R/checkout.queue"
: >"$T/claude.log"
echo 1 >"$S/$DEV2/alive"
cat >"$T/agents.json" <<EOF
[{"id":"deadjob1","sessionId":"$DEV2","status":null,"state":"stopped"}]
EOF
(cd "$ROOT" && team resume-agents >/dev/null 2>&1)
ok "one stopped on purpose stays stopped" "$(grep -c -- '--resume' "$T/claude.log")" "0"
rm -f "$G/issue-open"

echo "== team checkout-scheduler"
held() { [ -f "$R/checkout" ] && echo held || echo free; }
date +%s >"$S/$DEV2/alive"
state_dev2=$(st "$DEV2" state)
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
waited_on=$(st "$DEV" waits_on)
needs="team checkout-scheduler checkout-request needs --minutes N, N your estimate of how long you hold the checkout: a whole number of minutes, at least 1"
for args in "" "--as-is" "--minutes 0" "--minutes soon" "--minutes -5" "--minutes"; do
	# shellcheck disable=SC2086 # the arguments, one per word
	out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request $args 2>&1); code=$?
	ok "a checkout-request with [$args] is refused, saying so, and holds nothing" "$code $(held) | $out" "2 free | $([ "$args" = --minutes ] && echo "usage: team checkout-scheduler checkout-request [--as-is] --minutes N" || echo "$needs")"
done
ok "and queues nothing" "$(cat "$R/checkout.queue" 2>/dev/null)" ""
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "the first agent takes the checkout" "$code" "0"
ok "the lock keeps its minutes" "$(sed -n 5p "$R/checkout")" "30"
ok "checkout-status gives the holder with its minutes and since when" "$(cd "$ROOT" && team checkout-scheduler checkout-status | sed 's/since [0-9][0-9]:[0-9][0-9],/since HH:MM,/')" "held by dev #42 (30m) since HH:MM, on 42-feature"
ok "a command setting a state drops whom it waited on" "$waited_on -> $(st "$DEV" waits_on)" "tech lead -> "
ok "the main checkout is on its branch" "$(git -C "$ROOT" rev-parse HEAD)" "$(git -C "$ROOT" rev-parse origin/42-feature)"
ok "its place is the checkout" "$(st "$DEV" place)" "checkout"
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "the second one is queued" "$code" "3"
ok "and waits, purple" "$(st "$DEV2" state)" "others"
ok "checkout-status gives the waiting one with its minutes" "$(cd "$ROOT" && team checkout-scheduler checkout-status | tail -n +2)" "waiting: dev #43 (30m)"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release); code=$?
ok "given back, the checkout is on main" "$(git -C "$ROOT" rev-parse --abbrev-ref HEAD)" "main"
ok "the next in the queue is woken" "$(grep -c 'checkout is free' "$S/$DEV2/wake")" "1"
ok "told to take it with its minutes" "$(grep 'checkout is free' "$S/$DEV2/wake" | cut -f3)" "the main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N"
ok "and checkout-release says it is next" "$code | $out" "0 | given back: the checkout is on main, dev #43 is next"
ok "the giver is back in its worktree" "$(st "$DEV" place)" "worktree 42"

echo "== team checkout-scheduler: the free checkout kept 5 minutes for the one chosen"
ok "the checkout is kept for the one woken" "$(sed -n 1p "$R/checkout.woken")" "$DEV2"
# Someone else takes it meanwhile: it joins the queue, after the one the checkout is kept for.
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 20); code=$?
ok "someone else's checkout-request while it is kept joins the queue, and holds nothing" "$code $(held) | $(tr '\n' ' ' <"$R/checkout.queue")" "3 free | $DEV2 $DEV "
ok "and is told for whom it is kept, and until when" "$(printf '%s\n' "$out" | sed 's/until [0-9][0-9]:[0-9][0-9];/until HH:MM;/')" "QUEUED: the checkout is kept for dev #43 until HH:MM; you are in the queue and the plugin wakes you when it is yours"
ok "its row says it, purple" "$(st "$DEV" state) | $(st "$DEV" detail)" "others | queued for the checkout (kept for dev #43)"
ok "checkout-status says it is kept, then who waits with their minutes" "$(cd "$ROOT" && team checkout-scheduler checkout-status | sed 's/until [0-9][0-9]:[0-9][0-9],/until HH:MM,/' | tr '\n' '|')" "free, kept for dev #43 until HH:MM, on main|waiting: dev #43 (30m)|waiting: dev #42 (20m)|"
(cd "$ROOT" && team dispatch >/dev/null 2>&1)
ok "and nobody else is woken" "$(cat "$S/$DEV/wake" 2>/dev/null | grep -c 'checkout is free')" "0"
# Woken 5 minutes ago, and it has not taken it.
printf '%s\n%s\n' "$DEV2" "$(($(date +%s) - 300))" >"$R/checkout.woken"
(cd "$ROOT" && team checkout-scheduler checkout-schedule)
ok "the chosen one that does not take it in 5 minutes leaves the queue, with its times" "$(tr '\n' ' ' <"$R/checkout.queue")| $(cut -f1 "$R/checkout.queue.times" | tr '\n' ' ')" "$DEV | $DEV "
ok "and the next is chosen: woken, the checkout kept for it" "$(cat "$S/$DEV/wake" 2>/dev/null | grep -c 'checkout is free') $(sed -n 1p "$R/checkout.woken")" "1 $DEV"
out=$(CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30); code=$?
ok "a later checkout-request of the one that left joins the queue again, at its end" "$code | $(tr '\n' ' ' <"$R/checkout.queue")" "3 | $DEV $DEV2 "
# The one chosen no longer usable: its heartbeat is 11 minutes old.
echo $(($(date +%s) - 660)) >"$S/$DEV/alive"
(cd "$ROOT" && team checkout-scheduler checkout-schedule)
ok "the chosen one no longer usable leaves the queue, and the next is chosen" "$(tr '\n' ' ' <"$R/checkout.queue")| $(sed -n 1p "$R/checkout.woken") $(grep -c 'checkout is free' "$S/$DEV2/wake")" "$DEV2 | $DEV2 2"
date +%s >"$S/$DEV/alive"
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "the one it is kept for takes it" "$code $(sed -n 1p "$R/checkout") | $(cat "$R/checkout.queue") | $(cat "$R/checkout.queue.times") | $([ -f "$R/checkout.woken" ] && echo kept || echo none)" "0 $DEV2 |  |  | none"
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-release >/dev/null
ok "given back with nobody waiting, it is kept for nobody" "$(held) $([ -f "$R/checkout.woken" ] && echo kept || echo none) | $(cd "$ROOT" && team checkout-scheduler checkout-status)" "free none | free, on main"

echo "== team checkout-scheduler checkout-request --as-is"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
# A commit of main's own, so what stays checked out differs from the agent's branch.
git -C "$ROOT" -c user.email=t@t -c user.name=t commit -q --allow-empty -m "on main only"
head_before=$(git -C "$ROOT" rev-parse HEAD)
echo staged >"$ROOT/staged.txt" && git -C "$ROOT" add staged.txt
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 --as-is >/dev/null 2>&1; code=$?
ok "checkout-request --as-is refuses a main checkout with local changes, as checkout-request does" "$code $(held)" "1 free"
git -C "$ROOT" rm -q --cached staged.txt && rm -f "$ROOT/staged.txt"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 --asis >/dev/null 2>&1; code=$?
ok "a mistyped option is refused and moves nothing" "$code $(git -C "$ROOT" rev-parse --abbrev-ref HEAD) $(held)" "2 main free"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --as-is --minutes 30 >/dev/null; code=$?
ok "checkout-request --as-is holds the checkout" "$code $(sed -n 1p "$R/checkout")" "0 $DEV"
ok "and leaves HEAD where it was" "$(git -C "$ROOT" rev-parse --abbrev-ref HEAD) $(git -C "$ROOT" rev-parse HEAD)" "main $head_before"
ok "its place is the checkout" "$(st "$DEV" place)" "checkout"
ok "the head tested is the one checked out" "$(st "$DEV" tested_head)" "$head_before"
ok "checkout-status shows as-is after the holder's name, then its minutes" "$(cd "$ROOT" && team checkout-scheduler checkout-status | head -1 | sed 's/ since [^,]*,/,/')" "held by dev #42 as-is (30m), on main"
(cd "$ROOT" && team dispatch >/dev/null 2>&1)
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "a second agent queues as it does without --as-is" "$code $(st "$DEV2" state)" "3 others"
ok "its row names the holder with as-is" "$(st "$DEV2" detail)" "queued for the checkout (held by dev #42 as-is)"
woken=$(grep -c 'checkout is free' "$S/$DEV2/wake")
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null; code=$?
ok "checkout-release frees it, on main" "$code $(held) $(git -C "$ROOT" rev-parse --abbrev-ref HEAD)" "0 free main"
ok "and wakes the next in the queue" "$(grep -c 'checkout is free' "$S/$DEV2/wake")" "$((woken + 1))"
git -C "$ROOT" reset -q --hard origin/main
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null
(cd "$ROOT" && team dispatch >/dev/null 2>&1)
ok "a checkout-request after it holds without as-is" "$(cd "$ROOT" && team checkout-scheduler checkout-status | head -1 | sed 's/ since [^,]*,/,/')" "held by dev #43 (30m), on 43-other"
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-release >/dev/null

echo "== team checkout-scheduler checkout-request: git's index.lock in the main checkout"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
# Another git command, a checkout-release still finishing, holds the index for two seconds.
touch "$ROOT/.git/index.lock"
(sleep 2 && rm -f "$ROOT/.git/index.lock") &
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null 2>&1; code=$?
wait $!
ok "checkout-request waits for the lock to go and gets the checkout" "$code $(sed -n 1p "$R/checkout" 2>/dev/null)" "0 $DEV"
ok "and the main checkout is on its branch, detached" "$(git -C "$ROOT" rev-parse --abbrev-ref HEAD) $(git -C "$ROOT" rev-parse HEAD)" "HEAD $(git -C "$ROOT" rev-parse origin/42-feature)"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null
# One that stays.
touch "$ROOT/.git/index.lock"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 2>&1); code=$?
ok "a lock that stays fails the checkout-request, with git's reason, and nobody holds the checkout" "$code $(printf '%s\n' "$out" | grep -c 'index.lock') $(held)" "1 1 free"
rm -f "$ROOT/.git/index.lock"

echo "== team checkout-scheduler: the queue's order, the quick ones first and no slow one left waiting forever"
# Two waiting ones of their own, a 5-minute QA agent and a 150-minute developer, while the checkout is held.
Q5=88888888-0000-0000-0000-000000000005
L150=88888888-0000-0000-0000-000000000150
for id in $Q5 $L150; do mkdir -p "$S/$id" && date +%s >"$S/$id/alive"; done
echo '{"role":"qa","repo":"test/repo","issue":5,"state":"others"}' >"$S/$Q5/status"
echo '{"role":"dev","repo":"test/repo","issue":150,"state":"others"}' >"$S/$L150/status"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
date +%s >"$S/$DEV/alive"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null
cd "$ROOT" || exit 1
# waiting <queue ids> <times lines>: the queue and its times as given, then checkout-status's waiting lines, in one line.
waiting() {
	printf '%b' "$1" >"$R/checkout.queue"
	printf '%b' "$2" >"$R/checkout.queue.times"
	team checkout-scheduler checkout-status | tail -n +2 | tr '\n' '|'
}
now=$(date +%s)
ok "a 5-minute one waiting 1 minute goes before a 150-minute one waiting 10" \
	"$(waiting "$L150\n$Q5\n" "$L150\t$((now - 600))\t150\n$Q5\t$((now - 60))\t5\n")" "waiting: qa #5 (5m)|waiting: dev #150 (150m)|"
ok "and the queue is written in that order" "$(tr '\n' ' ' <"$R/checkout.queue")" "$Q5 $L150 "
ok "a 150-minute one that waited 150 minutes goes before a 5-minute one just arrived" \
	"$(waiting "$Q5\n$L150\n" "$Q5\t$now\t5\n$L150\t$((now - 9000))\t150\n")" "waiting: dev #150 (150m)|waiting: qa #5 (5m)|"
# Both waited a sixth of their minutes, 25 of 150 and 50 seconds of 5, when checkout-status reads them: written and
# read within one second, or tried again.
tie=""
while [ -z "$tie" ]; do
	now=$(date +%s)
	tie=$(waiting "$Q5\n$L150\n" "$Q5\t$((now - 50))\t5\n$L150\t$((now - 1500))\t150\n")
	[ "$(date +%s)" = "$now" ] || tie=""
done
ok "on a tie, the one that joined first" "$tie" "waiting: dev #150 (150m)|waiting: qa #5 (5m)|"
# One the previous version queued: an id with no times, behind one that waited a day.
ok "one with no times, queued by the previous version, waited forever: it goes first" \
	"$(waiting "$Q5\n$L150\n" "$Q5\t$((now - 86400))\t5\n")" "waiting: dev #150|waiting: qa #5 (5m)|"
CLAUDE_CODE_SESSION_ID=$L150 team checkout-scheduler checkout-request --minutes 120 >/dev/null; code=$?
ok "its checkout-request keeps its place, with its minutes, and when it joined stays unknown" "$code | $(tr '\n' ' ' <"$R/checkout.queue")| $(grep "^$L150" "$R/checkout.queue.times")" "3 | $L150 $Q5 | $L150${tab}0${tab}120"
CLAUDE_CODE_SESSION_ID=$Q5 team checkout-scheduler checkout-request --minutes 7 >/dev/null; code=$?
ok "a checkout-request from one already in the queue keeps when it joined, with its new minutes" "$code | $(grep "^$Q5" "$R/checkout.queue.times")" "3 | $Q5${tab}$((now - 86400))${tab}7"
ok "the ones that waited forever keep their order, whatever their minutes" \
	"$(waiting "$L150\n$Q5\n" "$L150\t0\t120\n$Q5\t0\t7\n")" "waiting: dev #150 (120m)|waiting: qa #5 (7m)|"
# Given back: the ones gone or done leave the queue, and the next is the first of the ones left.
echo '{"role":"dev","repo":"test/repo","issue":150,"state":"done"}' >"$S/$L150/status"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null
ok "given back, the done one leaves the queue and the next usable one is chosen" "$(tr '\n' ' ' <"$R/checkout.queue")| $(sed -n 1p "$R/checkout.woken") $(grep -c 'checkout is free' "$S/$Q5/wake")" "$Q5 | $Q5 1"
# The queue empty again, for what follows.
rm -rf "${S:?}/$Q5" "${S:?}/$L150" "$R/checkout.woken"
: >"$R/checkout.queue"
: >"$R/checkout.queue.times"

echo "== team checkout-scheduler: five waiting ones with mixed waits and minutes, and the checkout freed three ways"
# Five waiting ones of their own, named for how long they have waited, each with its minutes and the ratio
# (minutes waited + its minutes) / its minutes the scheduler orders them by:
#   W300  dev #300, 120 minutes, waited 300: 3.5     W70  qa #70, 20 minutes, waited 70: 4.5
#   W60   dev #60,   60 minutes, waited 60:  2       W30  dev #30, 10 minutes, waited 30: 4
#   W2    qa #2,      5 minutes, waited 2:   1.4
# The first to choose, W70, is neither the one that joined first (W300) nor the shortest (W2).
W300=99999999-0000-0000-0000-000000000300
W70=99999999-0000-0000-0000-000000000070
W60=99999999-0000-0000-0000-000000000060
W30=99999999-0000-0000-0000-000000000030
W2=99999999-0000-0000-0000-000000000002
for w in "$W300 dev 300" "$W70 qa 70" "$W60 dev 60" "$W30 dev 30" "$W2 qa 2"; do
	# Its id, role and issue, one per word.
	# shellcheck disable=SC2086
	set -- $w
	mkdir -p "$S/$1" && date +%s >"$S/$1/alive"
	echo '{"role":"'"$2"'","repo":"test/repo","issue":'"$3"',"state":"others"}' >"$S/$1/status"
done
# five: the five in the queue in the order they joined, with their times, and nobody told yet that the checkout is
# free.
five() {
	now=$(date +%s)
	printf '%s\n' "$W300" "$W70" "$W60" "$W30" "$W2" >"$R/checkout.queue"
	printf '%s\t%s\t%s\n' "$W300" $((now - 18000)) 120 "$W70" $((now - 4200)) 20 "$W60" $((now - 3600)) 60 \
		"$W30" $((now - 1800)) 10 "$W2" $((now - 120)) 5 >"$R/checkout.queue.times"
	for w in $W300 $W70 $W60 $W30 $W2; do rm -f "$S/$w/wake"; done
}
# woken: how many times each of the five was told the checkout is free, in the order they joined, then whom the
# free checkout is kept for.
woken() {
	for w in $W300 $W70 $W60 $W30 $W2; do printf '%s ' "$(cat "$S/$w/wake" 2>/dev/null | grep -c 'checkout is free')"; done
	printf '| %s\n' "$(sed -n 1p "$R/checkout.woken" 2>/dev/null)"
}
# schedule: the dispatcher's run, twice: a second run wakes nobody again.
schedule() { (cd "$ROOT" && team checkout-scheduler checkout-schedule && team checkout-scheduler checkout-schedule); }
# afresh: the queue empty and the checkout kept for nobody, so the next checkout-request gets it.
afresh() {
	rm -f "$R/checkout.woken"
	: >"$R/checkout.queue"
	: >"$R/checkout.queue.times"
}
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
date +%s >"$S/$DEV/alive"
cp "$S/$DEV/status" "$T/dev.status"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null
five
ok "five waiting ones with mixed waits and minutes go in the exact order their ratios give: 4.5, 4, 3.5, 2, 1.4" \
	"$(cd "$ROOT" && team checkout-scheduler checkout-status | tail -n +2 | tr '\n' '|')" \
	"waiting: qa #70 (20m)|waiting: dev #30 (10m)|waiting: dev #300 (120m)|waiting: dev #60 (60m)|waiting: qa #2 (5m)|"
ok "and checkout.queue is written in that order" "$(tr '\n' ' ' <"$R/checkout.queue")" "$W70 $W30 $W300 $W60 $W2 "
# Freed by checkout-release, with the queue as they joined.
five
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release)
schedule
ok "freed by checkout-release: the next is the scheduler's choice, woken once" "$(woken)" "0 1 0 0 0 | $W70"
ok "and checkout-release names it" "$out" "given back: the checkout is on main, qa #70 is next"
# Freed by a holder gone: its heartbeat 11 minutes old, and the dispatcher's run finds it.
afresh
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null
five
echo $(($(date +%s) - 660)) >"$S/$DEV/alive"
schedule
ok "freed by a holder gone: the next is the scheduler's choice, woken once" "$(held) $(woken)" "free 0 1 0 0 0 | $W70"
date +%s >"$S/$DEV/alive"
# Freed by a holder done.
afresh
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null
five
jq '.state = "done"' "$S/$DEV/status" >"$S/$DEV/status.t" && mv "$S/$DEV/status.t" "$S/$DEV/status"
schedule
ok "freed by a holder done: the next is the scheduler's choice, woken once" "$(held) $(woken)" "free 0 1 0 0 0 | $W70"
# As before: the developer back in its worktree, the main checkout on main, the queue empty.
mv "$T/dev.status" "$S/$DEV/status"
git -C "$ROOT" switch -q main
rm -rf "${S:?}/$W300" "${S:?}/$W70" "${S:?}/$W60" "${S:?}/$W30" "${S:?}/$W2"
afresh

echo "== team checkout-scheduler checkout-release: one that waits in the queue leaves it"
# A third waiting one of its own, dev #44, behind dev #43, while dev #42 holds the checkout.
W44=99999999-0000-0000-0000-000000000044
mkdir -p "$S/$W44" && date +%s >"$S/$W44/alive"
echo '{"role":"dev","repo":"test/repo","issue":44,"state":"working"}' >"$S/$W44/status"
date +%s >"$S/$DEV/alive"
date +%s >"$S/$DEV2/alive"
cp "$S/$DEV2/status" "$T/dev2.status"
# told_free <id>: how many times the session was told the checkout is free.
told_free() { cat "$S/$1/wake" 2>/dev/null | grep -c 'checkout is free'; }
dev2_woken=$(told_free "$DEV2")
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 30 >/dev/null
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null
CLAUDE_CODE_SESSION_ID=$W44 team checkout-scheduler checkout-request --minutes 30 >/dev/null
out=$(CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-release 2>&1); code=$?
ok "checkout-release of one that waits takes it out of the queue, with its times, and says so" "$code | $out | $(tr '\n' ' ' <"$R/checkout.queue")| $(cut -f1 "$R/checkout.queue.times" | tr '\n' ' ')" "0 | left the queue of the main checkout | $W44 | $W44 "
ok "the holder keeps the checkout, on its branch" "$(sed -n 1p "$R/checkout") $(git -C "$ROOT" rev-parse HEAD)" "$DEV $(git -C "$ROOT" rev-parse origin/42-feature)"
ok "its row no longer waits for the checkout" "$(st "$DEV2" state) | $(st "$DEV2" detail)" "working | left the queue of the main checkout"
ok "checkout-status lists the next one alone" "$(cd "$ROOT" && team checkout-scheduler checkout-status | tail -n +2)" "waiting: dev #44 (30m)"
out=$(CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-release 2>&1); code=$?
ok "run by one that neither holds nor waits, it says so" "$code | $out" "1 | you do not hold the checkout"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release); code=$?
ok "given back, the next one moved up is woken, not the one that left" "$code | $out | $(told_free "$W44") $(($(told_free "$DEV2") - dev2_woken))" "0 | given back: the checkout is on main, dev #44 is next | 1 0"
# The free checkout kept for dev #44, dev #43 queued behind it: dev #44 leaves.
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
out=$(CLAUDE_CODE_SESSION_ID=$W44 team checkout-scheduler checkout-release 2>&1); code2=$?
ok "the one the free checkout is kept for leaves the queue: the next is chosen now, woken, the checkout kept for it" "$code $code2 | $out | $(tr '\n' ' ' <"$R/checkout.queue")| $(sed -n 1p "$R/checkout.woken") $(($(told_free "$DEV2") - dev2_woken))" "3 0 | left the queue of the main checkout | $DEV2 | $DEV2 1"
ok "and nobody holds it" "$(held)" "free"
mv "$T/dev2.status" "$S/$DEV2/status"
rm -rf "${S:?}/$W44"
afresh

echo "== team checkout-scheduler: other fetches in the main checkout at the same moment"
# Another branch, other-fetch, with a commit of its own; another clone, which moves main on origin; and a loop of
# fetches of other-fetch in the main checkout, as another session or tool may run there, until stop-fetching (or
# the temporary folder) goes.
origin_main=$(git -C "$T/test/repo.git" rev-parse main)
root_main=$(git -C "$ROOT" rev-parse main)
root_origin_main=$(git -C "$ROOT" rev-parse origin/main)
git clone -q "$T/test/repo.git" "$T/moves-main" 2>/dev/null
git -C "$T/moves-main" -c user.email=t@t -c user.name=t commit -q --allow-empty -m "other fetch"
git -C "$T/moves-main" push -q origin HEAD:other-fetch
git -C "$T/moves-main" reset -q --hard origin/main
( while [ -d "$ROOT" ] && [ ! -f "$T/stop-fetching" ]; do git -C "$ROOT" fetch -q origin other-fetch 2>/dev/null; done ) &
fetcher=$!
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
date +%s >"$S/$DEV/alive"
feature=$(git ls-remote origin refs/heads/42-feature | cut -f1)
granted="" released=""
for round in 1 2 3 4 5; do
	CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 5 >/dev/null 2>&1; code=$?
	granted="$granted$code $([ "$(git -C "$ROOT" rev-parse HEAD)" = "$feature" ] && echo 42-feature || echo other)|"
	git -C "$T/moves-main" -c user.email=t@t -c user.name=t commit -q --allow-empty -m "main moves $round"
	git -C "$T/moves-main" push -q origin HEAD:main
	out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release 2>&1); code=$?
	released="$released$code $out $([ "$(git -C "$ROOT" rev-parse HEAD)" = "$(git ls-remote origin refs/heads/main | cut -f1)" ] && echo updated || echo behind)|"
	[ "$(held)" = free ] || CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null 2>&1
done
touch "$T/stop-fetching"
wait "$fetcher"
ok "a checkout-request during a loop of fetches of another branch grants the requested branch's commit every time" "$granted" "0 42-feature|0 42-feature|0 42-feature|0 42-feature|0 42-feature|"
ok "and its checkout-release updates main from origin every time" "$released" "$(for round in 1 2 3 4 5; do printf '0 given back: the checkout is on main updated|'; done)"
# As before: main on origin, and in the main checkout, where it was; no other branch, no other clone.
git -C "$T/test/repo.git" update-ref -d refs/heads/other-fetch
git -C "$T/test/repo.git" update-ref refs/heads/main "$origin_main"
git -C "$ROOT" update-ref -d refs/remotes/origin/other-fetch
git -C "$ROOT" update-ref refs/remotes/origin/main "$root_origin_main"
git -C "$ROOT" reset -q --hard "$root_main"
rm -rf "$T/moves-main" "$T/stop-fetching"

echo "== team checkout-scheduler checkout-request: a worktree whose head is not the branch as pushed"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
date +%s >"$S/$DEV/alive"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 5); code=$?
ok "a worktree on its branch as pushed: the GRANTED line alone" "$code $(printf '%s\n' "$out" | wc -l | tr -d ' ') $(printf '%s\n' "$out" | grep -c '^GRANTED: ')" "0 1 1"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null
# A commit of the developer's, not pushed.
pushed_head=$(git rev-parse HEAD)
git -c user.email=t@t -c user.name=t commit -q --allow-empty -m "not pushed"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 5); code=$?
ok "a worktree with a commit not pushed: the GRANTED line as it is, then one with both commits" "$code | $(printf '%s\n' "$out" | head -1 | grep -c '^GRANTED: the main checkout .* is on 42-feature at [0-9a-f]*, detached; test there, then team checkout-scheduler checkout-release$') | $(printf '%s\n' "$out" | tail -n +2)" "0 | 1 | $(git rev-parse --short "$pushed_head") is 42-feature as pushed, not the head of your worktree, $(git rev-parse --short HEAD)"
ok "and the main checkout on the branch as pushed" "$(git -C "$ROOT" rev-parse HEAD)" "$pushed_head"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --as-is --minutes 5); code=$?
ok "--as-is answers as before: its GRANTED line alone" "$code $(printf '%s\n' "$out" | wc -l | tr -d ' ') $(printf '%s\n' "$out" | grep -c '^GRANTED as-is: ')" "0 1 1"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release >/dev/null
# A QA agent of issue 42, which runs in the main checkout: no worktree of its own to compare with.
Q42=99999999-0000-0000-0000-000000000142
mkdir -p "$S/$Q42" && date +%s >"$S/$Q42/alive"
echo '{"role":"qa","repo":"test/repo","issue":42,"branch":"42-feature","state":"working"}' >"$S/$Q42/status"
printf '%s\n' "$ROOT" >"$S/$Q42/cwd"
out=$(cd "$ROOT" && CLAUDE_CODE_SESSION_ID=$Q42 team checkout-scheduler checkout-request --minutes 5); code=$?
ok "a QA agent, in the main checkout: the GRANTED line alone" "$code $(printf '%s\n' "$out" | wc -l | tr -d ' ') $(printf '%s\n' "$out" | grep -c '^GRANTED: ')" "0 1 1"
(cd "$ROOT" && CLAUDE_CODE_SESSION_ID=$Q42 team checkout-scheduler checkout-release >/dev/null)
# As before: the worktree on its branch as pushed, no QA agent.
git reset -q --hard "$pushed_head"
rm -rf "${S:?}/$Q42"
afresh

echo "== team checkout-scheduler checkout-release: GitHub's GraphQL limit spent"
# origin as GitHub gives it, git@github.com:test/repo.git, its SSH server a stub that runs git's command on the
# repositories of $T; origin's HEAD as a clone of a repository with commits has it. With graphql-limited every
# GraphQL call fails, as with the limit spent: the repository and its default branch come from git, GitHub's
# spelling of the repository from what the first command kept.
cat >"$T/github-ssh" <<'EOF'
#!/bin/sh
# github-ssh <host> <command>: git's command (git-upload-pack '<owner>/<name>.git', ...) on the repositories of
# $TT, as GitHub's SSH server runs it.
cd "$TT" && eval "git ${2#git-}"
EOF
chmod +x "$T/github-ssh"
git -C "$ROOT" config core.sshCommand "$T/github-ssh"
git -C "$ROOT" config ssh.variant simple
git -C "$ROOT" remote set-url origin git@github.com:test/repo.git
had_head=$(git -C "$ROOT" symbolic-ref -q refs/remotes/origin/HEAD)
git -C "$ROOT" remote set-head origin main >/dev/null
rm -rf "$T/state/team/repo-names"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
date +%s >"$S/$DEV/alive"
CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-request --minutes 5 >/dev/null 2>&1; code=$?
ok "a URL on github.com: GitHub's spelling of the repository asked once, and kept" "$code $(held) $(cat "$T/state/team/repo-names/test_repo" 2>/dev/null)" "0 held test/repo"
touch "$G/graphql-limited"
rm -f "$R/base"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team checkout-scheduler checkout-release 2>&1); code=$?
ok "with the limit spent, checkout-release gives the checkout back, on the default branch updated from origin" "$code $(held) $(git -C "$ROOT" rev-parse --abbrev-ref HEAD) | $out" "0 free main | given back: the checkout is on main"
ok "the default branch read from git, and kept for the hooks module" "$(cat "$R/base" 2>/dev/null)" "main"
git -C "$ROOT" remote set-url origin git@github.com:Test/Repo.git
out=$(cd "$ROOT" && team checkout-scheduler checkout-status 2>&1); code=$?
ok "a URL in another case, with the limit spent: the same repository, its spelling read from what was kept" "$code | $out" "0 | free, on main"
rm -rf "$T/state/team/repo-names"
out=$(cd "$ROOT" && team checkout-scheduler checkout-status 2>&1); code=$?
ok "a repository whose spelling was never kept, with the limit spent: stops, saying so" "$code | $(printf '%s\n' "$out" | tail -1)" "1 | team checkout-scheduler: the GitHub repository of $ROOT cannot be resolved (gh repo view failed): stopped before reading or writing any state"
# As before: origin's URL a path, no stub, no spelling kept, origin's HEAD as it was.
rm -f "$G/graphql-limited"
git -C "$ROOT" remote set-url origin "$T/test/repo.git"
git -C "$ROOT" config --unset core.sshCommand
git -C "$ROOT" config --unset ssh.variant
[ -n "$had_head" ] || git -C "$ROOT" remote set-head origin -d
rm -rf "$T/state/team/repo-names" "$T/github-ssh"
afresh

echo "== code review, QA and push: on the pushed branch, before the push to the default branch"
stamp='^[0-9]\{4\}-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z$'
# The repository's pre-push hook, which the main checkout and its worktrees share: each push to main it sees
# is a line of hook-runs, each ref it sees deleted a line of hook-deletes; it refuses every push while hook-refuses
# is there. With race, the first push to main
# it sees finds main moved meanwhile: another clone pushed to it. With hook-cuts, the push it runs for is cut off:
# the team push that runs the git push that runs it is killed, and the push refused.
git clone -q "$T/test/repo.git" "$T/landed" 2>/dev/null
# The developer's identity, which team push needs for the commit it lands.
git -C "$ROOT" config user.email t@t
git -C "$ROOT" config user.name t
cat >"$ROOT/.git/hooks/pre-push" <<'EOF'
#!/bin/sh
while read -r lref lsha rref rsha; do
	[ "$lref" != "(delete)" ] || echo "$rref" >>"$G/hook-deletes"
	[ "$rref" != refs/heads/main ] || [ "$lref" = "(delete)" ] || echo "$lsha" >>"$G/hook-runs"
done
[ ! -f "$G/hook-refuses" ] || { echo "pre-push: the checks failed" >&2; exit 1; }
if [ -f "$G/hook-cuts" ]; then
	rm -f "$G/hook-cuts"
	kill -9 "$(ps -o ppid= -p "$PPID" | tr -d ' ')"
	exit 1
fi
if [ -f "$G/race" ]; then
	rm -f "$G/race"
	# git hands a hook the variables of the repository it runs in: the other clone is another one.
	unset $(git rev-parse --local-env-vars)
	git -C "$TT/landed" pull -q --ff-only origin main
	echo race >>"$TT/landed/race.txt"
	git -C "$TT/landed" add race.txt
	git -C "$TT/landed" -c user.email=t@t -c user.name=t commit -q -m race
	git -C "$TT/landed" push -q origin main
fi
exit 0
EOF
chmod +x "$ROOT/.git/hooks/pre-push"
# landed <file> <line>: another developer's commit on main, pushed from another clone.
landed() {
	git -C "$T/landed" pull -q --ff-only origin main
	echo "$2" >>"$T/landed/$1"
	git -C "$T/landed" add "$1"
	git -C "$T/landed" -c user.email=t@t -c user.name=t commit -q -m "$1"
	git -C "$T/landed" push -q origin main
	git -C "$T/landed" rev-parse HEAD
}
# on_main: whether main on origin holds everything the worktree's HEAD changes: merged with HEAD, its tree is its
# own.
on_main() { git fetch -q origin main 2>/dev/null; [ "$(git merge-tree --write-tree HEAD origin/main 2>/dev/null)" = "$(git rev-parse 'origin/main^{tree}')" ] && echo pushed || echo not-pushed; }
# main_at: the commit main is at on origin.
main_at() { git ls-remote origin refs/heads/main | cut -f1; }
# past_checks <output>: team push went past its own checks, to the push the hook refused.
past_checks() { printf '%s' "$1" | grep -c '^NOT PUSHED: the push to main was refused: git says why above$'; }
# to_dev <issue> <id> <text>: a comment of the tech lead's to the developer of the issue, which the daemon reads
# into the developer's wake (team dispatch --comments) while the developer is in the middle of a turn.
to_dev() {
	printf '%s\t%s\ttester\t%s\thttps://x/%s#c%s\t-\t**tech lead → dev #%s**\t%s\n' "$2" "$(($(date +%s) + 5))" "$1" "$1" "$2" "$1" "$3" >"$G/repo-comments.tsv"
	(cd "$ROOT" && team dispatch --comments >/dev/null 2>&1)
	rm -f "$G/repo-comments.tsv"
}
# unread <refusal> <command> <line>: what a command that hands the work on prints when it stops on a comment the
# session has not read yet, that line.
unread() { printf '%s: comments written to you that you have not read yet:\n%s\nRead them, and run %s again if it still stands.' "$1" "$3" "$2"; }
# What the dispatch checks above wrote to the developer of 42, a wake delivered between turns: read.
wc -l <"$S/$DEV/wake" | tr -d ' ' >"$S/$DEV/wake-read"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
# Issue 42 carries the label review: its push needs a code review pass.
echo yes >"$G/review-42"
# The developer's work, committed on its branch.
echo work >work.txt
git add work.txt
git -c user.email=t@t -c user.name=t commit -q -m work
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "no code review: refused" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: issue #42 carries the label review and the code review has not passed the current head: push it, then team review request 42$') $(on_main)" "1 1 not-pushed"
reviewed=$(git rev-parse HEAD)
git push -q origin 42-feature
# The developer asked the tech lead; the answer reaches it in the middle of a turn, before it asks for the code
# review: the commands that hand its work on stop on a comment it has not read yet (internal/cli/unread.go).
echo "Posso chiedere la code review?" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" >/dev/null
to_dev 42 140 "Aspetta, prima rileggi le decisioni"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team review request 42 2>&1); code=$?
ok "a comment written to the developer it has not read yet: the code review request stops, printing it" "$code | $out" "1 | $(unread "NO CODE REVIEW ASKED FOR" "team review request 42" "tech lead on #42: Aspetta, prima rileggi le decisioni (https://x/42#c140)")"
ok "and does nothing else: no code review asked for" "$([ -f "$R/review/42" ] && echo asked || echo not-asked)" "not-asked"
ok "printed is read: carried now, so the wake after the turn does not deliver it again" "$(grep 'c140' "$S/$DEV/carried" | cut -f1 | grep -c -E '^[0-9]{10}$')" "1"
ok "and the answer it waited for ends its wait on the tech lead" "$(st "$DEV" state) | $(st "$DEV" detail) | $(st "$DEV" waits_on)" "working | answered by tech lead | "
CLAUDE_CODE_SESSION_ID=$DEV team review request 42 >/dev/null
ok "asking for the code review: waiting, purple" "$(st "$DEV" state) | $(st "$DEV" detail)" "others | waits for the code review on #42"
ok "its stage: code review" "$(st "$DEV" stage)" "code review"
ok "the request is keyed by the issue, with the pushed head and the branch" "$(cut -f1,2,3,5 "$R/review/42" 2>/dev/null)" "requested	$reviewed	42	42-feature"
ok "and the base the head is read against: origin's default branch, the one it was cut from" "$(cut -f6,7 "$R/review/42" 2>/dev/null)" "origin${tab}main"
echo yes >"$G/qa-42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team qa request 42 2>&1); code=$?
ok "QA before the code review passed the pushed head: refused" "$code $(printf '%s' "$out" | grep -c "the code review has not passed 42-feature at ${reviewed%"${reviewed#???????}"}: team review request 42") $([ -f "$R/qa/42" ] && echo asked || echo not-asked)" "1 1 not-asked"
ok "its stage stays code review" "$(st "$DEV" stage)" "code review"
# The dispatcher starts the reviewer, a session of its own in the main checkout's folder.
REV=66666666-0000-0000-0000-000000000042
saved_agents=$(cat "$T/agents.json" 2>/dev/null || echo '[]')
echo '[{"id":"abcd1234","sessionId":"'"$REV"'","name":"review #42 · repo","status":"running","state":"working"}]' >"$T/agents.json"
: >"$T/claude.log"
(cd "$ROOT" && team dispatch >/dev/null 2>&1)
ok "a reviewer is launched, while the issue is in progress" "$(grep -c -- '--name repo · review #42 · in progress · Title 42' "$T/claude.log")" "1"
ok "on the account's default model, with no subagents" "$(grep -c -- '--bg --model default --disallowedTools Agent --name repo · review #42' "$T/claude.log")" "1"
ok "its brief names the issue, the branch and the pushed head" "$(grep -c "You are the reviewer of issue #42 of test/repo: you review the code of its developer's branch \`42-feature\` at \`$reviewed\`" "$T/claude.log") $(grep -c '{{' "$T/claude.log")" "1 0"
ok "and reads the change against that base, the branch fetched from origin" "$(grep -cF "\`git fetch -q origin main\` and \`git fetch -q origin 42-feature\`, then \`git diff origin/main...$reviewed\`" "$T/claude.log")" "1"
ok "its role, issue, branch and the head it reads" "$(st "$REV" role) $(st "$REV" issue) $(st "$REV" branch) $(st "$REV" head)" "review 42 42-feature $reviewed"
ok "its stage on the board: code review" "$(st "$REV" stage)" "code review"
ok "with the time taken just before its launch, and no place: it never takes the checkout" "$(st "$REV" started | grep -c -E '^[0-9]{10}$') [$(st "$REV" place)]" "1 []"
ok "the request is taken" "$(cut -f1 "$R/review/42")" "reviewing"
ok "after a compaction it is pointed back to its brief, each placeholder named with the value its launch gave it" "$(compacted "$REV")" "Your context was compacted: read $W/briefs/reviewer.md and $W/briefs/common.md again now, whole, and follow them from here on (their {{...}} placeholders stand for these values: {{ISSUE}} is 42; {{REPO}} is test/repo; {{BRANCH}} is 42-feature; {{HEAD}} is $reviewed; {{ROOT}} is $ROOT; {{REMOTE}} is origin; {{BASE}} is main; {{ORIGIN}} is origin)$go_on"
date +%s >"$S/$REV/alive"
printf '130\t%s\ttester\t42\thttps://x/42#c130\t-\t**tech lead → review #42**\tleggi anche il README\n' "$(($(date +%s) + 5))" >"$G/repo-comments.tsv"
(cd "$ROOT" && team dispatch >/dev/null 2>&1)
rm -f "$G/repo-comments.tsv"
ok "not started twice" "$(grep -c -- '--name repo · review #42' "$T/claude.log")" "1"
ok "a comment written to the reviewer wakes it" "$(grep -c 'c130' "$S/$REV/wake" 2>/dev/null)" "1"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team review request 42 2>&1); code=$?
ok "another request while a reviewer is at work: refused" "$code $(printf '%s' "$out" | grep -c 'a code review of issue #42 is at work') $(cut -f1 "$R/review/42")" "1 1 reviewing"
CLAUDE_CODE_SESSION_ID=$REV team review pass 42 "codice conforme" >/dev/null
ok "the reviewer records the pass by issue, at the pushed head it read, with its time" "$(cut -f1,3 "$R/review/42") $(cut -f2 "$R/review/42" | grep -c "$stamp")" "$reviewed	codice conforme 1"
# A pass recorded by mistake: before ending its turn the reviewer finds a blocking problem in the same head.
out=$(CLAUDE_CODE_SESSION_ID=$REV team review fail 42 "manca il test del caso vuoto" 2>&1); code=$?
ok "then a fail on that head: recorded in place of the pass, which it says is withdrawn" "$code | $out | $(cut -f1,2,4 "$R/review/42") $(cut -f3 "$R/review/42" | grep -c "$stamp")" "0 | code review failed for issue #42 at ${reviewed%"${reviewed#???????}"}: the pass recorded for it is withdrawn | fail	$reviewed	manca il test del caso vuoto 1"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "team push refuses the head: it has no code review pass" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: issue #42 carries the label review and the code review has not passed the current head: push it, then team review request 42$') $(on_main)" "1 1 not-pushed"
out=$(CLAUDE_CODE_SESSION_ID=$REV team review fail 42 2>&1); code=$?
ok "a fail with nothing that blocks: refused, the fail as it was" "$code | $out | $(cut -f1,2,4 "$R/review/42")" "2 | team review: one line: what blocks | fail	$reviewed	manca il test del caso vuoto"
CLAUDE_CODE_SESSION_ID=$REV team review pass 42 "codice conforme" >/dev/null
ok "a pass on it again replaces the fail" "$(cut -f1,3 "$R/review/42")" "$reviewed	codice conforme"
CLAUDE_CODE_SESSION_ID=$REV team done "code review passed on #42" >/dev/null
ok "then it is done" "$(st "$REV" state)" "done"
rm -rf "${S:?}/$REV"
printf '%s\n' "$saved_agents" >"$T/agents.json"
to_dev 42 141 "Per la QA serve il seed"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team qa request 42 2>&1); code=$?
ok "the QA request too: it stops, printing the comment, and asks for nothing" "$code | $out | $([ -f "$R/qa/42" ] && echo asked || echo not-asked)" "1 | $(unread "NO QA ASKED FOR" "team qa request 42" "tech lead on #42: Per la QA serve il seed (https://x/42#c141)") | not-asked"
CLAUDE_CODE_SESSION_ID=$DEV team qa request 42 >/dev/null
ok "QA once the code review passed the pushed head: asked, waiting" "$(st "$DEV" state) $(cut -f1,2,3,5 "$R/qa/42" 2>/dev/null)" "others requested	$reviewed	42	42-feature"
ok "its stage: QA" "$(st "$DEV" stage)" "QA"
team qa pass 42 >/dev/null
ok "the QA outcome is recorded by issue, at the pushed head" "$(cut -f1,2 "$R/qa/42")" "pass	$reviewed"
# A commit after the code review: its head has no pass.
echo more >>work.txt
git -c user.email=t@t -c user.name=t commit -q -am more
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a head with no code review pass: refused" "$code $(printf '%s' "$out" | grep -c 'the code review has not passed the current head: push it, then team review request 42') $(on_main)" "1 1 not-pushed"
git reset -q --hard "$reviewed"
rm -f "$R/qa/42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a qa issue without QA: refused" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: issue #42 carries the label qa and the QA has not passed this head: team qa request 42$') $(on_main)" "1 1 not-pushed"
out=$(team qa pass 42 2>&1); code=$?
ok "an outcome with no head to name: refused, told to take the checkout with its minutes" "$code $([ -f "$R/qa/42" ] && echo recorded || echo not-recorded) | $out" "1 not-recorded | no head to record: take the checkout (team checkout-scheduler checkout-request --minutes N) and test there"
printf 'pass\t%s\n' "$reviewed" >"$R/qa/42"
# The repository's pre-push hook refuses: everything team push checks itself holds, and git says why.
touch "$G/hook-refuses"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a code review and a QA passed on the branch: past team push's checks, to the repository's pre-push hook" "$code $(past_checks "$out") $(printf '%s' "$out" | grep -c '^pre-push: the checks failed$') $(on_main)" "1 1 1 not-pushed"
ok "the worktree as it was: its head, on its branch, never rewritten" "$(git rev-parse HEAD) $(git rev-parse --abbrev-ref HEAD)" "$reviewed 42-feature"
ok "the hook's refusal is not taken for main moving: no second try" "$(printf '%s' "$out" | grep -c 'pushed again')" "0"

echo "== team push: Technical decisions newer than the code review or the QA"
# review_passed: a new round of code review on the pushed head of 42-feature, passed by its reviewer.
review_passed() { CLAUDE_CODE_SESSION_ID=$DEV team review request 42 >/dev/null && team review pass 42 "codice conforme" >/dev/null; }
echo no >"$G/qa-42"
sleep 1
echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) tester" >"$G/decided-42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a code review, then newer decisions: refused, asking for a new one" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: the decisions changed after the code review: team review request 42$') $(past_checks "$out")" "1 1 0"
sleep 1
review_passed
ok "the code review records its time beside the head and the summary" "$(cut -f1,3 "$R/review/42") $(cut -f2 "$R/review/42" | grep -c "$stamp")" "$reviewed	codice conforme 1"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1)
ok "a new code review: past the checks" "$(past_checks "$out")" "1"
sleep 1
echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) someone" >>"$G/decided-42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1)
ok "decisions written by another account after the code review count as none: past the checks" "$(past_checks "$out")" "1"
printf '%s\tcodice conforme\n' "$reviewed" >"$R/review/42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a code review recorded with no time counts as older than any decision" "$code $(printf '%s' "$out" | grep -c 'the decisions changed after the code review') $(past_checks "$out")" "1 1 0"
echo yes >"$G/qa-42"
sleep 1
echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) tester" >"$G/decided-42"
sleep 1
review_passed
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a QA pass older than the decisions: refused the same way" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: the decisions changed after the QA: team qa request 42$') $(past_checks "$out")" "1 1 0"
printf 'requested\t%s\t42\t%s\t42-feature\n' "$reviewed" "$DEV" >"$R/qa/42"
team qa pass 42 >/dev/null
ok "the QA pass records its time beside the head" "$(cut -f1,2 "$R/qa/42") $(cut -f3 "$R/qa/42" | grep -c "$stamp")" "pass	$reviewed 1"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1)
ok "a new QA pass: past the checks" "$(past_checks "$out")" "1"
printf 'pass\t%s\n' "$reviewed" >"$R/qa/42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a QA pass recorded with no time counts as older too" "$code $(printf '%s' "$out" | grep -c 'the decisions changed after the QA') $(past_checks "$out")" "1 1 0"
printf 'requested\t%s\t42\t%s\t42-feature\n' "$reviewed" "$DEV" >"$R/qa/42"
team qa pass 42 >/dev/null
touch "$G/comments-broken"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "decisions that cannot be read refuse the push" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: could not read the comments of #42: try again$') $(past_checks "$out")" "1 1 0"
rm -f "$G/comments-broken" "$G/decided-42"

echo "== team push: the code review only for an issue with the label review"
echo no >"$G/review-42"
echo yes >"$G/qa-42"
rm -f "$R/review/42" "$R/qa/42"
# With its decisions, as every issue has them, read for its QA, passed after them: a code review it never had
# is not older than them.
echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) tester" >"$G/decided-42"
sleep 1
printf 'requested\t%s\t42\t%s\t42-feature\n' "$reviewed" "$DEV" >"$R/qa/42"
team qa pass 42 >/dev/null
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1)
ok "an issue without the label review: past the checks with no code review pass" "$(past_checks "$out")" "1"
rm -f "$G/decided-42" "$R/qa/42"
echo no >"$G/qa-42"
# Neither a code review nor a QA: nothing checks the decisions, so its comments are not read, and comments that
# cannot be read refuse nothing.
touch "$G/comments-broken"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1)
ok "an issue with neither review nor qa: past the checks when its comments cannot be read" "$(past_checks "$out")" "1"
rm -f "$G/comments-broken"
echo yes >"$G/review-42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "one with it and no pass: refused" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: issue #42 carries the label review and the code review has not passed the current head: push it, then team review request 42$') $(past_checks "$out")" "1 1 0"
review_passed
out=$(team review fail 42 "il caso vuoto non torna" 2>&1); code=$?
ok "a fail from a session with no head of its own: on the head the pass names, in its place" "$code | $out | $(cut -f1,2,4 "$R/review/42")" "0 | code review failed for issue #42 at ${reviewed%"${reviewed#???????}"}: the pass recorded for it is withdrawn | fail	$reviewed	il caso vuoto non torna"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "refused the same way" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: issue #42 carries the label review and the code review has not passed the current head: push it, then team review request 42$') $(past_checks "$out")" "1 1 0"
out=$(team review pass 42 "codice conforme" 2>&1); code=$?
ok "no pass on it from there: a fail is no request" "$code | $out | $(cut -f1 "$R/review/42")" "1 | no head to record: no code review of issue #42 was asked for (team review request 42) | fail"
touch "$G/labels-broken"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "labels that cannot be read refuse the push" "$code $(printf '%s' "$out" | grep -c '^NOT PUSHED: could not read the labels of #42: try again$') $(past_checks "$out")" "1 1 0"
rm -f "$G/labels-broken"
review_passed
printf 'pass\t%s\n' "$reviewed" >"$R/qa/42"
echo yes >"$G/qa-42"

echo "== team push: the branch landed on the default branch as one commit"
rm -f "$G/hook-refuses"
: >"$G/hook-runs"
echo pr >"$G/pr-42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "an issue with the label pr: refused, it goes through its pull request" "$code | $out | $(on_main) $(wc -l <"$G/hook-runs" | tr -d ' ')" "1 | NOT PUSHED: issue #42 carries the label pr: it reaches main through its pull request (team merge <pr>) | not-pushed 0"
CLAUDE_CODE_SESSION_ID=$DEV team stage testing >/dev/null
rm -f "$G/pr-42"
echo "uncommitted" >>work.txt
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "uncommitted changes: refused, before anything" "$code | $out | $(on_main) $(wc -l <"$G/hook-runs" | tr -d ' ')" "1 | NOT PUSHED: 42-feature has uncommitted changes: commit them, or drop them, first | not-pushed 0"
git checkout -q -- work.txt
out=$(cd "$ROOT" && CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "from the main checkout, on main: refused" "$code | $out" "1 | NOT PUSHED: this is main: run it in your worktree, on your issue's branch"
ok "refused before its passes are checked: the stage as it was" "$(st "$DEV" stage)" "testing"
# Another developer pushed to main a commit that touches the same line: the merge conflicts.
landed work.txt "theirs" >/dev/null
# conflict_line <before team push>: the refusal of that conflict, with what comes before team push again.
conflict_line() { printf 'NOT PUSHED: 42-feature conflicts with main (work.txt): nothing is pushed. Merge origin/main into your branch (git merge origin/main), resolve the conflicts, test, push your branch (git push origin 42-feature)%s, then team push 42 again' "$1"; }
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a conflict: refused, naming its files; merge main into the branch, push it plainly, then the code review and the QA of the new head" "$code $(printf '%s\n' "$out" | grep -c -x -F "$(conflict_line ", get the code review and the QA of its new head, where the issue carries them")") $(printf '%s' "$out" | grep -c -i -e rebase -e force)" "1 1 0"
ok "the worktree never touched: its head, on its branch, no merge under way, nothing changed" "$(git rev-parse HEAD) $(git rev-parse --abbrev-ref HEAD) $([ -f "$(git rev-parse --git-dir)/MERGE_HEAD" ] && echo merging || echo clean) $(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')" "$reviewed 42-feature clean 0"
ok "nothing reaches main, and the passes stay on the head they were for" "$(on_main) $(wc -l <"$G/hook-runs" | tr -d ' ') $(cut -f1 "$R/review/42") $(cut -f2 "$R/qa/42")" "not-pushed 0 $reviewed $reviewed"
ok "its passes checked, it was pushing: the stage says so" "$(st "$DEV" stage)" "pushing"
# Neither a code review nor a QA: no new head to have them for.
echo no >"$G/review-42"
echo no >"$G/qa-42"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "with neither review nor qa: the same steps, with no code review or QA" "$code $(printf '%s\n' "$out" | grep -c -x -F "$(conflict_line "")") $(printf '%s' "$out" | grep -c '^pushed ')" "1 1 0"
ok "and still nothing reaches main" "$(on_main) $(wc -l <"$G/hook-runs" | tr -d ' ') $(git rev-parse HEAD)" "not-pushed 0 $reviewed"
echo yes >"$G/review-42"
echo yes >"$G/qa-42"
# The developer merges main into its branch, resolves, and pushes its branch with a plain push: a new head, which
# needs its code review and its QA.
git merge -q origin/main >/dev/null 2>&1
printf 'theirs\nwork\n' >work.txt
git add work.txt
git -c user.email=t@t -c user.name=t commit -q --no-edit
resolved=$(git rev-parse HEAD)
git push -q origin 42-feature; code=$?
ok "the merge, pushed with a plain push: the branch goes forward, never rewritten" "$code $(git ls-remote origin refs/heads/42-feature | cut -f1) $(git rev-list --parents -n1 HEAD | wc -w | tr -d ' ')" "0 $resolved 3"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "the merged head, with no code review of its own: refused" "$code $(printf '%s' "$out" | grep -c 'the code review has not passed the current head') $(on_main)" "1 1 not-pushed"
reviewed=$resolved
review_passed
printf 'requested\t%s\t42\t%s\t42-feature\n' "$reviewed" "$DEV" >"$R/qa/42"
team qa pass 42 >/dev/null
qa_time=$(cut -f3 "$R/qa/42")
review_time=$(cut -f2 "$R/review/42")
# Meanwhile main moved again, with no conflict; and while the push runs, another clone pushes to main first.
before_race=$(landed other.txt "other")
touch "$G/race"
: >"$G/hook-deletes"
: >"$G/rest.log"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
pushed=$(main_at)
raced=$(git -C "$T/landed" rev-parse HEAD)
ok "a clean merge, then a push refused because main moved: landed on it again and pushed" "$code $(on_main) $(printf '%s' "$out" | grep -c '^main moved: 42-feature landed on it again, and pushed again$') $(printf '%s' "$out" | grep -c "^pushed ${pushed%"${pushed#???????}"} to main$")" "0 pushed 1 1"
ok "one commit, of one parent, on top of both commits that reached main" "$(git rev-list --parents -n1 "$pushed") $(git rev-parse "$raced~1")" "$pushed $raced $before_race"
ok "holding the branch's work, its merge's resolution and both commits of main" "$(git show "$pushed:work.txt" | tr '\n' ' ')| $(git show "$pushed:other.txt") $(git show "$pushed:race.txt" | tail -1)" "theirs work | other race"
ok "its message: the issue's title and number, then the branch's commits but its merge" "$(git log -1 --format=%s "$pushed") | $(git log -1 --format=%b "$pushed")" "Title 42 (#42) | work"
ok "the branch goes forward, never rewritten: its head, with the commit pushed merged into it, the same tree, nothing else changed" "$(git rev-list --parents -n1 HEAD | cut -d' ' -f2-) $(git rev-parse --abbrev-ref HEAD) $(git rev-parse 'HEAD^{tree}') $(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')" "$resolved $pushed 42-feature $(git rev-parse "$pushed^{tree}") 0"
ok "through the repository's pre-push hook, run again for the second push" "$(wc -l <"$G/hook-runs" | tr -d ' ') $(tail -1 "$G/hook-runs")" "2 $pushed"
ok "the passes go with the commit pushed, their times kept" "$(cut -f1,2 "$R/review/42") $(cut -f1,2,3 "$R/qa/42")" "$pushed	$review_time pass	$pushed	$qa_time"
ok "the issue's branch is deleted on the remote" "$(git ls-remote origin refs/heads/42-feature | wc -l | tr -d ' ') $(printf '%s' "$out" | grep -c '^deleted 42-feature on origin$')" "0 1"
ok "through GitHub's API, not a git push: the pre-push hook does not run for it" "$(cat "$G/rest.log") | $(wc -l <"$G/hook-deletes" | tr -d ' ')" "api -X DELETE repos/test/repo/git/refs/heads/42-feature | 0"
ok "the session keeps the commit pushed and when" "$(st "$DEV" pushed) $(st "$DEV" pushed_at | grep -c -E '^[0-9]{10}$')" "$pushed 1"
ok "and waits for its run" "$(st "$DEV" state) | $(st "$DEV" detail)" "working | pushed ${pushed%"${pushed#???????}"} to main, waits for its run"
ok "its stage: CI" "$(st "$DEV" stage)" "CI"
ok "with the next step, team main-ci on the commit pushed" "$(printf '%s\n' "$out" | grep -c "^next: team main-ci $pushed --wait, in the background$")" "1"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "pushed already: nothing to push, before the passes, which went with the commit pushed" "$code | $out" "1 | NOT PUSHED: nothing to push: main holds already everything 42-feature changes"
# An issue without code review or QA, whose branch was never pushed: straight to main, no branch to delete.
echo no >"$G/review-42"
echo no >"$G/qa-42"
echo small >small.txt
git add small.txt
git -c user.email=t@t -c user.name=t commit -q -m small
to_dev 42 142 "Non pushare: prima entra la 43"
: >"$G/hook-runs"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "a comment written to the developer it has not read yet: the push stops, printing it, nothing pushed" "$code | $out | $(on_main) $(wc -l <"$G/hook-runs" | tr -d ' ')" "1 | $(unread "NOT PUSHED" "team push 42" "tech lead on #42: Non pushare: prima entra la 43 (https://x/42#c142)") | not-pushed 0"
# Cut off in the repository's pre-push hook, while the worktree is on the commit it pushes.
touch "$G/hook-cuts"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
left=$(git rev-parse HEAD)
ok "a team push cut off in the pre-push hook: nothing pushed, the worktree left detached on the commit it pushed" "$code $(on_main) $(git rev-parse --abbrev-ref HEAD) | $(git log -1 --format=%s HEAD) | $(git rev-parse HEAD~1)" "137 not-pushed HEAD | Title 42 (#42) | $(main_at)"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
ok "the next team push puts the worktree back on its branch first, and says so" "$(git rev-parse --abbrev-ref HEAD) $(printf '%s\n' "$out" | grep -c -x -F "the worktree was on ${left%"${left#???????}"}, the commit of a team push cut off: back on 42-feature")" "42-feature 1"
ok "an issue with neither review nor qa, its branch not on the remote: pushed, no branch to delete" "$code $(on_main) $(printf '%s' "$out" | grep -c -e deleted -e 'could not be deleted')" "0 pushed 0"
ok "after its push, the worktree back on its branch, nothing changed" "$(git rev-parse --abbrev-ref HEAD) $(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')" "42-feature 0"
# A follow-up commit on a file the branch landed, a plain append (a fix after a red run): the branch took the commit
# pushed in, so its merge base with main is that commit, and the follow-up meets no copy of what it landed.
first=$(main_at)
ok "once landed, the branch took the commit pushed in: its head merged with it, the same tree" "$(git rev-list --parents -n1 HEAD | cut -d' ' -f3) $(git rev-parse 'HEAD^{tree}')" "$first $(git rev-parse "$first^{tree}")"
echo "small fix" >>small.txt
git -c user.email=t@t -c user.name=t commit -q -am "small fix"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
pushed=$(main_at)
ok "a follow-up commit on a file the branch landed: the second team push lands it with no conflict" "$code $(on_main) $(printf '%s' "$out" | grep -c 'conflicts with main')" "0 pushed 0"
ok "main holds both, the follow-up on top of the first landing" "$(git show "$pushed:small.txt" | paste -sd' ' -) | $(git rev-parse "$pushed~1")" "small small fix | $first"
ok "the second landing's message lists the follow-up only, never again the commits the first one landed" "$(git log -1 --format=%B "$pushed")" "Title 42 (#42)

small fix"
# The branch's merge with the commit pushed fails, refused by a hook of the repository: undone and said, the
# landing standing.
printf '#!/bin/sh\necho "pre-merge-commit: refused" >&2\nexit 1\n' >"$ROOT/.git/hooks/pre-merge-commit"
chmod +x "$ROOT/.git/hooks/pre-merge-commit"
echo "small again" >>small.txt
git -c user.email=t@t -c user.name=t commit -q -am "small again"
before=$(git rev-parse HEAD)
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
rm -f "$ROOT/.git/hooks/pre-merge-commit"
pushed=$(main_at)
ok "a merge of the branch with the commit pushed that fails: the landing stands" "$code $(on_main) $(git show "$pushed:small.txt" | tail -1)" "0 pushed small again"
ok "said, with git's words and the command that makes it" "$(printf '%s' "$out" | grep -c '^pre-merge-commit: refused$') $(printf '%s\n' "$out" | grep -c -x -F "pushed ${pushed%"${pushed#???????}"} to main, but 42-feature has not taken it in: git says why above; merge it with git merge --no-edit $pushed, so a follow-up commit lands with no conflict")" "1 1"
ok "undone: the branch at its head, no merge under way, nothing changed" "$(git rev-parse HEAD) $(git rev-parse --abbrev-ref HEAD) $([ -f "$(git rev-parse --git-dir)/MERGE_HEAD" ] && echo merging || echo clean) $(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')" "$before 42-feature clean 0"
git merge -q --no-edit "$pushed"
ok "merged with that command, the branch takes it in" "$(git rev-list --parents -n1 HEAD | cut -d' ' -f2-)" "$before $pushed"
# Its branch on the remote, whose deletion GitHub refuses: the work is on main all the same, and one line says so.
echo more >more.txt
git add more.txt
git -c user.email=t@t -c user.name=t commit -q -m "small more"
git push -q origin 42-feature
echo "gh: Resource not accessible by integration (HTTP 403)" >"$G/fail-next"
: >"$G/hook-deletes"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
pushed=$(main_at)
ok "a deletion GitHub refuses: pushed all the same, the branch left on the remote" "$code $(on_main) $(git ls-remote origin refs/heads/42-feature | wc -l | tr -d ' ')" "0 pushed 1"
ok "one line says the work is on main at the commit pushed, why, and how to delete the branch" "$(printf '%s\n' "$out" | grep -v -e '^pushed ' -e '^next: ')" "the work is on main at ${pushed%"${pushed#???????}"}, but 42-feature could not be deleted on origin (gh: Resource not accessible by integration (HTTP 403)): delete it with gh api -X DELETE repos/test/repo/git/refs/heads/42-feature"
ok "with no failed to push from git, and no git push for the deletion" "$(printf '%s' "$out" | grep -c 'failed to push') $(wc -l <"$G/hook-deletes" | tr -d ' ')" "0 0"
rm -f "$G/fail-next"
git -C "$T/test/repo.git" update-ref -d refs/heads/42-feature
# main moved, and the merge of main into the branch needs a fix of its own, made in the merge commit: what lands
# is the head that was checked, the fix included.
echo mine >mine.txt
git add mine.txt
git -c user.email=t@t -c user.name=t commit -q -m mine
landed theirs.txt "theirs" >/dev/null
git fetch -q origin main
git merge -q --no-commit origin/main >/dev/null 2>&1
echo "the fix the merge needs" >fix.txt
git add fix.txt
git -c user.email=t@t -c user.name=t commit -q -m "merge main, with its fix"
git push -q origin 42-feature
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
pushed=$(main_at)
ok "a merge commit with a fix of its own: landed with the fix" "$code $(on_main) | $(git show "$pushed:fix.txt") | $(git show "$pushed:mine.txt") $(git show "$pushed:theirs.txt")" "0 pushed | the fix the merge needs | mine theirs"
ok "the tree pushed is the head's, which holds main already" "$(git rev-parse "$pushed^{tree}")" "$(git rev-parse 'HEAD^{tree}')"
# Two commits, each with a subject and a body: the commit landed keeps both whole messages, oldest first, a blank
# line between them, as git merge --squash prepares its message.
echo one >bodies-one.txt
git add bodies-one.txt
git -c user.email=t@t -c user.name=t commit -q -m "bodies one" -m "Why one: the first reason." -m "And its second paragraph."
echo two >bodies-two.txt
git add bodies-two.txt
git -c user.email=t@t -c user.name=t commit -q -m "bodies two" -m "Why two: the second reason."
before=$(main_at)
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 2>&1); code=$?
pushed=$(main_at)
msg=$(git log -1 --format=%B "$pushed")
ok "two commits with bodies: one commit, the issue's title and number, a blank line, then both whole messages, oldest first, a blank line before each" "$code $(on_main) $(git rev-parse "$pushed~1") | $(printf '%s\n' "$msg" | sed -n 1p) [$(printf '%s\n' "$msg" | sed -n 2p)] [$(printf '%s\n' "$msg" | tail -n 10 | head -n 1)] | $(printf '%s\n' "$msg" | tail -n 9)" "0 pushed $before | Title 42 (#42) [] [] | bodies one

Why one: the first reason.

And its second paragraph.

bodies two

Why two: the second reason."

echo "== team push --tag: the commit landed is tagged, the tag pushed once main took the commit"
# tag_on <name>: the commit the tag <name> names on origin, then here; none where there is no such tag.
tag_on() { echo "$(git ls-remote origin "refs/tags/$1^{}" | cut -f1 | grep . || echo none) $(git rev-parse -q --verify "refs/tags/$1^{commit}" || echo none)"; }
# Rules of the remote, the update hook of its repository: while remote-refuses is there it refuses main, while
# remote-refuses-tags is there every tag; and always a tag whose commit is not main's there yet, as a tag pushed
# with main, or before it, would be.
cat >"$T/test/repo.git/hooks/update" <<'EOF'
#!/bin/sh
[ "$1" = refs/heads/main ] && [ -f "$G/remote-refuses" ] && { echo "remote: main is closed" >&2; exit 1; }
case "$1" in refs/tags/*)
	[ ! -f "$G/remote-refuses-tags" ] || { echo "remote: tags are closed" >&2; exit 1; }
	[ "$(git rev-parse "$3^{commit}")" = "$(git rev-parse refs/heads/main)" ] || { echo "remote: main does not have the commit of $1" >&2; exit 1; }
esac
exit 0
EOF
chmod +x "$T/test/repo.git/hooks/update"
echo one >tagged.txt
git add tagged.txt
git -c user.email=t@t -c user.name=t commit -q -m tagged
: >"$G/hook-runs"
# The account's git signs every commit and every tag, with an SSH key: git tag would want a message, from an
# editor.
ssh-keygen -q -t ed25519 -N '' -C t -f "$T/tag-key"
git config commit.gpgSign true
git config tag.gpgSign true
git config gpg.format ssh
git config user.signingKey "$T/tag-key.pub"
out=$(CLAUDE_CODE_SESSION_ID=$DEV GIT_EDITOR=false team push 42 --tag v1.0.0 2>&1); code=$?
git config --unset commit.gpgSign
git config --unset tag.gpgSign
git config --unset gpg.format
git config --unset user.signingKey
pushed=$(main_at)
ok "main had not moved: main pushed, then the tag, on the commit pushed" "$code $(on_main) $(tag_on v1.0.0)" "0 pushed $pushed $pushed"
ok "through the repository's pre-push hook, once for main, saying the tag" "$(wc -l <"$G/hook-runs" | tr -d ' ') $(printf '%s' "$out" | grep -c "^tagged ${pushed%"${pushed#???????}"} v1.0.0 on origin$")" "1 1"
ok "an annotated tag, its message its name, signed as the account's git signs tags, with no editor" "$(git cat-file -t v1.0.0) $(git tag -l --format='%(contents:subject)' v1.0.0) $(git cat-file -p v1.0.0 | grep -c '^-----BEGIN SSH SIGNATURE-----$') $(git ls-remote origin refs/tags/v1.0.0 | cut -f1)" "tag v1.0.0 1 $(git rev-parse v1.0.0)"
ok "the commit signed as the account's git signs commits" "$(git cat-file -p "$pushed" | grep -c 'BEGIN SSH SIGNATURE')" "1"
# The tag exists already: never moved.
echo two >two.txt
git add two.txt
git -c user.email=t@t -c user.name=t commit -q -m tagged
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 --tag v1.0.0 2>&1); code=$?
ok "a tag that exists already: refused before anything is pushed, the tag where it was" "$code $(printf '%s\n' "$out" | grep -c -x -F 'NOT PUSHED: the tag v1.0.0 exists already') $(on_main) $(tag_on v1.0.0)" "1 1 not-pushed $pushed $pushed"
# The remote refuses main: no tag is made.
touch "$G/remote-refuses"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 --tag v1.0.1 2>&1); code=$?
ok "a push the remote refuses: stopped, with git's words" "$code $(past_checks "$out") $(printf '%s' "$out" | grep -c 'remote: main is closed')" "1 1 1"
ok "no tag, on the remote or here" "$(on_main) $(tag_on v1.0.1)" "not-pushed none none"
rm -f "$G/remote-refuses"
touch "$G/hook-refuses"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 --tag v1.0.1 2>&1); code=$?
ok "a push the pre-push hook refuses: no tag, on the remote or here" "$code $(past_checks "$out") $(on_main) $(tag_on v1.0.1)" "1 1 not-pushed none none"
rm -f "$G/hook-refuses"
# main takes the commit, the remote refuses the tag: the push stands, and it says how to push the tag.
touch "$G/remote-refuses-tags"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 --tag v1.0.1 2>&1); code=$?
pushed=$(main_at)
ok "main took the commit, the tag's push refused: it says so with the command that pushes it, and exits 1" "$code $(on_main) $(printf '%s\n' "$out" | grep -c -x -F "pushed ${pushed%"${pushed#???????}"} to main, but its tag v1.0.1 is not pushed: git says why above; push it with git push origin refs/tags/v1.0.1") $(printf '%s' "$out" | grep -c 'remote: tags are closed')" "1 pushed 1 1"
ok "the tag here, on the commit pushed, not on the remote; the next step all the same" "$(tag_on v1.0.1) $(printf '%s\n' "$out" | grep -c "^next: team main-ci $pushed --wait, in the background$")" "none $pushed 1"
rm -f "$G/remote-refuses-tags"
git push -q origin refs/tags/v1.0.1
ok "pushed with that command, the tag lands on it" "$(tag_on v1.0.1)" "$pushed $pushed"
# --message: the subject the repository's instructions ask for, and the subject only: the whole messages of the
# branch's commits follow it.
echo three >three.txt
git add three.txt
git -c user.email=t@t -c user.name=t commit -q -m "tagged three" -m "Why three: a reason of its own."
echo three more >three-more.txt
git add three-more.txt
git -c user.email=t@t -c user.name=t commit -q -m "tagged three more" -m "Why three more: another reason."
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 --message "Tagged three, in the repository's format" 2>&1); code=$?
pushed=$(main_at)
msg=$(git log -1 --format=%B "$pushed")
ok "--message: the subject given, in place of the issue's title and number" "$code $(on_main) | $(git log -1 --format=%s "$pushed")" "0 pushed | Tagged three, in the repository's format"
ok "--message replaces the subject only: a blank line, then both commits' whole messages, oldest first, a blank line before each" "[$(printf '%s\n' "$msg" | sed -n 2p)] [$(printf '%s\n' "$msg" | tail -n 8 | head -n 1)] | $(printf '%s\n' "$msg" | tail -n 7)" "[] [] | tagged three

Why three: a reason of its own.

tagged three more

Why three more: another reason."
ok "team push --help says it" "$(team push --help | sed -n 1p)" "Lands an issue's branch on the default branch as one commit, keeping its commits' messages; --message replaces the subject only"
# main moved since the last push, and moves again while the push runs: the tag goes on the commit that lands.
moved=$(landed other.txt "moved")
echo four >four.txt
git add four.txt
git -c user.email=t@t -c user.name=t commit -q -m "tagged four"
touch "$G/race"
: >"$G/hook-runs"
out=$(CLAUDE_CODE_SESSION_ID=$DEV team push 42 --tag v1.0.2 2>&1); code=$?
pushed=$(main_at)
raced=$(git -C "$T/landed" rev-parse HEAD)
ok "main moved twice: landed twice, then the tag pushed" "$code $(on_main) $(printf '%s' "$out" | grep -c '^main moved: 42-feature landed on it again, and pushed again$') $(printf '%s' "$out" | grep -c "^tagged ${pushed%"${pushed#???????}"} v1.0.2 on origin$")" "0 pushed 1 1"
ok "the tag on the commit pushed, on top of both commits that reached main" "$(tag_on v1.0.2) $(git rev-parse "$pushed~1") $(git rev-parse "$pushed~2")" "$pushed $pushed $raced $moved"
ok "two pushes of main through the pre-push hook, the second of the commit tagged" "$(wc -l <"$G/hook-runs" | tr -d ' ') $(tail -1 "$G/hook-runs")" "2 $pushed"
rm -f "$T/test/repo.git/hooks/update"

echo "== team merge: the pull request of an issue with the label pr"
# Issue 91 carries the label pr: its developer's branch and worktree, its pull request 92.
git -C "$ROOT" worktree add -q -b 91-flow "$WT/91-flow" origin/main
cd "$WT/91-flow" || exit 1
FLW=22222222-0000-0000-0000-000000000091
team role "$FLW" dev 91 91-flow >/dev/null
date +%s >"$S/$FLW/alive"
# flow_work <text>: a commit of the developer's, its branch pushed and its pull request open on it.
flow_work() {
	echo "$1" >>flow.txt
	git add flow.txt
	git commit -q -m "flow $1"
	git push -q --force origin 91-flow
	rm -f "$G/closed-92" "$G/merged-92" "$G/way-92"
	head91=$(git rev-parse HEAD)
}
merge92() { CLAUDE_CODE_SESSION_ID=$FLW team merge 92 "$@" 2>&1; }
way() { cat "$G/way-92" 2>/dev/null || echo not-merged; }
branch91() { git ls-remote origin refs/heads/91-flow | wc -l | tr -d ' '; }
flow_work one
rm -f "$G/pr-91"
out=$(merge92); code=$?
ok "an issue without the label pr: refused, it is pushed" "$code | $out | $(way)" "1 | NOT MERGED: issue #91 does not carry the label pr: push it to main with team push 91 | not-merged"
echo pr >"$G/pr-91"
touch "$G/labels-broken"
out=$(merge92); code=$?
ok "labels that cannot be read: refused" "$code | $out | $(way)" "1 | NOT MERGED: could not read the labels of #91: try again | not-merged"
rm -f "$G/labels-broken"
echo yes >"$G/review-91"
out=$(merge92); code=$?
ok "a review issue with no code review: refused" "$code | $out | $(way)" "1 | NOT MERGED: issue #91 carries the label review and the code review has not passed the current head: push it, then team review request 91 | not-merged"
printf '%s\t%s\tok\n' "$head91" 2026-01-01T10:00:00Z >"$R/review/91"
echo yes >"$G/qa-91"
out=$(merge92); code=$?
ok "a qa issue with no QA: refused" "$code | $out | $(way)" "1 | NOT MERGED: issue #91 carries the label qa and the QA has not passed this head: team qa request 91 | not-merged"
printf 'pass\t%s\t2026-01-01T11:00:00Z\n' "$head91" >"$R/qa/91"
echo "2026-01-01T10:30:00Z tester" >"$G/decided-91"
out=$(merge92); code=$?
ok "decisions newer than the code review: refused" "$code | $out | $(way)" "1 | NOT MERGED: the decisions changed after the code review: team review request 91 | not-merged"
printf '%s\t%s\tok\n' "$head91" 2026-01-01T12:00:00Z >"$R/review/91"
echo "2026-01-01T11:30:00Z tester" >"$G/decided-91"
out=$(merge92); code=$?
ok "and newer than the QA: refused the same way" "$code | $out | $(way)" "1 | NOT MERGED: the decisions changed after the QA: team qa request 91 | not-merged"
echo "2026-01-01T09:00:00Z tester" >"$G/decided-91"
touch "$G/comments-broken"
out=$(merge92); code=$?
ok "decisions that cannot be read: refused" "$code | $out | $(way)" "1 | NOT MERGED: could not read the comments of #91: try again | not-merged"
rm -f "$G/comments-broken"
touch "$G/conflicting-92"
out=$(merge92); code=$?
ok "a conflict: refused, saying to merge main into the branch and push it plainly, never rewritten" "$code $(printf '%s\n' "$out" | grep -c -x -F "NOT MERGED: #92 conflicts with main: merge origin/main into your branch (git fetch origin main, then git merge origin/main), resolve the conflicts, test, push it (git push origin 91-flow), never a rebase with a forced push, and start over: the new head needs its code review and its QA again, where the issue carries them") $(way)" "1 1 not-merged"
ok "refused before it waits for the checks: the stage as it was" "$(st "$FLW" stage)" "in progress"
rm -f "$G/conflicting-92"
echo '[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"IN_PROGRESS","bucket":"pending"},{"name":"lint","state":"FAILURE","bucket":"fail"}]' >"$G/checks-92"
out=$(merge92); code=$?
ok "a check failed while another is pending: refused at once, naming the one that failed" "$code | $out | $(way)" "1 | NOT MERGED: checks not green: lint: FAILURE | not-merged"
ok "it was waiting for the checks to merge: the stage says pushing" "$(st "$FLW" stage)" "pushing"
echo '[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"deploy","state":"CANCELLED","bucket":"cancel"}]' >"$G/checks-92"
out=$(merge92); code=$?
ok "a check cancelled: refused, naming it" "$code | $out | $(way)" "1 | NOT MERGED: checks not green: deploy: CANCELLED | not-merged"
echo '[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"IN_PROGRESS","bucket":"pending"},{"name":"e2e","state":"QUEUED","bucket":"pending"}]' >"$G/checks-92"
out=$(MERGE_CHECKS_PENDING=0 merge92); code=$?
ok "checks still pending past the limit of their wait: refused, naming them" "$code | $out | $(way)" "1 | NOT MERGED: checks still pending after 0 minutes: test: IN_PROGRESS, e2e: QUEUED | not-merged"
out=$(MERGE_CHECKS_PENDING=soon merge92); code=$?
ok "a limit that is not a number of minutes: refused" "$code | $out | $(way)" "2 | MERGE_CHECKS_PENDING: soon: not a number of minutes | not-merged"
rm -f "$G/checks-92"
touch "$G/checks-broken"
out=$(merge92); code=$?
ok "checks that cannot be read: refused" "$code | $out | $(way)" "1 | NOT MERGED: could not read the checks of #92: HTTP 502: Bad Gateway | not-merged"
rm -f "$G/checks-broken"
out=$(merge92 --fast); code=$?
ok "an unknown option: the usage" "$code | $out | $(way)" "2 | usage: team merge <pr> [--merge|--rebase|--squash] [--tag <name>] | not-merged"
to_dev 91 143 "Non mergiare ancora"
out=$(merge92); code=$?
ok "a comment written to the developer it has not read yet: the merge stops, printing it, nothing merged" "$code | $out | $(way)" "1 | $(unread "NOT MERGED" "team merge 92" "tech lead on #91: Non mergiare ancora (https://x/91#c143)") | not-merged"
: >"$G/hook-deletes"
: >"$G/rest.log"
out=$(merge92); code=$?
merged91=$(cat "$G/merged-92")
ok "its code review, its QA and its checks passed: merged with a merge commit" "$code $(way) $(printf '%s\n' "$out" | grep -c '^merged #92 to main (merge)$') $(git -C "$T/landed" rev-parse "$merged91^2")" "0 merge 1 $head91"
ok "its branch deleted on the remote" "$(branch91) $(printf '%s\n' "$out" | grep -c '^deleted 91-flow on origin$')" "0 1"
ok "through GitHub's API, not a git push: the pre-push hook does not run for it" "$(cat "$G/rest.log") | $(wc -l <"$G/hook-deletes" | tr -d ' ')" "api -X DELETE repos/test/repo/git/refs/heads/91-flow | 0"
ok "the session keeps the pull request merged, and waits for its run" "$(st "$FLW" merged) | $(st "$FLW" state) | $(st "$FLW" detail)" "92 | working | merged #92 to main, waits for its run"
ok "its stage: CI" "$(st "$FLW" stage)" "CI"
ok "with the next step, team main-ci on the pull request" "$(printf '%s\n' "$out" | grep -c '^next: team main-ci 92 --wait, in the background$')" "1"
out=$(merge92); code=$?
ok "merged already: refused" "$code | $out" "1 | NOT MERGED: #92 is not open"
# A fix, through a new pull request: issue 91 carries neither review nor qa from here on.
rm -f "$G/review-91" "$G/qa-91" "$G/decided-91"
git fetch -q origin main && git merge -q --ff-only origin/main
flow_work two
# GitHub refuses the deletion of its branch: merged all the same, and one line says so.
echo "gh: Resource not accessible by integration (HTTP 403)" >"$G/fail-next"
out=$(merge92 --squash); code=$?
ok "neither review nor qa: merged with no pass, the method the repository asks for" "$code $(way)" "0 squash"
squashed=$(cat "$G/merged-92")
ok "a deletion GitHub refuses: the branch left, one line says the work is on main at the merge commit, why, and how to delete it" "$(branch91) | $(printf '%s\n' "$out" | grep -v -e '^merged ' -e '^next: ' -e '^no check')" "1 | the work is on main at ${squashed%"${squashed#???????}"}, but 91-flow could not be deleted on origin (gh: Resource not accessible by integration (HTTP 403)): delete it with gh api -X DELETE repos/test/repo/git/refs/heads/91-flow"
rm -f "$G/fail-next"
git fetch -q origin main && git reset -q --hard origin/main
flow_work three
# No check reported yet: it waits for them, and decides on them once they start; pending ones, it waits for them
# to end. Its looks, every 10 seconds for up to 5 minutes, then up to 60, are a Go unit test's
# (internal/cli/wait_test.go); here 0.2 seconds apart (MERGE_CHECKS_LOOK).
touch "$G/checks-none"
MERGE_CHECKS_LOOK=0.2 CLAUDE_CODE_SESSION_ID=$FLW team merge 92 >"$T/merge.out" 2>&1 &
mpid=$!
sleep 0.5
ok "no checks reported yet: it waits for them to start, not merged" "$(kill -0 "$mpid" 2>/dev/null && echo waiting) $(way) | $(cat "$T/merge.out")" "waiting not-merged | no checks reported on #92 yet: waiting for them to start, up to 5 minutes"
sleep 0.5
ok "still none at its next looks: it waits on, and says it once" "$(kill -0 "$mpid" 2>/dev/null && echo waiting) $(way) $(grep -c 'waiting for them to start' "$T/merge.out")" "waiting not-merged 1"
echo '[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"QUEUED","bucket":"pending"}]' >"$G/checks-92"
rm -f "$G/checks-none"
sleep 0.5
ok "they start, one pending: it waits for it to end, not merged" "$(kill -0 "$mpid" 2>/dev/null && echo waiting) $(way) | $(tail -1 "$T/merge.out")" "waiting not-merged | checks of #92 still pending: waiting for them to end, up to 60 minutes"
echo '[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"IN_PROGRESS","bucket":"pending"}]' >"$G/checks-92"
sleep 0.5
ok "still pending at its next looks: it waits on, and says it once" "$(kill -0 "$mpid" 2>/dev/null && echo waiting) $(way) $(grep -c 'waiting for them to end' "$T/merge.out")" "waiting not-merged 1"
echo '[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"SUCCESS","bucket":"pass"},{"name":"docs","state":"SKIPPED","bucket":"skipping"}]' >"$G/checks-92"
wait "$mpid"; code=$?
ok "they end, passed or skipped: merged" "$code $(way) $(grep -c '^merged #92 to main (merge)$' "$T/merge.out")" "0 merge 1"
rm -f "$G/checks-92"
git fetch -q origin main && git reset -q --hard origin/main
flow_work three-a
echo '[{"name":"build","state":"IN_PROGRESS","bucket":"pending"},{"name":"lint","state":"QUEUED","bucket":"pending"}]' >"$G/checks-92"
MERGE_CHECKS_LOOK=0.2 CLAUDE_CODE_SESSION_ID=$FLW team merge 92 >"$T/merge.out" 2>&1 &
mpid=$!
sleep 0.5
echo '[{"name":"build","state":"IN_PROGRESS","bucket":"pending"},{"name":"lint","state":"FAILURE","bucket":"fail"}]' >"$G/checks-92"
wait "$mpid"; code=$?
ok "one fails while it waits for the pending ones: refused, naming it" "$code $(way) | $(tail -1 "$T/merge.out")" "1 not-merged | NOT MERGED: checks not green: lint: FAILURE"
rm -f "$G/checks-92"
touch "$G/checks-none"
MERGE_CHECKS_LOOK=0.2 CLAUDE_CODE_SESSION_ID=$FLW team merge 92 >"$T/merge.out" 2>&1 &
mpid=$!
sleep 0.5
rm -f "$G/checks-none"
wait "$mpid"; code=$?
ok "they start and pass: merged" "$code $(way) $(grep -c '^merged #92 to main (merge)$' "$T/merge.out")" "0 merge 1"
git fetch -q origin main && git reset -q --hard origin/main
flow_work three-b
echo "rebase" >"$G/merge-methods"
touch "$G/checks-none"
out=$(MERGE_CHECKS_WAIT=0 merge92); code=$?
ok "no method asked for: the only one the repository allows; no check started in its wait: it has none" "$code $(way) $(printf '%s\n' "$out" | grep -c '^no check started on #92 in 0 minutes: it has none$')" "0 rebase 1"
rm -f "$G/merge-methods" "$G/checks-none"
# No check reported: whether any can come, asked at that first look. With no workflow file at its head and no check
# main requires, none can: merged with no wait for checks to start. A workflow file, a check a ruleset or the branch
# protection of main requires, or any of those that cannot be read: it waits for them as before.
git fetch -q origin main && git reset -q --hard origin/main
flow_work three-c
touch "$G/checks-none"
# waits92: "waits" when team merge 92, looking 0.2 seconds apart, waits for checks to start (it is stopped then,
# nothing merged); else what it said.
waits92() {
	MERGE_CHECKS_LOOK=0.2 CLAUDE_CODE_SESSION_ID=$FLW team merge 92 >"$T/merge.out" 2>&1 &
	mpid=$!
	n=0
	while kill -0 "$mpid" 2>/dev/null && ! grep -q 'waiting for them to start' "$T/merge.out" && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
	if kill -0 "$mpid" 2>/dev/null && [ "$(cat "$T/merge.out")" = "no checks reported on #92 yet: waiting for them to start, up to 5 minutes" ]; then
		echo waits
	else
		cat "$T/merge.out"
	fi
	kill "$mpid" 2>/dev/null
	wait "$mpid" 2>/dev/null
}
ok "a workflow file at its head: it waits for checks to start" "$(waits92) $(way)" "waits not-merged"
touch "$G/no-workflow-92" "$G/required-rule"
ok "no workflow, a check a ruleset of main requires: it waits" "$(waits92) $(way)" "waits not-merged"
rm -f "$G/required-rule"
touch "$G/required-protection"
ok "no workflow, a check the branch protection of main requires: it waits" "$(waits92) $(way)" "waits not-merged"
rm -f "$G/required-protection"
for broken in workflows-broken rules-broken branch-broken; do
	touch "$G/$broken"
	ok "no workflow and no required check, but $broken: not known, it waits" "$(waits92) $(way)" "waits not-merged"
	rm -f "$G/$broken"
done
out=$(MERGE_CHECKS_WAIT=1 MERGE_CHECKS_LOOK=0.2 merge92); code=$?
ok "no workflow at its head and no check main requires: merged with no wait for checks to start, said" "$code $(way) | $(printf '%s\n' "$out" | grep -v -e '^deleted ' -e '^next: ')" "0 merge | no workflow and no required check on #92: no checks to wait for
merged #92 to main (merge)"
# A private repository of a plan with no rulesets: GitHub's rules API answers 403 asking for an upgrade, and no
# ruleset applies there.
git fetch -q origin main && git reset -q --hard origin/main
flow_work three-d
touch "$G/rules-upgrade"
out=$(MERGE_CHECKS_WAIT=1 MERGE_CHECKS_LOOK=0.2 merge92); code=$?
ok "no workflow, and a rules API that asks for an upgrade (403): no ruleset, merged with no wait for checks to start" "$code $(way) | $(printf '%s\n' "$out" | grep -v -e '^deleted ' -e '^next: ')" "0 merge | no workflow and no required check on #92: no checks to wait for
merged #92 to main (merge)"
rm -f "$G/checks-none" "$G/no-workflow-92" "$G/rules-upgrade"
git fetch -q origin main && git reset -q --hard origin/main
flow_work four
echo '[]' >"$G/closes-92"
out=$(merge92); code=$?
ok "a pull request that closes no issue: the session's issue" "$code $(way)" "0 merge"
git fetch -q origin main && git reset -q --hard origin/main
flow_work five
out=$(team merge 92 2>&1); code=$?
ok "and outside a session: refused" "$code | $out | $(way)" "1 | NOT MERGED: #92 closes no issue and this session has none: write Closes #<issue> in its description | not-merged"
# Issue 90 has no label pr: closed alone, it is the one checked; closed with the session's own, it is not.
echo '[{"number":90}]' >"$G/closes-92"
out=$(merge92); code=$?
ok "a pull request that closes only another issue, without the label pr: refused" "$code | $out | $(way)" "1 | NOT MERGED: issue #90 does not carry the label pr: push it to main with team push 90 | not-merged"
echo '[{"number":90},{"number":91}]' >"$G/closes-92"
date +%s >"$S/$FLW/alive"
out=$(echo "Puoi mergiare" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 92 dev --fyi)
last=$(ls -t "$G/comments" | head -1)
ok "one that closes that issue first, with the one its branch is named after: the tech lead's comment to dev reaches that one's developer" "$(head -1 "$G/comments/$last") | $(printf '%s\n' "$out" | grep -c 'NOT READ') | $(tail -1 "$S/$TL1/commented" | cut -f2,3)" "**tech lead → dev #91** · fyi | 0 | 91${tab}dev #91"
rm -f "$G/comments/$last"
out=$(merge92); code=$?
ok "and its developer's merge checks its own issue: merged" "$code $(way)" "0 merge"
git fetch -q origin main && git reset -q --hard origin/main
flow_work five-a
rm -f "$G/closes-92"
# A pull request from a fork whose branch has the name of ours: merged, and our branch left where it is.
touch "$G/fork-92"
out=$(merge92); code=$?
ok "a pull request from a fork: merged, the branch of ours with its name not deleted" "$code $(way) $(branch91) $(printf '%s\n' "$out" | grep -c '^deleted ')" "0 merge 1 0"
rm -f "$G/fork-92"
git fetch -q origin main && git reset -q --hard origin/main
flow_work five-b

echo "== team merge: gh pr merge fails"
touch "$G/merge-fails"
out=$(merge92); code=$?
ok "nothing merged: it fails with gh's error, the branch where it was" "$code | $out | $(branch91)" "1 | HTTP 502: Bad Gateway | 1"
rm -f "$G/merge-fails"
# A ruleset that asks for review threads to be resolved: GitHub refuses the merge while one is open.
touch "$G/merge-blocked"
thread() { printf '{"isResolved":%s,"comments":{"nodes":[{"url":"https://github.com/test/repo/pull/92#discussion_r%s"}]}}' "$1" "$2"; }
printf '[%s,%s,%s]\n' "$(thread false 101)" "$(thread true 102)" "$(thread false 103)" >"$G/threads-92"
out=$(merge92); code=$?
ok "refused with two review threads not resolved: it names both, the link of each one's first comment" "$code | $out | $(way) $(branch91)" "1 | NOT MERGED: 2 review threads are not resolved
https://github.com/test/repo/pull/92#discussion_r101
https://github.com/test/repo/pull/92#discussion_r103 | not-merged 1"
printf '[%s]\n' "$(thread false 104)" >"$G/threads-92"
out=$(merge92); code=$?
ok "one: named the same way" "$code | $out" "1 | NOT MERGED: 1 review thread is not resolved
https://github.com/test/repo/pull/92#discussion_r104"
printf '[%s,%s]\n' "$(thread true 101)" "$(thread true 103)" >"$G/threads-92"
out=$(merge92); code=$?
ok "refused with every review thread resolved: GitHub's words, as before" "$code | $out | $(way) $(branch91)" "1 | Pull request test/repo#92 is not mergeable: the base branch policy prohibits the merge. | not-merged 1"
printf '[%s]\n' "$(thread false 101)" >"$G/threads-92"
touch "$G/threads-broken"
out=$(merge92); code=$?
ok "review threads that cannot be read: GitHub's words" "$code | $out | $(way)" "1 | Pull request test/repo#92 is not mergeable: the base branch policy prohibits the merge. | not-merged"
rm -f "$G/merge-blocked" "$G/threads-92" "$G/threads-broken"
touch "$G/merge-queued"
out=$(merge92); code=$?
ok "gh answers and the pull request is not merged: said, the branch where it was" "$code $(printf '%s' "$out" | grep -c '^NOT MERGED: gh pr merge answered, but GitHub has not merged #92') $(branch91)" "1 1 1"
rm -f "$G/merge-queued"
touch "$G/merge-queued" "$G/merge-unread"
out=$(merge92 --tag v3.0.0); code=$?
ok "nor when its merge commit cannot be read, with the steps left" "$code $(printf '%s' "$out" | grep -c "^NOT MERGED: gh pr merge answered, but the merge commit of #92 could not be read: look at it there, and once it is merged delete its branch, tag its merge commit v3.0.0, push the tag and go on with team main-ci 92 --wait$") $(branch91)" "1 1 1"
rm -f "$G/merge-queued" "$G/merge-unread"
touch "$G/merge-unmarked"
out=$(merge92); code=$?
ok "the merge landed and GitHub has not marked it: gone on with, as after a merge" "$code $(printf '%s\n' "$out" | grep -c "^merged #92 to main (merge): gh pr merge failed, but the merge landed$") $(branch91) $(st "$FLW" merged)" "0 1 0 92"
unmarked=$(cat "$G/merged-92")
rm -f "$G/merge-unmarked"

echo "== team merge --tag: the merge commit is tagged right after the merge"
git fetch -q origin main && git reset -q --hard origin/main
flow_work six
out=$(merge92 --tag v1.0.0); code=$?
ok "a tag that exists already: refused before the merge" "$code | $out | $(way) $(branch91)" "1 | NOT MERGED: the tag v1.0.0 exists already | not-merged 1"
out=$(merge92 --squash --tag v2.0.0); code=$?
merged91=$(cat "$G/merged-92")
ok "merged, the tag on the merge commit, pushed" "$code $(way) $(tag_on v2.0.0) $(printf '%s\n' "$out" | grep -c "^tagged ${merged91%"${merged91#???????}"} v2.0.0 on origin$")" "0 squash $merged91 $merged91 1"
ok "an annotated tag, its message its name" "$(git cat-file -t v2.0.0) $(git tag -l --format='%(contents:subject)' v2.0.0)" "tag v2.0.0"
ok "and its branch deleted" "$(branch91)" "0"
git fetch -q origin main && git reset -q --hard origin/main
flow_work seven
touch "$G/hook-refuses"
out=$(merge92 --tag v2.0.1); code=$?
merged91=$(cat "$G/merged-92")
ok "a tag the pre-push hook refuses: the merge stays, and how to push the tag" "$code $(way) $(tag_on v2.0.1) $(printf '%s\n' "$out" | grep -c "^#92 is merged, but its tag v2.0.1 is not pushed: git says why above; push it with git push origin refs/tags/v2.0.1$")" "1 merge none $merged91 1"
ok "the session keeps the pull request merged all the same" "$(st "$FLW" merged)" "92"
rm -f "$G/hook-refuses"
git push -q origin --delete 91-flow 2>/dev/null

echo "== team done: after team merge"
CLAUDE_CODE_SESSION_ID=$FLW team done "merged" >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "a developer whose pull request merged tells the tech lead, expecting no answer" "$(head -1 "$G/comments/$last") | $(sed -n 3p "$G/comments/$last")" "**dev #91 → tech lead** · fyi | merged as #92"
rm -f "$G/comments/$last"
rm -rf "${S:?}/$FLW"
cd "$ROOT" || exit 1
git worktree remove --force "$WT/91-flow"
git branch -q -D 91-flow
git fetch -q origin main

echo "== team hook asks and team hook session-blocked"
payload() { jq -n --arg s "$1" --arg c "$2" --arg m "${3:-}" '{session_id:$s,cwd:$c,transcript_path:"",last_assistant_message:$m,tool_name:"Bash",tool_input:{command:"npm publish"}}'; }
payload "$DEV" "$ROOT/.claude/worktrees/42-feature" "Ho finito i test. Se mi dai l'ok lo lancio io." | team hook asks
ok "a developer asking in its chat waits on the tech lead, not the user" "$(st "$DEV" state)" "others"
ok "and the question is recorded" "$(sed -n 3p "$S/$DEV/asked")" "42"
payload "$TL1" "$ROOT" "Procedo con la B?" | team hook asks
ok "a tech lead asking the user turns yellow" "$(st "$TL1" state)" "you"
ok "with no record for the dispatcher" "$([ -f "$S/$TL1/asked" ] && echo yes || echo no)" "no"
payload "$DEV" "$ROOT/.claude/worktrees/42-feature" | team hook session-blocked ask
ok "a permission prompt stops an agent: red, with what it asks" "$(st "$DEV" state) | $(st "$DEV" detail)" "stuck | waits for a permission: npm publish"
payload "$TL1" "$ROOT" | team hook session-blocked ask
ok "and a tech lead: yellow" "$(st "$TL1" state)" "you"
payload "$TL1" "$ROOT" | team hook session-blocked go
payload "$DEV" "$ROOT/.claude/worktrees/42-feature" | team hook session-blocked go
ok "going on: working again" "$(st "$DEV" state)" "working"

echo "== team hook compacted: after a compaction, a team session is pointed back to its role file"
ok "the SessionStart hook of a compaction runs it, with the plugin's folder" "$(jq -r '.hooks.SessionStart[] | select(.matcher == "compact") | .hooks[] | "\(.type) \(.command) \(.async // false)"' "$W/hooks/hooks.json")" 'command team hook compacted "${CLAUDE_PLUGIN_ROOT}" false'
ok "a tech lead: its skill, with no placeholder to name" "$(compacted "$TL1")" "Your context was compacted: read $W/skills/tech-lead/SKILL.md again now, whole, and follow it from here on$go_on"
ok "a developer with no record of its brief's values (one launched before they were recorded): its brief alone" "$([ -f "$S/$DEV/placeholders" ] && echo recorded || echo none) | $(compacted "$DEV")" "none | Your context was compacted: read $W/briefs/dev.md and $W/briefs/common.md again now, whole, and follow them from here on$go_on"
out=$(printf '{"session_id":"%s","source":"compact"}' 99999999-0000-0000-0000-000000000377 | team hook compacted "$W" 2>&1); code=$?
ok "a session that is no team session: nothing" "$code [$out]" "0 []"
out=$(printf '{"source":"compact"}' | team hook compacted "$W" 2>&1); code=$?
ok "a payload with no session: nothing" "$code [$out]" "0 []"
out=$(printf '{"session_id":"%s","source":"compact"}' "$TL1" | team hook compacted 2>&1); code=$?
ok "without the plugin's folder: a usage error" "$code $out" "2 team hook compacted: the plugin's folder"

echo "== team note --close: the developer closes its issue with what was tried"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
: >"$G/rest.log"
out=$(printf 'Provato: e2e verde, main-ci GREEN\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 42 --close); code=$?
last=$(ls -t "$G/comments" | head -1)
ok "the note, signed, then the issue closed as completed" "$code | $(head -1 "$G/comments/$last") | $(tail -1 "$G/comments/$last") | $(grep -c '^api -X PATCH repos/test/repo/issues/42 -f state=closed -f state_reason=completed$' "$G/rest.log") | $(printf '%s\n' "$out" | tail -1)" "0 | Provato: e2e verde, main-ci GREEN | <!-- team · dev #42 --> | 1 | closed #42"
ok "the note first, the close after it" "$(grep -n -e '/issues/42/comments' -e 'X PATCH' "$G/rest.log" | cut -d: -f1 | paste -sd' ')" "1 2"
ok "and GitHub has it closed" "$(gh issue view 42 --json state --jq .state)" "CLOSED"
rm -f "$G/closed-42"
touch "$G/close-fails"
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 42 --close 2>&1); code=$?
ok "a close GitHub refuses: the note stays, and how to close it" "$code | $(printf '%s\n' "$out" | tail -1) | $(gh issue view 42 --json state --jq .state)" "1 | the note is posted, but #42 is still open: close it with gh issue close 42 --reason completed | OPEN"
rm -f "$G/close-fails"
: >"$G/rest.log"
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$TL1 team note 7 --repo someone/else --close 2>&1); code=$?
ok "never on another repository" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ')" "2 | --close closes an issue of this repository: not with --repo | 0"

echo "== team note --reply-to: an answer inside a review thread of a pull request"
: >"$G/rest.log"
before=$(cat "$S/$DEV/commented")
out=$(printf 'Corretto: il caso nil ora è gestito\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 92 --reply-to 5501); code=$?
ok "posted through the REST API, as a reply to that review comment" "$code | $(sed 's/body=@.*/body=@/' "$G/rest.log")" "0 | api repos/test/repo/pulls/92/comments/5501/replies --jq .html_url -F body=@"
ok "as written, and its last line signs it" "$(head -1 "$G/replies/92.5501") | $(tail -1 "$G/replies/92.5501")" "Corretto: il caso nil ora è gestito | <!-- team · dev #42 -->"
ok "it prints the reply's link" "$(printf '%s\n' "$out" | grep -c '^https://github.com/test/repo/pull/92#discussion_r[0-9]*$')" "1"
ok "it records nothing on the session: no commented line" "$(cat "$S/$DEV/commented")" "$before"
: >"$G/rest.log"
printf 'Risolto dal nostro lato\n' | CLAUDE_CODE_SESSION_ID=$TL1 team note 12 --repo someone/else --reply-to 77 >/dev/null; code=$?
ok "with --repo, in a review thread of that repository's pull request, signed with this repository" "$code | $(sed 's/body=@.*/body=@/' "$G/rest.log") | $(grep '^12.77 ' "$G/reply-repos" | cut -d' ' -f2) | $(tail -1 "$G/replies/12.77")" "0 | api repos/someone/else/pulls/12/comments/77/replies --jq .html_url -F body=@ | someone/else | <!-- team · tech lead of test/repo -->"
: >"$G/rest.log"
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 12 --repo someone/else --reply-to 77 2>&1); code=$?
ok "with --repo, from a tech lead only" "$code | $(wc -l <"$G/rest.log" | tr -d ' ')" "2 | 0"
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 92 --reply-to 5501 --close 2>&1); code=$?
ok "never with --close: nothing posted" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ')" "2 | --reply-to answers in a review thread: not with --close | 0"
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 92 --reply-to r5501 2>&1); code=$?
ok "the id of a review comment, digits only: nothing posted" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ')" "2 | --reply-to takes the id of a review comment, not 'r5501' | 0"

echo "== team note and team comment --attach: an image or a video in a signed comment, through gh"
cd "$ROOT/.claude/worktrees/42-feature" || exit 1
printf 'png' >a.png
printf 'mp4' >b.mp4
: >"$G/rest.log"
out=$(printf 'Prima del fix\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 42 --attach './a.png#before'); code=$?
last=$(ls -t "$G/comments" | head -1)
ok "team note --attach passes the file and its text to gh issue comment, the note on its input" "$code | $(tail -1 "$G/attach.log")" "0 | issue comment 42 -R test/repo --body-file - --attach ./a.png#before"
ok "as written, signed, the image after the signature as gh puts it" "$(head -1 "$G/comments/$last") | $(tail -2 "$G/comments/$last" | head -1) | $(tail -1 "$G/comments/$last")" "Prima del fix | <!-- team · dev #42 --> | ![before](https://github.com/user-attachments/assets/${last#*.}-a.png)"
ok "it prints the comment's link, nothing through the REST API" "$out | $(wc -l <"$G/rest.log" | tr -d ' ')" "https://github.com/test/repo/issues/42#issuecomment-${last#*.} | 0"
ok "it is recorded on its thread, to nobody" "$(tail -1 "$S/$DEV/commented" | cut -f2,3)" "42${tab}"
out=$(printf 'Dopo il fix\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 42 --attach ./a.png --attach b.mp4 --close); code=$?
ok "repeatable, the alt text optional; with --close, the note then the close" "$code | $(tail -1 "$G/attach.log") | $(grep -c '^api -X PATCH repos/test/repo/issues/42 -f state=closed -f state_reason=completed$' "$G/rest.log") | $(printf '%s\n' "$out" | tail -1)" "0 | issue comment 42 -R test/repo --body-file - --attach ./a.png --attach b.mp4 | 1 | closed #42"
rm -f "$G/closed-42"
printf 'Ecco lo stato\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 50 --attach './a.png#stato' >/dev/null; code=$?
ok "on a pull request, through gh pr comment" "$code | $(tail -1 "$G/attach.log")" "0 | pr comment 50 -R test/repo --body-file - --attach ./a.png#stato"
out=$(printf 'Guarda qui\n' | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" --fyi --attach './a.png#errore'); code=$?
last=$(ls -t "$G/comments" | head -1)
ok "team comment --attach: through gh, its header first, the image after the message" "$code | $(tail -1 "$G/attach.log") | $(head -1 "$G/comments/$last") | $(tail -1 "$G/comments/$last") | $out" "0 | issue comment 42 -R test/repo --body-file - --attach ./a.png#errore | **dev #42 → tech lead** · fyi | ![errore](https://github.com/user-attachments/assets/${last#*.}-a.png) | https://github.com/test/repo/issues/42#issuecomment-${last#*.}"
printf 'Il bug da noi\n' | CLAUDE_CODE_SESSION_ID=$TL1 team comment 7 "tech lead" --repo someone/else --attach './a.png#bug' >/dev/null; code=$?
last=$(ls -t "$G/comments" | head -1)
ok "with --repo, on that repository, signed with this one" "$code | $(tail -1 "$G/attach.log") | $(tail -2 "$G/comments/$last" | head -1)" "0 | issue comment 7 -R someone/else --body-file - --attach ./a.png#bug | <!-- team · tech lead of test/repo -->"
printf 'Il bug da noi\n' | CLAUDE_CODE_SESSION_ID=$TL1 team note 7 --repo someone/else --attach './a.png#bug' >/dev/null; code=$?
ok "team note --repo --attach too" "$code | $(tail -1 "$G/attach.log")" "0 | issue comment 7 -R someone/else --body-file - --attach ./a.png#bug"
: >"$G/rest.log"
n=$(wc -l <"$G/attach.log" | tr -d ' ')
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 92 --reply-to 5501 --attach ./a.png 2>&1); code=$?
ok "never with --reply-to: nothing posted" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ') $(wc -l <"$G/attach.log" | tr -d ' ')" "2 | --attach is not with --reply-to: no documented way puts a file in a reply inside a review thread; put it in a top-level comment of the pull request, team note 92 --attach | 0 $n"
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 42 --attach 2>&1); code=$?
ok "--attach names a file" "$code | $out" "2 | team note: file to attach, '<file>#<alt text>'"
before=$(ls "$G/comments" | wc -l)
out=$(printf 'x\n' | CLAUDE_CODE_SESSION_ID=$DEV team note 42 --attach './c.png#manca' 2>&1); code=$?
ok "a file that is not there: gh's error, nothing posted" "$code | $out | $(ls "$G/comments" | wc -l)" "1 | open ./c.png: no such file or directory | $before"
rm -f a.png b.mp4

echo "== team done"
(cd "$ROOT/.claude/worktrees/42-feature" && CLAUDE_CODE_SESSION_ID=$DEV team done "pushata" >/dev/null)
last=$(ls -t "$G/comments" | head -1)
ok "a developer that pushed its work tells the tech lead the commit, expecting no answer" "$(head -1 "$G/comments/$last") | $(sed -n 3p "$G/comments/$last")" "**dev #42 → tech lead** · fyi | pushed as ${pushed%"${pushed#???????}"}"
ok "done" "$(st "$DEV" state)" "done"

echo "== team hook migrate"
OLD="$T/state/release-manager/sessions"
mkdir -p "$OLD/aaaa-planner" "$OLD/bbbb-manager" "$T/data/release-manager/notes/test_repo"
echo planner >"$OLD/aaaa-planner/role"
echo /x >"$OLD/aaaa-planner/cwd"
echo manager >"$OLD/bbbb-manager/role"
echo note >"$T/data/release-manager/notes/test_repo/a.md"
echo '{"session_id":"x"}' | team hook migrate
ok "a planner becomes a tech lead" "$(cat "$S/aaaa-planner/role" 2>/dev/null)" "tech-lead"
ok "a release manager is dropped" "$([ -d "$S/bbbb-manager" ] && echo yes || echo no)" "no"
ok "notes move" "$(cat "$T/data/team/notes/test_repo/a.md" 2>/dev/null)" "note"

echo "== revive.sh: after a restart, a tech lead resumed with its skill, the hook's stdin not its own"
# A state folder of its own: revive.sh removes the folders of the sessions stopped before the machine went down.
RV="$T/revive"
TLR=11111111-0000-0000-0000-000000000099
mkdir -p "$RV/team/sessions/$TLR"
echo tech-lead >"$RV/team/sessions/$TLR/role"
echo "$ROOT" >"$RV/team/sessions/$TLR/cwd"
if [ -r /proc/stat ]; then
	boot=$(awk '/^btime/ {print $2}' /proc/stat)
else
	boot=$(sysctl -n kern.boottime 2>/dev/null | sed -n 's/.*sec = \([0-9]*\).*/\1/p')
fi
# Its last heartbeat a minute before this boot: it was running when the machine went down.
echo $((boot - 60)) >"$RV/team/sessions/$TLR/alive"
saved_agents=$(cat "$T/agents.json" 2>/dev/null || echo '[]')
echo '[]' >"$T/agents.json"
: >"$T/claude.log"
: >"$T/bg-stdin"
# The hook's stdin: the SessionStart payload of the session that runs it, another one.
printf '{"session_id":"44444444-0000-0000-0000-000000000001","hook_event_name":"SessionStart","source":"startup"}\n' |
	XDG_STATE_HOME="$RV" team hook revive
ok "the tech lead is resumed in the background, with its skill" "$(grep -c -x -- "--bg --resume $TLR /team:tech-lead" "$T/claude.log")" "1"
ok "its stdin is not the hook's: the SessionStart payload never reaches it" "$(wc -c <"$T/bg-stdin" | tr -d ' ')" "0"
rm -f "$T/bg-stdin"
rm -rf "$RV"
printf '%s\n' "$saved_agents" >"$T/agents.json"

echo "== a tech lead resumed without its record registers again, with the command the hooks module runs"
# Its folder gone (revive.sh removes those of the sessions stopped before a restart), the user resumes it by hand:
# the hooks module finds in its transcript that it was started as the tech lead and runs team role from the
# folder the session runs in (hooks/stuck.test.tsx). A state folder of its own: no other tech lead here.
AG="$T/again"
TLG=11111111-0000-0000-0000-0000000000a7
mkdir -p "$AG"
out=$(cd "$ROOT" && XDG_STATE_HOME="$AG" team role "$TLG" tech-lead); code=$?
ok "registered again under its own id, on the main checkout, the repository's tech lead" \
	"$code | $out | $(jq -r '[.role, .repo, .state] | join(" ")' "$AG/team/sessions/$TLG/status") | $(cat "$AG/team/sessions/$TLG/cwd")" \
	"0 | repo · tech lead | tech-lead test/repo working | $ROOT"
rm -rf "$AG"

echo "== team start-dev --here: the developer of an issue the scheduler placed on this machine"
cd "$ROOT" || exit 1
git -C "$ROOT" branch -q 44-new-thing
git -C "$ROOT" push -q origin 44-new-thing
NEW=44444444-0000-0000-0000-000000000044
echo '{"number":44,"title":"New thing","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >"$G/queue"
cat >"$T/agents.json" <<EOF
[{"id":"abcd1234","sessionId":"$NEW","cwd":"$WT/44-new-thing","name":"dev #44 · repo · new-thing","status":"running","state":"working"}]
EOF
# Issue 44 is ready, not started and nothing blocks it: workable only with technical decisions written by the
# team's account, tester.
not_workable="it is not workable (not ready for development, started, blocked, with a question or with no technical decisions from tester)"
out=$(team start-dev 44 --here --workable 2>&1); code=$?
ok "ready with no technical decisions: neither started nor taken" "$code | $out | $(ls "$G/comments" | grep -c '^44\.') $(grep -c -- '--name repo · dev #44' "$T/claude.log")" "1 | issue 44 is not started: $not_workable | 0 0"
team dispatch >/dev/null 2>&1
ok "the board names no next one" "[$(jq -r '.queue.next' "$R/board.json")] $(jq -r '.queue.ready' "$R/board.json")" "[] 0"
echo "2026-01-01T00:00:00Z someone" >"$G/decided-44"
out=$(team start-dev 44 --here --workable 2>&1); code=$?
ok "decisions written by another account count as none: neither started nor taken" "$code | $out | $(ls "$G/comments" | grep -c '^44\.') $(grep -c -- '--name repo · dev #44' "$T/claude.log")" "1 | issue 44 is not started: $not_workable | 0 0"
ok "team queue says why: no decisions, not workable" "$(team queue | jq -r 'select(.number == 44) | "\(.ready) \(.decisions) \(.workable)"')" "true false false"
echo "2026-01-02T00:00:00Z tester" >>"$G/decided-44"
ok "with decisions written by the team's account: workable" "$(team queue | jq -r 'select(.number == 44) | "\(.decisions) \(.workable)"')" "true true"
team dispatch >/dev/null 2>&1
ok "a repository's cycle starts no developer: the scheduler places the issue on a machine" "$(grep -c -- '--name repo · dev #44' "$T/claude.log")" "0"
ok "the board names it the next one" "$(jq -r '.queue.next' "$R/board.json")" "#44"
echo '{"number":45,"title":"Not ready","labels":{"nodes":[]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >>"$G/queue"
decide 45
ok "team queue: an issue whose comments it does not read (not ready, with decisions) has decisions null, never false" "$(team queue | jq -c 'select(.number == 45) | [.decisions, .workable]')" "[null,false]"
out=$(team start-dev 45 --here --workable 2>&1); code=$?
ok "--workable: an issue not workable now is neither started nor taken" "$code | $out | $(ls "$G/comments" | grep -c '^45\.')" "1 | issue 45 is not started: $not_workable | 0"
rm -f "$G/decided-45"
sed -i.t '/"number":45,/d' "$G/queue" && rm -f "$G/queue.t"
# Issue 46: labelled ready for development, with decisions, assigned to nobody; 47 to another account only. The queue
# lists them, not workable, with their assignees; the scheduler places neither, and --workable starts neither.
printf '%s\n' '{"number":46,"title":"Nobody","assignees":{"nodes":[]},"labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' \
	'{"number":47,"title":"Elsewhere","assignees":{"nodes":[{"login":"someone"}]},"labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >"$G/labelled"
decide 46 47
ok "team queue lists a ready issue assigned to nobody or to another account only: its assignees, not workable, its comments not read" "$(team queue | jq -c 'select(.number == 46 or .number == 47) | [.number, .assignees, .ready, .decisions, .workable]' | paste -sd' ' -)" '[46,[],true,null,false] [47,["someone"],true,null,false]'
ok "and the assignees of an issue assigned to the team's account" "$(team queue | jq -c 'select(.number == 44) | .assignees')" '["tester"]'
team dispatch >/dev/null 2>&1
ok "the board counts neither ready, and still names #44 the next one" "$(jq -r '.queue.next' "$R/board.json") $(jq -r '.queue.ready' "$R/board.json")" "#44 1"
out=$(team start-dev 46 --here --workable 2>&1); code=$?
ok "--workable: one assigned to nobody is neither started nor taken" "$code | $out | $(ls "$G/comments" | grep -c '^46\.')" "1 | issue 46 is not started: it is not assigned to tester | 0"
rm -f "$G/labelled" "$G/decided-46" "$G/decided-47"
# Started with a PATH of its own, as the daemon's service has one: Claude Code's background process may hold another.
: >"$T/bg-settings.log"
PATH="$T/own-path:$PATH" team start-dev 44 --here --workable >/dev/null 2>&1
ok "a developer session is launched with its name" "$(grep -c -- '--name repo · dev #44 · in progress · Title 44' "$T/claude.log")" "1"
ok "on the account's default model, with no subagents" "$(grep -c -- '--bg --model default --disallowedTools Agent --name repo · dev #44' "$T/claude.log")" "1"
ok "its settings give it its repository's GH_REPO and the start's own PATH in env" "$(jq -c --arg p "$T/own-path:$PATH" '[(.env | keys), .env.GH_REPO, .env.PATH == $p]' "$T/bg-settings.log")" '[["GH_REPO","PATH"],"test/repo",true]'
ok "its role is recorded" "$(cat "$S/$NEW/role" 2>/dev/null)" "dev"
ok "with the time taken just before its launch" "$(st "$NEW" started | grep -c -E '^[0-9]{10}$')" "1"
ok "in its own worktree" "$(st "$NEW" place)" "worktree 44"
ok "beside the main checkout, on the issue's branch" "$(git -C "$WT/44-new-thing" rev-parse --abbrev-ref HEAD 2>/dev/null)" "44-new-thing"
ok "the session starts there" "$(cat "$S/$NEW/cwd" 2>/dev/null)" "$WT/44-new-thing"
ok "nothing of it under the main checkout's tree" "$(find "$ROOT" -path "$ROOT/.git" -prune -o -name '44-new-thing*' -print | wc -l | tr -d ' ')" "0"
ok "the brief names the issue" "$(grep -c 'You are the developer of issue #44 of test/repo' "$T/claude.log")" "1"
ok "and that worktree" "$(grep -c "in the worktree \`$WT/44-new-thing\`" "$T/claude.log")" "1"
ok "the rules every brief shares come right after its role, before its own" "$(grep -A2 'You are the developer of issue #44 of test/repo' "$T/claude.log" | sed -n 3p) | $(awk '/You are the developer of issue #44 of test\/repo/ { on = 1 } on && /--bg/ && !/You are the developer/ { on = 0 } on && /^## /' "$T/claude.log" | tr '\n' '|')" "## Rules every agent of the team follows | ## Rules every agent of the team follows|## Standing rules|## Steps|## Old names|"
ok "after a compaction it is pointed back to its brief, each placeholder named with the value its launch gave it" "$(compacted "$NEW")" "Your context was compacted: read $W/briefs/dev.md and $W/briefs/common.md again now, whole, and follow them from here on (their {{...}} placeholders stand for these values: {{ISSUE}} is 44; {{REPO}} is test/repo; {{BRANCH}} is 44-new-thing; {{WORKTREE}} is $WT/44-new-thing; {{ROOT}} is $ROOT)$go_on"
team dispatch >/dev/null 2>&1
ok "the next minute it is not started again" "$(grep -c -- '--name repo · dev #44' "$T/claude.log")" "1"
CLAUDE_CODE_SESSION_ID=$NEW team stage testing >/dev/null
CLAUDE_CODE_SESSION_ID=$NEW team issue-status 44 in_review >/dev/null
ok "in review: the developer's name says so, its stage stays" "$(cat "$S/$NEW/name") | $(st "$NEW" stage)" "repo · dev #44 · in review · Title 44 | testing"
CLAUDE_CODE_SESSION_ID=$NEW team stage QA >/dev/null
CLAUDE_CODE_SESSION_ID=$NEW team issue-status 44 in_progress >/dev/null
ok "in progress again, to fix what failed: its name and its stage say so" "$(cat "$S/$NEW/name") | $(st "$NEW" stage)" "repo · dev #44 · in progress · Title 44 | in progress"
CLAUDE_CODE_SESSION_ID=$NEW team issue-status 44 in_review >/dev/null
ok "developers at work on the board, the one beside the main checkout too" "$(jq -r '.developers.busy' "$R/board.json")" "2"
cd "$WT/44-new-thing" || exit 1
CLAUDE_CODE_SESSION_ID=$NEW team checkout-scheduler checkout-request --minutes 30 >/dev/null
CLAUDE_CODE_SESSION_ID=$NEW team checkout-scheduler checkout-release >/dev/null
ok "given back from beside the main checkout, it is back in its worktree" "$(st "$NEW" place)" "worktree 44"
cd "$ROOT" || exit 1
saved_agents=$(cat "$T/agents.json")
echo true >"$G/issue-open"
echo 1 >"$S/$NEW/alive"
: >"$T/claude.log"
cat >"$T/agents.json" <<EOF
[{"id":"abcd1234","sessionId":"$NEW","cwd":"$WT/44-new-thing","status":null,"state":"blocked"}]
EOF
team resume-agents >/dev/null 2>&1
ok "a dead developer beside the main checkout is resumed" "$(grep -c -- "--bg --resume $NEW " "$T/claude.log")" "1"
rm -f "$G/issue-open" "$S/$NEW/alive"
printf '%s\n' "$saved_agents" >"$T/agents.json"

echo "== team dispatch starts QA once, and QA ends only with an outcome"
QA=55555555-0000-0000-0000-000000000042
# The developer's branch on the remote again, which its push to main deleted: a new round of work on it.
git -C "$ROOT" push -q origin "$pushed:refs/heads/42-feature"
printf 'requested\tabc1234567\t42\t%s\t42-feature\n' "$DEV" >"$R/qa/42"
cat >"$T/agents.json" <<EOF
[{"id":"abcd1234","sessionId":"$QA","name":"qa #42 · repo","status":"running","state":"working"},
 {"id":"efgh5678","sessionId":"$NEW","name":"dev #44 · repo · new-thing","status":"running","state":"working"}]
EOF
team dispatch >/dev/null 2>&1
ok "a QA agent is launched, while the issue is in progress" "$(grep -c -- '--name repo · qa #42 · in progress · Title 42' "$T/claude.log")" "1"
ok "its brief names the issue and the developer's branch" "$(grep -c "You are the QA agent of issue #42 of test/repo: you test its developer's branch \`42-feature\`, before its work reaches the default branch" "$T/claude.log") $(grep -c '{{PR}}' "$T/claude.log")" "1 0"
ok "on the account's default model too, with no subagents" "$(grep -c -- '--bg --model default --disallowedTools Agent --name repo · qa #42' "$T/claude.log")" "1"
ok "the request is taken" "$(cut -f1 "$R/qa/42")" "testing"
ok "its role, issue, branch and its stage on the board" "$(st "$QA" role) $(st "$QA" issue) $(st "$QA" branch) $(st "$QA" stage)" "qa 42 42-feature QA"
ok "with the time taken just before its launch" "$(st "$QA" started | grep -c -E '^[0-9]{10}$')" "1"
ok "no place before it takes the lock" "$(st "$QA" place)" ""
ok "after a compaction it is pointed back to its brief, each placeholder named with the value its launch gave it" "$(compacted "$QA")" "Your context was compacted: read $W/briefs/qa.md and $W/briefs/common.md again now, whole, and follow them from here on (their {{...}} placeholders stand for these values: {{ISSUE}} is 42; {{REPO}} is test/repo; {{BRANCH}} is 42-feature; {{REMOTE}} is origin; {{BASE}} is main; {{ROOT}} is $ROOT)$go_on"
team dispatch >/dev/null 2>&1
ok "not started twice" "$(grep -c -- '--name repo · qa #42' "$T/claude.log")" "1"

echo "== team spike: the default model, Fable when chosen"
cd "$ROOT" || exit 1
saved_agents=$(cat "$T/agents.json" 2>/dev/null || echo '[]')
echo '[{"id":"abcd1234","sessionId":"abcd1234-0000-0000-0000-000000000001","status":"running","state":"working"}]' >"$T/agents.json"
: >"$T/claude.log"
echo "Perché la CI è instabile?" | CLAUDE_CODE_SESSION_ID=$TL1 team spike "flaky ci" 1 >/dev/null 2>&1 &
spk=$!
n=0
# Launched, its role and what filled its brief recorded: then it only waits for its report.
while ! [ -f "$S/abcd1234-0000-0000-0000-000000000001/placeholders" ] && [ "$n" -lt 20 ]; do sleep 0.5; n=$((n + 1)); done
kill "$spk" 2>/dev/null
spk=""
ok "a spike runs on the account's default model, with no subagents" "$(grep -c -- '--bg --model default --disallowedTools Agent --name' "$T/claude.log")" "1"
report=$(jq -r '.REPORT // ""' "$S/abcd1234-0000-0000-0000-000000000001/placeholders" 2>/dev/null)
ok "its question comes last, inside question tags" "$(grep -A2 -x '<question>' "$T/claude.log" | tr '\n' '|')" "<question>|Perché la CI è instabile?|</question>|"
ok "its report is recorded, as its brief was filled" "$(case "$report" in "$T/data/team/spikes/test_repo/"*-flaky-ci.md) echo yes ;; *) echo "no: $report" ;; esac)" "yes"
ok "after a compaction it is pointed back to its brief, each placeholder named with the value its launch gave it" "$(compacted abcd1234-0000-0000-0000-000000000001)" "Your context was compacted: read $W/briefs/spike.md and $W/briefs/common.md again now, whole, and follow them from here on (their {{...}} placeholders stand for these values: {{REPO}} is test/repo; {{TECH_LEAD}} is tech lead; {{BASE}} is main; {{REMOTE}} is origin; {{REPORT}} is $report)$go_on"
: >"$T/claude.log"
echo "Quale libreria per le mappe?" | CLAUDE_CODE_SESSION_ID=$TL1 team spike --fable "map library" 1 >/dev/null 2>&1 &
spk=$!
n=0
while ! grep -q -- '--bg' "$T/claude.log" 2>/dev/null && [ "$n" -lt 20 ]; do sleep 0.5; n=$((n + 1)); done
kill "$spk" 2>/dev/null
spk=""
ok "on Fable when the user chose it" "$(grep -c -- '--bg --model fable --disallowedTools Agent --name' "$T/claude.log")" "1"
rm -rf "$S/abcd1234-0000-0000-0000-000000000001"

echo "== team spike --wait: a spike waiting on a permission prompt is not over"
# Its looks once every 20 seconds pass at once here (SPIKE_LOOK, in seconds).
SPB=abcd5678-0000-0000-0000-000000000002
team role "$SPB" spike "blocked topic" >/dev/null
echo '[{"id":"abcd5678","sessionId":"'"$SPB"'","state":"blocked"}]' >"$T/agents.json"
report="$T/spike-report.md"
out=$(SPIKE_LOOK=0 team spike --wait abcd5678 "$report" 1 2>&1); code=$?
ok "blocked: it says the spike waits on a permission prompt, for the user, and how to wait again" "$code $(printf '%s\n' "$out" | grep -c -e '^spike abcd5678 waits on a permission prompt in its own session: only the user can answer it there. It is not over:$' -e "^  team spike --wait abcd5678 \"$report\"$")" "0 2"
ok "and does not mark it done: its session stays" "$(st "$SPB" state)" "working"
printf 'Il report\n' >"$report"
echo '[{"id":"abcd5678","sessionId":"'"$SPB"'","state":"done"}]' >"$T/agents.json"
out=$(SPIKE_LOOK=0 team spike --wait abcd5678 "$report" 1 2>&1); code=$?
ok "once the permission is granted and it ends: its report, and it is done" "$code $(printf '%s\n' "$out" | tail -1) $(st "$SPB" state)" "0 Il report done"
# A spike whose session was removed before the wait ended: done, with no folder left behind to mark so.
SPG=abcd9999-0000-0000-0000-000000000003
echo '[{"id":"abcd9999","sessionId":"'"$SPG"'","state":"done"}]' >"$T/agents.json"
out=$(SPIKE_LOOK=0 team spike --wait abcd9999 "$report" 1 2>&1); code=$?
ok "a spike already removed: its report, and no folder made for it" "$code $(printf '%s\n' "$out" | tail -1) $([ -e "$S/$SPG" ] && echo folder || echo none)" "0 Il report none"
# A spike whose session leaves the agent list while the wait looks, as the daemon removes a spike's session once
# it ran team done: the wait ends with its report, never at its limit saying the spike is still at work. Looks
# once a second (SPIKE_LOOK); the list changes after two of them, the first one done with the session listed.
SPL=abcd7777-0000-0000-0000-000000000004
echo '[{"id":"abcd7777","sessionId":"'"$SPL"'","status":"running","state":"working"}]' >"$T/agents.json"
looks=$(grep -c ' agents --json --all$' "$T/claude-gh-repo.log")
SPIKE_LOOK=1 team spike --wait abcd7777 "$report" 1 >"$T/spike-wait.out" 2>&1 &
spk=$!
n=0
while [ "$(grep -c ' agents --json --all$' "$T/claude-gh-repo.log")" -lt $((looks + 2)) ] && [ "$n" -lt 40 ]; do sleep 0.25; n=$((n + 1)); done
echo '[]' >"$T/agents.json"
wait "$spk"; code=$?
spk=""
ok "a spike whose session leaves the list while it waits: over, with its report" "$code $(head -1 "$T/spike-wait.out") | $(tail -1 "$T/spike-wait.out") | $(grep -c 'still at work' "$T/spike-wait.out")" "0 spike abcd7777: over, its session no longer listed | Il report | 0"
rm -rf "${S:?}/$SPB" "$report" "$T/spike-wait.out"
printf '%s\n' "$saved_agents" >"$T/agents.json"
CLAUDE_CODE_SESSION_ID=$QA team done "fatto" >/dev/null 2>&1; code=$?
ok "done without an outcome is refused" "$code" "1"
team qa fail 42 >/dev/null
CLAUDE_CODE_SESSION_ID=$QA team done "QA failed on #50" >/dev/null 2>&1; code=$?
ok "done after the outcome" "$code $(st "$QA" state)" "0 done"

echo "== QA comes last, and the QA agent of a failed round goes on where it stopped"
git -C "$ROOT" branch -q 70-qa
git -C "$ROOT" push -q origin 70-qa
git -C "$ROOT" worktree add -q "$ROOT/.claude/worktrees/70-qa" 70-qa
DEV70=22222222-0000-0000-0000-000000000070
QA70=55555555-0000-0000-0000-000000000070
cd "$ROOT/.claude/worktrees/70-qa" || exit 1
# Issue 70 carries the label review: its QA waits for a code review pass.
echo yes >"$G/review-70"
team role "$DEV70" dev 70 70-qa >/dev/null
date +%s >"$S/$DEV70/alive"
git -c user.email=t@t -c user.name=t commit -q --allow-empty -m work
git push -q origin 70-qa
first=$(git rev-parse HEAD)
CLAUDE_CODE_SESSION_ID=$DEV70 team review request 70 >/dev/null
team review pass 70 "codice conforme" >/dev/null
CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 >/dev/null
ok "with no QA agent yet, one is asked for" "$(cut -f1,2 "$R/qa/70")" "requested	$first"
# A QA agent took it, tested and failed: it stays, waiting for the fix.
(cd "$ROOT" && team role "$QA70" qa 70 70-qa >/dev/null)
sed -i '1s/^requested\t/testing\t/' "$R/qa/70"
CLAUDE_CODE_SESSION_ID=$QA70 team qa fail 70 >/dev/null
# The fix, pushed: QA again only once the code review passed it.
git -c user.email=t@t -c user.name=t commit -q --allow-empty -m fix
git push -q origin 70-qa
fixed=$(git rev-parse HEAD)
out=$(CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 2>&1); code=$?
ok "QA again before the code review passed the fix: refused" "$code $(printf '%s' "$out" | grep -c "the code review has not passed 70-qa at ${fixed%"${fixed#???????}"}") $(cut -f1 "$R/qa/70")" "1 1 fail"
CLAUDE_CODE_SESSION_ID=$DEV70 team review request 70 >/dev/null
team review pass 70 "codice conforme" >/dev/null
: >"$T/claude.log"
CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "the QA agent still there is woken with a comment to it" "$(head -1 "$G/comments/$last")" "**dev #70 → qa #70**"
ok "to go on from where it stopped, on the new head" "$(grep -c "QA again on \`70-qa\` at ${fixed%"${fixed#???????}"}, where the code review passed. Go on from where you stopped: first what failed, then the criteria you had not reached yet; take the main checkout again (team checkout-scheduler checkout-request --minutes N)\.$" "$G/comments/$last")" "1"
ok "the request is taken by it, at the new head" "$(cut -f1,2 "$R/qa/70")" "testing	$fixed"
ok "the developer waits on it" "$(st "$DEV70" state) | $(st "$DEV70" waits_on)" "others | qa #70"
ok "its stage: QA" "$(st "$DEV70" stage)" "QA"
(cd "$ROOT" && team dispatch >/dev/null 2>&1)
ok "and no other QA agent starts" "$(grep -c -- '--name repo · qa #70' "$T/claude.log")" "0"
# Once it is gone, a new one is asked for.
jq '.state = "done"' "$S/$QA70/status" >"$S/$QA70/status.t" && mv "$S/$QA70/status.t" "$S/$QA70/status"
CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 >/dev/null
ok "with the QA agent gone, a new one is asked for" "$(cut -f1,2 "$R/qa/70")" "requested	$fixed"
# Without the label review, QA waits for no code review: a head with no pass is accepted.
echo no >"$G/review-70"
git -c user.email=t@t -c user.name=t commit -q --allow-empty -m again
git push -q origin 70-qa
unreviewed=$(git rev-parse HEAD)
CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 >/dev/null 2>&1; code=$?
ok "a qa issue without the label review: QA asked with no code review pass" "$code $(cut -f1,2 "$R/qa/70") $(cut -f1 "$R/review/70")" "0 requested	$unreviewed $fixed"
# A QA agent of a failed round still there is woken by a comment that names no code review.
jq '.state = "others"' "$S/$QA70/status" >"$S/$QA70/status.t" && mv "$S/$QA70/status.t" "$S/$QA70/status"
CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 >/dev/null
last=$(ls -t "$G/comments" | head -1)
ok "and the QA agent still there is woken with no code review named" "$(head -1 "$G/comments/$last") $(grep -c "^QA again on \`70-qa\` at ${unreviewed%"${unreviewed#???????}"}\. Go on from where you stopped" "$G/comments/$last") $(grep -c 'code review' "$G/comments/$last")" "**dev #70 → qa #70** 1 0"
touch "$G/labels-broken"
out=$(CLAUDE_CODE_SESSION_ID=$DEV70 team qa request 70 2>&1); code=$?
ok "labels that cannot be read refuse the request" "$code | $out" "1 | could not read the labels of #70: try again"
rm -f "$G/labels-broken"
cd "$ROOT" || exit 1
rm -rf "${S:?}/$DEV70" "${S:?}/$QA70" "$R/qa/70" "$R/review/70" "$G/review-70"
git -C "$ROOT" worktree remove --force "$ROOT/.claude/worktrees/70-qa"

echo "== review fixes"
cd "$ROOT" || exit 1
date +%s >"$S/$TL1/alive"
echo "Come lo chiamiamo?" | CLAUDE_CODE_SESSION_ID=$TL1 team comment 44 you >/dev/null
ok "a tech lead asking on GitHub records where" "$(st "$TL1" asked_on)" "44"
printf '201\t1795000000\ttester\t44\thttps://x/44#c201\t-\tchiamalo pippo\t\n' >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "the user's answer on GitHub reaches the tech lead who asked there" "$(grep -c 'chiamalo pippo' "$S/$TL1/wake")" "1"

jq -c '.state = "working" | del(.asked_on)' "$S/$TL1/status" >"$S/$TL1/status.t" && mv "$S/$TL1/status.t" "$S/$TL1/status"
printf '202\t%s\ttester\t51\thttps://github.com/test/repo/pull/51#issuecomment-202\t-\trinomina la funzione\t\n' "$(date +%s)" >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "a comment on a pull request reaches the developer of the issue it closes" "$(grep -c 'rinomina la funzione' "$S/$NEW/wake" 2>/dev/null)" "1"
printf '204\t%s\ttester\t52\thttps://github.com/test/repo/pull/52#issuecomment-204\t-\taggiungi un test\t\n' "$(date +%s)" >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "of several, the one its branch is named after, remembered for the pull request" "$(grep -c 'aggiungi un test' "$S/$NEW/wake") $(grep -c 'the user on #44.*aggiungi un test' "$S/$NEW/wake") $(grep -c 'aggiungi un test' "$S/$DEV2/wake") $(cat "$R/pr-issue/52")" "1 1 0 44"

echo 1 >"$S/$DEV2/alive"
printf '203\t1795000000\ttester\t43\thttps://x/43#c203\t-\t**tech lead → dev #43**\tusa la porta 4000\n' >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "a comment for a dead developer waits in its wake file" "$(grep -c 'usa la porta 4000' "$S/$DEV2/wake")" "1"

date +%s >"$S/$NEW/alive"
date +%s >"$S/$DEV2/alive"
before=$(grep -c 'checkout is free' "$S/$DEV2/wake")
cd "$WT/44-new-thing" || exit 1
CLAUDE_CODE_SESSION_ID=$NEW team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "another developer takes the checkout" "$code" "0"
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "and the next one queues" "$code" "3"
echo 1 >"$S/$NEW/alive"
cd "$ROOT" || exit 1
team checkout-scheduler checkout-status >/dev/null
ok "a dead holder frees the checkout and wakes the queue" "$(grep -c 'checkout is free' "$S/$DEV2/wake")" "$((before + 1))"
ok "and the lock is gone" "$([ -f "$R/checkout" ] && echo held || echo free)" "free"
date +%s >"$S/$NEW/alive"

out=$(team start-dev 44 --here 2>&1); code=$?
ok "a second developer for an issue is refused" "$code $(printf '%s' "$out" | grep -c 'already has a developer')" "1 1"

echo "== team start-dev: an older worktree under the main checkout stays where it is"
# Issue 66, which no other check uses: team start-dev takes it on GitHub (team claim), and the take stays.
git -C "$ROOT" branch -q 66-older
git -C "$ROOT" push -q origin 66-older
git -C "$ROOT" worktree add -q "$ROOT/.claude/worktrees/66-older" 66-older
DEV66=22222222-0000-0000-0000-000000000066
saved_agents=$(cat "$T/agents.json")
echo "[{\"id\":\"abcd1234\",\"sessionId\":\"$DEV66\",\"status\":\"running\",\"state\":\"working\"}]" >"$T/agents.json"
team start-dev 66 --here >/dev/null 2>&1; code=$?
ok "its developer starts in it, and none goes beside" "$code $(cat "$S/$DEV66/cwd" 2>/dev/null) $([ -e "$WT/66-older" ] && echo beside || echo none)" "0 $ROOT/.claude/worktrees/66-older none"
ok "its place is that worktree" "$(st "$DEV66" place)" "worktree 66"
printf '%s\n' "$saved_agents" >"$T/agents.json"
rm -rf "${S:?}/$DEV66"
git -C "$ROOT" worktree remove --force "$ROOT/.claude/worktrees/66-older"

cd "$ROOT" || exit 1
jq -c '.tested_head = "deadbeef00"' "$S/$QA/status" >"$S/$QA/status.t" && mv "$S/$QA/status.t" "$S/$QA/status"
CLAUDE_CODE_SESSION_ID=$QA team qa pass 42 >/dev/null
ok "QA passes the head it tested, not the branch's newest" "$(cut -f2 "$R/qa/42")" "deadbeef00"


echo "== team daemon: the user service"
cd "$ROOT" || exit 1
CL="$T/state/team/cluster"
ok "never started: stopped" "$(team daemon status)" "stopped"
service_of "$T/bin/team"
case "$(uname -s)" in
Darwin)
	svc_start="launchctl enable gui/$(id -u)/team.daemon|launchctl bootstrap gui/$(id -u) $HOME/Library/LaunchAgents/team.daemon.plist|"
	svc_stop="launchctl bootout gui/$(id -u)/team.daemon|launchctl disable gui/$(id -u)/team.daemon|" ;;
*)
	svc_start="systemctl --user enable --now team.service|"
	svc_stop="systemctl --user disable --now team.service|" ;;
esac
: >"$T/service.log"
out=$(team daemon start 2>&1); code=$?
ok "a start starts the user service, and enables it at login" "$code | $out | $(tr '\n' '|' <"$T/service.log")" "0 | the daemon runs on this machine, and starts at login | $svc_start"
ok "the service runs it" "$(team daemon status | cut -d' ' -f1)" "running"
: >"$T/service.log"
out=$(team daemon stop 2>&1); code=$?
ok "a stop stops the service, and disables it" "$code | $out | $(tr '\n' '|' <"$T/service.log")" "0 | the daemon is stopped on this machine, until you start it again | $svc_stop"
ok "recorded as by hand, so the tech lead leaves it stopped" "$(team daemon status) $([ -s "$CL/stopped" ] && echo yes || echo no)" "stopped (by hand) yes"
team daemon start >/dev/null 2>&1
ok "a start by hand clears it" "$([ -f "$CL/stopped" ] && echo yes || echo no) $(team daemon status | cut -d' ' -f1)" "no running"
team daemon stop >/dev/null 2>&1
rm -f "$CL/stopped" "$CL/daemon.version" "$XDG_CONFIG_HOME/systemd/user/team.service" "$HOME/Library/LaunchAgents/team.daemon.plist"
out=$(team cluster list 2>&1); code=$?
ok "with no daemon running, team cluster says so and how to start it" "$code | $(printf '%s' "$out" | grep -c 'team daemon start starts it')" "1 | 1"
out=$(team agents 2>&1); code=$?
ok "with no daemon running, team agents says so as team cluster does" "$code | $(printf '%s' "$out" | grep -c '^the daemon does not answer on this machine (.*): team daemon status says how it stands, team daemon start starts it$')" "1 | 1"
# The service starts the daemon again, none running yet (systemd's RestartSec, launchd's respawn): starting. A
# command that reaches the daemon says once that it waits for it (RESTART_WAIT: 2 seconds here, 60 by default),
# then, none come, fails as with none.
touch "$T/service-activating"
ok "the service starts it again, none running yet: starting" "$(team daemon status)" "starting"
out=$(RESTART_WAIT=2 team agents 2>&1); code=$?
ok "team agents meanwhile says once that it waits for the daemon, then fails as with none" "$code | $(printf '%s\n' "$out" | grep -c '^the daemon is restarting on this machine: waiting for it (up to 2 seconds)$') $(printf '%s\n' "$out" | grep -c '^the daemon does not answer on this machine (.*): team daemon status says how it stands, team daemon start starts it$')" "1 | 1 1"
rm -f "$T/service-activating"

echo "== team daemon: three machines on one host, the scheduler places the issues on them"
# Three daemons, each with its own state and data folders and machine name, its cycle a second long, any free
# port, the loopback allowed (TEAM_LOOPBACK) and mDNS off: each finds the others at the addresses it is given
# (TEAM_PEERS), all against the same fake GitHub. Each reads its AMD and Intel GPUs in a drm folder of its own
# (TEAM_DRM): an AMD one on box-a, an Intel one on box-b, none on box-c. An SSH clone of test/repo comes from the
# local origin. The default account's folder is in the one home of this host, logged in.
M="$T/m"
mkdir -p "$T/home/.claude"
# as_machine <machine> <command...>: the command as on that machine, in its home when it has one ($M/<machine>/home,
# its accounts file and its accounts' folders there), else in the one home of this host.
as_machine() {
	m=$1
	shift
	h=$HOME
	[ ! -d "$M/$m/home" ] || h="$M/$m/home"
	HOME="$h" XDG_CONFIG_HOME="$h/.config" XDG_STATE_HOME="$M/$m/state" XDG_DATA_HOME="$M/$m/data" TEAM_MACHINE="$m" "$@"
}
# start_daemon <machine> [<peers>] [<cycle>]: that machine's daemon, detached, its minute <cycle> seconds long (1
# by default), what it prints kept in daemon.out beside it.
start_daemon() {
	mkdir -p "$M/$1/state" "$M/$1/data" "$M/$1/drm"
	as_machine "$1" env TEAM_PORT=0 TEAM_LOOPBACK=on TEAM_MDNS=off TEAM_PEERS="${2:-}" DAEMON_CYCLE="${3:-1}" TEAM_DRM="$M/$1/drm" \
		GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.$T/test/repo.git.insteadOf" GIT_CONFIG_VALUE_0="git@github.com:test/repo.git" \
		sh -c 'cd / && team daemon >>"$0" 2>&1 </dev/null & echo $!' "$M/$1/daemon.out" >"$M/$1/pid"
}
dlog() { cat "$M/$1/state/team/cluster/daemon.log" 2>/dev/null; }
# dump_logs <failed before> <machine...>: when a check failed since, each machine's daemon log and what its daemon
# printed, for the failure to say why.
dump_logs() {
	[ "$fail" != "$1" ] || return 0
	shift
	for m in "$@"; do
		echo "---- $m: daemon.log"
		dlog "$m"
		echo "---- $m: daemon.out"
		cat "$M/$m/daemon.out" 2>/dev/null
	done
	echo "----"
}
failed_before=$fail
# addr <machine>: its daemon's address on the loopback with its peer ID, from the last start in its log (the log
# keeps every run's: the last is the one up now).
addr() {
	l=$(dlog "$1" | grep ' listening on ' | tail -1)
	echo "$(printf '%s' "$l" | grep -o '/ip4/127\.0\.0\.1/tcp/[0-9]*' | head -1)/p2p/$(printf '%s' "$l" | sed -n 's/.*, peer \([^ ,]*\),.*/\1/p')"
}
# view <machine> <jq>: that machine's cluster.json through jq.
view() { jq -r "$2" "$M/$1/state/team/cluster/cluster.json" 2>/dev/null; }
# status_of <machine> <of>: how that machine sees the other one.
status_of() { view "$1" ".members[] | select(.machine == \"$2\") | .status"; }
hears() { [ "$(view "$1" '[.members[] | select(.status == "on")] | length')" = "$2" ]; }
all_hear() { hears box-a 3 && hears box-b 3 && hears box-c 3; }
# devs <machine>: the issues of the developers started on that machine.
devs() { for f in "$M/$1/state/team/sessions"/*/status; do [ -f "$f" ] && jq -r 'select(.role == "dev") | .issue' "$f"; done | sort | tr '\n' ' '; }
dev_count() { [ "$(for m in box-a box-b box-c; do devs "$m"; done | wc -w | tr -d ' ')" = "$1" ]; }
saved_queue=$(cat "$G/queue")
saved_agents=$(cat "$T/agents.json")
: >"$G/queue"
touch "$T/bg-unique"
for n in 71 72 73 74; do
	git -C "$ROOT" push -q origin "main:refs/heads/$n-cluster"
	printf '%s-cluster\thttps://x\n' "$n" >"$G/develop-$n"
done
# trust <file> <root>: the workspace trust on that main checkout in that .claude.json, as the trust dialog writes it.
trust() {
	[ -s "$1" ] || echo '{}' >"$1"
	jq --arg r "$2" '.projects[$r].hasTrustDialogAccepted = true' "$1" >"$1.t" && mv "$1.t" "$1"
}
# box-a has a clone of test/repo with its tech lead; the others have nothing of it. That checkout is trusted on the
# three, which share the one home of this host: by the default account, which a machine without a tech lead of
# test/repo starts its developers on, and by the tech leads' (CLAUDE_CONFIG_DIR here), which one with a tech lead does.
mkdir -p "$M/box-a"
git clone -q "$T/test/repo.git" "$M/box-a/repo"
trust "$HOME/.claude.json" "$M/box-a/repo"
trust "$CLAUDE_CONFIG_DIR/.claude.json" "$M/box-a/repo"
TLA=11111111-0000-0000-0000-00000000000a
(cd "$M/box-a/repo" && as_machine box-a team role "$TLA" tech-lead >/dev/null)
# box-a has an AMD GPU, as the amdgpu driver tells of it: 41% busy, 2 GiB of its 8 GiB of video memory in use.
mkdir -p "$M/box-a/drm/card0/device"
echo 41 >"$M/box-a/drm/card0/device/gpu_busy_percent"
echo 2147483648 >"$M/box-a/drm/card0/device/mem_info_vram_used"
echo 8589934592 >"$M/box-a/drm/card0/device/mem_info_vram_total"
start_daemon box-a
waits 20 eval 'dlog box-a | grep -q "on the members list as box-a"'
gist=$(cut -f2 "$G/gists/list" 2>/dev/null | head -1)
ok "the first machine puts itself on the members list, a secret gist" "$(jq -r '[.[].machine] | join(" ")' "$G/gists/$gist" 2>/dev/null) $(grep -c 'gists -X POST -f description=team cluster -F public=false ' "$G/rest.log")" "box-a 1"
ok "with its peer ID, the public part of its key, which only it can read" "$(jq -r '.[0].peer' "$G/gists/$gist" | cut -c1-4) $(ls -l "$M/box-a/state/team/cluster/key" | cut -c1-10)" "12D3 -rw-------"
# The socket comes right after the daemon's lock, before its members list: waited for, as the board below.
waits 20 test -S "$M/box-a/state/team/cluster/daemon.sock"
ok "the socket the commands reach it on is the user's alone" "$(ls -l "$M/box-a/state/team/cluster/daemon.sock" | cut -c1-10)" "srw-------"
waits 20 test -f "$M/box-a/state/team/repos/test_repo/board.json"
ok "it runs the cycle of a repository with a session here, in its main checkout" "$([ -f "$M/box-a/state/team/repos/test_repo/board.json" ] && echo yes || echo no) $(cat "$M/box-a/state/team/repos/test_repo/dispatcher.version" 2>/dev/null)" "yes dev"
ok "team daemon status says it runs" "$(as_machine box-a team daemon status | cut -d' ' -f1)" "running"
out=$(as_machine box-a env TEAM_PORT=0 TEAM_MDNS=off team daemon 2>&1); code=$?
ok "a second daemon on a machine is refused" "$code | $(printf '%s' "$out" | grep -c '^the daemon already runs on this machine (pid [0-9]*)$')" "1 | 1"
a=$(addr box-a)
# box-b has an Intel GPU, as the i915 driver tells of it: its time in RC6, its idle state, standing still, so busy
# all the time.
mkdir -p "$M/box-b/drm/card0/gt/gt0"
echo 123456 >"$M/box-b/drm/card0/gt/gt0/rc6_residency_ms"
start_daemon box-b "$a"
waits 20 eval 'dlog box-b | grep -q " listening on "'
start_daemon box-c "$a,$(addr box-b)"
waits 90 all_hear
ok "each machine hears the two others, on" "$(all_hear && echo yes || echo no) $(jq -r '[.[].machine] | sort | join(" ")' "$G/gists/$gist")" "yes box-a box-b box-c"
sched=$(view box-a '.scheduler')
lowest=$(view box-a '.members | min_by(.peer) | .machine')
ok "they agree on the scheduler: the machine with the lowest peer ID" "$(view box-b .scheduler) $(view box-c .scheduler) $sched" "$lowest $lowest $lowest"
ok "none of the others runs a repository's cycle: none has a session" "$(ls "$M/box-b/state/team/repos" "$M/box-c/state/team/repos" 2>/dev/null | grep -c test_repo)" "0"
# box-b's GPU from its second reading on: waited for.
waits 30 eval 'as_machine box-b team cluster list | grep "^box-b " | grep -q GPU'
out=$(as_machine box-b team cluster list); code=$?
ok "team cluster list: every machine, on, this one marked" "$code | $(printf '%s\n' "$out" | awk '{print $1, $2}' | tr '\n' '|') $(printf '%s\n' "$out" | grep '^box-b ' | grep -c ' here')" "0 | box-a on|box-b on|box-c on| 1"
ok "team cluster list: box-a's GPU and VRAM after its CPU and RAM, from its presence; only CPU and RAM for box-c, which has no GPU" "$(printf '%s\n' "$out" | grep '^box-a ' | grep -c 'CPU [0-9]*% · RAM [0-9]*% · GPU 41% · VRAM 25%  ') $(printf '%s\n' "$out" | grep '^box-c ' | grep -c 'CPU [0-9]*% · RAM [0-9]*%  ') $(printf '%s\n' "$out" | grep '^box-c ' | grep -c 'GPU')" "1 1 0"
ok "team cluster list: box-b's Intel GPU after its CPU and RAM, busy all the time, and no VRAM, as it has no video memory of its own" "$(printf '%s\n' "$out" | grep '^box-b ' | grep -c 'CPU [0-9]*% · RAM [0-9]*% · GPU 100%  ') $(printf '%s\n' "$out" | grep '^box-b ' | grep -c 'VRAM')" "1 0"

# A restart of the daemon of a machine that does not schedule (rs), as an update does it: a SIGTERM during its cycle,
# while its read of the members list takes 3 seconds (slow-<machine>).
rs=box-c
[ "$sched" != box-c ] || rs=box-b
rsc="$M/$rs/state/team/cluster"
echo 3 >"$G/slow-$rs"
waits 20 test -s "$G/slow-$rs.reads"
rpid=$(cat "$rsc/daemon.pid")
kill -TERM "$rpid"
out=$(as_machine "$rs" team agents 2>&1); code=$?
ok "a daemon told to stop answers until it ends: team agents during its stop lists the three machines" "$code $(kill -0 "$rpid" 2>/dev/null && echo alive) $(printf '%s\n' "$out" | grep -c '^box-[abc] ')" "0 alive 3"
# A daemon of an older version closes its socket at the signal: its process lives on, without it.
rm -f "$rsc/daemon.sock"
ok "team daemon status: stopping, while the daemon's process lives without its socket" "$(as_machine "$rs" team daemon status) $(kill -0 "$rpid" 2>/dev/null && echo alive)" "stopping (pid $rpid, team dev) alive"
# team agents meanwhile, in the background: it waits for the daemon started again.
as_machine "$rs" team agents >"$T/restart.out" 2>"$T/restart.err" &
ag=$!
waits 10 eval '! kill -0 "$rpid" 2>/dev/null'
ok "the daemon ends within seconds of the signal" "$(kill -0 "$rpid" 2>/dev/null && echo alive || echo ended)" "ended"
rm -f "$G/slow-$rs" "$G/slow-$rs.reads"
start_daemon "$rs" "$a"
wait "$ag"
code=$?
ok "team agents during a restart: said once that it waits, then the answer of the daemon started again" "$code | $(cat "$T/restart.err") | $(grep -c '^box-[abc] ' "$T/restart.out")" "0 | the daemon is restarting on this machine: waiting for it (up to 60 seconds) | 3"
# Its first answer comes before it has heard the two others: they show as its previous daemon last wrote them.
ok "the daemon started again shows the two other machines on, as before its restart, never gone" "$(grep '^box-[abc] ' "$T/restart.out" | grep -v "^$rs " | awk '{print $1, $2}' | tr '\n' ' ')" "$(for m in box-a box-b box-c; do [ "$m" = "$rs" ] || printf '%s on ' "$m"; done)"
waits 90 all_hear
ok "after the restart, each machine hears the two others again" "$(all_hear && echo yes || echo no)" "yes"

# Three ready issues, in the queue at once: one on each machine, the least loaded first; each machine takes its own
# and starts its developer, the two without the repository in the checkout at the path box-a announces, which is
# box-a's own on this host. GitHub's take is the lock: a start
# that fails there is placed again, on another machine, and each issue ends with one take standing and one
# developer, on the machine it was placed on last.
printf '%s\n' \
	'{"number":71,"title":"Cluster one","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' \
	'{"number":72,"title":"Cluster two","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' \
	'{"number":73,"title":"Cluster three","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >"$G/queue.t" && decide 71 72 73 && mv "$G/queue.t" "$G/queue"
waits 60 dev_count 3
# starts: what the scheduler says of each issue's start, in its order: "<n> placed <machine>", and "<n> failed
# <machine>" when its start failed there.
starts() {
	dlog "$sched" | sed -n -e 's/.* scheduler: placed test\/repo#\(7[123]\) on \([a-z-]*\)$/\1 placed \2/p' \
		-e 's/.* scheduler: test\/repo#\(7[123]\) not started on \([a-z-]*\): .*/\1 failed \2/p'
}
# last_on <n>: the machine the issue was placed on last.
last_on() { starts | awk -v n="$1" '$1 == n && $2 == "placed" { m = $3 } END { print m }'; }
# placed_again: for each issue, yes when each of its placements after the first came after its start failed on the
# machine placed on before, went to a machine where none of its starts failed, and its last start did not fail.
placed_again() {
	starts | awk '
	$2 == "placed" {
		if (($1 in last) && fail[$1] != last[$1]) bad[$1] = 1
		if (index(failed[$1], " " $3 " ")) bad[$1] = 1
		last[$1] = $3; fail[$1] = ""
	}
	$2 == "failed" {
		if ($3 != last[$1] || fail[$1] != "") bad[$1] = 1
		fail[$1] = $3; failed[$1] = failed[$1] " " $3 " "
	}
	END { for (i = 71; i <= 73; i++) printf "%d:%s ", i, ((i in last) && !(i in bad) && fail[i] == "") ? "yes" : "no" }'
}
ok "the scheduler places the three issues at once, one on each machine" "$(starts | awk '$2 == "placed" && !seen[$1]++ { print $3 }' | sort | tr '\n' ' ')" "box-a box-b box-c "
took="" started="" want=""
for n in 71 72 73; do
	m=$(last_on "$n")
	took="$took$n:$(cat "$G/comments/$n".* 2>/dev/null | grep -c '^\*\*dispatcher · ')$(cat "$G/comments/$n".* 2>/dev/null | grep -c "^\*\*dispatcher · $m\*\* takes #$n$") "
	started="$started$n:$(for x in box-a box-b box-c; do devs "$x" | grep -qw "$n" && echo "$x"; done | paste -sd, -) "
	want="$want$n:${m:-none} "
done
ok "each issue ends with one take standing on GitHub, the take of team claim by the machine it was placed on last" "$took" "71:11 72:11 73:11 "
ok "and with one developer, started on that machine" "$started" "$want"
ok "with the trust on that checkout, no machine lists test/repo without workspace trust" "$(view "$sched" '[.members[].presence.untrusted[]?] | length') $(view "$sched" '[.members[].no_trust[]?] | length')" "0 0"
# What the boards read of the other machines: each developer's session in its machine's presence, with its stage
# and since when it is in its state.
presenced() { view "$sched" '[.members[].presence.repos[]? | select(.repo == "test/repo") | .sessions[] | select(.role == "dev") | "\(.issue) \(.stage) \(.since | tostring | test("^[0-9]{10}$"))"] | sort | join(",")'; }
waits 30 eval '[ "$(presenced)" = "71 in progress true,72 in progress true,73 in progress true" ]'
ok "each developer in its machine's presence, with its stage and since when, for the boards" "$(presenced)" "71 in progress true,72 in progress true,73 in progress true"
# Taken, each issue is In progress on GitHub: out of the queue.
jq -c 'if .number == 71 or .number == 72 or .number == 73 then .status = {"name": "In progress", "category": {"key": "started"}} else . end' "$G/queue" >"$G/queue.t" && mv "$G/queue.t" "$G/queue"
ok "every machine keeps the path of the repository its tech lead's machine announces" "$(for m in box-a box-b box-c; do view "$m" '.repos["test/repo"] | "\(.root) \(.tech_lead)"'; done | sort -u)" "$M/box-a/repo true"
ok "a machine without the repository starts its developers in the checkout at that path" "$(jq -r '[.[] | select(.id | test("^bb")) | .cwd | sub("\\.worktrees/.*$"; "")] | unique | join(" ")' "$T/agents.json")" "$M/box-a/repo"
sleep 3
ok "an issue is placed once, again only after its start failed, on another machine" "$(placed_again)" "71:yes 72:yes 73:yes "

# Issue 84's developer does not start on the machine it is placed on first (bg-fails-84), as in a folder claude does
# not trust there. GitHub's queue follows the issue's status (live-status): taken, In progress; given back, Todo.
git -C "$ROOT" push -q origin "main:refs/heads/84-cluster"
printf '84-cluster\thttps://x\n' >"$G/develop-84"
touch "$G/live-status" "$T/bg-fails-84"
decide 84
echo '{"number":84,"title":"Cluster trust","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >>"$G/queue"
waits 60 eval 'for m in box-a box-b box-c; do devs "$m"; done | grep -qw 84'
failed_on=$(cat "$T/bg-failed-84" 2>/dev/null)
started_on=$(for m in box-a box-b box-c; do devs "$m" | grep -qw 84 && echo "$m"; done | paste -sd, -)
ok "a launch that fails on the machine the issue is placed on: the scheduler logs the launch's error" "$(dlog "$sched" | grep -c "scheduler: test/repo#84 not started on $failed_on: Workspace not trusted. Run \`claude\` in .*/84-cluster\$")" "1"
ok "that machine gives its take back, the reason what failed" "$(cat "$G/comments/84".* 2>/dev/null | grep -c "^\*\*dispatcher · $failed_on\*\* releases #84\$") $(cat "$G/comments/84".* 2>/dev/null | grep -c "^start failed on $failed_on: Workspace not trusted. Run \`claude\` in .*/84-cluster\$")" "1 1"
ok "the next cycle places it on another machine, which takes it and starts its developer" "$(dlog "$sched" | sed -n 's/.* scheduler: placed test\/repo#84 on \([a-z-]*\)$/\1/p' | tr '\n' ' ')| $([ -n "$failed_on" ] && [ -n "$started_on" ] && [ "$started_on" != "$failed_on" ] && echo another) $(cd "$ROOT" && team claim who 84)" "$failed_on $started_on | another $started_on"
jq -c 'if .number == 84 then .status = {"name": "In progress", "category": {"key": "started"}} else . end' "$G/queue" >"$G/queue.t" && mv "$G/queue.t" "$G/queue"
rm -f "$G/live-status" "$T/bg-fails-84" "$T/bg-failed-84" "$G/develop-84"

# A machine paused gets no new issue from the scheduler: the queue's placements skip it. A start the user forces
# on it (team start-dev --on) starts its developer there all the same, while it stays paused.
# load_of <machine>: its developers, reviewers and QA agents in its presence, as the scheduler sees them.
load_of() { view "$sched" "[.members[] | select(.machine == \"$1\") | .presence.repos[]? | .sessions[]? | select(.role == \"dev\" or .role == \"review\" or .role == \"qa\")] | length"; }
waits 30 eval '[ "$(for m in box-a box-b box-c; do load_of "$m"; done | awk "{ n += \$1 } END { print n }")" = 4 ]'
# The machine paused is one of the two lightest: one developer, the two others one and two (#84's). Of two issues
# queued while it is paused, the first goes to the other one with one, the second to either of the two with two:
# on, the paused one would have taken it, the lightest.
pz=$(for m in box-c box-b box-a; do echo "$(load_of "$m") $m"; done | sort -s -n -k1,1 | head -1 | cut -d' ' -f2)
by=box-a
[ "$pz" != box-a ] || by=box-b
ok "the machine to pause is one of the two lightest: one developer, the two others one and two" "$(load_of "$pz") | $(for m in box-a box-b box-c; do [ "$m" = "$pz" ] || load_of "$m"; done | sort -n | tr '\n' ' ')" "1 | 1 2 "
out=$(as_machine "$by" team cluster pause "$pz"); code=$?
ok "team cluster pause <machine>: told over the network" "$code | $out" "0 | $pz is paused: it gets no new issue from the scheduler (team start-dev --on still starts one there), its sessions finish their work"
# seen_paused: every machine sees it paused.
seen_paused() { for m in box-a box-b box-c; do [ "$(status_of "$m" "$pz")" = paused ] || return 1; done; }
waits 15 seen_paused
ok "every machine sees it paused, and it stays paused across a restart" "$(for m in box-a box-b box-c; do status_of "$m" "$pz"; done | tr '\n' ' ')$([ -f "$M/$pz/state/team/cluster/paused" ] && echo kept || echo lost)" "paused paused paused kept"
for n in 67 68; do
	git -C "$ROOT" push -q origin "main:refs/heads/$n-cluster"
	printf '%s-cluster\thttps://x\n' "$n" >"$G/develop-$n"
done
decide 67 68
# Both in the queue at once, for one round of the scheduler to place them together.
{
	cat "$G/queue"
	printf '%s\n' \
		'{"number":67,"title":"Paused one","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' \
		'{"number":68,"title":"Paused two","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}'
} >"$G/queue.t" && mv "$G/queue.t" "$G/queue"
# have_devs <n>...: each of those issues has a developer on one of the machines.
have_devs() { for n in "$@"; do for m in box-a box-b box-c; do devs "$m"; done | grep -qw "$n" || return 1; done; }
waits 60 have_devs 67 68
ok "the queue's placements skip the paused machine: both issues are placed on, and started by, the two others" "$(dlog "$sched" | sed -n 's/.* scheduler: placed test\/repo#6[78] on \([a-z-]*\)$/\1/p' | grep -cx "$pz") $(devs "$pz" | tr ' ' '\n' | grep -c '^6[78]$') $(for m in box-a box-b box-c; do [ "$m" = "$pz" ] || devs "$m"; done | tr ' ' '\n' | grep -c '^6[78]$')" "0 0 2"
jq -c 'if .number == 67 or .number == 68 then .status = {"name": "In progress", "category": {"key": "started"}} else . end' "$G/queue" >"$G/queue.t" && mv "$G/queue.t" "$G/queue"
out=$(cd "$ROOT" && as_machine "$by" team start-dev 74 --on "$pz" 2>&1); code=$?
waits 30 eval 'devs "$pz" | grep -qw 74'
ok "team start-dev --on a paused machine starts its developer there at once, ahead of the queue, not workable" "$code | $(printf '%s\n' "$out" | grep -c "^#74 started on $pz: ") $(devs "$pz" | tr ' ' '\n' | grep -c '^74$') $(jq -r '[.[] | select(.issue == "74")] | length' "$M/$by/state/team/cluster/starts.json" 2>/dev/null || echo 0)" "0 | 1 1 0"
ok "placed there as asked, by the scheduler, and the machine stays paused" "$(dlog "$sched" | grep -c "scheduler: placed test/repo#74 on $pz, as asked\$") $(status_of "$sched" "$pz")" "1 paused"
out=$(as_machine "$pz" team cluster resume); code=$?
ok "team cluster resume: this machine is on again" "$code | $out" "0 | $pz is on again: it gets new issues"
# The scheduler sees #74's developer live on it: listed at once, it counts as dead until its machine's next cycle
# reads its account's agent list.
waits 30 eval '[ "$(view "$sched" "[.members[] | select(.machine == \"$pz\") | .presence.repos[].sessions[] | select(.role == \"dev\" and .issue == \"74\" and (.dead | not))] | length")" = 1 ]'
out=$(cd "$ROOT" && as_machine box-b team start-dev 74 2>&1); code=$?
ok "a start of an issue with a developer is refused, wherever it runs" "$code | $out" "1 | #74 already has a developer, on $pz"

# A tech lead of test/repo on a machine that is not the scheduler's, in its checkout at the same path: whichever
# machine has the lowest peer ID (random keys) and dies next, a tech lead of it stays on, for the scheduler to read
# its queue.
tl2=box-b
[ "$sched" != box-b ] || tl2=box-c
TLB=11111111-0000-0000-0000-00000000000b
(cd "$M/box-a/repo" && as_machine "$tl2" team role "$TLB" tech-lead >/dev/null)
waits 30 eval '[ "$(view "$sched" "[.members[] | select(.machine == \"$tl2\") | .presence.repos[] | select(.repo == \"test/repo\") | .tech_lead] | any")" = true ]'
ok "a tech lead registered in a machine's checkout: its presence says so" "$(view "$sched" "[.members[] | select(.machine == \"$tl2\") | .presence.repos[] | select(.repo == \"test/repo\") | .tech_lead] | any")" "true"

# The scheduler's machine dies: the others see it gone, keep its issues on it, and the next lowest peer ID
# schedules.
spid=$(cat "$M/$sched/state/team/cluster/daemon.pid")
kill -9 "$spid"
m1="" m2=""
for m in box-a box-b box-c; do
	[ "$m" != "$sched" ] || continue
	if [ -z "$m1" ]; then m1=$m; else m2=$m; fi
done
waits 45 eval '[ "$(status_of "$m1" "$sched")" = gone ] && [ "$(status_of "$m2" "$sched")" = gone ]'
ok "the machine killed is gone for the others" "$(status_of "$m1" "$sched") $(status_of "$m2" "$sched")" "gone gone"
ok "the others stay on for each other" "$(status_of "$m1" "$m2") $(status_of "$m2" "$m1")" "on on"
next=$(view "$m1" "[.members[] | select(.status != \"gone\")] | min_by(.peer) | .machine")
ok "the scheduler moves to the lowest peer ID left" "$(view "$m1" .scheduler) $(view "$m2" .scheduler)" "$next $next"
ok "the machine gone keeps its issues: no other takes them over" "$(as_machine "$m1" team cluster list | grep "^$sched " | grep -c 'gone since') $(view "$m1" "[.members[] | select(.machine == \"$sched\") | .issues[] | sub(\"repo#\"; \"\")] | sort | join(\" \")") $(dlog "$next" | grep -c 'scheduler: placed ')" "1 $(devs "$sched")0"
# A takeover: the user releases one of its issues, Todo again on GitHub; the scheduler places it on a machine that
# is on, which takes it and starts its developer.
n=$(devs "$sched" | tr ' ' '\n' | grep -m1 '^7[123]$')
(cd "$ROOT" && CLAUDE_CODE_SESSION_ID=$TL1 team claim release "$n" "takeover: the machine is off" >/dev/null)
jq -c --argjson n "$n" 'if .number == $n then .status = {"name": "Todo", "category": {"key": "unstarted"}} else . end' "$G/queue" >"$G/queue.t" && mv "$G/queue.t" "$G/queue"
waits 60 eval 'devs "$m1" | grep -qw "$n" || devs "$m2" | grep -qw "$n"'
to=$(dlog "$next" | sed -n "s/.* scheduler: placed test\/repo#$n on \([a-z-]*\)\$/\1/p" | tail -1)
ok "a takeover: the issue released from the machine gone is placed on one that is on, which takes it and starts its developer" "$([ -n "$to" ] && [ "$to" != "$sched" ] && echo on) $(cat "$G/comments/$n".* 2>/dev/null | grep -c "^\*\*dispatcher · $to\*\* takes #$n\$") $(devs "$to" | tr ' ' '\n' | grep -c "^$n\$")" "on 1 1"
for m in box-a box-b box-c; do
	p=$(cat "$M/$m/state/team/cluster/daemon.pid" 2>/dev/null)
	[ -z "$p" ] || kill "$p" 2>/dev/null
done
for m in box-a box-b box-c; do
	p=$(cat "$M/$m/pid")
	waits 10 eval '! kill -0 "$p" 2>/dev/null'
done
ok "a daemon stops on a signal" "$(for m in box-a box-b box-c; do kill -0 "$(cat "$M/$m/pid")" 2>/dev/null && echo alive; done | wc -l | tr -d ' ')" "0"
dump_logs "$failed_before" box-a box-b box-c
printf '%s\n' "$saved_queue" >"$G/queue"
printf '%s\n' "$saved_agents" >"$T/agents.json"
rm -f "$T/bg-unique" "$G"/develop-7* "$G"/develop-6[78]

echo "== team daemon: a comment to a session of another machine wakes it at once, nudged"
# box-d has the developer of #75, box-e the tech lead, each in its clone of test/repo, both live; their minute is 5
# minutes long, so before it only a nudge has a comment read. The fake GitHub lists the comments written on #75.
saved_queue=$(cat "$G/queue")
: >"$G/queue"
echo 75 >"$G/live-comments"
failed_before=$fail
TLE=11111111-0000-0000-0000-00000000000e
DVD=22222222-0000-0000-0000-000000000d75
for m in box-d box-e; do
	mkdir -p "$M/$m"
	git clone -q "$T/test/repo.git" "$M/$m/repo"
done
(cd "$M/box-e/repo" && as_machine box-e team role "$TLE" tech-lead >/dev/null)
(cd "$M/box-d/repo" && as_machine box-d team role "$DVD" dev 75 75-nudge >/dev/null)
date +%s >"$M/box-e/state/team/sessions/$TLE/alive"
date +%s >"$M/box-d/state/team/sessions/$DVD/alive"
# as_session <machine> <session> <command...>: the command in that session, in that machine's clone.
as_session() {
	m=$1 sid=$2
	shift 2
	(cd "$M/$m/repo" && as_machine "$m" env CLAUDE_CODE_SESSION_ID="$sid" "$@")
}
# lists <machine> <of> <address>: that machine sees the other one has that session of test/repo.
lists() { [ "$(view "$1" "[.members[] | select(.machine == \"$2\") | .presence.repos[]? | select(.repo == \"test/repo\") | .addresses[]?] | any(. == \"$3\")")" = true ]; }
# wake_of <machine> <session>: the wake lines of that session, without their time.
wake_of() { cut -f2- "$M/$1/state/team/sessions/$2/wake" 2>/dev/null; }
# read_once <machine>: that machine's cycle of test/repo has run once, at its daemon's start, and ended.
read_once() { [ -f "$M/$1/state/team/repos/test_repo/comments.since" ] && [ ! -d "$M/$1/state/team/repos/test_repo/dispatch.lock" ]; }
# link_of_last: the link of the last comment written on #75.
link_of_last() { f=$(ls -t "$G/comments/75."* | head -1) && echo "https://github.com/test/repo/issues/75#issuecomment-${f##*.}"; }
# A daemon reads the members list when it starts, then at each minute: box-d joins it once first, so each one lets
# the other in from its start.
start_daemon box-d
waits 20 eval 'dlog box-d | grep -q "on the members list as box-d"'
kill "$(cat "$M/box-d/state/team/cluster/daemon.pid")"
p=$(cat "$M/box-d/pid")
waits 10 eval '! kill -0 "$p" 2>/dev/null'
start_daemon box-e "" 300
waits 20 eval 'dlog box-e | grep -q " listening on "'
start_daemon box-d "$(addr box-e)" 300
waits 60 eval 'lists box-d box-e "tech lead" && lists box-e box-d "dev #75" && read_once box-d && read_once box-e'
ok "each machine's presence names its sessions, where the nudges for them go" "$(lists box-d box-e 'tech lead' && echo yes) $(lists box-e box-d 'dev #75' && echo yes)" "yes yes"
# team messages -f --nudges on box-e, from now on: what its daemon reads, and the nudges it gets.
XDG_STATE_HOME="$M/box-e/state" XDG_DATA_HOME="$M/box-e/data" TEAM_MACHINE=box-e team messages -f --nudges >"$M/box-e/follow.out" 2>&1 &
fol=$!
sleep 1.5

# team agents, on either machine: both machines, each with its sessions not done, their state and stage as the
# board names them, read from the presences; the three machines of the section before, still on the members list and
# never heard by these two, gone, with no session. The developer waits on the tech lead, testing.
as_session box-d "$DVD" team stage testing >/dev/null
as_session box-d "$DVD" team status others "the tech lead" >/dev/null
# agents_of <machine>: what team agents prints there, one line each, its spaces squeezed, without the machines'
# since and the sessions' ages.
agents_of() { as_machine "$1" team agents | sed 's/ since [0-9:]*$//' | tr -s ' ' | sed 's/ [0-9][0-9hm]*$//' | tr '\n' '|'; }
want_agents="box-a gone|box-b gone|box-c gone|box-d on| test/repo dev #75 waiting on others testing|box-e on| test/repo tech lead working|"
waits 30 eval '[ "$(agents_of box-d)" = "$want_agents" ] && [ "$(agents_of box-e)" = "$want_agents" ]'
ok "team agents, on either machine: every machine and its sessions not done, with their state and stage as the board names them" "$(agents_of box-d) $(agents_of box-e)" "$want_agents $want_agents"
ok "each machine with its status as team cluster list writes it, each session with how long it has been in its state" "$(as_machine box-e team agents | grep -c '^box-d  on since [0-9][0-9]:[0-9][0-9]$') $(as_machine box-e team agents | grep -c '^  test/repo  dev #75    waiting on others  testing   *[0-9][0-9]*m$')" "1 1"
as_session box-d "$DVD" team stage in progress >/dev/null
as_session box-d "$DVD" team status working starting >/dev/null

out=$(echo "Su quale porta ascolta il servizio 75?" | as_session box-d "$DVD" team comment 75 "tech lead"); code=$?
link=$(link_of_last)
ok "a developer's comment to the tech lead of another machine: a GitHub comment, its link only printed" "$code | $out | $(head -1 "$G/comments/75.${link##*-}")" "0 | $link | **dev #75 → tech lead**"
waits 10 eval 'wake_of box-e "$TLE" | grep -q "porta ascolta"'
ok "nudged, the tech lead's machine reads it at once: woken within seconds, long before its 5-minute cycle" "$(wake_of box-e "$TLE")" "dev #75 on #75${tab}Su quale porta ascolta il servizio 75?${tab}$link"
waits 5 eval 'dlog box-d | grep -q "nudge for tech lead of test/repo#75 to box-e: "'
ok "the daemon that sent the nudge logs where it went, the one that got it what it does" "$(dlog box-d | grep -c '^.* nudge for tech lead of test/repo#75 to box-e: box-e reads the comments of test/repo$') $(dlog box-e | grep -c '^.* nudge for test/repo#75 from box-d: box-e reads the comments of test/repo$')" "1 1"
# untimed <lines>: the lines without their time, `<date> <time> · `.
untimed() { printf '%s\n' "$1" | sed 's/^[0-9]\{4\}-[0-9][0-9]-[0-9][0-9] [0-9][0-9]:[0-9][0-9]:[0-9][0-9] · //'; }
waits 10 eval 'grep -q "porta ascolta" "$M/box-e/follow.out" && grep -q " · nudge · " "$M/box-e/follow.out"'
ok "team messages -f --nudges: the message as soon as the nudge has it read, with who writes to whom, and the nudge (in the order they came)" \
	"$(untimed "$(cat "$M/box-e/follow.out")" | sort)" "nudge · test/repo#75 from box-d: box-e reads the comments of test/repo
test/repo#75 · dev #75 → tech lead · Su quale porta ascolta il servizio 75? · $link"
kill "$fol" 2>/dev/null
waits 10 eval '! kill -0 "$fol" 2>/dev/null'
ok "-f ends on a signal" "$(kill -0 "$fol" 2>/dev/null && echo running || echo ended)" "ended"
fol=""

out=$(echo "La 4000" | as_session box-e "$TLE" team comment 75 dev)
link=$(link_of_last)
waits 10 eval 'wake_of box-d "$DVD" | grep -q "La 4000"'
# Its link first: then what team comment says of a developer with no session on this machine.
ok "the tech lead's answer wakes the developer of the other machine within seconds" "$(printf '%s\n' "$out" | head -1) | $(wake_of box-d "$DVD")" "$link | tech lead on #75${tab}La 4000${tab}$link"
ok "team comment says where it runs, from the cluster's presence: no machine took #75, and it is read there all the same" "$(printf '%s\n' "$out" | sed -n 2p) | $(ls "$G/comments" | grep '^75\.' | xargs -I{} head -1 "$G/comments/{}" | grep -c 'takes #75')" "NOT READ HERE: no developer session of #75 on this machine; its developer runs on box-d, whose daemon delivers it there. | 0"

: >"$M/box-d/state/team/sessions/$DVD/wake"
printf 'Nota per il registro\n' | as_session box-e "$TLE" team note 75 >/dev/null
link=$(link_of_last)
waits 10 eval 'wake_of box-d "$DVD" | grep -q "Nota per il registro"'
ok "a note for the record wakes the issue's developer on the other machine within seconds" "$(wake_of box-d "$DVD")" "tech lead on #75${tab}Nota per il registro${tab}$link${tab}note"

# Two comments 3 seconds apart: the tech lead's technical decisions, then its --fyi to the developer about them.
: >"$M/box-d/state/team/sessions/$DVD/wake"
printf '## Technical decisions\n1. La porta è la 4000\n' | as_session box-e "$TLE" team note 75 >/dev/null
decisions=$(link_of_last)
sleep 3
printf 'Le decisioni sono nel commento sopra\n' | as_session box-e "$TLE" team comment 75 dev --fyi >/dev/null
fyi=$(link_of_last)
waits 10 eval 'wake_of box-d "$DVD" | grep -q "commento sopra"'
ok "two comments written 3 seconds apart reach the developer on the other machine within seconds, in order, each once" "$(wake_of box-d "$DVD")" "tech lead on #75${tab}## Technical decisions${tab}$decisions${tab}note
tech lead on #75${tab}Le decisioni sono nel commento sopra${tab}$fyi${tab}fyi"

# A question left in the developer's chat, which a cycle on box-d (run here by hand) posts to the tech lead. The
# developer is alive: its heartbeat, as its hooks module writes it.
: >"$M/box-e/state/team/sessions/$TLE/wake"
date +%s >"$M/box-d/state/team/sessions/$DVD/alive"
date +%s >"$M/box-d/state/team/sessions/$DVD/idle"
printf '%s\n%s\n%s\n%s\n' "$(($(date +%s) - 400))" "Quale porta uso?" 75 "Quale porta uso?" >"$M/box-d/state/team/sessions/$DVD/asked"
(cd "$M/box-d/repo" && as_machine box-d team dispatch >/dev/null 2>&1)
link=$(link_of_last)
waits 10 eval 'wake_of box-e "$TLE" | grep -q "own chat"'
ok "the question left in a chat, posted by the cycle, wakes the tech lead on the other machine within seconds" "$(head -1 "$G/comments/75.${link##*-}") | $(wake_of box-e "$TLE")" "**dev #75 → tech lead** | dev #75 on #75${tab}Asked in its own chat:${tab}$link"
rm -f "$M/box-d/state/team/sessions/$DVD/idle" "$M/box-d/state/team/sessions/$DVD/asked"*

# A QA agent of #76 on box-d whose session Claude Code ended (no heartbeat, no process, not in its agent list), its
# record not done: a cycle there marks it stuck, session ended, tells the tech lead, and team agents keeps listing
# it, with why, on either machine.
QAD=55555555-0000-0000-0000-000000000d76
(cd "$M/box-d/repo" && as_machine box-d team role "$QAD" qa 76 76-ended >/dev/null)
(cd "$M/box-d/repo" && as_machine box-d team dispatch >/dev/null 2>&1)
waits 30 eval 'as_machine box-e team agents | grep -q "qa #76 .*session ended"'
ok "a session whose Claude Code job ended, its record not done, stays in team agents: stuck, session ended" "$(for m in box-d box-e; do as_machine "$m" team agents | grep 'qa #76' | tr -s ' ' | sed 's/ [0-9][0-9hm]*$//'; done)" " test/repo qa #76 stuck QA session ended
 test/repo qa #76 stuck QA session ended"
ok "and the tech lead is told, from that machine" "$(head -1 "$G/comments/76."*) | $(sed -n 3p "$G/comments/76."*)" "**qa #76 → tech lead** | Written by the plugin, not by the agent: qa #76 is stuck on box-d, session ended."

# box-e's daemon stops: no nudge reaches it, and the cycle of its daemon, started again, wakes its tech lead.
: >"$M/box-e/state/team/sessions/$TLE/wake"
p=$(cat "$M/box-e/state/team/cluster/daemon.pid")
kill "$p"
waits 10 eval '! kill -0 "$p" 2>/dev/null'
out=$(echo "Ci sei?" | as_session box-d "$DVD" team comment 75 "tech lead"); code=$?
link=$(link_of_last)
sleep 3
ok "to a machine whose daemon stopped: the comment is written, its link only printed, and nobody is woken there" "$code | $out | $(wake_of box-e "$TLE" | wc -l | tr -d ' ')" "0 | $link | 0"
start_daemon box-e "$(addr box-d)" 300
waits 30 eval 'wake_of box-e "$TLE" | grep -q "Ci sei?"'
ok "started again, its daemon's cycle wakes the tech lead with it" "$(wake_of box-e "$TLE")" "dev #75 on #75${tab}Ci sei?${tab}$link"

# box-d's daemon stops: a comment written there goes to GitHub all the same, at once, its link only printed.
p=$(cat "$M/box-d/state/team/cluster/daemon.pid")
kill "$p"
waits 10 eval '! kill -0 "$p" 2>/dev/null'
t0=$(date +%s)
out=$(echo "Daemon fermo" | as_session box-d "$DVD" team comment 75 "tech lead" 2>&1); code=$?
ok "with the daemon down, team comment prints the comment's link only, and does not wait" "$code | $out | $(($(date +%s) - t0 <= 2))" "0 | $(link_of_last) | 1"
for m in box-d box-e; do
	p=$(cat "$M/$m/state/team/cluster/daemon.pid" 2>/dev/null)
	[ -z "$p" ] || kill "$p" 2>/dev/null
done
for m in box-d box-e; do
	p=$(cat "$M/$m/pid")
	waits 10 eval '! kill -0 "$p" 2>/dev/null'
done
dump_logs "$failed_before" box-d box-e
printf '%s\n' "$saved_queue" >"$G/queue"
rm -f "$G/live-comments"

echo "== team messages: the team's messages from GitHub, live as the daemon reads them, and the nudges"
# box-d and box-e as the section before left them, their daemons stopped: the developer of #75 on box-d, the tech
# lead on box-e, the comments written on #75 on the fake GitHub, and the nudges in their daemons' logs.
saved_queue=$(cat "$G/queue")
: >"$G/queue"
echo 75 >"$G/live-comments"
failed_before=$fail
# links_75: the links of the comments written on #75, in the order they were written.
links_75() { for f in "$G/comments/75."*; do echo "${f##*.}"; done | sort -n | sed 's|^|https://github.com/test/repo/issues/75#issuecomment-|'; }
out=$(as_machine box-e team messages); code=$?
ok "team messages: every comment of the repositories of this machine in the last 24 hours, from GitHub, oldest first" "$code | $(printf '%s\n' "$out" | sed 's/.* · //')" "0 | $(links_75)"
ok "each with its time, its repository and issue, who writes to whom from the team's header, its first line; a note as its signer's" \
	"$(printf '%s\n' "$out" | head -3 | grep -c '^[0-9]\{4\}-[0-9][0-9]-[0-9][0-9] [0-9][0-9]:[0-9][0-9]:[0-9][0-9] · ') | $(untimed "$out" | head -3 | sed 's/ · https:.*//' | paste -sd'|' -)" \
	"3 | test/repo#75 · dev #75 → tech lead · Su quale porta ascolta il servizio 75?|test/repo#75 · tech lead → dev #75 · La 4000|test/repo#75 · tech lead (note) · Nota per il registro"
out=$(as_machine box-z team messages); code=$?
ok "on a machine with no session of any repository: it says so" "$code | $out" "0 | no repository has a session on this machine"
out=$(as_machine box-z team messages --repo test/repo --since 2h); code=$?
ok "--repo: that repository's, wherever it is worked on" "$code | $(printf '%s\n' "$out" | sed 's/.* · //')" "0 | $(links_75)"
out=$(as_machine box-z team messages --repo test/repo --since "$(date -u -d '+1 hour' +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -v+1H +%Y-%m-%dT%H:%M:%SZ)"); code=$?
ok "--since a date: none written after it" "$code | $out" "0 | "
out=$(as_machine box-z team messages --repo broken/repo 2>&1 >/dev/null); code=$?
ok "a repository whose comments cannot be read: it says which, and fails" "$code | $out" "1 | the comments of broken/repo cannot be read: HTTP 502: Bad Gateway"

out=$(as_machine box-d team messages --nudges); code=$?
# The nudge comes after the message it is for: in the same second as a later message, after that one too.
ok "--nudges: the nudges this machine's daemon sent, from its log, in their place by time, after the message they are for" \
	"$code | $(untimed "$out" | sed 's/ · https:.*//' | grep -F -e 'Su quale porta ascolta il servizio 75?' -e 'nudge · tech lead of test/repo#75 to box-e: ' | head -2)" "0 | test/repo#75 · dev #75 → tech lead · Su quale porta ascolta il servizio 75?
nudge · tech lead of test/repo#75 to box-e: box-e reads the comments of test/repo"
out=$(as_machine box-e team messages --nudges --repo broken/repo 2>/dev/null)
ok "--nudges with --repo: only that repository's nudges" "$(printf '%s\n' "$out" | grep -c ' · nudge · ')" "0"
ok "without --nudges, the messages only" "$(as_machine box-d team messages | grep -c ' · nudge · ')" "0"

# -f with box-e's daemon alone, its minute 2 seconds long: a comment nobody nudges is printed once that minute
# reads it.
start_daemon box-e "" 2
waits 20 eval '[ "$(as_machine box-e team daemon status | cut -d" " -f1)" = running ]'
# kept_75: how many comments of #75 box-e's daemon keeps in messages.jsonl, and how many there are on GitHub.
kept_75() { echo "$(grep -c '"issue":"75"' "$M/box-e/state/team/messages.jsonl") $(ls "$G/comments/75."* | wc -l | tr -d ' ')"; }
waits 20 eval '[ "$(kept_75 | cut -d" " -f1)" = "$(kept_75 | cut -d" " -f2)" ]'
ok "the daemon keeps each comment it reads in messages.jsonl, once, the one written while it was stopped too" "$(kept_75 | awk '{print ($1 == $2) ? "all" : $1 " of " $2}') $(tail -1 "$M/box-e/state/team/messages.jsonl" | jq -r '.second // .first')" "all Daemon fermo"
XDG_STATE_HOME="$M/box-e/state" XDG_DATA_HOME="$M/box-e/data" TEAM_MACHINE=box-e team messages -f >"$M/box-e/follow.out" 2>&1 &
fol=$!
sleep 1.5
ok "team messages -f prints nothing read before it started" "$(cat "$M/box-e/follow.out")" ""
# The user writes on GitHub, nobody nudges: box-e's daemon reads it at its next minute.
printf 'Scritto sul web\n' >"$T/tmp/web"
gh api repos/test/repo/issues/75/comments -F body=@"$T/tmp/web" >/dev/null
link=$(link_of_last)
waits 10 eval 'grep -q "Scritto sul web" "$M/box-e/follow.out"'
sleep 3
ok "a comment written after it started: printed once the daemon reads it, within a minute, once; a comment with no header by its author's login" "$(untimed "$(cat "$M/box-e/follow.out")")" "test/repo#75 · tester · Scritto sul web · $link"
ok "messages.jsonl keeps it once, whatever minutes read the comments after it" "$(grep -c "\"link\":\"$link\"" "$M/box-e/state/team/messages.jsonl")" "1"
kill "$fol" 2>/dev/null
waits 10 eval '! kill -0 "$fol" 2>/dev/null'
fol=""
p=$(cat "$M/box-e/state/team/cluster/daemon.pid" 2>/dev/null)
[ -z "$p" ] || kill "$p" 2>/dev/null
p=$(cat "$M/box-e/pid")
waits 10 eval '! kill -0 "$p" 2>/dev/null'
out=$(as_machine box-e team messages -f 2>&1); code=$?
ok "-f with the daemon not running: it says so and ends" "$code | $out" "1 | the daemon does not run on this machine, so nothing is read: team daemon status says how it stands, team daemon start starts it"
out=$(as_machine box-e team messages -f --since 2h 2>&1); code=$?
ok "-f with --since: refused with the usage" "$code | $out" "2 | -f prints what the daemon reads from now on: no --since with it
usage: team messages [-f] [--repo <owner/name>] [--since <2h|3d|date>] [--nudges]"
dump_logs "$failed_before" box-e
printf '%s\n' "$saved_queue" >"$G/queue"
rm -f "$G/live-comments"

echo "== team daemon: a repository at the same path on every machine, its sessions on the account listed for its owner, with its workspace trust"
# box-f has a checkout of test/repo with its tech lead, box-g nothing of it; each has a home of its own, with its
# default account and an accounts file listing the owner test for ~/.claude-test, whose folder only box-g has, not
# logged in at first. An issue of test/repo waits while that account is ready nowhere, then while it has no
# workspace trust on box-g; once the command team cluster list gives for it ran on box-g, the issue is placed there,
# in the checkout at the path box-f announces, which is box-f's own on this host. With box-f's daemon stopped and
# its checkout moved away, box-g has no checkout at that path: a start asked for it waits, saying why, and is placed
# once that command ran again, which clones test/repo at that path.
failed_before=$fail
saved_queue=$(cat "$G/queue")
saved_agents=$(cat "$T/agents.json")
: >"$G/queue"
: >"$T/bg-accounts.log"
touch "$T/bg-unique"
for n in 76 77 78; do
	git -C "$ROOT" push -q origin "main:refs/heads/$n-cluster"
	printf '%s-cluster\thttps://x\n' "$n" >"$G/develop-$n"
done
for m in box-f box-g; do
	mkdir -p "$M/$m/home/.config/team" "$M/$m/home/.claude"
	echo '{"test": "~/.claude-test"}' >"$M/$m/home/.config/team/accounts.json"
done
mkdir -p "$M/box-g/home/.claude-test"
touch "$M/box-g/home/.claude-test/logged-out"
P="$M/box-f/repo"
git clone -q "$T/test/repo.git" "$P"
TLF=11111111-0000-0000-0000-00000000000f
(cd "$P" && as_machine box-f team role "$TLF" tech-lead >/dev/null)
out=$(as_machine box-g team accounts); code=$?
ok "team accounts: each owner listed, its account's folder, and why it is not ready here" "$code | $out | $(as_machine box-f team accounts)" "0 | test  ~/.claude-test  not ready: not logged in | test  ~/.claude-test  not ready: its folder does not exist"
decide 76
printf '%s\n' '{"number":76,"title":"Account one","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >"$G/queue"
born=$(date +%s)
start_daemon box-f
waits 20 eval 'dlog box-f | grep -q " listening on "'
start_daemon box-g "$(addr box-f)"
waits 60 eval 'hears box-f 2 && hears box-g 2'
ok "the two machines hear each other" "$(hears box-f 2 && hears box-g 2 && echo yes)" "yes"
# account_of <machine> <of> <folder>: how that machine sees the other one's account: ready, not ready, missing.
account_of() { view "$1" "[.members[] | select(.machine == \"$2\") | .presence.accounts[]? | select(.folder == \"$3\") | if .missing then \"missing\" elif .ready then \"ready\" else \"not ready\" end] | join(\" \")"; }
waits 30 eval '[ "$(view box-g ".repos[\"test/repo\"].root")" = "$P" ] && [ "$(account_of box-f box-g "~/.claude-test")" = "not ready" ]'
ok "each presence carries the accounts: the listed one, ready or not, and missing where its folder is" "$(account_of box-f box-g '~/.claude-test') | $(account_of box-g box-f '~/.claude-test') | $(view box-g "[.members[] | select(.machine == \"box-f\") | .presence.accounts[] | select(.folder == \"~/.claude-test\") | .owners[]] | join(\" \")")" "not ready | missing | test"
ok "box-g keeps the path box-f announces, its tech lead's" "$(view box-g '.repos["test/repo"] | "\(.root) \(.tech_lead)"')" "$P true"
sched=$(view box-f .scheduler)
# The scheduler runs its first round once it has heard the others for a presence expiry (30 seconds); then a few.
wait_s=$((born + 36 - $(date +%s)))
[ "$wait_s" -le 0 ] || sleep "$wait_s"
ok "an issue of a listed owner waits while its account is ready on no machine" "$(dlog "$sched" | grep -c 'placed test/repo#76') $(for m in box-f box-g; do devs "$m"; done | wc -w | tr -d ' ')" "0 0"
rm "$M/box-g/home/.claude-test/logged-out"
# untrusted_on <machine> <of>: the repositories that machine sees the other one list without workspace trust.
untrusted_on() { view "$1" "[.members[] | select(.machine == \"$2\") | .presence.untrusted[]?] | join(\" \")"; }
waits 30 eval '[ "$(account_of box-f box-g "~/.claude-test")" = ready ] && [ "$(untrusted_on box-f box-g)" = test/repo ]'
sleep 3
ok "ready on box-g, the account has no workspace trust there: box-g lists test/repo without it, and gets none of its issues" "$(account_of box-f box-g '~/.claude-test') $(untrusted_on box-f box-g) $(dlog "$sched" | grep -c 'placed test/repo#76') $(devs box-g | wc -w | tr -d ' ')" "ready test/repo 0 0"
ok "box-g's daemon log says why, once" "$(dlog box-g | grep -c "^.* test/repo: box-g gets none of its issues: no workspace trust on $P for the account ~/.claude-test\$")" "1"
cmd="[ -d $P ] || git clone git@github.com:test/repo.git $P; cd $P && CLAUDE_CONFIG_DIR=~/.claude-test claude"
out=$(as_machine box-f team cluster list); code=$?
ok "team cluster list: under box-g, the repository without workspace trust, and the command that gives it, run there" "$code | $(printf '%s\n' "$out" | grep -A1 '^box-g ' | tail -1)" "0 |   no trust on test/repo: $cmd"
# The user runs it on box-g: the checkout is there, nothing is cloned; Claude Code starts in it on that account, the
# user accepts the trust dialog and exits.
as_machine box-g env -u CLAUDE_CONFIG_DIR sh -c "$cmd" >/dev/null 2>&1
waits 60 eval 'devs box-g | grep -qw 76'
ok "the trust given, the issue is placed on box-g and its developer started" "$(jq -r --arg r "$P" '.projects[$r].hasTrustDialogAccepted' "$M/box-g/home/.claude-test/.claude.json" 2>/dev/null) $(dlog "$sched" | sed -n 's/.* scheduler: placed test\/repo#76 on \([a-z-]*\)$/\1/p' | sort -u | tr '\n' ' ')$(devs box-g)" "true box-g 76 "
ok "on that account, in the checkout at the path the cluster knows" "$(grep -c "^$M/box-g/home/.claude-test $P.worktrees/76-cluster\$" "$T/bg-accounts.log")" "1"
ok "box-g's daemon log says it has the trust" "$(dlog box-g | grep -c "^.* test/repo: box-g has the workspace trust on it\$")" "1"
out=$(as_machine box-g team accounts)
ok "team accounts: ready now" "$out" "test  ~/.claude-test  ready"
jq -c '.status = {"name": "In progress", "category": {"key": "started"}}' "$G/queue" >"$G/queue.t" && mv "$G/queue.t" "$G/queue"

# box-f's daemon stops and its checkout goes away: box-g still keeps the path, but has no checkout there, so no
# workspace trust on test/repo: a start asked for it waits, and says why.
p=$(cat "$M/box-f/state/team/cluster/daemon.pid")
kill "$p"
waits 10 eval '! kill -0 "$p" 2>/dev/null'
mv "$P" "$P.away"
waits 45 eval '[ "$(status_of box-g box-f)" = gone ]'
waits 30 eval '[ "$(untrusted_on box-g box-g)" = test/repo ]'
# A folder that is not a checkout at that path: box-g cannot host test/repo there, and lists it among those only,
# not among those without workspace trust too: there is nothing to trust until the path is a checkout.
# cannot_on <machine> <of>: the repositories that machine sees the other one list as those it cannot host.
cannot_on() { view "$1" "[.members[] | select(.machine == \"$2\") | .presence.cannot_host[]?] | join(\" \")"; }
mkdir -p "$P"
touch "$P/notes"
waits 30 eval '[ "$(cannot_on box-g box-g)" = test/repo ]'
out=$(as_machine box-g team cluster list)
ok "a folder that is not a checkout at the path: box-g lists test/repo among those it cannot host, not without workspace trust, and team cluster list gives no command for it" "$(cannot_on box-g box-g) | $(untrusted_on box-g box-g) | $(view box-g '[.members[] | select(.machine == "box-g") | .no_trust[]?] | length') | $(printf '%s\n' "$out" | awk '/^[^ ]/ { g = ($1 == "box-g") } g && /^  no trust on / { n++ } END { print n + 0 }')" "test/repo |  | 0 | 0"
rm -r "$P"
waits 30 eval '[ -z "$(cannot_on box-g box-g)" ] && [ "$(untrusted_on box-g box-g)" = test/repo ]'
ok "the folder gone, box-g can host test/repo at the path again, and lists it without workspace trust" "$(cannot_on box-g box-g) | $(untrusted_on box-g box-g)" " | test/repo"
out=$(cd "$ROOT" && as_machine box-g team start-dev 77 --on box-g 2>&1); code=$?
ok "team start-dev --on a machine without workspace trust on the repository waits, says why, and is kept" "$code | $out | $(jq -r '.[] | .repo + "#" + .issue + " on " + .on' "$M/box-g/state/team/cluster/starts.json" 2>/dev/null)" "0 | #77 waits for box-g: no workspace trust on test/repo for the account ~/.claude-test | test/repo#77 on box-g"
ok "box-g's daemon log says it has no checkout at that path" "$(dlog box-g | grep -c "^.* test/repo: box-g gets none of its issues: no checkout of it at $P\$")" "1"
out=$(as_machine box-g team cluster list)
ok "team cluster list gives box-g the same command" "$(printf '%s\n' "$out" | grep -A1 '^box-g ' | tail -1)" "  no trust on test/repo: $cmd"
# The user runs it on box-g: it clones test/repo over SSH at that path (from the local origin here), and Claude Code
# starts in it on that account.
as_machine box-g env -u CLAUDE_CONFIG_DIR GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.$T/test/repo.git.insteadOf" \
	GIT_CONFIG_VALUE_0="git@github.com:test/repo.git" sh -c "$cmd" >/dev/null 2>&1
waits 60 eval 'devs box-g | grep -qw 77'
ok "the command clones test/repo over SSH at the path the cluster knows, and the start waiting is placed there" "$(git -C "$P" remote get-url origin 2>/dev/null) $(grep -c "^$M/box-g/home/.claude-test $P.worktrees/77-cluster\$" "$T/bg-accounts.log") $(jq -r 'length' "$M/box-g/state/team/cluster/starts.json" 2>/dev/null)" "git@github.com:test/repo.git 1 0"

# box-g's accounts file goes wrong: the daemon goes by the last good one, which it keeps on disk, across a restart
# too. With no file, no owner is listed and no good one is kept; a file that is not valid then finds none, and
# box-g starts nothing, every account of it not ready, until the file is valid again.
good="$M/box-g/state/team/cluster/accounts.good.json"
# restart_g: box-g's daemon stopped and started again, alone, until the new one wrote cluster.json, which it does
# once it has read the accounts file (its ` listening on ` comes before that read). The file stays: the new daemon
# reads the paths it keeps; its `updated` newer than the stopped daemon's says the new one wrote it.
restart_g() {
	p=$(cat "$M/box-g/state/team/cluster/daemon.pid")
	kill "$p"
	waits 10 eval '! kill -0 "$p" 2>/dev/null'
	was=$(view box-g .updated)
	start_daemon box-g
	waits 30 eval '[ "$(view box-g .updated)" -gt "${was:-0}" ] 2>/dev/null'
}
ok "the daemon keeps the last good accounts file on disk" "$(jq -r .test "$good" 2>/dev/null)" "~/.claude-test"
echo '{"test": ' >"$M/box-g/home/.config/team/accounts.json"
waits 10 eval 'dlog box-g | grep -q "/team/accounts.json is not used, the last good one stays: "'
ok "a file that is not valid is not used: the last good one stays, and the log says why" "$(dlog box-g | grep -c "/team/accounts.json is not used, the last good one stays: ") $(account_of box-g box-g '~/.claude-test')" "1 ready"
restart_g
waits 20 eval '[ "$(account_of box-g box-g "~/.claude-test")" = ready ]'
ok "and across a restart, from the good one kept on disk" "$(account_of box-g box-g '~/.claude-test') $(view box-g "[.members[] | select(.machine == \"box-g\") | .presence.accounts[] | select(.folder == \"~/.claude-test\") | .owners[]] | join(\" \")")" "ready test"
rm "$M/box-g/home/.config/team/accounts.json"
# The daemon takes the good one away before it logs why: both are waited for.
waits 10 eval '[ ! -e "$good" ] && dlog box-g | grep -q "/team/accounts.json is gone: no owner is listed$"'
ok "with no accounts file, no owner is listed and no good one is kept, the log says so" "$([ -e "$good" ] && echo kept || echo none) $(account_of box-g box-g '~/.claude') $(dlog box-g | grep -c '/team/accounts.json is gone: no owner is listed$')" "none ready 1"
echo '{"test": ' >"$M/box-g/home/.config/team/accounts.json"
waits 20 eval 'dlog box-g | grep -q "box-g starts nothing until it is valid: "'
waits 20 eval '[ "$(account_of box-g box-g "~/.claude")" = "not ready" ]'
ok "with none known, the machine starts nothing, every account of it not ready, and the log says why" "$(dlog box-g | grep -c "box-g starts nothing until it is valid: .*/team/accounts.json is not valid, and no good one is known here: ") $(account_of box-g box-g '~/.claude') $(account_of box-g box-g '~/.claude-test')" "1 not ready "
alive_g=$(cat "$M/box-g/state/team/repos/test_repo/dispatcher.alive" 2>/dev/null)
sleep 3
ok "nor runs the cycles of its repositories, which start sessions" "$([ -n "$alive_g" ] && [ "$(cat "$M/box-g/state/team/repos/test_repo/dispatcher.alive")" = "$alive_g" ] && echo none)" "none"
out=$(cd "$ROOT" && as_machine box-g team start-dev 78 --on box-g 2>&1); code=$?
ok "a start asked for it waits" "$code | $out" "0 | #78 waits for box-g"
echo '{"test": "~/.claude-test"}' >"$M/box-g/home/.config/team/accounts.json"
waits 90 eval 'devs box-g | grep -qw 78'
ok "once the file is valid, the start is placed there, on the account it lists" "$(dlog box-g | grep -c '/team/accounts.json is used again$') $(grep -c "^$M/box-g/home/.claude-test $P.worktrees/78-cluster\$" "$T/bg-accounts.log") $(jq -r .test "$good" 2>/dev/null)" "1 1 ~/.claude-test"
for m in box-f box-g; do
	p=$(cat "$M/$m/state/team/cluster/daemon.pid" 2>/dev/null)
	[ -z "$p" ] || kill "$p" 2>/dev/null
done
for m in box-f box-g; do
	p=$(cat "$M/$m/pid")
	waits 10 eval '! kill -0 "$p" 2>/dev/null'
done
dump_logs "$failed_before" box-f box-g
printf '%s\n' "$saved_queue" >"$G/queue"
printf '%s\n' "$saved_agents" >"$T/agents.json"
rm -f "$T/bg-unique" "$G"/develop-7*

echo "== team daemon: the accounts' memory, kept in sync between the machines"
# box-h and box-i, each with a home of its own and its default account there, with the memory folder of one
# project. A memory written on one machine is on the other within seconds; changed on both while one daemon is
# stopped, the newer wins on both, the other beside it as a conflict file named after its machine; MEMORY.md
# merges; a removal reaches the other machine and does not come back.
failed_before=$fail
# mem <machine>: the memory folder of the project on that machine.
mem() { echo "$M/$1/home/.claude/projects/-src-repo/memory"; }
for m in box-h box-i; do mkdir -p "$(mem "$m")"; done
# put <machine> <file> <seconds ago> <text>: the memory file written on that machine, modified that long ago, in
# one move as Claude Code's own writes are.
put() {
	printf '%s\n' "$4" >"$T/tmp/put.md"
	touch -d "@$(($(date +%s) - $3))" "$T/tmp/put.md"
	mv "$T/tmp/put.md" "$(mem "$1")/$2"
}
start_daemon box-h
waits 20 eval 'dlog box-h | grep -q " listening on "'
start_daemon box-i "$(addr box-h)"
waits 60 eval 'hears box-h 2 && hears box-i 2'
put box-h user.md 600 "first"
put box-h old.md 600 "outdated"
put box-h MEMORY.md 600 "- [User](user.md)"
waits 20 eval '[ "$(cat "$(mem box-i)/MEMORY.md" "$(mem box-i)/user.md" "$(mem box-i)/old.md" 2>/dev/null)" = "$(printf -- "- [User](user.md)\nfirst\noutdated")" ]'
ok "a memory written on one machine is on the other within seconds, with its modification time" "$(cat "$(mem box-i)/user.md" 2>/dev/null) $([ "$(stat -c %Y "$(mem box-h)/user.md")" = "$(stat -c %Y "$(mem box-i)/user.md" 2>/dev/null)" ] && echo same)" "first same"

# box-i's daemon stops; user.md and MEMORY.md change on both machines, newer on box-i.
p=$(cat "$M/box-i/state/team/cluster/daemon.pid")
kill "$p"
waits 10 eval '! kill -0 "$p" 2>/dev/null'
put box-h user.md 120 "from h"
put box-h MEMORY.md 120 "$(printf -- '- [User](user.md)\n- [H](h.md)')"
put box-i user.md 60 "from i"
put box-i MEMORY.md 60 "$(printf -- '- [I](i.md)\n- [User](user.md)')"
sleep 2
start_daemon box-i "$(addr box-h)"
merged=$(printf -- '- [I](i.md)\n- [User](user.md)\n- [H](h.md)')
resolved() { [ "$(cat "$(mem "$1")/user.md" 2>/dev/null)" = "from i" ] && [ "$(cat "$(mem "$1")/user.conflict-box-h.md" 2>/dev/null)" = "from h" ] && [ "$(cat "$(mem "$1")/MEMORY.md" 2>/dev/null)" = "$merged" ]; }
waits 60 eval 'resolved box-h && resolved box-i'
ok "changed on both while apart: the newer wins on both, the other beside it as a conflict file named after its machine" "$(for m in box-h box-i; do cat "$(mem "$m")/user.md" "$(mem "$m")/user.conflict-box-h.md" 2>/dev/null | paste -sd, -; done | sort -u)" "from i,from h"
ok "MEMORY.md is never in conflict: the newer's lines, then the other's it lacks" "$(for m in box-h box-i; do cat "$(mem "$m")/MEMORY.md" 2>/dev/null | paste -sd, -; done | sort -u) $(ls "$(mem box-h)" "$(mem box-i)" | grep -c 'MEMORY.conflict')" "- [I](i.md),- [User](user.md),- [H](h.md) 0"
ok "the daemon that kept the newer says which file is the other" "$(cat "$M"/box-[hi]/state/team/cluster/daemon.log | grep -c 'memory: ~/.claude/-src-repo/user.md changed here and on box-h: the newer stays, the other is user.conflict-box-h.md$' | sed 's/^[1-9][0-9]*$/yes/')" "yes"

# In conflict again, box-h's version losing again, before its first conflict file was merged: the new one goes
# beside it, numbered, and the first is kept.
p=$(cat "$M/box-i/state/team/cluster/daemon.pid")
kill "$p"
waits 10 eval '! kill -0 "$p" 2>/dev/null'
put box-h user.md 50 "again h"
put box-i user.md 30 "again i"
sleep 2
start_daemon box-i "$(addr box-h)"
again() { [ "$(cat "$(mem "$1")/user.md" 2>/dev/null)" = "again i" ] && [ "$(cat "$(mem "$1")/user.conflict-box-h.2.md" 2>/dev/null)" = "again h" ]; }
waits 60 eval 'again box-h && again box-i'
ok "in conflict again before the first was merged: a numbered conflict file beside the first, which is kept" "$(for m in box-h box-i; do cat "$(mem "$m")/user.md" "$(mem "$m")/user.conflict-box-h.md" "$(mem "$m")/user.conflict-box-h.2.md" 2>/dev/null | paste -sd, -; done | sort -u)" "again i,from h,again h"

# A removal on box-h reaches box-i, and does not come back when box-i's daemon starts again.
rm "$(mem box-h)/old.md"
waits 20 eval '[ ! -e "$(mem box-i)/old.md" ]'
ok "a removal reaches the other machine within seconds" "$([ -e "$(mem box-i)/old.md" ] && echo there || echo gone)" "gone"
p=$(cat "$M/box-i/state/team/cluster/daemon.pid")
kill "$p"
waits 10 eval '! kill -0 "$p" 2>/dev/null'
start_daemon box-i "$(addr box-h)"
waits 60 eval 'hears box-h 2 && hears box-i 2'
sleep 3
ok "and does not come back" "$(ls "$(mem box-h)/old.md" "$(mem box-i)/old.md" 2>/dev/null | wc -l | tr -d ' ')" "0"
out=$(as_machine box-h team memory status); code=$?
ok "team memory status: each account, its memory folders, its last sync with each machine, its conflict files" "$code | $(printf '%s\n' "$out" | sed -n '1p;/^  memory/p;/^  conflict/p' | tr -s ' ' | paste -sd'|' -) | $(printf '%s\n' "$out" | grep -c '^  synced *box-i *[0-9]')" "0 | ~/.claude| memory -src-repo 4 files| conflict -src-repo/user.conflict-box-h.2.md| conflict -src-repo/user.conflict-box-h.md | 1"
for m in box-h box-i; do
	p=$(cat "$M/$m/state/team/cluster/daemon.pid" 2>/dev/null)
	[ -z "$p" ] || kill "$p" 2>/dev/null
done
for m in box-h box-i; do
	p=$(cat "$M/$m/pid")
	waits 10 eval '! kill -0 "$p" 2>/dev/null'
done
dump_logs "$failed_before" box-h box-i

echo "== a repository gh cannot resolve"
cd "$ROOT" || exit 1
touch "$G/repo-view-broken"
# What the state folder holds, every file and folder: a command that stops touches none of it.
before=$(cd "$T/state/team" && find . | sort)
stopped="the GitHub repository of $ROOT cannot be resolved (gh repo view failed): stopped before reading or writing any state"
# Each stops before it reads or writes any state.
for cmd in "team dispatch" "team start-dev 42" "team checkout-scheduler checkout-request --minutes 30" "team issue-status 42 in_review" "team review needed 42"; do
	# team and the command's name, then its arguments.
	# shellcheck disable=SC2086
	set -- $cmd
	out=$(CLAUDE_CODE_SESSION_ID=$DEV "$@" 2>&1 </dev/null); code=$?
	ok "$cmd stops with the error" "$code | $(printf '%s\n' "$out" | tail -1)" "1 | $1 $2: $stopped"
done
comments=$(ls "$G/comments" | wc -l)
out=$(echo "Una domanda" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" 2>&1); code=$?
ok "team comment stops with the error, and writes no comment" "$code | $(printf '%s\n' "$out" | tail -1) | $(ls "$G/comments" | wc -l)" "1 | team comment: $stopped | $comments"
ok "no repos// path is touched: the state folder is as it was" "$(cd "$T/state/team" && find . | sort)" "$before"
rm -f "$G/repo-view-broken"

echo "== a clone with no origin: no team's repository"
# The team's repository is the one origin names: a clone with remotes, none of them origin, has none.
git init -q -b main "$T/no-origin"
git -C "$T/no-origin" remote add upstream "$T/test/repo.git"
cd "$T/no-origin" || exit 1
stopped="$T/no-origin has no git remote origin, the team's repository: stopped before reading or writing any state"
for cmd in "team dispatch" "team start-dev 42" "team checkout-scheduler checkout-request --minutes 30" "team review needed 42"; do
	# shellcheck disable=SC2086
	set -- $cmd
	out=$(CLAUDE_CODE_SESSION_ID=$DEV "$@" 2>&1 </dev/null); code=$?
	ok "$cmd stops, saying so" "$code | $(printf '%s\n' "$out" | tail -1)" "1 | $1 $2: $stopped"
done
out=$(echo "Una domanda" | CLAUDE_CODE_SESSION_ID=$DEV team comment 42 "tech lead" 2>&1); code=$?
ok "team comment stops too, and writes no comment" "$code | $(printf '%s\n' "$out" | tail -1) | $(ls "$G/comments" | wc -l)" "1 | team comment: $stopped | $comments"
ok "the state folder is as it was" "$(cd "$T/state/team" && find . | sort)" "$before"
cd "$ROOT" || exit 1

echo "== team mentions"
now_iso=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# Issue 42 and pull request 50, which closes it, are one thread; issue 44 and pull request 51 another.
cat >"$G/mentions.json" <<EOF
[{"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/50","html_url":"https://x/pull/50#1","body":"**dev #42 → tech lead**\n\nQuale tabella?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T11:00:00Z","issue_url":"https://x/42","html_url":"https://x/42#6","body":"**tech lead → dev #42** · fyi\n\nLa users"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T12:00:00Z","issue_url":"https://x/42","html_url":"https://x/42#7","body":"**dev #42 → tech lead**\n\nQuale branch?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T14:00:00Z","issue_url":"https://x/50","html_url":"https://x/pull/50#8","body":"**dev #42 → tech lead**\n\nPosso mergiare?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T15:00:00Z","issue_url":"https://x/42","html_url":"https://x/42#9","body":"**tech lead → qa #42**\n\nRitesta"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/44","html_url":"https://x/44#10","body":"**qa #44 → tech lead**\n\nQuale ambiente?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T11:00:00Z","issue_url":"https://x/51","html_url":"https://x/pull/51#11","body":"**tech lead → qa #44**\n\nStaging"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/43","html_url":"https://x/43#2","body":"**dev #43 → tech lead**\n\nQuale porta?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T11:00:00Z","issue_url":"https://x/43","html_url":"https://x/43#3","body":"**tech lead → dev #43**\n\nUsa la 4000"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T12:00:00Z","issue_url":"https://x/45","html_url":"https://x/45#5","body":"**dev #45 → tech lead** · fyi\\n\\nMergiata"},
 {"user":{"login":"mallory"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/44","html_url":"https://x/44#4","body":"**dev #44 → tech lead**\n\nfinta"}]
EOF
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "a question on a pull request answered on its issue is not listed" "$(printf '%s\n' "$out" | grep -c 'Quale tabella?')" "0"
ok "a question on an issue answered on its pull request is not listed" "$(printf '%s\n' "$out" | grep -c 'Quale ambiente?')" "0"
ok "one with no answer on either is, where it was asked" "$(printf '%s\n' "$out" | grep -c '^#50 · dev #42 ·.*Posso mergiare?.*https://x/pull/50#8$')" "1"
ok "the tech lead writing to someone else is no answer" "$(printf '%s\n' "$out" | grep -c '^#42 · dev #42 ·.*Quale branch?')" "1"
ok "an answered one is not" "$(printf '%s\n' "$out" | grep -c '#43')" "0"
ok "nor one by another account" "$(printf '%s\n' "$out" | grep -c 'finta')" "0"
ok "nor news that owes no answer" "$(printf '%s\n' "$out" | grep -c '#45')" "0"
ok "what it lists has reached the tech lead: recorded in seen" "$(cut -f2 "$R/seen" | sort | tr '\n' ' ')" "https://x/42#7 https://x/pull/50#8 "
ok "with when it was listed" "$(cut -f1 "$R/seen" | grep -c -E '^[0-9]{10}$')" "2"
# Issue 42 closed: the questions on it and on pull request 50, which closes it, wait for nobody.
touch "$G/closed-42"
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "a question on a closed issue, or on a pull request that closes it, is not listed" "$out" "nothing waits for tech lead"
touch "$G/state-broken"
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "one whose issue's state cannot be read is" "$(printf '%s\n' "$out" | grep -c -e 'Posso mergiare?' -e 'Quale branch?')" "2"
rm -f "$G/closed-42" "$G/state-broken"

echo "== team mentions: a question is answered by a write to its asker after it, before or after it reached the tech lead"
epoch() { date -u -d "$1" +%s; }
# The second question reached the tech lead at 10:30 and again at 12:00; the third at 10:40, through a wake that
# came after the tech lead had answered it on its issue at 10:20, busy in a turn.
{
	printf '%s\t%s\n' "$(epoch 2026-11-24T09:00:00Z)" "https://x/40#1"
	printf '%s\t%s\n' "$(epoch 2026-11-24T10:30:00Z)" "https://x/46#21"
	printf '%s\t%s\n' "$(epoch 2026-11-24T12:00:00Z)" "https://x/46#21"
	printf '%s\t%s\n' "$(epoch 2026-11-24T10:40:00Z)" "https://x/48#40"
} >"$R/seen"
cat >"$G/mentions.json" <<'EOF'
[{"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/46","html_url":"https://x/46#20","body":"**dev #46 → tech lead**\n\nPrima domanda?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:10:00Z","issue_url":"https://x/46","html_url":"https://x/46#21","body":"**dev #46 → tech lead**\n\nSeconda domanda?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T11:00:00Z","issue_url":"https://x/46","html_url":"https://x/46#22","body":"**tech lead → dev #46** · fyi\n\nLe decisioni sono cambiate"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T08:00:00Z","issue_url":"https://x/47","html_url":"https://x/47#30","body":"**dev #47 → tech lead**\n\nVecchia domanda?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T08:30:00Z","issue_url":"https://x/47","html_url":"https://x/47#31","body":"**tech lead → dev #47**\n\nRisposta"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/48","html_url":"https://x/48#40","body":"**dev #48 → tech lead**\n\nVista dopo?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:20:00Z","issue_url":"https://x/48","html_url":"https://x/48#41","body":"**tech lead → dev #48**\n\nUsa la users"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T09:00:00Z","issue_url":"https://x/49","html_url":"https://x/49#61","body":"**tech lead → dev #49**\n\nParti dalla migrazione"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/49","html_url":"https://x/49#62","body":"**dev #49 → tech lead**\n\nQuale migrazione?"}]
EOF
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "a question never seen, its asker written to after it, is not listed" "$(printf '%s\n' "$out" | grep -c 'Prima domanda?')" "0"
ok "one seen, then written to, is not" "$(printf '%s\n' "$out" | grep -c 'Seconda domanda?')" "0"
ok "one the tech lead answered before its wake reached it is not, once the wake has shown it" "$(printf '%s\n' "$out" | grep -c 'Vista dopo?')" "0"
ok "nor one older than the record, written to after it" "$(printf '%s\n' "$out" | grep -c 'Vecchia domanda?')" "0"
ok "a write before the question is no answer: it is listed" "$(printf '%s\n' "$out" | grep -c '^#49 · dev #49 ·.*Quale migrazione?')" "1"
ok "what it lists is appended to the record" "$(sed -n '5,$p' "$R/seen" | cut -f2 | sort | tr '\n' ' ')" "https://x/49#62 "

echo "== team mentions: an --fyi that crossed a question does not answer it"
# Every question asked at 10:00:00. #46: an --fyi 20 seconds later, the question not shown to the tech lead yet. #47:
# one 2 minutes later. #48: one 20 seconds later, the question shown 10 seconds after it was asked. #49: the same,
# shown only after the --fyi. #51: a comment that is no --fyi, 20 seconds later.
{
	printf '%s\t%s\n' "$(epoch 2026-11-24T10:00:10Z)" "https://x/48#73"
	printf '%s\t%s\n' "$(epoch 2026-11-24T10:00:30Z)" "https://x/49#75"
} >>"$R/seen"
cat >"$G/mentions.json" <<'EOF'
[{"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/46","html_url":"https://x/46#69","body":"**dev #46 → tech lead**\n\nIncrociata?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:20Z","issue_url":"https://x/46","html_url":"https://x/46#70","body":"**tech lead → dev #46** · fyi\n\nLa 45 è chiusa"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/47","html_url":"https://x/47#71","body":"**dev #47 → tech lead**\n\nDopo due minuti?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:02:00Z","issue_url":"https://x/47","html_url":"https://x/47#72","body":"**tech lead → dev #47** · fyi\n\nLa users"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/48","html_url":"https://x/48#73","body":"**dev #48 → tech lead**\n\nMostrata prima?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:20Z","issue_url":"https://x/48","html_url":"https://x/48#74","body":"**tech lead → dev #48** · fyi\n\nLa users"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/49","html_url":"https://x/49#75","body":"**dev #49 → tech lead**\n\nMostrata dopo?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:20Z","issue_url":"https://x/49","html_url":"https://x/49#76","body":"**tech lead → dev #49** · fyi\n\nLa 45 è chiusa"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/51","html_url":"https://x/51#77","body":"**qa #44 → tech lead**\n\nSenza fyi?"},
 {"user":{"login":"tester"},"created_at":"2026-11-24T10:00:20Z","issue_url":"https://x/51","html_url":"https://x/51#78","body":"**tech lead → qa #44**\n\nSì"}]
EOF
# Twice: what the first run lists has reached the tech lead from then on, long after those --fyi.
for again in "" ", listed again"; do
	out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
	ok "one 20 seconds after a question not shown yet leaves it open$again" "$(printf '%s\n' "$out" | grep -c '^#46 · dev #46 ·.*Incrociata?')" "1"
	ok "so does one the question was shown after$again" "$(printf '%s\n' "$out" | grep -c '^#49 · dev #49 ·.*Mostrata dopo?')" "1"
	ok "one 2 minutes later answers it, one after the question was shown too, and any comment that is no --fyi$again" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "2"
done

echo "== team mentions: another repository's tech lead answered on this repository's issue"
# Its comment (team comment --repo there) reached the tech lead at 10:30; the answer is the one team comment wrote above.
printf '%s\t%s\n' "$(epoch 2026-11-24T10:30:00Z)" "https://x/42#50" >>"$R/seen"
question='{"user":{"login":"tester"},"created_at":"2026-11-24T10:00:00Z","issue_url":"https://x/42","html_url":"https://x/42#50","body":"**tech lead of someone/else → tech lead**\n\nServe un endpoint per gli ordini?\n\n<!-- team · tech lead of someone/else -->\n"}'
printf '[%s]\n' "$question" >"$G/mentions.json"
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "unanswered, it is listed" "$(printf '%s\n' "$out" | grep -c '^#42 · tech lead of someone/else ·.*Serve un endpoint per gli ordini?')" "1"
jq -n --argjson q "$question" --rawfile b "$reply" \
	'[$q, {user: {login: "tester"}, created_at: "2026-11-24T11:00:00Z", issue_url: "https://x/42", html_url: "https://x/42#51", body: $b}]' >"$G/mentions.json"
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "answered with team comment <n> \"tech lead of <owner/name>\", it is not" "$out" "nothing waits for tech lead"

echo "== team mentions: the plugin's comment on a stuck agent waits until the tech lead writes to the agent, or the agent works or waits again"
# The comments the dispatcher wrote in the agents' name (team dispatch's section), as GitHub lists them: each one
# dated from its own id, a minute apart per id from 2026-11-25 10:00 UTC, so the one written later is dated later
# whatever order they are read in (the second one to dev #56 last). Never from an order sort gives them: uutils'
# sort (Ubuntu 26.04) orders "<issue>.<id>" by the issue under -t. -k2 -n.
for f in $(ls "$G/comments" | grep -E '^(56|57|58|63|64|65|69)\.'); do
	jq -n --rawfile b "$G/comments/$f" --arg n "${f%.*}" --argjson id "${f#*.}" \
		'{user: {login: "tester"}, created_at: (1795600800 + $id * 60 | todate), issue_url: "https://x/\($n)", html_url: "https://x/\($n)#\($id)", body: $b}'
done | jq -s . >"$T/stuck-told.json"
cp "$T/stuck-told.json" "$G/mentions.json"
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
# told_listed <issue> <address> <cause>: how many lines list the plugin's comment in that agent's name, with that cause.
told_listed() { printf '%s\n' "$out" | grep "^#$1 · $2 · " | grep -c -F "· Written by the plugin, not by the agent: $2 is stuck on box-here, $3 · https://x/$1#"; }
ok "each is listed, in the agent's name, with its cause" \
	"$(told_listed 56 'dev #56' 'silent for 20m with nothing to wait for.') $(told_listed 57 'review #57' 'the model refused.') $(told_listed 58 'qa #58' 'API error.') $(told_listed 63 'dev #63' 'API error.') $(told_listed 64 'dev #64' 'waits for a permission: Bash.') $(told_listed 65 'dev #65' 'session stopped.') $(told_listed 69 'qa #69' 'session ended.') $(printf '%s\n' "$out" | wc -l | tr -d ' ')" \
	"2 1 1 1 1 1 1 8"
# Four of those agents on this machine, no daemon answering: dev #64 works again and qa #58 waits again, since after
# their comments; review #57 is still stuck; dev #65 works, but since before its comment.
# agent_since <id> <role> <issue> <state> <since>: a session of that agent, in that state since then.
agent_since() {
	mkdir -p "$S/$1"
	jq -n --arg r "$2" --argjson n "$3" --arg s "$4" --argjson t "$5" \
		'{role: $r, repo: "test/repo", issue: $n, state: $s, since: $t}' >"$S/$1/status"
}
agent_since "$K64" dev 64 working "$(date +%s)"
agent_since "$K58" qa 58 others "$(date +%s)"
agent_since "$K57" review 57 stuck "$(date +%s)"
agent_since "$K65" dev 65 working 1795600800
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "a stuck note leaves once its agent works or waits again after it, with no comment of the tech lead; still stuck, or in that state since before it, it stays" \
	"$(printf '%s\n' "$out" | sed 's/ · .*//' | sort | uniq -c | awk '{printf "%s:%s ", $2, $1}')" "#56:2 #57:1 #63:1 #65:1 #69:1 "
rm -rf "${S:?}/$K64" "${S:?}/$K58" "${S:?}/$K57" "${S:?}/$K65"
# The tech lead writes to each of those agents 30 seconds before the second comment to dev #56: after each other one.
jq '([.[] | select(.issue_url == "https://x/56") | .created_at | fromdate] | max - 30 | todate) as $at
	| . + ([.[] | {n: (.issue_url | sub(".*/"; "")), a: (.body | capture("^\\*\\*(?<a>[^*]+) → ").a)}] | unique
	| map({user: {login: "tester"}, created_at: $at, issue_url: "https://x/\(.n)", html_url: "https://x/\(.n)#answer", body: "**tech lead → \(.a)**\n\nCi sei?"}))' \
	"$T/stuck-told.json" >"$G/mentions.json"
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>&1)
ok "once the tech lead writes to the agent, its comment is not listed; one written after that write is" "$(printf '%s\n' "$out" | sed 's/ · .*//' | tr '\n' ' ')" "#56 "
rm -f "$G/mentions.json" "$T/stuck-told.json"

echo "== a repository with issues disabled: team mentions and team queue say so, not all clear"
touch "$G/issues-disabled"
for cmd in mentions queue; do
	out=$(CLAUDE_CODE_SESSION_ID=$TL1 team "$cmd" 2>&1); code=$?
	ok "team $cmd says issues are disabled and fails" "$code $(printf '%s\n' "$out" | grep -c 'test/repo.*issues disabled')" "1 1"
done
out=$(CLAUDE_CODE_SESSION_ID=$TL1 team mentions 2>/dev/null || true)
ok "and prints no all clear" "$out" ""
rm -f "$G/issues-disabled"
out=$(team queue 2>&1); code=$?
ok "with issues, team queue lists as before" "$code" "0"

echo "== team claim: one machine per issue"
cd "$ROOT" || exit 1
out=$(TEAM_MACHINE=box-here team claim take 46); code=$?
ok "a free issue: this machine takes it" "$code $(cat "$G/status-last")" "0 S_PROG"
ok "with a take comment naming the machine" "$(head -1 "$(grep -l 'takes #46' "$G/comments/"*)")" "**dispatcher · box-here** takes #46"
ok "posted through the REST API" "$(grep -c '^api repos/test/repo/issues/46/comments --jq .html_url -F body=@' "$G/rest.log")" "1"
printf '**dispatcher · other-1234** takes #47\n' >"$G/comments/47.1"
out=$(team claim take 47); code=$?
ok "an issue another machine took: left to it" "$code $(printf '%s' "$out" | grep -c 'taken by other-1234') $(ls "$G/comments" | grep -c '^47\.')" "1 1 1"
printf '**dispatcher · other-1234** takes #48\n' >"$G/comments/48.2"
printf '**tech lead** releases #48\n\ntakeover\n' >"$G/comments/48.3"
team claim take 48 >/dev/null; code=$?
ok "a take released before: free again" "$code" "0"
touch "$G/race-49"
out=$(team claim take 49); code=$?
ok "a race lost to an older take: given up" "$code $(printf '%s' "$out" | grep -c 'taken by other-9999')" "1 1"
ok "and its own take deleted" "$(ls "$G/comments" | grep -c '^49\.')" "0"
ok "through the REST API" "$(grep -c '^api -X DELETE repos/test/repo/issues/comments/[0-9]*$' "$G/rest.log")" "1"
rm -f "$G/race-49"
touch "$G/unseen-52"
out=$(team claim take 52); code=$?
ok "its own take not read back: the take not confirmed, released" "$code $out" "1 issue 52: take not confirmed, released"
ok "its take posted, then deleted" "$(grep -c '^api repos/test/repo/issues/52/comments --jq .html_url -F body=@' "$G/rest.log") $(ls "$G/comments" | grep -c '^52\.')" "1 0"
rm -f "$G/unseen-52"
CLAUDE_CODE_SESSION_ID=$TL1 team claim release 46 "takeover: the machine is off" >/dev/null
ok "a takeover: released by the tech lead, Todo again" "$(head -1 "$(grep -l 'releases #46' "$G/comments/"*)") $(cat "$G/status-last")" "**tech lead** releases #46 S_TODO"
ok "the release posted through the REST API" "$(tail -1 "$G/rest.log" | sed 's/body=@.*/body=@/')" "api repos/test/repo/issues/46/comments -F body=@"
ok "who has it now: nobody" "$(team claim who 46)" ""

echo "== team start-dev --here: a start that fails after its take gives the take back"
# Issue 79 in the queue, ready, its branch on origin, GitHub's queue following its status (live-status); its
# developer does not start on this machine (bg-fails-79), as in a folder claude does not trust.
cd "$ROOT" || exit 1
git -C "$ROOT" push -q origin "main:refs/heads/79-trust"
printf '79-trust\thttps://x\n' >"$G/develop-79"
decide 79
echo '{"number":79,"title":"Trust","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >>"$G/queue"
touch "$G/live-status" "$T/bg-fails-79"
# queued <n>: the issue's status and whether it is workable, as team queue lists it.
queued() { team queue 2>/dev/null | jq -r --argjson n "$1" 'select(.number == $n) | "\(.statusName) \(.workable)"'; }
# released <n>: the first line of the issue's release, then its reason.
released() { f=$(grep -l " releases #$1\$" "$G/comments/$1".* 2>/dev/null | head -1); [ -z "$f" ] || sed -e 2d "$f"; }
trust='Workspace not trusted. Run `claude` in .*/79-trust'
# This machine's name in the takes.
me_host=box-here
out=$(TEAM_MACHINE=$me_host team start-dev 79 --here --workable 2>&1); code=$?
ok "a launch that fails after the take: the start fails, its last line, which the scheduler logs, the launch's error" "$code $(printf '%s\n' "$out" | tail -1 | grep -c "^$trust\$")" "1 1"
ok "the take given back by this machine, the reason what failed" "$(released 79 | head -1) | $(released 79 | sed -n 2p | grep -c "^start failed on $me_host: $trust\$")" "**dispatcher · $me_host** releases #79 | 1"
ok "after its take: nobody has the issue" "$(ls "$G/comments" | grep -c '^79\.') [$(team claim who 79)]" "2 []"
ok "Todo again: team queue lists it workable" "$(queued 79)" "Todo true"
ok "and no developer of it is recorded" "$(for f in "$S"/*/status; do jq -r 'select(.role == "dev") | .issue' "$f"; done 2>/dev/null | grep -c '^79$')" "0"
touch "$G/releases-refused"
out=$(TEAM_MACHINE=$me_host team start-dev 79 --here --workable 2>&1); code=$?
ok "a release GitHub refuses: its error said before the launch's, which stays the last line" "$code | $(printf '%s\n' "$out" | tail -2 | head -1) | $(printf '%s\n' "$out" | tail -1 | grep -c "^$trust\$")" "1 | gh: Resource not accessible by integration (HTTP 403) | 1"
ok "and the take stands, the issue In progress, as before" "$(team claim who 79) | $(queued 79)" "$me_host | In progress false"
rm -f "$G/releases-refused"
# Issue 82's branch is not on origin: its fetch fails, before the launch.
printf '82-gone\thttps://x\n' >"$G/develop-82"
out=$(TEAM_MACHINE=$me_host team start-dev 82 --here 2>&1); code=$?
ok "a failure before the launch gives the take back too, the reason what failed" "$code | $(printf '%s\n' "$out" | tail -1) | $(released 82 | tr '\n' '|')[$(team claim who 82)]" "128 | fatal: couldn't find remote ref 82-gone | **dispatcher · $me_host** releases #82|start failed on $me_host: fatal: couldn't find remote ref 82-gone|[]"
# Issue 83's session starts, but the agent list does not show it: it may be running.
git -C "$ROOT" push -q origin "main:refs/heads/83-lost"
printf '83-lost\thttps://x\n' >"$G/develop-83"
agents_before=$(cat "$T/agents.json")
echo '[]' >"$T/agents.json"
out=$(TEAM_MACHINE=$me_host team start-dev 83 --here 2>&1); code=$?
ok "a launch whose session is not found: the start fails, the take stays, since a session may be running" "$code $(printf '%s\n' "$out" | grep -c '^could not find the session repo · dev #83 · in progress · Title 83 just started$') | $(team claim who 83) | $(cat "$G/comments/83".* 2>/dev/null | grep -c ' releases #83$')" "1 1 | $me_host | 0"
printf '%s\n' "$agents_before" >"$T/agents.json"
sed -i.t '/"number":79,/d' "$G/queue" && rm -f "$G/queue.t"
for b in 79-trust 83-lost; do git -C "$ROOT" worktree remove --force "$WT/$b"; done
rm -f "$G/live-status" "$T/bg-fails-79" "$T/bg-failed-79" "$G/develop-79" "$G/develop-82" "$G/develop-83"

echo "== team start-dev --here: a transient GitHub error after the take is tried again"
# Issues 85 to 89 in the queue, ready and decided, GitHub's queue following their status (live-status); 85 and 86
# have their branch on origin, linked; 87 and 88 none yet. Each developer started gets a session of its own.
cd "$ROOT" || exit 1
saved_agents=$(cat "$T/agents.json")
touch "$G/live-status" "$T/bg-unique"
: >"$G/develop.log"
for n in 85 86 87 88 89; do
	decide "$n"
	echo '{"number":'"$n"',"title":"Flaky","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >>"$G/queue"
done
for n in 85 86 89; do
	git -C "$ROOT" push -q origin "main:refs/heads/$n-flaky"
	printf '%s-flaky\thttps://x\n' "$n" >"$G/develop-$n"
done
wrong='GraphQL: Something went wrong while executing your query on 2026-12-10T17:04:00Z. Please include `BB98:12E037:387F1BE:54C2238:6B1ADBAB` when reporting this issue.'
# developed <n> <what>: how many gh issue develop calls on issue <n> listed its branches (list) or made one (base).
developed() { grep -c "^issue develop $1 --$2" "$G/develop.log"; }
# started_dev <n>: the session of the developer recorded for issue <n>, none when there is none.
started_dev() { for f in "$S"/*/status; do jq -r --argjson n "$1" 'select(.role == "dev" and .issue == $n) | input_filename' "$f"; done 2>/dev/null | sed 's#/status$##; s#.*/##'; }
printf '%s\n%s\n' "$wrong" "$wrong" >"$G/list-fails-85"
out=$(TEAM_MACHINE=$me_host team start-dev 85 --here --workable 2>&1); code=$?
ok "GraphQL fails twice reading the issue's branch, then answers: the start goes on, read again once the take is confirmed, In progress all the same" "$code $(printf '%s\n' "$out" | grep -c '^started repo · dev #85 ') $(developed 85 list)" "0 1 3"
ok "and the take stands, never given back" "$(team claim who 85) | $(released 85 | head -1)" "$me_host | "
ok "its developer recorded, in progress" "$(queued 85) [$(started_dev 85 | wc -l | tr -d ' ')]" "In progress false [1]"
printf '%s\n' "$wrong" "$wrong" "$wrong" "$wrong" >"$G/list-fails-86"
out=$(TEAM_MACHINE=$me_host team start-dev 86 --here --workable 2>&1); code=$?
ok "GraphQL fails 4 times: tried again 3 times, then the start fails, its last line GitHub's error" "$code $(developed 86 list) | $(printf '%s\n' "$out" | tail -1)" "1 4 | $wrong"
ok "and the take is given back, the reason GitHub's error" "$(released 86 | tr '\n' '|')[$(team claim who 86)]" "**dispatcher · $me_host** releases #86|start failed on $me_host: $wrong|[]"
ok "Todo again, and no developer of it" "$(queued 86) [$(started_dev 86)]" "Todo true []"
echo "HTTP 502: Bad Gateway" >"$G/make-fails-87"
out=$(TEAM_MACHINE=$me_host team start-dev 87 --here 2>&1); code=$?
ok "making the branch fails with a 5xx and the issue has no linked branch: made again, the start goes on" "$code $(developed 87 base) $(git -C "$WT/87-made" rev-parse --abbrev-ref HEAD 2>/dev/null) [$(released 87)]" "0 2 87-made []"
echo "HTTP 502: Bad Gateway" >"$G/make-fails-88"
touch "$G/make-lands-88"
out=$(TEAM_MACHINE=$me_host team start-dev 88 --here 2>&1); code=$?
ok "the branch made all the same, its answer a 5xx: never made again, the start goes on with it" "$code $(developed 88 base) $(git -C "$WT/88-made" rev-parse --abbrev-ref HEAD 2>/dev/null) [$(released 88)]" "0 1 88-made []"
# A blocked by added to issue 89 while its take waits: the check that placed it saw it workable.
touch "$G/blocked-on-take-89"
out=$(TEAM_MACHINE=$me_host team start-dev 89 --here --workable 2>&1); code=$?
ok "an issue blocked while its take waits: not started, its last line what keeps it" "$code | $(printf '%s\n' "$out" | tail -1)" "1 | issue 89 is not started: it is not workable (blocked by #12)"
ok "the take given back, the reason what keeps it" "$(released 89 | tr '\n' '|')[$(team claim who 89)]" "**dispatcher · $me_host** releases #89|start failed on $me_host: issue 89 is not started: it is not workable (blocked by #12)|[]"
ok "and no branch, worktree or session of it" "$(developed 89 list) $(grep -c -- '--name repo · dev #89' "$T/claude.log") [$(started_dev 89)] $(test -d "$WT/89-flaky" && echo worktree)" "0 0 [] "
for n in 85 87 88; do id=$(started_dev "$n"); [ -z "$id" ] || rm -rf "${S:?}/$id"; done
for b in 85-flaky 87-made 88-made; do git -C "$ROOT" worktree remove --force "$WT/$b"; done
for n in 85 86 87 88 89; do sed -i.t '/"number":'"$n"',/d' "$G/queue" && rm -f "$G/queue.t"; rm -f "$G/decided-$n" "$G/develop-$n" "$G/list-fails-$n" "$G/make-fails-$n"; done
rm -f "$G/live-status" "$T/bg-unique" "$G/make-lands-88" "$G/blocked-on-take-89"
printf '%s\n' "$saved_agents" >"$T/agents.json"

echo "== team dispatch --starts: the take of a start that never finished is given back"
# Issues 121 to 128 in the queue, ready and decided, GitHub's queue following their status (live-status). Each start
# is killed after its take, as by a machine that goes down: kill -9, or the SIGTERM of a shutdown.
cd "$ROOT" || exit 1
saved_agents=$(cat "$T/agents.json")
touch "$G/live-status"
for n in 121 122 123 124 125 126 127 128; do
	decide "$n"
	echo '{"number":'"$n"',"title":"Cut off","status":{"name":"Todo","category":{"key":"unstarted"}},"labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]}}' >>"$G/queue"
done
# cut_off <n> <signal> <take's wait> <until>: a start of issue <n>, its take waiting that many seconds, killed once
# the command <until> succeeds.
cut_off() {
	env TEAM_MACHINE=$me_host CLAIM_WAIT="$3" team start-dev "$1" --here >/dev/null 2>&1 &
	cut=$!
	waits 20 eval "$4"
	kill "-$2" "$cut"
	wait "$cut" 2>/dev/null
}
# taking <n>: cut_off while its take waits, the issue still Todo.
taking() { cut_off "$1" "${2:-KILL}" 30 "grep -q ' takes #$1\$' \"\$G/comments/$1\".* 2>/dev/null"; }
# later <n>: 10 minutes went by since the daemon last looked at the issue's mark; looked: what it does of the marks.
later() { touch -d '11 minutes ago' "$R/taken.$1"; }
looked() { TEAM_MACHINE=$me_host team dispatch --starts 2>&1; }
marked() { [ -f "$R/taken.$1" ] && echo marked || echo "no mark"; }
# to_lead <n>: the comments on the issue to the tech lead, one line each: its first line, then its text.
to_lead() { told "$1" | grep '→ tech lead\*\*'; }
taking 121
ok "a start killed while its take waits: the take stands, the issue still Todo, and its mark stays" "$(team claim who 121) | $(queued 121) | $(marked 121)" "$me_host | Todo true | marked"
out=$(looked)
ok "before 10 minutes nothing happens" "$out[$(team claim who 121)] $(marked 121)" "[$me_host] marked"
later 121
out=$(looked)
ok "10 minutes later its machine gives the take back, the reason that its developer never started" "$out | $(released 121 | tr '\n' '|')[$(team claim who 121)] $(marked 121)" "gave back #121: its developer never started on $me_host | **dispatcher · $me_host** releases #121|its developer never started on $me_host|[] no mark"
ok "Todo again, the tech lead told, with no answer owed" "$(queued 121) | $(to_lead 121)" "Todo true | **dispatcher · $me_host → tech lead** · fyi | Its developer never started on $me_host: the issue is released, Todo again, and the scheduler places it."
touch "$G/develop-slow-122"
cut_off 122 TERM 0 'grep -q "^issue develop 122 " "$G/develop.log"'
ok "a start ended by a SIGTERM once its take is won: the issue In progress, the take and its mark there" "$(team claim who 122) | $(queued 122) | $(marked 122)" "$me_host | In progress false | marked"
later 122
out=$(looked)
ok "given back too: Todo again, the tech lead told" "$(released 122 | head -1) [$(team claim who 122)] | $(queued 122) | $(to_lead 122 | wc -l | tr -d ' ') $(marked 122)" "**dispatcher · $me_host** releases #122 [] | Todo true | 1 no mark"
rm -f "$G/develop-slow-122"
# Its session started, then the start was killed before it recorded it: the agent list has it by its name.
taking 123
jq -c --arg cwd "$WT/123-cut-off" '. + [{id: "lost1230", sessionId: "22222222-0000-0000-0000-000000000123", name: "repo · dev #123 · in progress · Cut off", status: "running", state: "working", cwd: $cwd}]' "$T/agents.json" >"$T/agents.t" && mv "$T/agents.t" "$T/agents.json"
later 123
out=$(looked)
later 123
out=$out$(looked)
ok "a session of its developer in the agent list: never given back, the tech lead told once" "$out[$(team claim who 123)] $(marked 123) | $(to_lead 123)" "[$me_host] marked | **dev #123 → tech lead** | Written by the plugin, not by the agent: #123 is taken by $me_host, where the start of its developer never finished, and its session runs there but was never recorded (lost1230 in claude agents): the issue is not given back, or a second developer could start on it."
printf '%s\n' "$saved_agents" >"$T/agents.json"
later 123
looked >/dev/null
ok "that session gone, the take is given back" "[$(team claim who 123)] $(queued 123) $(marked 123)" "[] Todo true no mark"
# A take with no mark: an older version's, or one made by hand.
TEAM_MACHINE=$me_host team claim take 124 >/dev/null
looked >/dev/null
ok "a take with no mark: left as it is" "$(team claim who 124) | $(queued 124) | $(to_lead 124)" "$me_host | In progress false | "
# Its developer recorded, stuck or done: no longer a start that never finished.
for n in 125 126; do
	taking "$n"
	(cd "$ROOT" && team role "22222222-0000-0000-0000-000000000$n" dev "$n" "$n-cut-off" >/dev/null)
	later "$n"
done
jq '.state = "stuck" | .detail = "session ended"' "$S/22222222-0000-0000-0000-000000000125/status" >"$T/st.t" && mv "$T/st.t" "$S/22222222-0000-0000-0000-000000000125/status"
jq '.state = "done"' "$S/22222222-0000-0000-0000-000000000126/status" >"$T/st.t" && mv "$T/st.t" "$S/22222222-0000-0000-0000-000000000126/status"
out=$(looked)
ok "a developer recorded, stuck or ended: the take is left as it is, only the mark goes" "$out[$(team claim who 125) $(team claim who 126)] $(to_lead 125)$(to_lead 126) $(marked 125) $(marked 126)" "[$me_host $me_host]  no mark no mark"
# Taken over meanwhile: released by the tech lead, taken by another machine.
taking 127
CLAUDE_CODE_SESSION_ID=$TL1 team claim release 127 "takeover: the machine is off" >/dev/null
TEAM_MACHINE=other-1234 team claim take 127 >/dev/null
later 127
out=$(looked)
ok "another machine's take: left as it is, only the mark goes" "$out[$(team claim who 127)] | $(queued 127) | $(cat "$G/comments/127".* | grep -c ' releases #127$') $(to_lead 127)| $(marked 127)" "[other-1234] | In progress false | 1 | no mark"
# box-cut, whose only session of test/repo would have been the developer its start never got to: its daemon runs no
# cycle of the repository, and looks at the mark all the same.
failed_before=$fail
mkdir -p "$M/box-cut/state" "$M/box-cut/data"
as_machine box-cut env CLAIM_WAIT=30 sh -c 'echo $$ >"$0" && exec team start-dev 128 --here' "$M/box-cut/start.pid" >/dev/null 2>&1 &
cut=$!
waits 20 eval 'grep -q " takes #128\$" "$G/comments/128".* 2>/dev/null'
kill -9 "$(cat "$M/box-cut/start.pid")"
wait "$cut" 2>/dev/null
touch -d '11 minutes ago' "$M/box-cut/state/team/repos/test_repo/taken.128"
start_daemon box-cut
waits 30 eval '[ ! -f "$M/box-cut/state/team/repos/test_repo/taken.128" ]'
ok "a machine with no session of the repository: its daemon gives the take back and tells the tech lead" "$(released 128 | tr '\n' '|')[$(team claim who 128)] | $(to_lead 128 | cut -d'|' -f1)| $(dlog box-cut | grep -c 'test/repo: gave back #128: its developer never started on box-cut$')" "**dispatcher · box-cut** releases #128|its developer never started on box-cut|[] | **dispatcher · box-cut → tech lead** · fyi | 1"
ok "with no cycle of the repository run there" "$([ -f "$M/box-cut/state/team/repos/test_repo/board.json" ] && echo cycle || echo none) $([ -f "$M/box-cut/state/team/repos/test_repo/taken.128" ] && echo marked || echo "no mark")" "none no mark"
p=$(cat "$M/box-cut/state/team/cluster/daemon.pid" 2>/dev/null)
[ -z "$p" ] || kill "$p" 2>/dev/null
waits 10 eval '! kill -0 "$p" 2>/dev/null'
dump_logs "$failed_before" box-cut
rm -rf "${S:?}/22222222-0000-0000-0000-000000000125" "${S:?}/22222222-0000-0000-0000-000000000126"
for n in 121 122 123 124 125 126 127 128; do sed -i.t '/"number":'"$n"',/d' "$G/queue" && rm -f "$G/queue.t"; rm -f "$G/decided-$n" "$G/status-$n"; done
rm -f "$G/live-status"
printf '%s\n' "$saved_agents" >"$T/agents.json"

echo "== team issue-status and team project: boards"
cd "$ROOT" || exit 1
# Issue 42 on the board "Roadmap", whose Status has no In Review, its card in In Progress.
cat >"$G/items.json" <<'EOF'
{"data":{"repository":{"issue":{"projectItems":{"nodes":[{"id":"ITEM_1","fieldValueByName":{"name":"In Progress"},
 "project":{"id":"P_1","title":"Roadmap","field":{"id":"F_1","options":[{"id":"OPT_TODO","name":"Todo"},{"id":"OPT_PROG","name":"In Progress"},{"id":"OPT_DONE","name":"Done"}]}}}]}}}}}
EOF
rm -f "$G/card-moves"
out=$(team issue-status 42 in_review 2>&1); code=$?
ok "a board without the status: one clear line, exit 0" "$code $out" '0 issue 42: In review (board "Roadmap" has no "In Review" status: its card stays in "In Progress")'
ok "the issue's own status is set" "$(cat "$G/status-last")" "S_REV"
ok "and the card is left where it is" "$(cat "$G/card-moves" 2>/dev/null)" ""
out=$(team issue-status 42 in_progress 2>&1)
ok "a board with the status: the card moves" "$(printf '%s' "$out" | tr '\n' '|') $(cat "$G/card-moves")" "issue 42: In progress|issue 42: In Progress on Roadmap OPT_PROG"
sed -e 's/"fieldValueByName":{"name":"In Progress"}/"fieldValueByName":null/' "$G/items.json" >"$G/items.t" && mv "$G/items.t" "$G/items.json"
ok "a card with no status" "$(team issue-status 42 in_review 2>&1)" 'issue 42: In review (board "Roadmap" has no "In Review" status: its card has no status)'
sed -e 's/"name":"Done"/"name":"in review"/' "$G/items.json" >"$G/items.t" && mv "$G/items.t" "$G/items.json"
rm -f "$G/card-moves"
out=$(team issue-status 42 in_review 2>&1)
ok "option names compared without case" "$(printf '%s' "$out" | tr '\n' '|') $(cat "$G/card-moves")" "issue 42: In review|issue 42: In Review on Roadmap OPT_DONE"
cat >"$G/items.json" <<'EOF'
{"data":{"repository":{"issue":{"projectItems":{"nodes":[
 {"id":"ITEM_1","fieldValueByName":{"name":"Todo"},"project":{"id":"P_1","title":"Roadmap","field":{"id":"F_1","options":[{"id":"OPT_TODO","name":"Todo"}]}}},
 {"id":"ITEM_2","fieldValueByName":{"name":"Doing"},"project":{"id":"P_2","title":"Ops","field":{"id":"F_2","options":[{"id":"OPT_DOING","name":"Doing"},{"id":"OPT_REV","name":"In Review"}]}}},
 {"id":"ITEM_3","fieldValueByName":null,"project":{"id":"P_3","title":"Notes","field":null}}]}}}}}
EOF
rm -f "$G/card-moves"
out=$(team issue-status 42 in_review 2>&1)
ok "several boards: one part per board lacking it, then the boards that move" "$(printf '%s' "$out" | tr '\n' '|') $(cat "$G/card-moves")" 'issue 42: In review (board "Roadmap" has no "In Review" status: its card stays in "Todo"; board "Notes" has no "In Review" status: its card has no status)|issue 42: In Review on Ops OPT_REV'
# A board's ids as GitHub gives them, its Done option's all digits: a closed issue's card moves to Done.
cat >"$G/items.json" <<'EOF'
{"data":{"repository":{"issue":{"projectItems":{"nodes":[{"id":"PVTI_1","fieldValueByName":{"name":"In review"},
 "project":{"id":"PVT_1","title":"Roadmap","field":{"id":"PVTSSF_1","options":[{"id":"47fc9ee4","name":"In progress"},{"id":"98236657","name":"Done"}]}}}]}}}}}
EOF
rm -f "$G/card-moves"
out=$(team project 42 "Done" 2>&1); code=$?
ok "an option id all in digits (Done, for a closed issue): sent as a string, the card moves" "$code | $out | $(cat "$G/card-moves" 2>/dev/null)" "0 | issue 42: Done on Roadmap | 98236657"
rm -f "$G/items.json"
ok "an issue on no board: its status alone" "$(team issue-status 42 in_review 2>&1)" "issue 42: In review"
# A token without the project scope: its cards cannot be read; with read:project only, a card cannot be moved.
scope="the GitHub token lacks the project scope, add it with gh auth refresh -h github.com -s project"
words="Your token has not been granted the required scopes to execute this query."
touch "$G/no-project-scope"
rm -f "$G/status-last"
team issue-status 42 in_review >"$T/is.out" 2>"$T/is.err"; code=$?
ok "cards that cannot be read for the token's scope: the issue's own status is set and said, exit 0" "$code | $(cat "$T/is.out") | $(cat "$G/status-last")" "0 | issue 42: In review | S_REV"
ok "and the error output says, in one line, that none moved, with the command that adds the scope and GitHub's words" "$(cat "$T/is.err")" "issue 42: its cards on the project boards cannot be read, so none moved to \"In Review\": $scope (GitHub: $words The 'projectItems' field requires one of the following scopes: ['read:project'], but your token has only been granted the: ['gist', 'read:org', 'repo'] scopes. Please modify your token's scopes at: https://github.com/settings/tokens.)"
out=$(team project 42 "In Review" 2>&1); code=$?
ok "team project says the same, and fails" "$code | $out" "1 | $(cat "$T/is.err")"
rm -f "$G/no-project-scope"
cat >"$G/items.json" <<'EOF'
{"data":{"repository":{"issue":{"projectItems":{"nodes":[{"id":"ITEM_1","fieldValueByName":{"name":"In Progress"},
 "project":{"id":"P_1","title":"Roadmap","field":{"id":"F_1","options":[{"id":"OPT_PROG","name":"In Progress"},{"id":"OPT_REV","name":"In Review"}]}}}]}}}}}
EOF
touch "$G/no-project-write"
rm -f "$G/card-moves"
team issue-status 42 in_review >"$T/is.out" 2>"$T/is.err"; code=$?
ok "a card GitHub refuses to move for the token's scope: the issue's status set and said, exit 0" "$code | $(cat "$T/is.out") | $(cat "$G/card-moves" 2>/dev/null)" "0 | issue 42: In review | "
ok "and the error output names the board, the command that adds the scope and GitHub's words" "$(cat "$T/is.err")" "issue 42: its card on \"Roadmap\" cannot be moved to \"In Review\": $scope (GitHub: $words The 'updateProjectV2ItemFieldValue' field requires one of the following scopes: ['project'], but your token has only been granted the: ['gist', 'read:org', 'read:project', 'repo'] scopes. Please modify your token's scopes at: https://github.com/settings/tokens.)"
out=$(team project 42 "In Review" 2>&1); code=$?
ok "team project: the same line, and it fails" "$code | $out" "1 | $(cat "$T/is.err")"
rm -f "$G/no-project-write"
touch "$G/items-broken"
out=$(team project 42 "In Review" 2>&1); code=$?
ok "cards that cannot be read another way: GitHub's words, no scope to add, and it fails" "$code | $out" '1 | issue 42: its cards on the project boards cannot be read, so none moved to "In Review": HTTP 502: Bad Gateway'
rm -f "$G/items-broken" "$G/items.json" "$T/is.out" "$T/is.err"
ok "check, with no board: nothing" "$(team project check 2>&1)" ""
touch "$G/no-project-scope"
out=$(team project check 2>&1); code=$?
ok "check with a token that lacks read:project: says so in one line, with the command that adds it, and fails" "$code | $out" "1 | the GitHub token lacks the read:project scope, so the boards cannot be read: add it with gh auth refresh -s read:project"
rm -f "$G/no-project-scope"
touch "$G/boards-broken"
out=$(team project check 2>&1); code=$?
ok "check when gh fails another way: gh's error, and it fails" "$code | $out" "1 | HTTP 502: Bad Gateway"
rm -f "$G/boards-broken"
cat >"$G/boards.json" <<'EOF'
{"data":{"repository":{"projectsV2":{"nodes":[
 {"number":3,"title":"Roadmap","field":{"options":[{"name":"Todo"},{"name":"In Progress"},{"name":"Done"}]}},
 {"number":4,"title":"Ops","field":{"options":[{"name":"todo"},{"name":"In progress"},{"name":"in review"},{"name":"DONE"}]}},
 {"number":5,"title":"Ideas","field":{"options":[{"name":"Backlog"}]}},
 {"number":6,"title":"Notes","field":null}]}}}}
EOF
ok "check lists the boards that lack a status, with what they lack and what to do" "$(team project check 2>&1 | tr '\n' '|')" 'board 3 "Roadmap" lacks: In Review. Ask the user whether to add it, then: team project asked 3 yes|no|board 5 "Ideas" lacks: Todo, In Progress, In Review, Done. Ask the user whether to add them, then: team project asked 5 yes|no|board 6 "Notes" has no Status field. Ask the user whether to add it, then: team project asked 6 yes|no|'
ok "asked records the user's answer" "$(team project asked 3 no 2>&1) $(cat "$R/board-asked.3")" "board 3: the user's answer is recorded (no) no"
ok "check marks the boards already asked with the answer, and says what to do with the others" "$(team project check 2>&1 | head -2 | tr '\n' '|')" 'board 3 "Roadmap" lacks: In Review (asked: no)|board 5 "Ideas" lacks: Todo, In Progress, In Review, Done. Ask the user whether to add them, then: team project asked 5 yes|no|'
team project asked 5 maybe >/dev/null 2>&1; code=$?
ok "asked takes only yes or no" "$code $([ -f "$R/board-asked.5" ] && echo recorded || echo none)" "2 none"
cat >"$G/board.json" <<'EOF'
{"title":"Roadmap","field":{"id":"F_1","options":[{"id":"OPT_TODO","name":"Todo","color":"GREEN","description":"to do"},
 {"id":"OPT_PROG","name":"In Progress","color":"YELLOW","description":""},{"id":"OPT_DONE","name":"Done","color":"PURPLE","description":"shipped"}]}}
EOF
rm -f "$G/add-status-sent"
out=$(team project add-status 3 "In Review" 2>&1); code=$?
ok "add-status adds the option" "$code $out" '0 board 3 "Roadmap": "In Review" added to its Status'
ok "to the board's Status field" "$(jq -r .variables.f "$G/add-status-sent" 2>/dev/null)" "F_1"
ok "sending the existing options with their ids, the new one at its place" "$(jq -c .variables.o "$G/add-status-sent" 2>/dev/null)" '[{"id":"OPT_TODO","name":"Todo","color":"GREEN","description":"to do"},{"id":"OPT_PROG","name":"In Progress","color":"YELLOW","description":""},{"name":"In Review","color":"GRAY","description":""},{"id":"OPT_DONE","name":"Done","color":"PURPLE","description":"shipped"}]'
cat >"$G/board.json" <<'EOF'
{"title":"Ideas","field":{"id":"F_5","options":[{"id":"OPT_BACK","name":"Backlog","color":"GRAY","description":""},
 {"id":"OPT_PROG","name":"in progress","color":"YELLOW","description":""},{"id":"OPT_DONE","name":"Done","color":"PURPLE","description":""}]}}
EOF
team project add-status 5 "Todo" >/dev/null 2>&1
ok "before the first one that comes after it; an option the plugin does not know keeps its place" "$(jq -r '[.variables.o[].name] | join(", ")' "$G/add-status-sent" 2>/dev/null)" "Backlog, Todo, in progress, Done"
team project add-status 5 "Blocked" >/dev/null 2>&1
ok "a status the plugin does not know goes at the end" "$(jq -r '[.variables.o[].name] | join(", ")' "$G/add-status-sent" 2>/dev/null)" "Backlog, in progress, Done, Blocked"
cat >"$G/board.json" <<'EOF'
{"title":"Roadmap","field":{"id":"F_1","options":[{"id":"OPT_TODO","name":"Todo","color":"GREEN","description":"to do"},
 {"id":"OPT_PROG","name":"In Progress","color":"YELLOW","description":""},{"id":"OPT_DONE","name":"Done","color":"PURPLE","description":"shipped"}]}}
EOF
rm -f "$G/add-status-sent"
out=$(team project add-status 3 "in progress" 2>&1); code=$?
ok "a status the board has already: said, nothing sent" "$code $out $([ -f "$G/add-status-sent" ] && echo sent || echo none)" '0 board 3 "Roadmap" already has "in progress" none'
rm -f "$G/boards.json" "$G/board.json" "$R/board-asked.3"

echo "== team set-fields: the repository's own issue fields, on a repository of a personal account"
rm -f "$G/field-sets"
out=$(team set-fields 42 High Low 2>&1); code=$?
ok "Priority and Effort set, by the ids of the repository's fields and options" "$code | $out | $(grep -o -e 'i=I_42' -e 'pf=F_PRI' -e 'po=O_HIGH' -e 'ef=F_EFF' -e 'eo=O_ELOW' "$G/field-sets" | paste -sd' ' -)" "0 | issue 42: Priority High, Effort Low | i=I_42 pf=F_PRI po=O_HIGH ef=F_EFF eo=O_ELOW"
rm -f "$G/field-sets"
out=$(team set-fields 42 Huge Low 2>&1); code=$?
ok "an option the field lacks: refused, nothing set" "$code | $out | $(cat "$G/field-sets" 2>/dev/null | wc -l | tr -d ' ')" "1 | unknown Priority 'Huge' or Effort 'Low' | 0"
touch "$G/no-issue-fields"
out=$(team set-fields 42 High Low 2>&1); code=$?
ok "a repository with no issue fields: it says so in one line, changes nothing and exits 0" "$code | $out | $(cat "$G/field-sets" 2>/dev/null | wc -l | tr -d ' ')" "0 | test/repo has no issue fields: Priority and Effort not set | 0"
rm -f "$G/no-issue-fields"
touch "$G/fields-broken"
out=$(team set-fields 42 High Low 2>&1); code=$?
ok "fields that cannot be read: gh's error, never no fields, and nothing set" "$code | $out | $(cat "$G/field-sets" 2>/dev/null | wc -l | tr -d ' ')" "1 | HTTP 502: Bad Gateway | 0"
rm -f "$G/fields-broken"

echo "== team dispatch: takes are no messages"
date +%s >"$S/$TL1/alive"
before=$(cat "$S/$TL1/wake" 2>/dev/null | wc -l)
printf '301\t1795000000\ttester\t50\thttps://x/50#c301\t-\t**dispatcher · other-9999** takes #50\t\n' >"$G/repo-comments.tsv"
team dispatch >/dev/null 2>&1
ok "a take comment wakes nobody" "$(cat "$S/$TL1/wake" 2>/dev/null | wc -l)" "$before"
echo '{"number":50,"title":"Remote thing","labels":{"nodes":[{"name":"ready for development"}]},"blockedBy":{"nodes":[]},"issueFieldValues":{"nodes":[]},"status":{"name":"In progress","category":{"key":"started"}}}' >"$G/queue"
team dispatch >/dev/null 2>&1
# The board reads the other machines' agents and the checkouts from cluster.json (team daemon): the summary keeps
# neither, and nothing keeps what last happened on an issue for it.
ok "the board's summary has no checkout and no agents of other machines, and no activity is kept" "$(jq -r '[has("checkout"), has("elsewhere")] | join(" ")' "$R/board.json") $([ -e "$R/activity" ] && echo kept || echo none)" "false false none"
ok "a started issue is not workable" "$(jq -r '.queue.ready' "$R/board.json")" "0"

echo "== team main-ci: the CI and deploy of the commit pushed"
cd "$ROOT" || exit 1
# within <seconds> <command...>: its output once it ends, or TIMEOUT, with it stopped, when it still runs then.
# Its exit code, or TIMEOUT, goes in $T/within.code.
within() {
	secs=$1
	shift
	"$@" >"$T/within.out" 2>&1 &
	wpid=$!
	n=0
	while kill -0 "$wpid" 2>/dev/null && [ "$n" -lt $((secs * 10)) ]; do sleep 0.1; n=$((n + 1)); done
	if kill -0 "$wpid" 2>/dev/null; then
		pkill -P "$wpid" 2>/dev/null
		kill "$wpid" 2>/dev/null
		wait "$wpid" 2>/dev/null
		echo TIMEOUT >"$T/within.code"
		echo TIMEOUT
		return
	fi
	wait "$wpid" 2>/dev/null
	echo $? >"$T/within.code"
	cat "$T/within.out"
}
# The commit the developer pushed last (team push), whose runs GitHub lists (ci-sha); the session team push recorded
# it in, with when.
P=$pushed
p=${P%"${P#???????}"}
echo "$P" >"$G/ci-sha"
CI=44444444-0000-0000-0000-000000000042
mkdir -p "$S/$CI"
# pushed_ago <seconds>: team push recorded the push that long ago.
pushed_ago() { jq -n --arg p "$P" --argjson at "$(($(date +%s) - $1))" '{pushed: $p, pushed_at: $at}' >"$S/$CI/status"; }
pushed_ago 0
export CLAUDE_CODE_SESSION_ID=$CI
echo '[{"id":1,"name":"ci","path":".github/workflows/ci.yml","state":"active"}]' >"$G/workflows"
printf 'name: ci\non:\n  push:\n    branches: [main]\n' >"$G/workflow-1.yml"
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"},{"status":"completed","conclusion":"success","workflowName":"deploy","url":"u2"}]' >"$G/runs"
ok "green: the change is deployed" "$(team main-ci "$P")" "GREEN main $p: the CI and deploy runs of your push passed, your change is deployed"
ok "and the developer's state says it" "$(st "$CI" state) | $(st "$CI" detail)" "working | pushed $p to main, its run green"
ok "following the runs, its stage is CI" "$(st "$CI" stage)" "CI"
ok "and --wait ends on it" "$(within 10 team main-ci "$P" --wait | cut -c1-18)" "GREEN main $p"
ok "with exit 0" "$(cat "$T/within.code")" "0"
ok "the commit named by its short sha too" "$(team main-ci "$p" | cut -c1-18)" "GREEN main $p"
echo '[{"status":"completed","conclusion":"failure","workflowName":"deploy","url":"https://x/run/9"},{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
out=$(team main-ci "$P")
code=$?
ok "red: the failed runs, and whose it is to say" "$(printf '%s\n' "$out" | grep -c -e "^RED main $p (the push of $p, or a newer commit holding it)$" -e 'deploy: failure https://x/run/9' -e "fix it with a new commit, or revert it, and tell the tech lead;$" -e 'tell the tech lead what fails')" "4"
ok "with exit 1" "$code" "1"
ok "and the state says it" "$(st "$CI" detail)" "pushed $p to main, its run red"
ok "and no bug issue opened" "$(ls "$G/comments" | grep -c 'CI')" "0"
echo '[{"status":"in_progress","conclusion":"","workflowName":"deploy","url":"u2"}]' >"$G/runs"
ok "still running" "$(team main-ci "$P")" "PENDING main $p: 1 run(s) still going"
ok "and the state says it" "$(st "$CI" detail)" "pushed $p to main, its run still going"
ok "a run still going at the limit of --wait: PENDING, and to run it again" "$(within 10 env MAIN_CI_WAIT=0 team main-ci "$P" --wait)" "PENDING main $p: 1 run(s) still going after 0 minutes: run team main-ci $P --wait again"
ok "with exit 3" "$(cat "$T/within.code")" "3"
out=$(team main-ci abc1234567 2>&1); code=$?
ok "a commit main does not have: said, exit 1" "$code | $out" "1 | abc1234567 is not on main"
# ended <pid>: team main-ci <pid> once it ends, stopped when it still runs 5 seconds on; its exit code, or "still
# running", in $code.
ended() {
	n=0
	while kill -0 "$1" 2>/dev/null && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
	if kill -0 "$1" 2>/dev/null; then
		pkill -P "$1" 2>/dev/null
		kill -KILL "$1" 2>/dev/null
		wait "$1" 2>/dev/null
		code="still running"
	else
		wait "$1" 2>/dev/null
		code=$?
	fi
}
# interrupt_wait [<pause>]: team main-ci <the commit pushed> --wait, its pause between two looks <pause> seconds
# (60 when not given), stopped by a TERM a second on, while it waits. Its output goes in $T/main-ci.out, its exit
# code (or "still running") in $code. Its pauses' length is a Go unit test's (internal/cli/wait_test.go).
interrupt_wait() {
	MAIN_CI_LOOK=${1:-60} team main-ci "$P" --wait >"$T/main-ci.out" 2>&1 &
	mpid=$!
	sleep 1
	kill -TERM "$mpid" 2>/dev/null
	ended "$mpid"
}
# A TERM while it waits between two looks: it says so at once, not at the end of its pause.
interrupt_wait
ok "a TERM during the wait: INTERRUPTED, and to run it again" "$(cat "$T/main-ci.out")" "INTERRUPTED main $p: run team main-ci $P --wait again"
ok "with exit 4" "$code" "4"
ok "and the state stays as it was" "$(st "$CI" detail)" "pushed $p to main, its run still going"
echo '[]' >"$G/runs"
ok "a workflow on push to the default branch and no run yet: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
pushed_ago 60
ok "pushed a minute ago, no run yet: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
# A run that appears after its first look, within the 5 minutes: followed.
MAIN_CI_LOOK=0.2 team main-ci "$P" --wait >"$T/main-ci.out" 2>&1 &
mpid=$!
sleep 0.5
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
ended "$mpid"
ok "a run that appears within the 5 minutes: followed" "$code $(cut -c1-18 "$T/main-ci.out")" "0 GREEN main $p"
# Pushed 6 minutes ago, and the only push workflow filters on other branches: no run starts for this push.
pushed_ago 360
echo '[]' >"$G/runs"
printf "name: int\non:\n  push:\n    branches: ['release/**']\n  workflow_dispatch:\n" >"$G/workflow-1.yml"
ok "no run of the commit pushed 5 minutes after the push: NO CI" "$(within 10 team main-ci "$P" --wait)" "NO CI main $p: no workflow run started for this push"
ok "with exit 0" "$(cat "$T/within.code")" "0"
ok "and the state says it" "$(st "$CI" detail)" "pushed $p to main, no CI"
# GitHub has the commit's check suite of GitHub Actions and the list misses its run, still pending: never NO CI.
touch "$G/suite-$P"
ok "no run listed then, and a check suite of GitHub Actions: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
ok "at the limit of --wait: PENDING, and to run it again" "$(within 10 env MAIN_CI_WAIT=0 team main-ci "$P" --wait)" "PENDING main $p: 0 run(s) still going after 0 minutes: run team main-ci $P --wait again"
ok "with exit 3" "$(cat "$T/within.code")" "3"
MAIN_CI_LOOK=0.2 team main-ci "$P" --wait >"$T/main-ci.out" 2>&1 &
mpid=$!
sleep 0.5
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
ended "$mpid"
ok "the run listed later: followed to its end" "$code $(cut -c1-18 "$T/main-ci.out")" "0 GREEN main $p"
echo '[]' >"$G/runs"
# A TERM at the limit of --wait, while it reads the check suites.
touch "$G/suites-slow"
MAIN_CI_WAIT=0 team main-ci "$P" --wait >"$T/main-ci.out" 2>&1 &
mpid=$!
n=0
while [ ! -f "$G/suites-asked" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
kill -TERM "$mpid" 2>/dev/null
ended "$mpid"
ok "a TERM while it reads them at the limit: INTERRUPTED, not PENDING" "$code $(cat "$T/main-ci.out")" "4 INTERRUPTED main $p: run team main-ci $P --wait again"
rm -f "$G/suites-slow" "$G/suites-asked" "$G/suite-$P"
touch "$G/suites-broken"
ok "check suites that cannot be read: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
rm -f "$G/suites-broken"
# Its 5 minutes start from the push team push recorded in this session only: elsewhere, from now.
ok "a push recorded by no session: the 5 minutes start now, and it waits" "$(within 2 env -u CLAUDE_CODE_SESSION_ID team main-ci "$P" --wait)" "TIMEOUT"
touch "$G/runs-broken"
ok "runs that cannot be read then: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
rm -f "$G/runs-broken"
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
ok "a run of the commit pushed then: followed" "$(within 10 team main-ci "$P" --wait | cut -c1-18)" "GREEN main $p"
printf 'name: ci\non:\n  push:\n    branches: [main]\n' >"$G/workflow-1.yml"
pushed_ago 0
echo '[]' >"$G/runs"
rm -f "$G/workflows"
ok "no workflow: NO CI at once, without waiting" "$(within 10 team main-ci "$P" --wait)" "NO CI main $p: no workflow runs on main"
ok "with exit 0" "$(cat "$T/within.code")" "0"
ok "and without --wait too" "$(team main-ci "$P")" "NO CI main $p: no workflow runs on main"
echo '[{"id":2,"name":"pr","path":".github/workflows/pr.yml","state":"active"},{"id":3,"name":"Dependabot Updates","path":"dynamic/dependabot/dependabot-updates","state":"active"},{"id":1,"name":"ci","path":".github/workflows/ci.yml","state":"disabled_manually"}]' >"$G/workflows"
printf 'name: pr\non: [pull_request, workflow_dispatch]\n' >"$G/workflow-2.yml"
ok "workflows on other events, a dynamic one and a disabled one on push: NO CI" "$(within 10 team main-ci "$P" --wait)" "NO CI main $p: no workflow runs on main"
# A release's workflow, on the push of tags alone (and by hand), runs on no push to a branch: only on a commit
# with a tag on the remote, as the one pushed with its tag (v1.0.2, by team push --tag), not on the one before it.
untagged=$(git rev-parse "$P~1")
u=${untagged%"${untagged#???????}"}
echo '[{"id":5,"name":"release","path":".github/workflows/release.yml","state":"active"}]' >"$G/workflows"
printf 'name: release\non:\n  push:\n    tags: ["v*"]\n  workflow_dispatch:\n    inputs:\n      dry_run:\n        type: boolean\n' >"$G/workflow-5.yml"
ok "only a release's workflow, on tags, and a commit with no tag: NO CI at once" "$(within 10 team main-ci "$untagged" --wait)" "NO CI main $u: no workflow runs on main"
ok "a commit with its tag on the remote, no run yet: it waits for the tag's run" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
echo '[{"status":"completed","conclusion":"success","workflowName":"release","url":"u5"}]' >"$G/runs"
ok "and the tag's run, followed: GREEN" "$(within 10 team main-ci "$P" --wait | cut -c1-18)" "GREEN main $p"
echo '[]' >"$G/runs"
printf 'name: release\non:\n  push:\n    tags: ["v*"]\n    paths: [cmd/**]\n' >"$G/workflow-5.yml"
ok "on tags and paths, it may run on the branch: it waits for a commit with no tag" "$(within 2 team main-ci "$untagged" --wait)" "TIMEOUT"
echo '[{"id":2,"name":"pr","path":".github/workflows/pr.yml","state":"active"},{"id":4,"name":"gone","path":".github/workflows/gone.yml","state":"active"}]' >"$G/workflows"
ok "a workflow file that cannot be read: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
touch "$G/workflows-broken"
ok "a workflow list that cannot be read: it waits" "$(within 2 team main-ci "$P" --wait)" "TIMEOUT"
rm -f "$G/workflows-broken"

echo "== team main-ci: every run of the commit pushed cancelled by a newer push"
echo '[{"id":1,"name":"ci","path":".github/workflows/ci.yml","state":"active"}]' >"$G/workflows"
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
# Another developer pushed after it: main's newest commit, which holds the change, has no run yet.
N=$(landed after.txt after)
newest=${N%"${N#???????}"}
touch "$G/cancelled-$P"
interrupt_wait
ok "every run cancelled: it follows the newest commit of main" "$(cat "$T/main-ci.out")" "INTERRUPTED main $newest: run team main-ci $P --wait again"
# The pushed commit's 5 minutes are over, the newest commit's start when it is followed, not at the push.
pushed_ago 360
interrupt_wait 0.2
ok "and 5 minutes after the push, the newest commit just followed with no run yet: it waits for it" "$(cat "$T/main-ci.out")" "INTERRUPTED main $newest: run team main-ci $P --wait again"
# Without --wait, the newest commit answers for it too: never GREEN on the cancelled runs.
ok "without --wait, every run cancelled: the newest commit, PENDING while it has no run" "$(team main-ci "$P")" "PENDING main $newest: 0 run(s) still going"
ok "and the state says it" "$(st "$CI" detail)" "pushed $p to main, its run still going"
echo "$N" >"$G/ci-sha"
echo '[{"status":"in_progress","conclusion":"","workflowName":"ci","url":"u1"}]' >"$G/runs"
ok "PENDING while its runs go" "$(team main-ci "$P")" "PENDING main $newest: 1 run(s) still going"
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
ok "GREEN once they passed" "$(team main-ci "$P")" "GREEN main $newest: the CI and deploy runs of your push passed, your change is deployed"
touch "$G/cancelled-$N"
ok "every run cancelled and no newer commit: not GREEN either" "$(team main-ci "$P")" "PENDING main $newest: 0 run(s) still going"
rm -f "$G/cancelled-$N" "$G/cancelled-$P"
echo "$P" >"$G/ci-sha"
pushed_ago 0
rm -f "$G/workflows"

echo "== team main-ci: the CI and deploy of a pull request's merge commit"
# Pull request 92, merged above; the session its developer's, as team merge leaves it.
P=$merged91
p=${P%"${P#???????}"}
echo "$P" >"$G/ci-sha"
jq -n '{merged: 92, state: "working", detail: "merged #92 to main, waits for its run"}' >"$S/$CI/status"
# merged_ago <seconds>: GitHub has the pull request merged that long ago.
merged_ago() { jq -nr --argjson s "$1" 'now - $s | floor | todate' >"$G/merged-at-92"; }
echo '[{"id":1,"name":"ci","path":".github/workflows/ci.yml","state":"active"}]' >"$G/workflows"
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
ok "green: the change is deployed" "$(team main-ci 92)" "GREEN main $p: the CI and deploy runs of #92 passed, your change is deployed"
ok "and the developer's state says it, for the board" "$(st "$CI" state) | $(st "$CI" detail)" "working | merged #92 to main, its run green"
echo '[{"status":"completed","conclusion":"failure","workflowName":"deploy","url":"https://x/run/9"}]' >"$G/runs"
out=$(team main-ci 92); code=$?
ok "red: the merge, the failed runs, and how to fix its own" "$code $(printf '%s\n' "$out" | grep -c -e "^RED main $p (the merge of #92, or a newer commit holding it)$" -e 'deploy: failure https://x/run/9' -e 'fix it with a new commit, or revert it, through a new pull request, and tell the tech lead;$' -e 'tell the tech lead what fails')" "1 4"
ok "and the state says it" "$(st "$CI" detail)" "merged #92 to main, its run red"
echo '[{"status":"in_progress","conclusion":"","workflowName":"deploy","url":"u2"}]' >"$G/runs"
ok "a run still going at the limit of --wait: PENDING, and to run it again" "$(within 10 env MAIN_CI_WAIT=0 team main-ci 92 --wait)" "PENDING main $p: 1 run(s) still going after 0 minutes: run team main-ci 92 --wait again"
echo '[]' >"$G/runs"
merged_ago 60
ok "merged a minute ago, no run yet: it waits" "$(within 2 team main-ci 92 --wait)" "TIMEOUT"
merged_ago 360
ok "no run of the merge commit 5 minutes after the merge: NO CI" "$(within 10 team main-ci 92 --wait)" "NO CI main $p: no workflow run started for this merge"
ok "and the state says it" "$(st "$CI" detail)" "merged #92 to main, no CI"
touch "$G/suite-$P"
ok "no run listed then, and a check suite of GitHub Actions on the merge commit: PENDING at the limit" "$(within 10 env MAIN_CI_WAIT=0 team main-ci 92 --wait)" "PENDING main $p: 0 run(s) still going after 0 minutes: run team main-ci 92 --wait again"
rm -f "$G/suite-$P"
rm -f "$G/workflows"
ok "no workflow: NO CI at once, without waiting" "$(within 10 team main-ci 92 --wait)" "NO CI main $p: no workflow runs on main"
echo '[{"id":1,"name":"ci","path":".github/workflows/ci.yml","state":"active"}]' >"$G/workflows"
# A newer push cancelled every run of the merge commit.
echo '[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]' >"$G/runs"
touch "$G/cancelled-$P"
newest=$(git ls-remote origin refs/heads/main | cut -f1)
team main-ci 92 --wait >"$T/main-ci.out" 2>&1 &
mpid=$!
sleep 1
kill -TERM "$mpid" 2>/dev/null
ended "$mpid"
ok "every run cancelled by a newer push: it follows the newest commit" "$code $(cat "$T/main-ci.out")" "4 INTERRUPTED main ${newest%"${newest#???????}"}: run team main-ci 92 --wait again"
rm -f "$G/cancelled-$P" "$G/merged-at-92"
# A merge that landed and GitHub has not marked: the commit of main whose second parent is the pull request's head.
merge_head=$(git rev-parse "$unmarked^2")
echo "$merge_head" >"$G/head-92"
touch "$G/merge-unmarked"
echo "$unmarked" >"$G/ci-sha"
ok "no mergeCommit yet: the merge commit by its second parent, and its CI" "$(within 10 team main-ci 92 --wait | cut -c1-18)" "GREEN main ${unmarked%"${unmarked#???????}"}"
git rev-parse 42-feature >"$G/head-92"
out=$(team main-ci 92 2>&1); code=$?
ok "no mergeCommit and no such commit: not merged" "$code | $out" "1 | #92 is not merged"
rm -f "$G/merge-unmarked"
# The branch it merged into is the pull request's base, when that is not the default one.
git -C "$T/landed" fetch -q origin
git -C "$T/landed" push -q origin origin/main:refs/heads/release
echo release >"$G/base-92"
printf 'name: ci\non:\n  push:\n    branches: [release]\n' >"$G/workflow-1-release.yml"
echo "$P" >"$G/ci-sha"
ok "merged into another branch than the default one: the answer names it" "$(team main-ci 92 | cut -c1-21)" "GREEN release $p"
touch "$G/base-broken"
ok "a base branch that cannot be read: the default branch" "$(team main-ci 92 | cut -c1-18)" "GREEN main $p"
rm -f "$G/base-broken" "$G/base-92" "$G/workflow-1-release.yml" "$G/workflows"
git -C "$T/landed" push -q origin --delete release
unset CLAUDE_CODE_SESSION_ID
rm -rf "${S:?}/$CI"

echo "== team report: the same title again, right after, comments on the open report"
cd "$T" || exit 1
# reports: the issues opened with the label flow-report, one number per line.
reports() { grep -l 'labels=flow-report' "$G/issues/"*.meta 2>/dev/null | sed 's#.*/##; s#\.meta$##'; }
plugin=$(jq -r .repository "$W/.claude-plugin/plugin.json" | sed -E 's#^https?://github\.com/##; s#\.git$##')
echo "first" | CLAUDE_CODE_SESSION_ID=$TL1 team report "A wake for nothing" >/dev/null
echo "second" | CLAUDE_CODE_SESSION_ID=$TL1 team report "A wake for nothing" >/dev/null
rep=$(reports | head -1)
ok "one issue" "$(reports | wc -l)" "1"
ok "opened through the REST API on the plugin's repository, with its title" "$(grep -c "^api repos/$plugin/issues -f title=A wake for nothing -f labels\\[\\]=flow-report " "$G/rest.log") $(cat "$G/issues/$rep.title")" "1 A wake for nothing"
ok "its body signed" "$(head -1 "$G/issues/$rep.body") $(tail -1 "$G/issues/$rep.body")" "first <!-- team · tech lead -->"
ok "and one comment on it, with the second report" "$(ls "$G/comments" | grep -c "^$rep\.") $(cat "$G/comments/$rep".* 2>/dev/null | head -1)" "1 second"
ok "through the REST API" "$(grep -c "^api repos/$plugin/issues/$rep/comments " "$G/rest.log")" "1"
echo "third" | CLAUDE_CODE_SESSION_ID=$TL1 team report "a WAKE for nothing" >/dev/null
ok "the title compared without case" "$(reports | wc -l) $(ls "$G/comments" | grep -c "^$rep\.")" "1 2"
echo "Board shows a wrong color" >"$G/report-pr"
echo "fourth" | CLAUDE_CODE_SESSION_ID=$TL1 team report "Board shows a wrong color" >/dev/null
ok "a pull request with the title is no report: a new issue" "$(reports | wc -l) $(ls "$G/comments" | grep -c '^900\.')" "2 0"
echo other >"$G/plugin-labels"
out=$(echo "fifth" | CLAUDE_CODE_SESSION_ID=$TL1 team report "A missing label")
ok "a missing label is created first, through the REST API; the new issue's link printed" "$(tail -1 "$G/labels-created") $(printf '%s' "$out" | grep -c "^https://github.com/$plugin/issues/[0-9]*$")" "flow-report d73a4a 1"
rm -f "$G/plugin-labels"

echo "== a write GitHub fails for a moment is tried again"
cd "$ROOT" || exit 1
: >"$G/rest.log"
echo "gh: Server Error (HTTP 502)" >"$G/fail-next"
out=$(printf 'una nota lunga\n' | CLAUDE_CODE_SESSION_ID=$TL1 team note 42 2>"$T/rest.err"); code=$?
last=$(ls -t "$G/comments" | head -1)
ok "a first 5xx answer is tried again, and the second try posts it" "$code $(wc -l <"$G/rest.log") $(head -1 "$G/comments/$last")" "0 2 una nota lunga"
ok "the same body both times, and only the link printed" "$(cut -d' ' -f2 "$G/rest.log" | sort -u) $out $(cat "$T/rest.err")" "repos/test/repo/issues/42/comments https://github.com/test/repo/issues/42#issuecomment-${last#42.} "
: >"$G/rest.log"
printf '%s\n' "error connecting to api.github.com" 'Post "https://api.github.com/repos/test/repo/issues/42/comments": dial tcp: connect: connection refused' >"$G/fail-next"
echo "Ci sei?" | team comment 42 "tech lead" --fyi >/dev/null 2>&1; code=$?
ok "a connection that fails is tried again too, 3 tries in all" "$code $(wc -l <"$G/rest.log") $(head -1 "$G/comments/$(ls -t "$G/comments" | head -1)")" "0 3 **team → tech lead** · fyi"
: >"$G/rest.log"
echo "gh: Validation Failed (HTTP 422)" >"$G/fail-next"
out=$(printf 'x\n' | team note 42 2>"$T/rest.err"); code=$?
ok "a 4xx answer is not tried again: it fails with the error" "$code $(wc -l <"$G/rest.log") [$out] $(cat "$T/rest.err")" "1 1 [] gh: Validation Failed (HTTP 422)"
rm -f "$G/fail-next"

echo "== team ready: the label through the REST API"
echo "2026-01-01T00:00:00Z someone" >"$G/decided-42"
: >"$G/rest.log"
# An issue no developer takes: assigned to nobody, or to other accounts only.
: >"$G/assignees-42"
out=$(team ready 42 2>&1); code=$?
ok "an issue assigned to nobody: refused, with what to do, and no label" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ') $(grep -c '^42 ready for development$' "$G/labels-added" 2>/dev/null)" "1 | issue 42 is assigned to nobody, so no developer will take it: assign it with gh issue edit 42 --add-assignee tester, then mark it ready | 0 0"
echo someone >"$G/assignees-42"
out=$(team ready 42 2>&1); code=$?
ok "an issue assigned to another account only: refused the same way, naming it" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ') $(grep -c '^42 ready for development$' "$G/labels-added" 2>/dev/null)" "1 | issue 42 is assigned to someone, not to tester, so no developer will take it: assign it with gh issue edit 42 --add-assignee tester, then mark it ready | 0 0"
# Assigned to the team's account among others, from here on: as assigned to it alone.
printf 'someone\ntester\n' >"$G/assignees-42"
out=$(team ready 42 2>&1); code=$?
ok "decisions written by another account only: refused, and no label" "$code | $out | $(wc -l <"$G/rest.log" | tr -d ' ') $(grep -c '^42 ready for development$' "$G/labels-added" 2>/dev/null)" "1 | issue 42 has no '## Technical decisions' comment written by tester yet: post the decisions first, then mark it ready | 0 0"
echo "2026-01-02T00:00:00Z tester" >>"$G/decided-42"
team ready 42 >/dev/null; code=$?
ok "the missing label is created with its color, then added" "$code $(grep '^ready for development ' "$G/labels-created") $(grep -c '^42 ready for development$' "$G/labels-added")" "0 ready for development 0E8A16 1"
out=$(team ready --remove 42 2>&1); code=$?
ok "taken back: removed by its name, encoded" "$code $(grep -c '^42 ready for development$' "$G/labels-added") $(tail -1 "$G/rest.log")" "0 0 api -X DELETE repos/test/repo/issues/42/labels/ready%20for%20development"
out=$(team ready --remove 42 2>&1); code=$?
ok "an issue without the label is already in the backlog" "$code $out" "0 issue 42: back to the backlog"
echo "gh: Not Found (HTTP 404)" >"$G/fail-next"
out=$(team ready --remove 42 2>&1); code=$?
ok "any other refusal fails with its error" "$code $out" "1 gh: Not Found (HTTP 404)"
team ready 42 >/dev/null
out=$(team ready 42 --remove 2>&1); code=$?
ok "--remove after the issue number takes the label away too" "$code $(grep -c '^42 ready for development$' "$G/labels-added") $out" "0 0 issue 42: back to the backlog"
: >"$G/rest.log"
out=$(team ready 42 extra 2>&1); code=$?
ok "an argument it does not expect: its usage, and nothing changes" "$code $(printf '%s' "$out" | grep -c '^usage: team ready') $(wc -l <"$G/rest.log") $(grep -c '^42 ready for development$' "$G/labels-added")" "2 1 0 0"
rm -f "$G/decided-42" "$G/fail-next" "$G/assignees-42"

echo "== team block"
out=$(team block 42 43 extra 2>&1); code=$?
ok "an argument it does not expect: its usage, and no relationship changes" "$code $(printf '%s' "$out" | grep -c '^usage: team block') $(cat "$G/blocks" 2>/dev/null | wc -l)" "2 1 0"

echo "== team open-issue: a new issue through the REST API"
url=$(printf 'Il corpo\n' | team open-issue "Un nuovo tema" @me); code=$?
n=${url##*/}
ok "opened in this repository, assigned to the team's account, its link printed" "$code $url $(cat "$G/issues/$n.meta")" "0 https://github.com/test/repo/issues/$n repo=test/repo labels= assignees=tester"
ok "with its title and body" "$(cat "$G/issues/$n.title") / $(cat "$G/issues/$n.body")" "Un nuovo tema / Il corpo"
url=$(printf 'Altro\n' | team open-issue "Per un altro" someone)
ok "or to the login given" "$(sed 's/.*assignees=//' "$G/issues/${url##*/}.meta")" "someone"

echo "== install.sh: team from the plugin's GitHub releases, checked against their checksums"
release 0.9.0
release 9.9.9
mkdir -p "$T/dl/latest"
cp "$T/dl/v9.9.9/"* "$T/dl/latest/"
# inst <install.sh> [<argument>]: that install.sh run into $T/inst, its output and errors.
inst() { TEAM_BIN_DIR="$T/inst" sh "$@" 2>&1; }
# inst_team <file>: <file> as the team in $T/inst, moved into place as install.sh does: the one there was just run
# (by install.sh, the service it restarted, a check), and a write into its file could find it still busy.
inst_team() { cp "$1" "$T/inst/.team.t" && mv -f "$T/inst/.team.t" "$T/inst/team"; }
gh_releases=https://github.com/alessandrolattao/team/releases
: >"$T/curl.log"
out=$(inst "$W/install.sh" 0.9.0); code=$?
ok "a version: its release's team for this platform, and its checksums" "$code | $(tr '\n' ' ' <"$T/curl.log")" "0 | $gh_releases/download/v0.9.0/team_$platform $gh_releases/download/v0.9.0/checksums.txt "
ok "installed where TEAM_BIN_DIR says, said, and its folder not on PATH said too" "$("$T/inst/team" version) | $(printf '%s\n' "$out" | tr '\n' '|')" "0.9.0 | team 0.9.0 installed in $T/inst/team|$svc_runs|$T/inst is not on PATH: add it (export PATH=\"$T/inst:\$PATH\" in your shell's profile), the plugin runs team from there|"
: >"$T/curl.log"
inst "$W/install.sh" v9.9.9 >/dev/null
ok "a version with its v: the same release" "$("$T/inst/team" version) $(grep -c "/download/v9.9.9/" "$T/curl.log")" "9.9.9 2"
inst_team "$T/dl/v0.9.0/team_$platform"
: >"$T/curl.log"
out=$(PATH="$T/inst:$PATH" inst "$W/install.sh"); code=$?
ok "no version: the latest release, and nothing said of a folder on PATH" "$code | $(printf '%s' "$out" | tr '\n' '|') | $(grep -c '/releases/latest/download/' "$T/curl.log")" "0 | team 9.9.9 installed in $T/inst/team|$svc_runs | 2"
inst_team "$T/dl/v0.9.0/team_$platform"
: >"$T/curl.log"
out=$(inst "$T/releases/9.9.9/install.sh" --if-needed); code=$?
ok "--if-needed with a build from source on PATH: it counts as current, nothing downloaded" "$code [$out] $(wc -l <"$T/curl.log" | tr -d ' ')" "0 [] 0"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/9.9.9/install.sh" --if-needed); code=$?
ok "--if-needed with an older version on PATH: the plugin's own installed" "$code | $(printf '%s' "$out" | tr '\n' '|') | $("$T/inst/team" version)" "0 | team 9.9.9 installed in $T/inst/team|$svc_runs | 9.9.9"
: >"$T/curl.log"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/9.9.9/install.sh" --if-needed); code=$?
ok "--if-needed with the plugin's version on PATH: nothing downloaded" "$code [$out] $(wc -l <"$T/curl.log" | tr -d ' ')" "0 [] 0"
# A session on an older plugin (0.9.0) beside a newer team (9.9.9): neither the older team put back, nor the daemon
# restarted.
: >"$T/service.log"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/0.9.0/install.sh" --if-needed); code=$?
ok "--if-needed beside an older plugin, a newer version on PATH: nothing downloaded or installed, no service touched" "$code [$out] $(wc -l <"$T/curl.log" | tr -d ' ') $(wc -l <"$T/service.log" | tr -d ' ') $("$T/inst/team" version)" "0 [] 0 0 9.9.9"
# 9.10.0 is newer than 9.9.9 by its numbers, older as text.
printf '#!/bin/sh\necho 9.10.0\n' >"$T/team-9.10.0"
chmod +x "$T/team-9.10.0"
inst_team "$T/team-9.10.0"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/9.9.9/install.sh" --if-needed); code=$?
ok "--if-needed compares versions as numbers: 9.10.0 on PATH beside 9.9.9 is newer, nothing installed" "$code [$out] $(wc -l <"$T/curl.log" | tr -d ' ') $(wc -l <"$T/service.log" | tr -d ' ') $("$T/inst/team" version)" "0 [] 0 0 9.10.0"
printf '#!/bin/sh\nexit 1\n' >"$T/team-mute"
chmod +x "$T/team-mute"
inst_team "$T/team-mute"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/9.9.9/install.sh" --if-needed); code=$?
ok "--if-needed with a team on PATH that does not say its version: it counts as older, the plugin's own installed" "$code | $(printf '%s' "$out" | tr '\n' '|') | $("$T/inst/team" version)" "0 | team 9.9.9 installed in $T/inst/team|$svc_runs | 9.9.9"
# A plugin whose version is not major.minor.patch: refused, as one with no version.
mkdir -p "$T/releases/rc/.claude-plugin"
cp "$W/install.sh" "$T/releases/rc/"
printf '{"name": "team", "version": "0.10.0-rc1"}\n' >"$T/releases/rc/.claude-plugin/plugin.json"
: >"$T/curl.log"
: >"$T/service.log"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/rc/install.sh" --if-needed); code=$?
ok "--if-needed beside a plugin version that is not major.minor.patch: refused, nothing downloaded or installed, no service touched" "$code | $out | $(wc -l <"$T/curl.log" | tr -d ' ') $(wc -l <"$T/service.log" | tr -d ' ') $("$T/inst/team" version)" "1 | team install: --if-needed: version 0.10.0-rc1 in $T/releases/rc/.claude-plugin/plugin.json is not major.minor.patch | 0 0 9.9.9"
inst_team "$T/dl/v0.9.0/team_$platform"
mkdir -p "$T/dl/v9.9.8"
cp "$T/dl/v9.9.9/team_$platform" "$T/dl/v9.9.8/"
printf '0000  team_%s\n' "$platform" >"$T/dl/v9.9.8/checksums.txt"
out=$(inst "$W/install.sh" 9.9.8); code=$?
ok "a team that does not match its checksum: refused, the one installed left" "$code | $(printf '%s\n' "$out" | grep -c "^team install: team_$platform does not match its checksum in the release (got [0-9a-f]*, want 0000): not installed$") | $("$T/inst/team" version) $(ls -A "$T/inst" | tr '\n' ' ')" "1 | 1 | 0.9.0 team "
out=$(inst "$W/install.sh" 9.9.7); code=$?
ok "a release that is not there: said, nothing changed" "$code | $(printf '%s\n' "$out" | tail -1) | $("$T/inst/team" version)" "1 | team install: cannot download $gh_releases/download/v9.9.7/team_$platform | 0.9.0"
out=$(inst "$W/install.sh" --now); code=$?
ok "an unknown flag: the usage" "$code | $out" "1 | team install: usage: install.sh [<version> | --if-needed]"

echo "== install.sh: the daemon's user service, registered and restarted on each team it installs"
# Registered here for the first time: the installs above registered it with their own PATH.
rm -f "$XDG_CONFIG_HOME/systemd/user/team.service" "$HOME/Library/LaunchAgents/team.daemon.plist"
: >"$T/service.log"
out=$(inst "$W/install.sh" 0.9.0); code=$?
case "$(uname -s)" in
Darwin)
	plist="$HOME/Library/LaunchAgents/team.daemon.plist"
	ok "a launch agent runs team daemon from where it installed team, kept alive, with this PATH" "$(grep -c "<string>$T/inst/team</string><string>daemon</string>" "$plist") $(grep -c '<key>KeepAlive</key><true/>' "$plist") $(grep -c '<key>PATH</key>' "$plist")" "1 1 1"
	ok "booted out and in again, on the team installed" "$(tr '\n' '|' <"$T/service.log") $(cat "$XDG_STATE_HOME/team/cluster/daemon.version")" "launchctl bootout gui/$(id -u)/team.daemon|launchctl bootstrap gui/$(id -u) $plist| 0.9.0" ;;
*)
	unit="$XDG_CONFIG_HOME/systemd/user/team.service"
	ok "a systemd user unit runs team daemon from where it installed team, restarted always, at login" "$(grep -cxF "ExecStart=\"$T/inst/team\" daemon" "$unit") $(grep -cx 'Restart=always' "$unit") $(grep -cx 'WantedBy=default.target' "$unit")" "1 1 1"
	ok "and a stop or restart of it signals the daemon alone, the sessions it started left up" "$(grep -cx 'KillMode=process' "$unit")" "1"
	ok "and when the kernel's OOM killer kills one of its processes, the others go on" "$(grep -cx 'OOMPolicy=continue' "$unit")" "1"
	ok "with this PATH, and the state and data folders the sessions have" "$(grep -cxF "Environment=\"PATH=$PATH\"" "$unit") $(grep -cxF "Environment=\"XDG_STATE_HOME=$XDG_STATE_HOME\"" "$unit") $(grep -cxF "Environment=\"XDG_DATA_HOME=$XDG_DATA_HOME\"" "$unit")" "1 1 1"
	ok "systemd reads it again, and the service restarts on the team installed" "$(tr '\n' '|' <"$T/service.log") $(cat "$XDG_STATE_HOME/team/cluster/daemon.version")" "systemctl --user daemon-reload|systemctl --user enable team.service|systemctl --user restart team.service| 0.9.0"
	touch "$T/systemd-quiet"
	out=$(inst "$W/install.sh" 0.9.0); code=$?
	ok "a systemd that does not answer: the install goes on, and says so" "$code | $(printf '%s\n' "$out" | sed -n 2p)" "0 | the daemon's service is in $unit, but systemd's user manager does not answer: team daemon start starts it"
	rm -f "$T/systemd-quiet" ;;
esac
mkdir -p "$XDG_STATE_HOME/team/cluster"
date +%s >"$XDG_STATE_HOME/team/cluster/stopped"
: >"$T/service.log"
out=$(inst "$W/install.sh" 9.9.9); code=$?
ok "a daemon stopped by hand stays stopped" "$code | $(printf '%s\n' "$out" | sed -n 2p) | $(grep -c -e restart -e bootstrap "$T/service.log")" "0 | the daemon was stopped by hand: it stays stopped (team daemon start starts it) | 0"
rm -f "$XDG_STATE_HOME/team/cluster/stopped"
: >"$T/service.log"
out=$(PATH="$T/inst:$PATH" inst "$T/releases/9.9.9/install.sh" --if-needed); code=$?
ok "no team installed: the service is left as it is" "$code [$out] $(wc -l <"$T/service.log" | tr -d ' ')" "0 [] 0"

echo "== install.sh: the daemon's service never gets a shorter PATH"
# The systemd unit and the launch agent, on every host: a stub uname tells install.sh the system it is on, and
# the release serves this host's team under that system's name too, with its checksum.
real_uname=$(command -v uname)
for sys in Linux Darwin; do
	mkdir -p "$T/os/$sys"
	printf '#!/bin/sh\nif [ "$*" = -s ]; then echo %s; else exec %s "$@"; fi\n' "$sys" "$real_uname" >"$T/os/$sys/uname"
	chmod +x "$T/os/$sys/uname"
	f="team_$(echo "$sys" | tr '[:upper:]' '[:lower:]')_$arch"
	[ -f "$T/dl/v0.9.0/$f" ] || cp "$T/dl/v0.9.0/team_$platform" "$T/dl/v0.9.0/$f"
done
(cd "$T/dl/v0.9.0" && sum256 team_* >checksums.txt)
unit="$XDG_CONFIG_HOME/systemd/user/team.service"
plist="$HOME/Library/LaunchAgents/team.daemon.plist"
# inst_on <system> <PATH>: install.sh run on that system with that PATH, into $T/inst: its exit code, then the
# PATH the daemon's service of that system has, as its file has it.
inst_on() {
	PATH=$2 TEAM_BIN_DIR="$T/inst" sh "$W/install.sh" 0.9.0 >/dev/null 2>&1
	code=$?
	if [ "$1" = Darwin ]; then
		got=$(sed -n 's#.*<key>PATH</key><string>\([^<]*\)</string>.*#\1#p' "$plist")
	else
		got=$(sed -n 's/^Environment="PATH=\(.*\)"$/\1/p' "$unit")
	fi
	echo "$code | $got"
}
for sys in Linux Darwin; do
	# This host's PATH, install.sh seeing that system; /opt/50%&co as each file writes it: % doubled in the unit,
	# & escaped in the launch agent.
	on="$T/os/$sys:$PATH"
	case "$sys" in
	Darwin) svc="the launch agent" co='/opt/50%&amp;co' ;;
	*) svc="the systemd unit" co='/opt/50%%&co' ;;
	esac
	rm -f "$unit" "$plist"
	ok "$svc, none yet: this PATH" "$(inst_on "$sys" "$on:/opt/tools:/opt/50%&co")" "0 | $on:/opt/tools:$co"
	ok "$svc, with every entry of a shorter PATH: its own left as it is, order included" "$(inst_on "$sys" "/opt/tools:$on")" "0 | $on:/opt/tools:$co"
	ok "$svc, without an entry of this PATH: this PATH, then the entries of its own it lacks, in their order" "$(inst_on "$sys" "/opt/new:$on")" "0 | /opt/new:$on:/opt/tools:$co"
done
for f in "$T/dl/v0.9.0"/team_*; do [ "$f" = "$T/dl/v0.9.0/team_$platform" ] || rm -f "$f"; done
(cd "$T/dl/v0.9.0" && sum256 "team_$platform" >checksums.txt)
rm -rf "$T/os"
rm -f "$unit" "$plist"
rm -rf "$T/inst" "$T/dl/v9.9.8" "$T/dl/latest"
rm -f "$T/service-active" "$XDG_STATE_HOME/team/cluster/daemon.version"

echo "== team update"
cd "$ROOT" || exit 1
# From here to the end of the checks of team update, the team on PATH is a release's, at first 0.9.0, in $T/up
# (TEAM_BIN_DIR) as install.sh installs it: an update installs the newer one there and goes on with it. (A build
# from source, dev, counts as current: an update never replaces it.)
put_team "$T/dl/v0.9.0/team_$platform"
# 9.9.9 published: the update installs it on the team's account. No session runs a version that reloads it by
# itself: one recorded 0.5.7, the others none, as when an older version started them. Each one restarts.
echo "$T/config 9.9.9" >"$T/publish"
echo 0.5.7 >"$S/$DEV2/version"
date +%s >"$S/$TL1/alive"
date +%s >"$S/$DEV2/alive"
date +%s >"$S/$NEW/alive"
# A developer that ran team done just now (the dispatcher removes it 2 minutes after), alive, between turns for a
# minute, on a version too old to reload: its work is over, the update leaves it alone.
DONE61=77777777-0000-0000-0000-000000000061
mkdir -p "$S/$DONE61"
echo dev >"$S/$DONE61/role"
jq -n --argjson now "$(date +%s)" '{role: "dev", repo: "test/repo", name: "repo · dev #61 · in review · Title 61", issue: 61, state: "done", detail: "pushed 1a2b3c4 to main, its run green", since: $now}' >"$S/$DONE61/status"
echo "$T/config" >"$S/$DONE61/config"
echo "$ROOT" >"$S/$DONE61/cwd"
echo 0.5.7 >"$S/$DONE61/version"
date +%s >"$S/$DONE61/alive"
echo $(($(date +%s) - 60)) >"$S/$DONE61/idle"
# The daemon's service runs, on 0.9.0: the team on PATH, where install.sh put it (TEAM_BIN_DIR).
service_of "$T/up/team"
touch "$T/service-active"
mkdir -p "$T/state/team/cluster"
echo 0.9.0 >"$T/state/team/cluster/daemon.version"
: >"$T/service.log"
: >"$T/claude.log"
# Two live sessions with an `idle` file: the first listed in a turn (its `idle` empty, its transcript
# untouched for an hour) until the second has restarted, then between turns; the second between turns for a
# minute, its transcript touched again and again as while it waits, until it restarts. The tech lead, listed
# before them, started the update and has no `idle` file, as with a version that did not write it: its
# transcript touched until the first one has restarted. The toucher notes when the sessions' step starts (the
# daemon's line, the last before it) and when each session restarts.
mkdir -p "$T/config/projects/repo"
touch -d '1 hour ago' "$T/config/projects/repo/$DEV2.jsonl"
: >"$S/$DEV2/idle"
echo $(($(date +%s) - 60)) >"$S/$NEW/idle"
rm -f "$S/$TL1/idle"
# The second one waits in the queue for the main checkout.
cp "$R/checkout.queue" "$T/queue.saved" 2>/dev/null || : >"$T/queue.saved"
echo "$NEW" >"$R/checkout.queue"
: >"$T/update.out"
(
	n=0
	until grep -q -- "--resume $TL1 " "$T/claude.log" || [ "$n" -ge 400 ]; do
		[ -s "$T/step3-at" ] || ! grep -q '^daemon: ' "$T/update.out" || date +%s >"$T/step3-at"
		if [ ! -s "$T/new-at" ]; then
			touch "$T/config/projects/repo/$NEW.jsonl"
			if grep -q -- "--resume $NEW " "$T/claude.log"; then
				date +%s >"$T/new-at"
				date +%s >"$S/$DEV2/idle"
			fi
		fi
		if [ ! -s "$T/dev2-at" ]; then
			touch "$T/config/projects/repo/$TL1.jsonl"
			! grep -q -- "--resume $DEV2 " "$T/claude.log" || date +%s >"$T/dev2-at"
		fi
		sleep 0.2
		n=$((n + 1))
	done
	! grep -q -- "--resume $TL1 " "$T/claude.log" || date +%s >"$T/tl1-at"
) &
busy=$!
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_TRANSCRIPT_QUIET=2 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
wait "$busy"
busy=""
first=no
[ -s "$T/new-at" ] && [ -s "$T/step3-at" ] && [ $(($(cat "$T/new-at") - $(cat "$T/step3-at"))) -lt 10 ] && first=yes
ok "a session between turns restarts in the first pass, though its transcript keeps changing" "$first" "yes"
ok "one on a version too old to reload restarts as one with none recorded" "$(grep -c -- "--bg --resume $DEV2 The team plugin was updated to 9.9.9 " "$T/claude.log")" "1"
ok "one in a turn waits for the next pass, though its transcript is an hour old" "$(grep -o -e "--resume $DEV2 " -e "--resume $NEW " "$T/claude.log" | cut -d' ' -f2 | tr '\n' ' ')" "$NEW $DEV2 "
fallback=no
[ -s "$T/tl1-at" ] && [ -s "$T/dev2-at" ] && [ $(($(cat "$T/tl1-at") - $(cat "$T/dev2-at"))) -ge 5 ] && [ $(($(cat "$T/tl1-at") - $(cat "$T/dev2-at"))) -lt 20 ] && fallback=yes
ok "one with no idle file waits for its transcript to stay unchanged, then restarts the pass after" "$fallback" "yes"
ok "the one that started the update restarts last" "$(grep -o -e "--resume [^ ]* " "$T/claude.log" | cut -d' ' -f2 | tr '\n' ' ')" "$NEW $DEV2 $TL1 "
ok "each restart has its line in the log, in the order they happen" "$(grep ': backgrounded' "$T/update.out" | cut -d: -f1 | tr '\n' '|')" "repo · dev #44 · in review · Title 44|repo · dev #43 · in progress · Title 43|repo · tech lead|"
ok "nobody is left busy" "$(grep -c 'still busy' "$T/update.out")" "0"
ok "the plugin is updated on the team's account" "$(grep -c 'plugin update team@team' "$T/claude.log")" "2"
ok "9.9.9's team is installed, checked against its release, and the update goes on with it" "$("$T/up/team" version) $(grep -c "^team 9.9.9 installed in $T/up/team$" "$T/update.out") $(grep -c '^continuing with team 9.9.9$' "$T/update.out")" "9.9.9 1 1"
ok "a live session resumes on the new version" "$(grep -c -- "--bg --resume $TL1 The team plugin was updated to 9.9.9 and this session was restarted to load it. Your role.s rules may have changed: read [^ ]*/skills/tech-lead/SKILL.md again" "$T/claude.log")" "1"
ok "it is told its background commands keep running" "$(grep -- "--bg --resume $TL1 " "$T/claude.log" | grep -cF 'Then go on from where you were. Commands you started in the background before the restart (a `team main-ci --wait`, a spike'"'"'s wait) keep running and their end still reaches you: do not start them again.')" "1"
ok "and that its subagents may have been stopped, to start again when their hand-back does not come" "$(grep -- "--bg --resume $TL1 " "$T/claude.log" | grep -cF 'do not start them again. Subagents you started with the Agent tool before the restart may have been stopped: if a hand-back you wait for does not come, start that subagent again.')" "1"
ok "with no flags, which would start a copy" "$(grep -- '--resume' "$T/claude.log" | grep -c -- '--name')" "0"
ok "the one waiting in the queue for the main checkout is told to take it, no other" "$(grep -- "--bg --resume $NEW " "$T/claude.log" | grep -cF 'and end your turn. You are in the queue for the main checkout: run team checkout-scheduler checkout-request --minutes N now, N your estimate of how long you hold it (GRANTED when it is free, QUEUED otherwise).') $(grep -c 'You are in the queue for the main checkout' "$T/claude.log")" "1 1"
mv "$T/queue.saved" "$R/checkout.queue"
ok "the running daemon restarts on 9.9.9, as its install restarts the service" "$(grep -c -e 'restart team.service' -e 'bootstrap ' "$T/service.log") $(grep -cx "$svc_runs" "$T/update.out") $(grep -cx 'daemon: already on 9.9.9' "$T/update.out") $(cat "$T/state/team/cluster/daemon.version")" "1 1 1 9.9.9"
ok "before any session" "$(grep -e '^daemon: ' -e ': backgrounded' "$T/update.out" | head -1 | cut -d: -f1)" "daemon"
ok "a done session is neither stopped nor restarted, and has no line" "$(grep -c -e "--resume $DONE61" -e "^stop ${DONE61%%-*}" "$T/claude.log") $(grep -c 'dev #61' "$T/update.out") $(st "$DONE61" state)" "0 0 done"
ok "and the update says it is done" "$(tail -1 "$T/update.out" | cut -c21-)" "update done"
rm -rf "${S:?}/$DONE61"

echo "== team update: a second run right after the first restarts nothing"
: >"$T/service.log"
date +%s >"$S/$TL1/alive"
date +%s >"$S/$DEV2/alive"
date +%s >"$S/$NEW/alive"
: >"$T/claude.log"
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
ok "the plugin is updated on each account, and none gets a new version" "$(grep -c 'plugin update team@team' "$T/claude.log") $(grep -c 'is already at the latest version$' "$T/update.out")" "2 2"
ok "nothing to update" "$(grep -c '^nothing to update$' "$T/update.out")" "1"
ok "no session restarts" "$(grep -c -- '--resume' "$T/claude.log")" "0"
ok "nor the daemon" "$(wc -l <"$T/service.log" | tr -d ' ') $(grep -c '^daemon' "$T/update.out")" "0 0"
ok "and the update says it is done" "$(tail -1 "$T/update.out" | cut -c21-)" "update done"

echo "== team update: a new version on one account: the session behind it reloads it, and none restarts"
# The default account has 9.9.9 too, and 9.9.10 is published there alone. Its session runs 9.9.9; the team's
# account stays on 9.9.9, where its sessions, restarted by the first run, run it already. The daemon runs the
# machine's one team, which becomes 9.9.10.
# The session behind reloads it by itself (hooks/sessions.tsx): its `version` reaches 9.9.10 a few seconds in.
ACC=55555555-0000-0000-0000-000000000045
mkdir -p "$T/home/.claude/plugins/cache/team/team" "$S/$ACC"
ln -s "$T/releases/9.9.9" "$T/home/.claude/plugins/cache/team/team/9.9.9"
release 9.9.10
echo "$T/home/.claude 9.9.10" >>"$T/publish"
echo dev >"$S/$ACC/role"
echo '{"role":"dev","repo":"test/repo","name":"repo · dev #45 · in progress · Title 45","issue":45,"state":"working"}' >"$S/$ACC/status"
echo >"$S/$ACC/config"
echo "$ROOT" >"$S/$ACC/cwd"
for id in $TL1 $DEV2 $NEW $ACC; do
	date +%s >"$S/$id/alive"
	echo 9.9.9 >"$S/$id/version"
done
ok "the daemon runs 9.9.9" "$(cat "$T/state/team/cluster/daemon.version")" "9.9.9"
: >"$T/service.log"
: >"$T/claude.log"
(
	sleep 3
	echo 9.9.10 >"$S/$ACC/version"
) &
reloader=$!
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
wait "$reloader"
ok "the default account gets 9.9.10" "$(grep -c '^account .*/home/.claude: Plugin "team" updated to 9.9.10$' "$T/update.out")" "1"
ok "no session restarts" "$(grep -c -e '--resume' -e '^stop ' "$T/claude.log")" "0"
ok "the update waits for the session behind to reach 9.9.10, and says so" "$(grep -c '^repo · dev #45 · in progress · Title 45: now on 9.9.10$' "$T/update.out")" "1"
ok "every session already on its account's newest version is left alone, with its line" "$(grep ': already on 9.9.9$' "$T/update.out" | grep -v '^daemon' | cut -d: -f1 | sort | tr '\n' '|')" "repo · dev #43 · in progress · Title 43|repo · dev #44 · in review · Title 44|repo · tech lead|"
ok "the daemon restarts on 9.9.10, the team every account runs" "$(grep -c -e 'restart team.service' -e 'bootstrap ' "$T/service.log") $(cat "$T/state/team/cluster/daemon.version")" "1 9.9.10"
ok "and the update says it is done" "$(tail -1 "$T/update.out" | cut -c21-)" "update done"

echo "== team update: a new version on the team's account restarts the daemon, and no session"
# 9.9.11 published on the team's account, where the sessions run 9.9.9. The two developers
# reload it by themselves: one as soon as it is installed, before the update looks at the sessions, the other
# a few seconds in; the tech lead, which started the update, reloads like them but has not when the update
# stops waiting.
release 9.9.11
echo "$T/config 9.9.11" >>"$T/publish"
echo "$S/$DEV2 9.9.11" >"$T/reloads"
for id in $TL1 $DEV2 $NEW $ACC; do date +%s >"$S/$id/alive"; done
# The daemon runs 9.9.10, and its service is slow to start a new one: when the update looks at it, the one install.sh
# restarted has not said its version yet, so the update restarts the service itself.
echo 9.9.10 >"$T/state/team/cluster/daemon.version"
touch "$T/service-slow"
: >"$T/service.log"
: >"$T/claude.log"
(
	sleep 3
	echo 9.9.11 >"$S/$NEW/version"
) &
reloader=$!
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_GONE=1 UPDATE_WAIT=5 team update run >"$T/update.out" 2>&1
wait "$reloader"
ok "the daemon is restarted on 9.9.11, by its install and by the update" "$(grep -c -e 'restart team.service' -e 'bootstrap ' -e 'kickstart -k ' "$T/service.log") $(grep -cx 'daemon: restarted on team 9.9.11' "$T/update.out")" "2 1"
ok "no session restarts, the one that started the update neither" "$(grep -c -e '--resume' -e '^stop ' "$T/claude.log")" "0"
ok "each session that reached 9.9.11 has its line, the one that reloaded before the update looked at it too" "$(grep ': now on 9.9.11$' "$T/update.out" | cut -d: -f1 | sort | tr '\n' '|') $(grep -c ': already on 9.9.11$' "$T/update.out")" "repo · dev #43 · in progress · Title 43|repo · dev #44 · in review · Title 44| 0"
ok "the one on another account, already on its newest, is left alone" "$(grep -c '^repo · dev #45 · in progress · Title 45: already on 9.9.10$' "$T/update.out")" "1"
ok "one still behind when the update stops waiting is reported, last" "$(tail -2 "$T/update.out" | head -1)" "repo · tech lead: still behind after 0 minutes, on 9.9.9"
ok "and the update says it is done" "$(tail -1 "$T/update.out" | cut -c21-)" "update done"
rm -f "$T/service-slow"
rm -rf "${S:?}/$ACC" "$T/home/.claude/plugins"
rm -f "$S/$TL1/version" "$S/$DEV2/version" "$S/$NEW/version" "$T/config/plugins/cache/team/team/9.9.11"
: >"$T/publish"
: >"$T/reloads"

echo "== team update: every account of the accounts file, whether or not a session ran on it here"
# The accounts file names the default account and the sessions' one, each written another way than the sessions
# write it, and three accounts no session ran on here: one with the plugin, behind 9.9.11, published there; one
# whose folder does not exist; one with no plugin installed. The sessions run their account's newest version.
mkdir -p "$XDG_CONFIG_HOME/team" "$T/home/.claude-other/plugins/cache/team/team" "$T/home/.claude-bare"
ln -s "$T/releases/9.9.9" "$T/home/.claude-other/plugins/cache/team/team/9.9.9"
jq -n --arg team "$T/config/" '{other: "~/.claude-other", gone: "~/.claude-gone", bare: "~/.claude-bare", test: $team, me: "~/.claude"}' >"$XDG_CONFIG_HOME/team/accounts.json"
echo "$T/home/.claude-other 9.9.11" >"$T/publish"
for id in $TL1 $DEV2 $NEW; do
	date +%s >"$S/$id/alive"
	echo 9.9.9 >"$S/$id/version"
done
: >"$T/claude.log"
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
ok "the plugin is updated on the default account, the sessions' and the file's, each once" "$(grep -c 'plugin update team@team' "$T/claude.log") | $(grep '^account ' "$T/update.out" | grep -v ': skipped, ' | cut -d: -f1 | sort | tr '\n' '|')" "3 | account $T/config|account $T/home/.claude|account $T/home/.claude-other|"
ok "the one no session ran on here gets 9.9.11" "$(grep -c "^account $T/home/.claude-other: Plugin \"team\" updated to 9.9.11\$" "$T/update.out") $(ls "$T/home/.claude-other/plugins/cache/team/team" | tr '\n' ' ')" "1 9.9.11 9.9.9 "
ok "one whose folder does not exist is skipped, with its line" "$(grep -c "^account $T/home/.claude-gone: skipped, its folder does not exist\$" "$T/update.out") $([ -e "$T/home/.claude-gone" ] && echo made || echo none)" "1 none"
ok "one with no plugin installed is skipped, with its line, and nothing is installed there" "$(grep -c "^account $T/home/.claude-bare: skipped, no team plugin installed (team setup installs it)\$" "$T/update.out") $([ -e "$T/home/.claude-bare/plugins" ] && echo installed || echo none)" "1 none"
ok "no session restarts" "$(grep -c -e '--resume' -e '^stop ' "$T/claude.log")" "0"
ok "and the update says it is done" "$(tail -1 "$T/update.out" | cut -c21-)" "update done"
# The file is not valid: the update goes by the last good one the daemon kept, as the daemon does; with none
# kept, by none.
echo '{"other": ' >"$XDG_CONFIG_HOME/team/accounts.json"
echo '{"other": "~/.claude-other"}' >"$T/state/team/cluster/accounts.good.json"
: >"$T/claude.log"
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
ok "an accounts file that is not valid: the last good one the daemon kept" "$(grep -c 'plugin update team@team' "$T/claude.log") | $(grep '^account ' "$T/update.out" | cut -d: -f1 | sort | tr '\n' '|') | $(tail -2 "$T/update.out" | head -1)" "3 | account $T/config|account $T/home/.claude|account $T/home/.claude-other| | nothing to update"
rm "$T/state/team/cluster/accounts.good.json"
: >"$T/claude.log"
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
ok "with none kept, no account of the file" "$(grep -c 'plugin update team@team' "$T/claude.log") | $(grep '^account ' "$T/update.out" | cut -d: -f1 | sort | tr '\n' '|')" "2 | account $T/config|account $T/home/.claude|"
rm -rf "$T/home/.claude-other" "$T/home/.claude-bare"
rm -f "$XDG_CONFIG_HOME/team/accounts.json" "$S/$TL1/version" "$S/$DEV2/version" "$S/$NEW/version"
: >"$T/publish"

echo "== team update: started by an older version, the newest one restarts the sessions"
# An older version, built from a copy of this checkout whose restart prompt lacks a sentence of the newer one's.
CACHE="$T/config/plugins/cache/team/team"
sentence='Commands you started in the background before the restart'
mkdir -p "$T/old"
cp -R "$W/cmd" "$W/internal" "$W/briefs" "$W/.claude-plugin" "$W/embed.go" "$W/go.mod" "$W/go.sum" "$T/old/"
sed "s/ $sentence.*do not start them again\.//" "$W/internal/cli/update.go" >"$T/old/internal/cli/update.go"
ok "the older version's prompt lacks the sentence" "$(grep -c "$sentence" "$T/old/internal/cli/update.go")" "0"
release 0.0.1 "$T/old"
# The older version alone installed, by this run: it is the newest, it goes on by itself.
put_team "$T/dl/v0.0.1/team_$platform"
rm "$CACHE/9.9.9"
echo "$T/config 0.0.1" >"$T/publish"
date +%s >"$S/$TL1/alive"
: >"$T/claude.log"
UPDATE_QUIET=0 UPDATE_TRANSCRIPT_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
ok "the newest version installed hands over to nobody" "$(grep -c '^continuing with team' "$T/update.out") $(grep -c -- "--bg --resume $TL1 The team plugin was updated to 0.0.1 " "$T/claude.log")" "0 1"
ok "and restarts with its own prompt" "$(grep -- "--bg --resume $TL1 " "$T/claude.log" | grep -c "$sentence")" "0"
# 9.9.9 published too: the older version updates the plugin and installs 9.9.9's team, which goes on.
echo "$T/config 9.9.9" >>"$T/publish"
date +%s >"$S/$TL1/alive"
date +%s >"$S/$DEV2/alive"
: >"$T/claude.log"
CLAUDE_CODE_SESSION_ID=$TL1 UPDATE_QUIET=0 UPDATE_TRANSCRIPT_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
ok "the log notes the hand-over, to the team it installed" "$(grep -c '^continuing with team 9.9.9$' "$T/update.out") $("$T/up/team" version)" "1 9.9.9"
ok "the restarted sessions get the newer prompt" "$(grep -- "--bg --resume $TL1 The team plugin was updated to 9.9.9 " "$T/claude.log" | grep -c "$sentence") $(grep -- "--bg --resume $DEV2 The team plugin was updated to 9.9.9 " "$T/claude.log" | grep -c "$sentence")" "1 1"
ok "the plugin is updated once on each account" "$(grep -c 'plugin update team@team' "$T/claude.log")" "2"
ok "the one that started the update restarts last" "$(grep -- '--bg --resume' "$T/claude.log" | tail -1 | cut -d' ' -f3)" "$TL1"
ok "and the log says once that the update starts, and that it is done" "$(grep -c 'update starts$' "$T/update.out") $(tail -1 "$T/update.out" | cut -c21-)" "1 update done"

echo "== team update restart: a session whose reload failed restarts, in the background, its lines in the update's log"
# A developer on a version that reloads by itself, behind 9.9.9: its reload failed, and its module runs this.
ulog="$T/state/team/update.log"
echo "an earlier update's line" >"$ulog"
echo 9.9.8 >"$S/$DEV2/version"
echo $(($(date +%s) - 60)) >"$S/$DEV2/idle"
: >"$T/claude.log"
out=$(UPDATE_QUIET=0 UPDATE_GONE=1 team update restart "$DEV2" 2>&1)
code=$?
ok "it answers at once, with nothing to say" "$code [$out]" "0 []"
n=0
until grep -q ': backgrounded' "$ulog" || [ "$n" -ge 100 ]; do
	sleep 0.1
	n=$((n + 1))
done
ok "that session alone restarts" "$(grep -o -e "--resume [^ ]* " "$T/claude.log" | cut -d' ' -f2 | tr '\n' ' ')" "$DEV2 "
ok "on the newest version installed, with the restart's prompt" "$(grep -c -- "--bg --resume $DEV2 The team plugin was updated to 9.9.9 and this session was restarted to load it. Your role's rules may have changed: read [^ ]*/briefs/dev.md and [^ ]*/briefs/common.md again now, whole, and follow them" "$T/claude.log")" "1"
ok "the update's log says so, after what it held" "$(head -1 "$ulog") | $(grep -c ' repo · dev #43 · in progress · Title 43: its reload failed, it restarts$' "$ulog") | $(grep -c '^repo · dev #43 · in progress · Title 43: backgrounded' "$ulog")" "an earlier update's line | 1 | 1"
# Rolled back from 9.9.11 to 9.9.9: Claude Code left 9.9.11's folder behind, marked .orphaned_at.
ln -s "$T/releases/9.9.11" "$CACHE/9.9.11"
date +%s >"$CACHE/9.9.11/.orphaned_at"
: >"$T/claude.log"
UPDATE_QUIET=0 UPDATE_GONE=1 team update restart "$DEV2" --now >/dev/null 2>&1
ok "a newer folder marked .orphaned_at is not installed: the restart is on the newest one without the mark" "$(grep -c -- "--bg --resume $DEV2 The team plugin was updated to 9.9.9 and this session was restarted to load it. Your role's rules may have changed: read $CACHE/9.9.9/briefs/dev.md and $CACHE/9.9.9/briefs/common.md again" "$T/claude.log") $(grep -c '9\.9\.11' "$T/claude.log")" "1 0"
rm -f "$CACHE/9.9.11/.orphaned_at" "$CACHE/9.9.11"
rm -f "$S/$DEV2/version"

echo "== team daemon: a newer team installed at its path takes over"
cd "$ROOT" || exit 1
# A daemon started from 0.0.1, as its service starts it, its cycle a second long: once install.sh puts 9.9.9 in
# its place, it exits at its next cycle, for the service to start 9.9.9. The service is slow: the daemon's own
# files say what runs. Nothing in the queue, so no developer starts here.
CL="$T/state/team/cluster"
saved_queue=$(cat "$G/queue")
: >"$G/queue"
touch "$T/service-slow"
# daemon_of <team>: that team's daemon on this machine, detached; its pid.
daemon_of() { DAEMON_CYCLE=1 TEAM_PORT=0 TEAM_MDNS=off TEAM_MACHINE=box-up sh -c '"$1" daemon >/dev/null 2>&1 </dev/null & echo $!' sh "$1"; }
put_team "$T/dl/v0.0.1/team_$platform"
rm -f "$CL/daemon.log"
old=$(daemon_of "$T/up/team")
waits 20 eval 'grep -q "^[0-9: -]* team 0.0.1 on box-up, peer " "$CL/daemon.log" 2>/dev/null'
ok "started from 0.0.1, it runs 0.0.1" "$(cat "$CL/daemon.version" 2>/dev/null) $(cat "$CL/daemon.pid" 2>/dev/null)" "0.0.1 $old"
sh "$T/releases/9.9.9/install.sh" --if-needed >/dev/null
waits 20 eval '! kill -0 "$old" 2>/dev/null'
ok "9.9.9 installed in its place: at its next cycle it exits, for the service to start 9.9.9" "$(kill -0 "$old" 2>/dev/null && echo alive || echo gone) $(grep -c ' now on team 9.9.9: the service starts it$' "$CL/daemon.log")" "gone 1"
pid=$(daemon_of "$T/up/team")
sleep 3
ok "with no newer team, the one the service starts keeps running, cycle after cycle" "$(kill -0 "$pid" 2>/dev/null && echo alive || echo gone) $(cat "$CL/daemon.version") $(grep -c 'now on team' "$CL/daemon.log")" "alive 9.9.9 1"
# A team at its path that does not say its version (a broken install): it is no newer, the daemon stays and runs
# the repositories' cycles with it.
mkdir -p "$T/real"
cp "$T/up/team" "$T/real/team"
printf '#!/bin/sh\n[ "$1" != version ] || exit 1\nexec "%s" "$@"\n' "$T/real/team" >"$T/up/.team.t"
chmod +x "$T/up/.team.t"
mv -f "$T/up/.team.t" "$T/up/team"
rm -f "$R/board.json"
waits 20 test -f "$R/board.json"
ok "a team at its path that does not say its version: it stays, and runs the cycles with it" "$([ -f "$R/board.json" ] && echo yes || echo no) $(kill -0 "$pid" 2>/dev/null && echo alive || echo gone) $(grep -c 'now on team' "$CL/daemon.log")" "yes alive 1"
kill "$pid" 2>/dev/null
waits 20 eval '! kill -0 "$pid" 2>/dev/null'
ok "it stops on a signal, and its pid file goes" "$(kill -0 "$pid" 2>/dev/null && echo alive || echo gone) $([ -f "$CL/daemon.pid" ] && echo pid || echo no-pid)" "gone no-pid"
put_team "$T/real/team"
printf '%s\n' "$saved_queue" >"$G/queue"
rm -f "$T/service-slow"

echo "== team update: a session that holds the main checkout restarts only once it has given it back"
# 9.9.12 published on the team's account. The developer, too old to reload by itself and between turns, holds
# the main checkout, testing there; the other live sessions run 9.9.12 already. It gives the checkout back once
# the update's first pass has looked at every session (the last one listed has its line).
release 9.9.12
echo "$T/config 9.9.12" >>"$T/publish"
for id in $TL1 $NEW; do echo 9.9.12 >"$S/$id/version"; done
for id in $TL1 $DEV2 $NEW; do date +%s >"$S/$id/alive"; done
echo $(($(date +%s) - 60)) >"$S/$DEV2/idle"
cd "$ROOT/.claude/worktrees/43-other" || exit 1
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null; code=$?
ok "the developer holds the checkout" "$code $(sed -n 1p "$R/checkout")" "0 $DEV2"
cd "$ROOT" || exit 1
: >"$T/claude.log"
: >"$T/update.out"
(
	n=0
	until grep -q '^repo · dev #44 · [^:]*: [a-z]* on 9.9.12$' "$T/update.out" || [ "$n" -ge 300 ]; do
		sleep 0.1
		n=$((n + 1))
	done
	grep -c -- "--resume $DEV2 " "$T/claude.log" >"$T/held-restarts"
	cd "$ROOT/.claude/worktrees/43-other" && CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-release >/dev/null
) &
giver=$!
UPDATE_QUIET=0 UPDATE_GONE=1 team update run >"$T/update.out" 2>&1
wait "$giver"
ok "while it holds the checkout it does not restart" "$(cat "$T/held-restarts")" "0"
ok "once it has given it back it restarts, on the new version" "$(grep -o -e "--resume [^ ]* " "$T/claude.log" | cut -d' ' -f2 | tr '\n' ' ') $(grep -c -- "--bg --resume $DEV2 The team plugin was updated to 9.9.12 " "$T/claude.log")" "$DEV2  1"
ok "and the update says it is done" "$(tail -1 "$T/update.out" | cut -c21-)" "update done"

echo "== team update restart: one still holding the checkout when the update stops waiting is left on its version"
cd "$ROOT/.claude/worktrees/43-other" || exit 1
date +%s >"$S/$DEV2/alive"
CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-request --minutes 30 >/dev/null
cd "$ROOT" || exit 1
: >"$T/claude.log"
out=$(UPDATE_QUIET=0 UPDATE_GONE=1 UPDATE_WAIT=3 team update restart "$DEV2" --now 2>&1)
ok "it does not restart" "$(grep -c -e '--resume' -e '^stop ' "$T/claude.log")" "0"
ok "and the log says it still holds the checkout" "$(printf '%s\n' "$out" | tail -1)" "repo · dev #43 · in progress · Title 43: still holds the checkout after 0 minutes, left on its version"
cd "$ROOT/.claude/worktrees/43-other" && CLAUDE_CODE_SESSION_ID=$DEV2 team checkout-scheduler checkout-release >/dev/null
cd "$ROOT" || exit 1
rm -f "$S/$TL1/version" "$S/$NEW/version"
# The build from source again, for the checks that follow.
rm -f "$T/up/team"
# The shell remembers where it found team: it looks for it again.
hash -r

echo "== a fork's clone: the team's repository is origin's, never gh's default"
cd "$ROOT" || exit 1
# origin is the team's repository, test/repo; upstream another one, someone/else, the one a fork comes from, its
# default branch trunk, three commits ahead of origin's main. gh has no default repository here (gh repo view
# with no repository is not answered), and with gh-repo-log each gh call is logged after its GH_REPO.
# commit_on <ref> <branch>: a new commit on top of <ref>, pushed to origin's <branch> from another clone, so the
# main checkout knows nothing of it until it fetches.
commit_on() {
	c=$(git -C "$T/landed" -c user.email=t@t -c user.name=t commit-tree -p "$1" -m "on $2" "$1^{tree}")
	git -C "$T/landed" push -q origin "$c:refs/heads/$2"
	echo "$c"
}
mkdir -p "$T/someone"
git init -q --bare -b trunk "$T/someone/else.git"
git -C "$T/landed" fetch -q origin
trunk=$(git -C "$T/landed" rev-parse origin/main)
for i in 1 2 3; do trunk=$(git -C "$T/landed" -c user.email=t@t -c user.name=t commit-tree -p "$trunk" -m "upstream $i" "$trunk^{tree}"); done
git -C "$T/landed" push -q "$T/someone/else.git" "$trunk:refs/heads/trunk"
git -C "$ROOT" remote add upstream "$T/someone/else.git"
touch "$G/gh-repo-log"
: >"$G/gh-repo.log"
: >"$T/bg-gh-repo.log"
# The issue's branch, cut from upstream's trunk and pushed to origin.
forked=$(commit_on "$trunk" 80-fork-thing)
FRK=88888888-0000-0000-0000-000000000080
cat >"$T/agents.json" <<EOF
[{"id":"abcd1234","sessionId":"$FRK","name":"repo · dev #80","status":"running","state":"working"}]
EOF
out=$(team start-dev 80 --here 2>&1); code=$?
ok "team start-dev fetches the issue's branch from origin" "$code $(git -C "$WT/80-fork-thing" rev-parse HEAD 2>/dev/null) $(git -C "$WT/80-fork-thing" rev-parse --abbrev-ref '@{upstream}' 2>/dev/null)" "0 $forked origin/80-fork-thing"
ok "and the session it starts works on origin's repository: GH_REPO in its settings, none in its environment" "$(cat "$T/bg-gh-repo.log")" "none test/repo $WT/80-fork-thing"
ok "the hooks module's remote is origin" "$(cat "$R/remote")" "origin"
date +%s >"$S/$FRK/alive"
cd "$WT/80-fork-thing" || exit 1
echo "Da quale remote parto?" | CLAUDE_CODE_SESSION_ID=$FRK team comment 80 "tech lead" >/dev/null 2>&1
echo "Provato il fetch da upstream" | CLAUDE_CODE_SESSION_ID=$FRK team note 80 >/dev/null 2>&1
ok "team comment and team note write on origin's repository" "$(tail -2 "$G/comment-repos" | cut -d' ' -f2 | paste -sd' ' -)" "test/repo test/repo"
# The code review reads the branch against the default branch it was cut from: upstream's trunk.
CLAUDE_CODE_SESSION_ID=$FRK team review request 80 >/dev/null 2>&1; code=$?
ok "team review request records upstream's default branch as the base" "$code $(cut -f1,2,6,7 "$R/review/80")" "0 requested${tab}$forked${tab}upstream${tab}trunk"
cd "$ROOT" || exit 1
REV=99999999-0000-0000-0000-000000000080
echo "[{\"id\":\"abcd1234\",\"sessionId\":\"$REV\",\"status\":\"running\",\"state\":\"working\"}]" >"$T/agents.json"
: >"$T/claude.log"
: >"$T/bg-gh-repo.log"
team start-review 80 >/dev/null 2>&1; code=$?
ok "the reviewer's brief reads the change against it, the branch fetched from origin" "$code $(grep -cF "\`git fetch -q upstream trunk\` and \`git fetch -q origin 80-fork-thing\`, then \`git diff upstream/trunk...$forked\`, \`git log upstream/trunk..$forked\`" "$T/claude.log") $(grep -c '{{' "$T/claude.log")" "0 1 0"
ok "and the reviewer works on origin's repository too" "$(cat "$T/bg-gh-repo.log")" "none test/repo $ROOT"
# A request an older version wrote names no base: read against the default branch on origin.
printf 'requested\t%s\t80\t%s\t80-fork-thing\n' "$forked" "$FRK" >"$R/review/80"
: >"$T/claude.log"
team start-review 80 >/dev/null 2>&1; code=$?
ok "a request with no base, from an older version: against origin's default branch" "$code $(grep -cF "\`git fetch -q origin main\` and \`git fetch -q origin 80-fork-thing\`, then \`git diff origin/main...$forked\`" "$T/claude.log")" "0 1"
CLAUDE_CODE_SESSION_ID=$REV team review pass 80 "reads the fork" >/dev/null
# The default branch comes from origin, never from upstream.
cd "$WT/80-fork-thing" || exit 1
CLAUDE_CODE_SESSION_ID=$FRK team checkout-scheduler checkout-request --minutes 30 >/dev/null 2>&1; code=$?
ok "checkout-request puts the main checkout on the branch as origin has it" "$code $(git -C "$ROOT" rev-parse HEAD)" "0 $forked"
newmain=$(commit_on "$(git -C "$T/landed" rev-parse origin/main)" main)
CLAUDE_CODE_SESSION_ID=$FRK team checkout-scheduler checkout-release >/dev/null 2>&1; code=$?
ok "checkout-release updates the default branch from origin" "$code $(git -C "$ROOT" rev-parse --abbrev-ref HEAD) $(git -C "$ROOT" rev-parse HEAD)" "0 main $newmain"
# An update that fails: the main checkout's main has a commit origin's has not, and origin's main another one, so
# the fast-forward fails each of its three tries.
CLAUDE_CODE_SESSION_ID=$FRK team checkout-scheduler checkout-request --minutes 30 >/dev/null 2>&1
mine=$(git -C "$ROOT" -c user.email=t@t -c user.name=t commit-tree -p main -m "not pushed" "main^{tree}")
git -C "$ROOT" update-ref refs/heads/main "$mine"
commit_on "$newmain" main >/dev/null
out=$(CLAUDE_CODE_SESSION_ID=$FRK team checkout-scheduler checkout-release 2>&1); code=$?
ok "an update that fails: the checkout given back on the default branch as it was, and the command fails saying what failed" "$code $(held) $(git -C "$ROOT" rev-parse --abbrev-ref HEAD) $(git -C "$ROOT" rev-parse HEAD) | $(printf '%s\n' "$out" | tail -1)" "1 free main $mine | given back, but not updated: git merge --ff-only of origin/main failed, so the checkout is on main as it was"
ok "after git's own error, once for each try" "$(printf '%s\n' "$out" | grep -c '^fatal: ')" "3"
ok "and the giver is back in its worktree" "$(st "$FRK" place) | $(st "$FRK" detail)" "worktree 80 | gave the checkout back"
# Each command's first call, the one that resolves the repository, names it: GH_REPO is set from its answer.
ok "every gh call of the section works on origin's repository: GH_REPO, or gh repo view naming it" "$(grep -v -e '^test/repo ' -e '^none repo view test/repo ' "$G/gh-repo.log" | sort -u) $(grep -c ' repo view --json' "$G/gh-repo.log")" " 0"
rm -f "$G/gh-repo-log"
cd "$ROOT" || exit 1
git -C "$ROOT" reset -q --hard origin/main
git -C "$ROOT" remote remove upstream

echo "== two repositories on one machine: a session gets its repository's GH_REPO through its settings, none in its environment"
# someone/else's main checkout beside test/repo's, a code review asked for on each, and the reviewer of each
# started right after the other's, by a command whose environment names the other repository (GH_REPO), as one
# run by a session of that repository has it. With gh-repo-log, each gh call is logged after its GH_REPO.
git clone -q "$T/someone/else.git" "$T/someone/else"
RS="$T/state/team/repos/someone_else"
mkdir -p "$RS/review"
printf 'requested\t%s\t7\t%s\t7-other\torigin\ttrunk\n' "$(git -C "$T/someone/else" rev-parse HEAD)" "$FRK" >"$RS/review/7"
printf 'requested\t%s\t81\t%s\t81-thing\torigin\tmain\n' "$(git -C "$ROOT" rev-parse HEAD)" "$FRK" >"$R/review/81"
REVS=77777777-0000-0000-0000-000000000007
REVR=77777777-0000-0000-0000-000000000081
touch "$G/gh-repo-log"
: >"$T/bg-gh-repo.log"
: >"$G/gh-repo.log"
cd "$T/someone/else" || exit 1
echo "[{\"id\":\"abcd1234\",\"sessionId\":\"$REVS\",\"status\":\"running\",\"state\":\"working\"}]" >"$T/agents.json"
GH_REPO=test/repo team start-review 7 >/dev/null 2>&1; code=$?
mv "$G/gh-repo.log" "$G/gh-repo-s.log"
cd "$ROOT" || exit 1
echo "[{\"id\":\"abcd1234\",\"sessionId\":\"$REVR\",\"status\":\"running\",\"state\":\"working\"}]" >"$T/agents.json"
GH_REPO=someone/else team start-review 81 >/dev/null 2>&1; code="$code $?"
ok "each session gets its own repository's GH_REPO in its settings, and none in its environment" "$code | $(paste -sd'|' - <"$T/bg-gh-repo.log")" "0 0 | none someone/else $T/someone/else|none test/repo $ROOT"
# Each command's first call, the one that resolves the repository, names it (gh repo view <owner>/<name>).
ok "each command's own gh calls go to its repository: GH_REPO, or gh repo view naming it" "$(grep -v -e '^someone/else ' -e '^[^ ]* repo view someone/else ' "$G/gh-repo-s.log" | sort -u)|$(grep -v -e '^test/repo ' -e '^[^ ]* repo view test/repo ' "$G/gh-repo.log" | sort -u)|$(grep -c '^someone/else issue view 7 ' "$G/gh-repo-s.log") $(grep -c '^test/repo issue view 81 ' "$G/gh-repo.log")" "||2 2"
rm -f "$G/gh-repo-log" "$G/gh-repo-s.log" "$R/review/81"
rm -rf "$T/someone/else" "$RS" "$S/$REVS" "$S/$REVR"

echo "== .githooks/pre-push: the checks before every push that brings commits, in the main checkout and in every worktree"
# A clone with this repository's hook, enabled as CLAUDE.md says, and a worktree of it. Its checks are stubs:
# its own tests/e2e.sh and, first on PATH, a go, a golangci-lint and a claude. Each check that runs is a line of checks.log, its name
# then the folder it runs in and the GIT_DIR it sees; a check fails while fails-<name> is there.
H="$T/hooked"
mkdir -p "$H/bin"
git init -q --bare -b main "$H/repo.git"
git clone -q "$H/repo.git" "$H/clone" 2>/dev/null
HK="$H/clone"
mkdir -p "$HK/.githooks" "$HK/tests"
cp "$W/.githooks/pre-push" "$HK/.githooks/pre-push"
cat >"$H/check" <<'EOF'
#!/bin/sh
# check <name>: one check of the hooked clone.
echo "$1 $(pwd -P) GIT_DIR=${GIT_DIR:-}" >>"$TT/hooked/checks.log"
[ ! -f "$TT/hooked/fails-$1" ] || { echo "$1: what failed"; exit 1; }
EOF
printf '#!/bin/sh\nexec sh "$TT/hooked/check" e2e\n' >"$HK/tests/e2e.sh"
printf '#!/bin/sh\nexec sh "$TT/hooked/check" "$1-$2$3"\n' >"$H/bin/claude"
printf '#!/bin/sh\nexec sh "$TT/hooked/check" "go-$1"\n' >"$H/bin/go"
printf '#!/bin/sh\nexec sh "$TT/hooked/check" "golangci-lint-$1"\n' >"$H/bin/golangci-lint"
chmod +x "$H/bin/claude" "$H/bin/go" "$H/bin/golangci-lint"
git -C "$HK" config core.hooksPath .githooks
git -C "$HK" add -A
git -C "$HK" -c user.email=t@t -c user.name=t commit -q -m init
# hpush <folder> <git push argument>...: a push from <folder>, the checks' stubs first on PATH.
hpush() { (cd "$1" && shift && PATH="$H/bin:$PATH" git push "$@" 2>&1); }
# hcommit <folder>: a new commit there.
hcommit() { date +%s%N >>"$1/work.txt"; git -C "$1" add work.txt; git -C "$1" -c user.email=t@t -c user.name=t commit -q -m work; }
# hremote <ref>: where <ref> is on the hooked clone's remote, or none.
hremote() { git -C "$HK" ls-remote origin "refs/heads/$1" | cut -f1 | grep . || echo none; }
# hran: the checks that ran since the last call, one line, and the folder each ran in, said as the clone, the
# worktree or another; any GIT_DIR they saw.
hran() {
	sed -e "s#$(cd "$HK" && pwd -P)#clone#" -e "s#$(cd "$H" && pwd -P)/wt#worktree#" "$H/checks.log" | tr '\n' ',' | sed 's/,$//'
	: >"$H/checks.log"
}
: >"$H/checks.log"
out=$(hpush "$HK" -q origin main); code=$?
pushed=$(git -C "$HK" rev-parse HEAD)
ok "every check passes: the push goes through" "$code $(hremote main)" "0 $pushed"
ok "after every check, each once, in the root of the checkout that pushes, with no GIT_DIR of git's" "$(hran)" "go-vet clone GIT_DIR=,go-test clone GIT_DIR=,golangci-lint-run clone GIT_DIR=,e2e clone GIT_DIR=,plugin-test. clone GIT_DIR=,plugin-validate. clone GIT_DIR="
for c in go-vet go-test golangci-lint-run e2e plugin-test. plugin-validate.; do
	hcommit "$HK"
	touch "$H/fails-$c"
	out=$(hpush "$HK" -q origin main); code=$?
	rm -f "$H/fails-$c"
	ok "$c fails: the push stops, saying which check failed and what it printed" "$code $(hremote main) | $(printf '%s\n' "$out" | grep -E '^(pre-push|'"$c"'):' | grep -v ': passed$')" "1 $pushed | $c: what failed
pre-push: $(printf '%s' "$c" | sed -e 's/^e2e$/sh tests\/e2e.sh/' -e 's/^plugin-\(.*\)\.$/claude plugin \1 ./' -e 's/^go-\(.*\)$/go \1 .\/.../' -e 's/^golangci-lint-run$/golangci-lint run/'): FAILED
pre-push: a check failed: nothing is pushed"
	ok "and every check ran all the same" "$(hran | tr ',' '\n' | cut -d' ' -f1 | tr '\n' ' ')" "go-vet go-test golangci-lint-run e2e plugin-test. plugin-validate. "
done
# A push that only deletes remote refs carries no commit: no check runs, even one that would fail.
out=$(hpush "$HK" -q origin HEAD:gone); code=$?
: >"$H/checks.log"
touch "$H/fails-e2e"
out=$(hpush "$HK" -q origin --delete gone); code=$?
ok "a push that only deletes a branch runs no checks: it goes, with a check that would fail" "$code $(hremote gone) [$(hran)]" "0 none []"
rm -f "$H/fails-e2e"
out=$(hpush "$HK" -q origin HEAD:gone HEAD:gone2); code=$?
: >"$H/checks.log"
touch "$H/fails-e2e"
out=$(hpush "$HK" -q origin --delete gone gone2); code=$?
ok "nor one that deletes two" "$code $(hremote gone) $(hremote gone2) [$(hran)]" "0 none none []"
rm -f "$H/fails-e2e"
out=$(hpush "$HK" -q origin HEAD:gone); code=$?
gone_at=$(git -C "$HK" rev-parse HEAD)
# A commit the remote has not got: one gone has, sent again, would bring none.
hcommit "$HK"
: >"$H/checks.log"
touch "$H/fails-e2e"
out=$(hpush "$HK" -q origin HEAD:main :gone); code=$?
ok "a push that deletes a branch and sends a commit runs them all: one fails, nothing goes" "$code $(hremote main) $(hremote gone) $(hran | tr ',' '\n' | cut -d' ' -f1 | tr '\n' ' ')" "1 $pushed $gone_at go-vet go-test golangci-lint-run e2e plugin-test. plugin-validate. "
date +%s%N >>"$HK/work.txt"
out=$(hpush "$HK" -q origin --delete gone); code=$?
git -C "$HK" checkout -q HEAD -- work.txt
ok "one that only deletes, with a tracked file changed and not committed: no check either, it goes" "$code $(hremote gone) [$(hran)]" "0 none []"
rm -f "$H/fails-e2e"
# The checks read the checkout: the push has to carry what it holds, or it stops before any check.
held=$(git -C "$HK" rev-parse HEAD)
date +%s%N >>"$HK/work.txt"
out=$(hpush "$HK" -q origin main); code=$?
ok "a tracked file changed and not committed: the push stops before any check, naming it" "$code $(hremote main) [$(hran)] | $out" "1 $pushed [] |  M work.txt
pre-push: uncommitted changes to tracked files, above: the checks would not read what is pushed; commit or undo them, then push again
error: failed to push some refs to '$H/repo.git'"
git -C "$HK" add work.txt
out=$(hpush "$HK" -q origin main); code=$?
ok "and so does one staged" "$code $(hremote main) [$(hran)] $(printf '%s\n' "$out" | head -1)" "1 $pushed [] M  work.txt"
git -C "$HK" checkout -q HEAD -- work.txt
date +%s%N >"$HK/new.txt"
out=$(hpush "$HK" -q origin HEAD:untracked); code=$?
rm -f "$HK/new.txt"
ok "a file git does not track does not stop it" "$code $(hremote untracked) $(hran | tr ',' '\n' | cut -d' ' -f1 | tr '\n' ' ')" "0 $held go-vet go-test golangci-lint-run e2e plugin-test. plugin-validate. "
# git runs the hook for a push with nothing to send too, with no ref on stdin: it is not one that only deletes.
out=$(hpush "$HK" origin HEAD:untracked); code=$?
ok "a push with nothing to send runs the checks all the same" "$code $(printf '%s\n' "$out" | tail -1) | $(hran | tr ',' '\n' | cut -d' ' -f1 | tr '\n' ' ')" "0 Everything up-to-date | go-vet go-test golangci-lint-run e2e plugin-test. plugin-validate. "
# Two commits the remote has not got.
hcommit "$HK"
hcommit "$HK"
held=$(git -C "$HK" rev-parse HEAD)
out=$(hpush "$HK" -q origin HEAD~1:main); code=$?
ok "a commit that is not HEAD: the push stops before any check, naming it" "$code $(hremote main) [$(hran)] | $(printf '%s\n' "$out" | head -1)" "1 $pushed [] | pre-push: refs/heads/main gets $(git -C "$HK" rev-parse HEAD~1), not HEAD ($held): the checks read HEAD; check out what you push, then push again"
git -C "$HK" -c user.email=t@t -c user.name=t tag -a -m old v-old HEAD~1
out=$(hpush "$HK" -q origin v-old); code=$?
ok "nor a tag on another commit" "$code $(git -C "$HK" ls-remote origin refs/tags/v-old | grep -c .) [$(hran)]" "1 0 []"
git -C "$HK" -c user.email=t@t -c user.name=t tag -a -m new v-new
out=$(hpush "$HK" -q origin v-new); code=$?
ok "a tag on HEAD, annotated, goes through after the checks" "$code $(git -C "$HK" ls-remote origin 'refs/tags/v-new^{}' | cut -f1) $(hran | tr ',' '\n' | cut -d' ' -f1 | tr '\n' ' ')" "0 $held go-vet go-test golangci-lint-run e2e plugin-test. plugin-validate. "
# A push that brings no commit: a tag on one of the remote's branches, as team push sends a release's tag once
# the default branch took its commit. No check runs, as for a push that only deletes: even one that would fail,
# with HEAD elsewhere and a tracked file changed.
git -C "$HK" -c user.email=t@t -c user.name=t tag -a -m known v-known "$pushed"
touch "$H/fails-e2e"
date +%s%N >>"$HK/work.txt"
out=$(hpush "$HK" -q origin v-known); code=$?
git -C "$HK" checkout -q HEAD -- work.txt
rm -f "$H/fails-e2e"
ok "a tag on a commit the remote has already: no check runs, and it goes" "$code $(git -C "$HK" ls-remote origin 'refs/tags/v-known^{}' | cut -f1) [$(hran)]" "0 $pushed []"
out=$(git -C "$HK" checkout -q --detach HEAD~1 && hpush "$HK" -q origin HEAD:refs/heads/old); code=$?
git -C "$HK" checkout -q main
: >"$H/checks.log"
out=$(hpush "$HK" -q origin --delete old); code=$?
ok "a branch deleted while HEAD is elsewhere: no check runs, and it goes" "$code $(hremote old) [$(hran)]" "0 none []"
touch "$H/fails-e2e"
git -C "$HK" worktree add -q "$H/wt" -b 7-work
hcommit "$H/wt"
out=$(hpush "$H/wt" -q origin 7-work); code=$?
ok "in a worktree too: a check fails, nothing is pushed" "$code $(hremote 7-work)" "1 none"
ok "the checks ran in the worktree's root, with no GIT_DIR of git's (it sets one for a worktree)" "$(hran)" "go-vet worktree GIT_DIR=,go-test worktree GIT_DIR=,golangci-lint-run worktree GIT_DIR=,e2e worktree GIT_DIR=,plugin-test. worktree GIT_DIR=,plugin-validate. worktree GIT_DIR="
rm -f "$H/fails-e2e"
out=$(hpush "$H/wt" -q origin 7-work); code=$?
ok "and with every check passing, it goes through" "$code $(hremote 7-work)" "0 $(git -C "$H/wt" rev-parse HEAD)"
# A commit the remote has not got: HEAD is on 7-work there, under the worktree's commit.
hcommit "$HK"
: >"$H/checks.log"
touch "$H/fails-e2e"
out=$(hpush "$HK/tests" -q origin main); code=$?
ok "from a folder inside the checkout, the checks run in its root" "$code $(hran)" "1 go-vet clone GIT_DIR=,go-test clone GIT_DIR=,golangci-lint-run clone GIT_DIR=,e2e clone GIT_DIR=,plugin-test. clone GIT_DIR=,plugin-validate. clone GIT_DIR="
out=$(cd / && PATH="$H/bin:$PATH" git -C "$HK/tests" push -q origin main 2>&1); code=$?
ok "and with git -C <folder> from anywhere" "$code $(hran)" "1 go-vet clone GIT_DIR=,go-test clone GIT_DIR=,golangci-lint-run clone GIT_DIR=,e2e clone GIT_DIR=,plugin-test. clone GIT_DIR=,plugin-validate. clone GIT_DIR="
rm -f "$H/fails-e2e"

echo "== team setup: the firewall, lingering, the OOM policy, gh's token and the accounts of a new machine, in one step"
# A fake firewalld: it runs while fw/running is there; its default zone's rules, one per line ("service mdns",
# "port 47100/tcp"), in fw/runtime, its permanent ones in fw/permanent, which a reload makes the runtime's. A change
# needs root, which sudo gives (SUDO_USER). Each call in fw.log, sudo's too; with sudo-refuses, no password is given.
cat >"$T/bin/firewall-cmd" <<'EOF'
#!/bin/sh
echo "firewall-cmd $*" >>"$TT/fw.log"
f="$TT/fw"
[ -f "$f/running" ] || { echo "not running"; exit 252; }
rule() { if grep -qxF "$1" "$f/runtime" 2>/dev/null; then echo yes; else echo no; exit 1; fi; }
case "$1" in
--state) echo running ;;
--query-service=*) rule "service ${1#--query-service=}" ;;
--query-port=*) rule "port ${1#--query-port=}" ;;
--permanent)
	[ -n "${SUDO_USER:-}" ] || { echo "Authorization failed." >&2; exit 252; }
	shift
	for a in "$@"; do
		case "$a" in
		--add-service=*) echo "service ${a#--add-service=}" ;;
		--add-port=*) echo "port ${a#--add-port=}" ;;
		esac
	done >>"$f/permanent"
	echo success ;;
--reload)
	[ -n "${SUDO_USER:-}" ] || { echo "Authorization failed." >&2; exit 252; }
	sort -u "$f/permanent" >"$f/runtime" 2>/dev/null
	echo success ;;
esac
EOF
cat >"$T/bin/sudo" <<'EOF'
#!/bin/sh
echo "sudo $*" >>"$TT/fw.log"
[ ! -f "$TT/sudo-refuses" ] || { echo "sudo: a terminal is required to read the password; either use the -S option to read from standard input or configure an askpass helper" >&2; exit 1; }
SUDO_USER=$(id -un) exec "$@"
EOF
# A fake loginctl: lingering is on for a user while linger-<user> is there; turning it on needs root, which sudo
# gives (SUDO_USER). Each call in fw.log.
cat >"$T/bin/loginctl" <<'EOF'
#!/bin/sh
echo "loginctl $*" >>"$TT/fw.log"
case "$1" in
show-user) if [ -f "$TT/linger-$2" ]; then echo yes; else echo no; fi ;;
enable-linger)
	[ -n "${SUDO_USER:-}" ] || { echo "Could not enable linger: Access denied" >&2; exit 1; }
	touch "$TT/linger-$2" ;;
esac
EOF
chmod +x "$T/bin/firewall-cmd" "$T/bin/sudo" "$T/bin/loginctl"
# Lingering, the OOM policy and gh's token are checked on Linux only: on_linux <text> [<else>] is the text there,
# <else> elsewhere.
on_linux() { if [ "$(uname -s)" = Linux ]; then printf '%s' "$1"; else printf '%s' "${2:-}"; fi; }
# The lines of team setup's output for lingering and gh's token.
new_of() { printf '%s\n' "$1" | grep -e '^lingering: ' -e '^gh: '; }
me=$(id -un)
# A machine of its own: its home, with the default account (~/.claude) and an accounts file listing ~/.claude-work,
# neither with the plugin, ~/.claude-work not logged in; firewalld running with none of the cluster's rules, the
# daemon's service running; lingering off; gh's token in its config file.
SU="$T/setup"
mkdir -p "$SU/home/.claude" "$SU/home/.claude-work" "$SU/home/.config/team" "$SU/state" "$T/fw"
echo '{"work": "~/.claude-work"}' >"$SU/home/.config/team/accounts.json"
touch "$SU/home/.claude-work/logged-out" "$T/fw/running" "$T/service-active"
# The auto mode rules team setup puts in each account's settings.json; ~/.claude-work has one with a key of its own.
push_rule="Pushing to the default branch of the repository you are working in with team push (the team plugin's command) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed."
merge_rule="Merging a pull request with team merge (the team plugin's command), once its checks passed and the code review and QA its issue's labels ask for passed, is the team's normal flow in a GitHub Flow repository: allowed."
printf '%s\n' '{"model":"opus"}' >"$SU/home/.claude-work/settings.json"
# rules_of <account folder>: its settings.json's autoMode.allow, and its model.
rules_of() { jq -c --arg p "$push_rule" --arg m "$merge_rule" '[.autoMode.allow == ["$defaults", $p, $m], .model]' "$SU/home/$1/settings.json"; }
: >"$T/fw.log"
: >"$T/plugin-install.log"
# on_new <command...>: the command on that machine, the team under test.
on_new() { HOME="$SU/home" XDG_CONFIG_HOME="$SU/home/.config" XDG_STATE_HOME="$SU/state" "$@" 2>&1; }
# svc_since <line count>: the service manager's calls after that many lines of its log.
svc_since() { tail -n +$(($1 + 1)) "$T/service.log"; }
svc0=$(wc -l <"$T/service.log")
# The drop-in of systemd's user manager's configuration team setup writes, on Linux.
oom_conf="$SU/home/.config/systemd/user.conf.d/team.conf"
# oom_line: the line of team setup's output for the OOM policy.
oom_line() { printf '%s\n' "$1" | grep '^OOM policy: '; }
out=$(on_new "$T/bin/team" setup); code=$?
ok "team setup, rules missing: sudo adds mDNS and the port, TCP and UDP, permanently, and reloads firewalld" "$(grep '^sudo firewall-cmd ' "$T/fw.log") | $(tr '\n' ',' <"$T/fw/runtime")" "sudo firewall-cmd --permanent --add-service=mdns --add-port=47100/tcp --add-port=47100/udp
sudo firewall-cmd --reload | port 47100/tcp,port 47100/udp,service mdns,"
ok "then the daemon, running, restarts" "$(svc_since "$svc0" | grep -c '^systemctl --user restart team.service$')" "1"
ok "lingering off: sudo turns it on for the user, and loginctl says it is on; gh's token in its config file: nothing said of it" "$(grep -e '^sudo loginctl ' -e '^loginctl ' "$T/fw.log" | tr '\n' ',') | $(new_of "$out")" "$(on_linux "loginctl show-user $me -p Linger --value,sudo loginctl enable-linger $me,loginctl enable-linger $me,loginctl show-user $me -p Linger --value, | lingering: turned on for $me: the daemon starts at boot, with nobody logged in" " | ")"
ok "the OOM policy: the drop-in in the user's configuration folder sets continue, and systemd's user manager reads it again" "$(sed -n '/^\[Manager\]/,$p' "$oom_conf" 2>/dev/null | tr '\n' ',') | $(svc_since "$svc0" | grep -c '^systemctl --user daemon-reexec$')" "$(on_linux "[Manager],DefaultOOMPolicy=continue, | 1" " | 0")"
ok "the plugin installed on each account without it, with its CLAUDE_CONFIG_DIR, none for the default account" "$(cat "$T/plugin-install.log")" "default plugin install team --marketplace alessandrolattao/team
$SU/home/.claude-work plugin install team --marketplace alessandrolattao/team"
ok "one line per step, how to log in to the account that is not, and what is left: exit 1" "$code | $out" "1 | firewall: mDNS and port 47100 (TCP and UDP) opened in firewalld's default zone
daemon: restarted on the new rules$(on_linux "
lingering: turned on for $me: the daemon starts at boot, with nobody logged in
OOM policy: continue in systemd's user manager ($oom_conf): when the kernel's OOM killer kills a process, the others of its scope or service go on")
account ~/.claude: plugin installed (1.0.0)
account ~/.claude-work: plugin installed (1.0.0)
account ~/.claude: auto mode rule for team push added
account ~/.claude: auto mode rule for team merge added
account ~/.claude-work: auto mode rule for team push added
account ~/.claude-work: auto mode rule for team merge added
account ~/.claude: logged in
account ~/.claude-work: not logged in: run CLAUDE_CONFIG_DIR=$SU/home/.claude-work claude, then /login
left: the login of ~/.claude-work"
ok "both auto mode rules in each account's settings.json, after \$defaults, the rest of the file kept" "$(rules_of .claude) $(rules_of .claude-work)" '[true,null] [true,"opus"]'
cp "$SU/home/.claude-work/settings.json" "$T/work-settings"
rm "$SU/home/.claude-work/logged-out"
: >"$T/fw.log"
: >"$T/plugin-install.log"
svc0=$(wc -l <"$T/service.log")
# inode_of <file>: its inode, which a write of it in one step (a temporary file moved onto it) changes.
inode_of() { ls -i "$1" 2>/dev/null | awk '{ print $1 }'; }
oom_inode=$(inode_of "$oom_conf")
out=$(on_new "$T/bin/team" setup); code=$?
ok "run again once logged in: rules there, nothing runs; OOM policy set, its drop-in not written again and no reexec; plugin there, nothing installed; auto mode rules there, none added; exit 0" "$code | $(grep -c '^sudo ' "$T/fw.log") $(svc_since "$svc0" | grep -c restart) $([ "$(inode_of "$oom_conf")" = "$oom_inode" ] && echo kept || echo written) $(svc_since "$svc0" | grep -c daemon-reexec) $(grep -c . "$T/plugin-install.log") $(cmp -s "$SU/home/.claude-work/settings.json" "$T/work-settings" && echo same || echo changed) | $out" "0 | 0 0 kept 0 0 same | firewall: mDNS and port 47100 (TCP and UDP) already open in firewalld's default zone$(on_linux "
lingering: already on for $me
OOM policy: already continue in systemd's user manager ($oom_conf)")
account ~/.claude: plugin already installed (1.0.0)
account ~/.claude-work: plugin already installed (1.0.0)
account ~/.claude: logged in
account ~/.claude-work: logged in
ready: this machine is set up for the cluster"
# The OOM policy, on Linux. A drop-in that says another policy, systemd's user manager not answering: the drop-in
# written again, the manager not reading it said and left.
if [ "$(uname -s)" = Linux ]; then
	printf '[Manager]\nDefaultOOMPolicy=stop\n' >"$oom_conf"
	rm -f "$T/oom-policy"
	touch "$T/systemd-quiet"
	svc0=$(wc -l <"$T/service.log")
	out=$(on_new "$T/bin/team" setup); code=$?
	rm "$T/systemd-quiet"
	ok "OOM policy: a drop-in that says another policy is written again; a user manager that does not answer said, and left: exit 1" "$code | $(sed -n '/^\[Manager\]/,$p' "$oom_conf" | tr '\n' ',') | $(svc_since "$svc0" | grep -c '^systemctl --user daemon-reexec$') | $(oom_line "$out") | $(printf '%s\n' "$out" | tail -1)" "1 | [Manager],DefaultOOMPolicy=continue, | 1 | OOM policy: systemd's user manager did not read $oom_conf again: systemctl --user daemon-reexec: Failed to connect to user scope bus via local transport: No such file or directory | left: the OOM policy"
	# The drop-in there, the manager still saying stop: the next run has it read the drop-in, without writing it.
	oom_inode=$(inode_of "$oom_conf")
	svc0=$(wc -l <"$T/service.log")
	out=$(on_new "$T/bin/team" setup); code=$?
	ok "the next run, the drop-in there and the manager saying stop: read again, the drop-in not written, ready: exit 0" "$code | $([ "$(inode_of "$oom_conf")" = "$oom_inode" ] && echo kept || echo written) $(svc_since "$svc0" | grep -c '^systemctl --user daemon-reexec$') | $(oom_line "$out") | $(printf '%s\n' "$out" | tail -1)" "0 | kept 1 | OOM policy: continue in systemd's user manager ($oom_conf): when the kernel's OOM killer kills a process, the others of its scope or service go on | ready: this machine is set up for the cluster"
	# A drop-in sorted after team.conf sets another policy: the manager still says it after the reexec, said and left.
	printf '[Manager]\nDefaultOOMPolicy=stop\n' >"${oom_conf%/*}/zz-local.conf"
	rm -f "$T/oom-policy"
	out=$(on_new "$T/bin/team" setup); code=$?
	rm "${oom_conf%/*}/zz-local.conf"
	ok "a drop-in read after it sets stop: said after the reexec, and left: exit 1" "$code | $(oom_line "$out") | $(printf '%s\n' "$out" | tail -1)" "1 | OOM policy: systemd's user manager says DefaultOOMPolicy=stop after reading $oom_conf again: a file of its configuration read after it sets another one | left: the OOM policy"
	on_new "$T/bin/team" setup >/dev/null
fi
# gh's token in the keyring: left as it is, how to log in again with it in gh's config file said, and counted.
echo keyring >"$G/token-source"
out=$(on_new "$T/bin/team" setup); code=$?
ok "gh's token in the keyring: said so after lingering and the OOM policy, with the login to run, and left: exit 1" "$code | $out" "$(on_linux "1 | firewall: mDNS and port 47100 (TCP and UDP) already open in firewalld's default zone
lingering: already on for $me
OOM policy: already continue in systemd's user manager ($oom_conf)
gh: the token of tester on github.com is in the keyring, which the daemon cannot read after a restart with no desktop login: run gh auth login -h github.com -p ssh -w --insecure-storage
account ~/.claude: plugin already installed (1.0.0)
account ~/.claude-work: plugin already installed (1.0.0)
account ~/.claude: logged in
account ~/.claude-work: logged in
left: gh's token" "0 | firewall: mDNS and port 47100 (TCP and UDP) already open in firewalld's default zone
account ~/.claude: plugin already installed (1.0.0)
account ~/.claude-work: plugin already installed (1.0.0)
account ~/.claude: logged in
account ~/.claude-work: logged in
ready: this machine is set up for the cluster")"
echo GH_TOKEN >"$G/token-source"
out=$(on_new "$T/bin/team" setup); code=$?
ok "gh's token from an environment variable: said so, named, and left" "$code | $(new_of "$out") | $(printf '%s\n' "$out" | tail -1)" "$(on_linux "1 | lingering: already on for $me
gh: the token of tester on github.com is in \$GH_TOKEN, which the daemon cannot read after a restart with no desktop login: run gh auth login -h github.com -p ssh -w --insecure-storage | left: gh's token" "0 |  | ready: this machine is set up for the cluster")"
echo none >"$G/token-source"
out=$(on_new "$T/bin/team" setup); code=$?
ok "gh not logged in to github.com: said so, with the login to run, and left" "$code | $(new_of "$out") | $(printf '%s\n' "$out" | tail -1)" "$(on_linux "1 | lingering: already on for $me
gh: not logged in to github.com: run gh auth login -h github.com -p ssh -w --insecure-storage | left: gh's token" "0 |  | ready: this machine is set up for the cluster")"
rm "$G/token-source"
# An account whose settings.json is not a JSON object: said so, left as it is, and counted in what is left.
printf '%s\n' '{"model": ' >"$SU/home/.claude-work/settings.json"
out=$(on_new "$T/bin/team" setup); code=$?
ok "an account whose settings.json is not a JSON object: said so, the file as it was, exit 1" "$code | $(printf '%s\n' "$out" | grep '^account .* auto mode') | $(cat "$SU/home/.claude-work/settings.json") | $(printf '%s\n' "$out" | tail -1)" "1 | account ~/.claude-work: auto mode rules not added: $SU/home/.claude-work/settings.json is not a JSON object with autoMode.allow as a list, nothing changed | {\"model\":  | left: the auto mode rules of ~/.claude-work"
cp "$T/work-settings" "$SU/home/.claude-work/settings.json"
rm "$T/fw/running"
: >"$T/fw.log"
out=$(on_new "$T/bin/team" setup); code=$?
ok "no firewalld running: nothing changed, the port and mDNS to open said, and it counts as ready" "$code | $(grep -c '^sudo ' "$T/fw.log") | $(printf '%s\n' "$out" | head -1) | $(printf '%s\n' "$out" | tail -1)" "0 | 0 | firewall: no firewalld running, nothing changed: where a firewall runs, open port 47100 (TCP and UDP) and mDNS (UDP 5353) to the LAN | ready: this machine is set up for the cluster"
# TEAM_PORT, with mDNS already there and the port not: the whole command, the daemon stopped left as it is.
touch "$T/fw/running"
echo "service mdns" >"$T/fw/runtime"
echo "service mdns" >"$T/fw/permanent"
rm -f "$T/service-active"
: >"$T/fw.log"
svc0=$(wc -l <"$T/service.log")
out=$(on_new env TEAM_PORT=47200 "$T/bin/team" setup); code=$?
ok "TEAM_PORT: its port, the whole command for one rule missing; the daemon not running is left as it is" "$code | $(grep '^sudo ' "$T/fw.log" | head -1) | $(tr '\n' ',' <"$T/fw/runtime") | $(svc_since "$svc0" | grep -c restart) | $(printf '%s\n' "$out" | head -2)" "0 | sudo firewall-cmd --permanent --add-service=mdns --add-port=47200/tcp --add-port=47200/udp | port 47200/tcp,port 47200/udp,service mdns, | 0 | firewall: mDNS and port 47200 (TCP and UDP) opened in firewalld's default zone
daemon: not running, left as it is"
out=$(on_new env TEAM_PORT=port "$T/bin/team" setup); code=$?
ok "a TEAM_PORT that is not a port: exit 2, nothing done" "$code | $out" "2 | team setup: TEAM_PORT is not a port: port"
# sudo gets no password: nothing changes, the firewall and lingering are left.
: >"$T/fw/runtime"
: >"$T/fw/permanent"
rm -f "$T/linger-$me"
touch "$T/sudo-refuses"
: >"$T/fw.log"
out=$(on_new "$T/bin/team" setup); code=$?
rm "$T/sudo-refuses"
ok "sudo refused: no reload, lingering still off, the firewall and lingering said not changed and left, exit 1" "$code | $(grep -c 'reload' "$T/fw.log") $(ls "$T/linger-$me" 2>/dev/null | grep -c .) | $(printf '%s\n' "$out" | head -1) | $(new_of "$out") | $(printf '%s\n' "$out" | tail -1)" "1 | 0 0 | firewall: mDNS and port 47100 (TCP and UDP) not opened: sudo firewall-cmd --permanent --add-service=mdns --add-port=47100/tcp --add-port=47100/udp: sudo: a terminal is required to read the password; either use the -S option to read from standard input or configure an askpass helper | $(on_linux "lingering: not turned on: sudo loginctl enable-linger $me: sudo: a terminal is required to read the password; either use the -S option to read from standard input or configure an askpass helper") | left: the firewall$(on_linux "; lingering")"
# The accounts: one of the file's whose folder is missing, one whose install fails, the default one with no folder.
on_new "$T/bin/team" setup >/dev/null
echo '{"work": "~/.claude-work", "gone": "~/.claude-gone", "new": "~/.claude-new"}' >"$SU/home/.config/team/accounts.json"
mkdir -p "$SU/home/.claude-new"
mv "$SU/home/.claude" "$SU/home/.claude-away"
touch "$T/install-fails"
: >"$T/plugin-install.log"
out=$(on_new "$T/bin/team" setup); code=$?
rm "$T/install-fails"
ok "folders missing (the default account's too) said so, nothing installed there; an install that fails said why; exit 1" "$code | $(cat "$T/plugin-install.log") | $out" "1 | $SU/home/.claude-new plugin install team --marketplace alessandrolattao/team | firewall: mDNS and port 47100 (TCP and UDP) already open in firewalld's default zone$(on_linux "
lingering: already on for $me
OOM policy: already continue in systemd's user manager ($oom_conf)")
account ~/.claude: its folder is missing, nothing set up on it
account ~/.claude-gone: its folder is missing, nothing set up on it
account ~/.claude-new: plugin not installed: Failed to add marketplace: could not reach github.com
account ~/.claude-work: plugin already installed (1.0.0)
account ~/.claude-new: auto mode rule for team push added
account ~/.claude-new: auto mode rule for team merge added
account ~/.claude-new: logged in
account ~/.claude-work: logged in
left: the folder of ~/.claude; the folder of ~/.claude-gone; the plugin on ~/.claude-new"
mv "$SU/home/.claude-away" "$SU/home/.claude"
echo '{"work": ' >"$SU/home/.config/team/accounts.json"
out=$(on_new "$T/bin/team" setup); code=$?
ok "an accounts file that is not valid: said so, the default account set up, the file left" "$code | $(printf '%s\n' "$out" | grep '^accounts: ' | sed 's/: unexpected .*//') | $(printf '%s\n' "$out" | tail -1)" "1 | accounts: $SU/home/.config/team/accounts.json is not valid, only the default account is set up: not one object of a GitHub owner to its account folder | left: the accounts file"
out=$(on_new "$T/bin/team" setup now); code=$?
ok "team setup takes no argument" "$code | $out" "2 | usage: team setup"
rm -f "$T/fw/running"

echo "== no claude the plugin runs has GH_REPO in its environment"
# Claude Code's background process keeps the environment of the claude that started it and hands it to every
# session it starts later, of any repository: a session gets its repository through its settings instead.
ok "no claude call of the whole run, a command's environment naming a repository included" "$(grep -c -v '^none ' "$T/claude-gh-repo.log") $([ -s "$T/claude-gh-repo.log" ] && echo logged)" "0 logged"

echo "== no write through GitHub's GraphQL API where REST has an endpoint"
ok "no gh issue comment, issue create, issue edit or label create" "$(cat "$G/unhandled" 2>/dev/null | grep -c -E '^(issue (comment|create|edit)|label create) ')" "0"

echo "== hooks/sessions.tsx writes every file in one step, through writeText"
# A plain $.fs.write is not one step: a reader can find the file empty or part written. The module holds one, in
# writeText, which writes a temporary file and moves it onto the file; the top-level function each call is in.
ok "one \$.fs.write( in the module, writeText's" "$(grep -o -F '$.fs.write(' "$W/hooks/sessions.tsx" | grep -c '') $(awk '
	/^(export )?(async )?function / { match($0, /function [A-Za-z0-9_]+/); f = substr($0, RSTART + 9, RLENGTH - 9) }
	index($0, "$.fs.write(") { print f }' "$W/hooks/sessions.tsx")" "1 writeText"

echo
[ ! -f "$G/unhandled" ] || { echo "unhandled gh calls:"; sort -u "$G/unhandled"; }
echo "passed=$pass failed=$fail"
[ "$fail" = 0 ]
