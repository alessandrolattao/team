package cli

import (
	"bytes"
	stdio "io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// quiet is the command's error output thrown away, as `2>/dev/null`, with its standard output captured in out
// (thrown away too when nil).
func quiet(io run.IO, out stdio.Writer) run.IO {
	if out == nil {
		out = stdio.Discard
	}
	return run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: out, Err: stdio.Discard, Ctx: io.Ctx}
}

// muted is the command's standard output thrown away, as `>/dev/null`, its error output kept.
func muted(io run.IO) run.IO {
	io.Out = stdio.Discard
	io.In = strings.NewReader("")
	return io
}

// answer is what a command run in-process printed, its trailing newlines removed, whatever its status.
func answer(io run.IO, f fn, args ...string) string {
	var b bytes.Buffer
	_ = f(quiet(io, &b), args) // a failure leaves an answer that is none of those expected
	return strings.TrimRight(b.String(), "\n")
}

// git runs git in the command's folder, its output and error output the command's own.
func git(io run.IO, args ...string) bool {
	return proc.Cmd{Dir: io.Cwd, Stdout: io.Out, Stderr: io.Err}.Run("git", args...).OK()
}

// gitOut is git's output in the command's folder, its error output the command's own.
func gitOut(io run.IO, args ...string) string {
	return proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", args...).Out()
}

// gitSaid is git's output and error output together, as $(git ... 2>&1), and whether it succeeded.
func gitSaid(io run.IO, args ...string) (string, bool) {
	var b bytes.Buffer
	res := proc.Cmd{Dir: io.Cwd, Stdout: &b, Stderr: &b}.Run("git", args...)
	return strings.TrimRight(b.String(), "\n"), res.OK()
}

var isoTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)

// checkPasses refuses the head unless
//   - the code review passed it, when the issue carries the label review (team review): without it, the work
//     goes with no code review;
//   - the QA passed it, when the issue carries the label qa (team qa);
//   - neither was recorded before the issue's latest `## Technical decisions` comment written by the team's
//     account, the one the issues are assigned to (read only for an issue with one of the two labels): one by any
//     other author counts as none.
//
// The review and QA records are keyed by the issue, with the pushed head of its branch they are about. refuse
// says why and ends the command. It tells whether the issue carries either label: a new head of its branch needs
// its code review or its QA.
func checkPasses(io run.IO, r *repo.Repo, issue, head string, refuse func(string) error) (bool, error) {
	reviewNeeded := answer(io, review, "needed", issue)
	switch reviewNeeded {
	case "yes":
		if field(r.Path("review", issue), 1) != head {
			return false, refuse("issue #" + issue + " carries the label review and the code review has not passed the current head: push it, then team review request " + issue)
		}
	case "no":
	default:
		return false, refuse("could not read the labels of #" + issue + ": try again")
	}
	qaNeeded := answer(io, qa, "needed", issue)
	if qaNeeded != "yes" && qaNeeded != "no" {
		return false, refuse("could not read the labels of #" + issue + ": try again")
	}
	// A review or a QA pass recorded before the issue's latest `## Technical decisions`, written by the team's
	// account, checked older decisions. An issue with neither a code review nor a QA has nothing to check against
	// them: its comments are not read.
	decided := ""
	if reviewNeeded == "yes" || qaNeeded == "yes" {
		user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
		if !user.OK() {
			return false, refuse("could not read the team's GitHub account: try again")
		}
		res := decisions(io.Cwd, r.Full, issue, user.Out())
		if !res.OK() {
			return false, refuse("could not read the comments of #" + issue + ": try again")
		}
		decided = res.Out()
	}
	// before tells whether the latest decisions are newer than the recorded time. The times are UTC in GitHub's
	// own format, so they compare as text; a record of an older version, with no time, is older than any.
	before := func(at string) bool {
		if decided == "" {
			return false
		}
		if !isoTime.MatchString(at) {
			return true
		}
		return decided > at
	}
	if reviewNeeded == "yes" && before(field(r.Path("review", issue), 2)) {
		return false, refuse("the decisions changed after the code review: team review request " + issue)
	}
	if qaNeeded == "yes" {
		rec := r.Path("qa", issue)
		if field(rec, 1) != "pass" || field(rec, 2) != head {
			return false, refuse("issue #" + issue + " carries the label qa and the QA has not passed this head: team qa request " + issue)
		}
		if before(field(rec, 3)) {
			return false, refuse("the decisions changed after the QA: team qa request " + issue)
		}
	}
	return reviewNeeded == "yes" || qaNeeded == "yes", nil
}

// replaceFirstLine changes the first line of the file, when it starts with prefix, to start with with.
func replaceFirstLine(path, prefix, with string) {
	b, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(b, []byte(prefix)) {
		return
	}
	_ = os.WriteFile(path, append([]byte(with), b[len(prefix):]...), 0o644) // as sed -i left it when it failed: as it was
}

// resolveConflict is how the developer goes on once team push undid a rebase of branch on base that conflicts:
// it rebases the branch itself and resolves the conflicts. Its new head needs its code review and its QA again,
// where the issue carries them (gated), and for those its branch is pushed first: with a plain git push when
// the remote has no such branch or its head is an ancestor of <remote>/<base>, with no commits of its own the
// rebase rewrites, so the rebased branch is a fast-forward of it; with --force-with-lease only when it has commits
// of its own. With neither, it is not pushed. Then team push again.
func resolveConflict(io run.IO, remote, base, branch, issue string, gated bool) string {
	resolve := "Rebase it yourself (git rebase " + remote + "/" + base + "), resolve the conflicts"
	if !gated {
		return resolve + ", then team push " + issue + " again"
	}
	how := "git push " + remote + " " + branch
	if at := pushedHead(io.Cwd, remote, branch); at != "" && !proc.Run(io.Cwd, "git", "merge-base", "--is-ancestor", at, remote+"/"+base).OK() {
		how = "git push --force-with-lease " + remote + " " + branch
	}
	return resolve + " and push your branch (" + how + "); the new head needs its code review and its QA again, where the issue carries them; then team push " + issue + " again"
}

// push pushes the developer's issue's work to the default branch, from its worktree, once everything holds for
// its current head (the worktree's HEAD): the code review and the QA its labels ask for passed it, neither
// recorded before the issue's latest `## Technical decisions` (checkPasses). An issue with the label pr is
// refused: it reaches the default branch through its pull request (team merge). So is a session with comments
// written to it that it has not read yet, before anything (stopOnUnread): it reads them in the output, and runs
// team push again if the push still stands.
// Then it fetches the default branch and rebases the issue's branch on it:
//   - a rebase with no conflict keeps the passes: they go with the rebased head, and it is pushed to the default
//     branch (HEAD:<default branch>), a fast-forward that goes through the repository's pre-push hook;
//   - a rebase with a conflict is aborted, and it stops: the developer rebases and resolves it, which gives a new
//     head that needs its code review and its QA again, and pushes its branch only for those, as it names the
//     push (resolveConflict);
//   - a push refused because the default branch moved is fetched, rebased and pushed again; any other refusal
//     (the pre-push hook, a rule of the remote) stops it, with git's own words;
//   - once pushed, it deletes the issue's branch on the remote, through GitHub's API: the pre-push hook runs
//     once (repo.DeleteBranch). When the deletion fails, one line says the work is on the default branch at
//     the commit pushed, and how to delete the branch.
//
// A red default branch stops nobody: it is red for many reasons, most of them someone else's.
// The session's status keeps the commit pushed and when (pushed, pushed_at): team done tells the tech lead, the
// developer's pane shows it, team main-ci starts its 5 minutes from it. Its stage is pushing once the passes are
// checked, CI once pushed.
// Then run team main-ci <sha> --wait in the background: it follows the runs of the pushed commit.
//
//	team push <issue> [--tag <name>]
//	--tag <name>   after its rebase, tags the head it pushes <name> (a release's v<version>, when the
//	               repository's instructions ask for one) and pushes the default branch and the tag in one atomic
//	               push: both land or neither does, so the default branch never names a tag that does not exist.
//	               The tag is annotated, its message its name, and signed where the account's git signs tags
//	               (tag.gpgSign): no editor opens. A push that does not land takes the tag away; when the default
//	               branch moved, the head rebased on it is tagged again. A tag that exists already stops it, as
//	               git tag says.
func push(io run.IO, args []string) error {
	const prog = "team push"
	issue, err := need(io, prog, args, 0, "issue number")
	if err != nil {
		return err
	}
	tag := ""
	for rest := args[1:]; len(rest) > 0; {
		if rest[0] != "--tag" {
			return io.Fail(2, "unknown option '"+rest[0]+"'")
		}
		v, err := need(io, prog, rest, 1, "name of the tag")
		if err != nil {
			return err
		}
		tag = v
		rest = rest[2:]
	}
	me := session()
	if err := stopOnUnread(io, me, "NOT PUSHED", prog+" "+strings.Join(args, " ")); err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	refuse := func(why string) error { return io.Fail(1, "NOT PUSHED: "+why) }

	remote := r.Remote()
	base := r.BaseBranch()
	res := proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", "rev-parse", "--abbrev-ref", "HEAD")
	if !res.OK() {
		return run.Exit(res.Code)
	}
	branch := res.Out()
	switch branch {
	case "HEAD":
		return refuse("no branch is checked out here: run it in your worktree, on your issue's branch")
	case base:
		return refuse("this is " + base + ": run it in your worktree, on your issue's branch")
	}
	if dirty := gitOut(io, "status", "--porcelain", "--untracked-files=no"); dirty != "" {
		return refuse(branch + " has uncommitted changes: commit them, or drop them, first")
	}
	res = proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", "rev-parse", "HEAD")
	if !res.OK() {
		return run.Exit(res.Code)
	}
	head := res.Out()

	switch issueMode(io.Cwd, issue).Out() {
	case "trunk":
	case "pr":
		return refuse("issue #" + issue + " carries the label pr: it reaches " + base + " through its pull request (team merge <pr>)")
	default:
		return refuse("could not read the labels of #" + issue + ": try again")
	}
	gated, err := checkPasses(io, r, issue, head, refuse)
	if err != nil {
		return err
	}
	state.SetStage(me, "pushing")

	// carry: a rebase with no conflict keeps the passes: the code review's and the QA's of old, the head before
	// it, go with now, the rebased one, with their time and summary.
	carry := func(old, now string) {
		if old == now {
			return
		}
		if rec := r.Path("review", issue); field(rec, 1) == old {
			replaceFirstLine(rec, old+"\t", now+"\t")
		}
		if rec := r.Path("qa", issue); field(rec, 1) == "pass" && field(rec, 2) == old {
			replaceFirstLine(rec, "pass\t"+old+"\t", "pass\t"+now+"\t")
		}
	}
	// rebase: the branch on the default branch as the remote has it now. A conflict aborts it and stops.
	rebase := func() error {
		if !git(io, "fetch", "-q", remote, base) {
			return refuse("could not fetch " + base + " from " + remote + ": try again")
		}
		before := gitOut(io, "rev-parse", "HEAD")
		if said, ok := gitSaid(io, "rebase", "-q", remote+"/"+base); !ok {
			files := proc.Run(io.Cwd, "git", "diff", "--name-only", "--diff-filter=U").Out()
			proc.Run(io.Cwd, "git", "rebase", "--abort")
			if files == "" {
				return refuse("the rebase of " + branch + " on " + remote + "/" + base + " failed, and it is undone: " + said)
			}
			return refuse(branch + " conflicts with " + base + " (" + strings.Join(strings.Split(files, "\n"), ", ") + "): the rebase is undone. " + resolveConflict(io, remote, base, branch, issue, gated))
		}
		after := gitOut(io, "rev-parse", "HEAD")
		carry(before, after)
		return nil
	}

	var pushed string
	for {
		if err := rebase(); err != nil {
			return err
		}
		pushed = gitOut(io, "rev-parse", "HEAD")
		if at := gitOut(io, "rev-parse", remote+"/"+base); pushed == at {
			return refuse("nothing to push: " + base + " already has every commit of " + branch)
		}
		if tag == "" {
			if git(io, "push", "-q", remote, "HEAD:"+base) {
				break
			}
		} else {
			if said, ok := gitSaid(io, "tag", "-m", tag, tag, "HEAD"); !ok {
				return refuse("could not tag " + run.Short(pushed) + " " + tag + ": " + said)
			}
			if git(io, "push", "-q", "--atomic", remote, "HEAD:"+base, "refs/tags/"+tag) {
				break
			}
			// Neither landed: the tag goes with the push it was made for.
			if res := (proc.Cmd{Dir: io.Cwd, Stderr: io.Err}).Run("git", "tag", "-d", tag); !res.OK() {
				return run.Exit(res.Code)
			}
		}
		// Refused: when the default branch moved, rebased on it and pushed again; for anything else git said why.
		if !git(io, "fetch", "-q", remote, base) {
			return refuse("the push to " + base + " was refused, and " + base + " could not be fetched: try again")
		}
		if git(io, "merge-base", "--is-ancestor", remote+"/"+base, "HEAD") {
			return refuse("the push to " + base + " was refused: git says why above")
		}
		io.Println(base + " moved: " + branch + " rebased on it again, and pushed again")
	}
	at := state.Now()
	if me != "" {
		state.StatusSet(me, func(o *ojson.Object) {
			o.Set("pushed", pushed)
			o.Set("pushed_at", state.Num(at))
			o.Del("merged")
			o.Set("stage", "CI")
		})
		state.Set(me, "working", "pushed "+run.Short(pushed)+" to "+base+", waits for its run")
	}
	io.Println("pushed " + run.Short(pushed) + " to " + base)
	if tag != "" {
		io.Println("tagged " + run.Short(pushed) + " " + tag + " on " + remote)
	}
	r.DeleteBranch(remote, branch, pushed, base)
	io.Println("next: team main-ci " + pushed + " --wait, in the background")
	return nil
}

// awaitChecks looks at a pull request's checks (look: repo.ChecksNotGreen) every 10 seconds (MERGE_CHECKS_LOOK)
// while they say nothing yet: with none reported, for up to start minutes from its first look, for them to
// start; while some are pending and none failed, for up to pending minutes from the first look that saw them
// pending, for them to end. Each wait is said once, and so is a wait for checks to start that ends with none.
// None can come (cannot, asked once, at the first look that sees none: no workflow at the pull request's head and
// no check its base branch requires): it says so and waits for none. It returns its last answer.
func awaitChecks(io run.IO, pr string, start, pending int, look func() (string, int), cannot func() bool) (string, int) {
	startEnd := state.Now() + int64(start)*60
	var pendingEnd int64
	toldNone, seenPending := false, false
	for {
		bad, got := look()
		switch got {
		case repo.ChecksNone:
			if !toldNone && cannot() {
				io.Println("no workflow and no required check on #" + pr + ": no checks to wait for")
				return bad, got
			}
			if state.Now() >= startEnd {
				io.Println("no check started on #" + pr + " in " + strconv.Itoa(start) + " minutes: it has none")
				return bad, got
			}
			if !toldNone {
				io.Println("no checks reported on #" + pr + " yet: waiting for them to start, up to " + strconv.Itoa(start) + " minutes")
				toldNone = true
			}
		case repo.ChecksPending:
			if !seenPending {
				seenPending = true
				pendingEnd = state.Now() + int64(pending)*60
				if state.Now() < pendingEnd {
					io.Println("checks of #" + pr + " still pending: waiting for them to end, up to " + strconv.Itoa(pending) + " minutes")
				}
			}
			if state.Now() >= pendingEnd {
				return bad, got
			}
		default:
			return bad, got
		}
		_ = clock.Sleep(io.Context(), envSeconds("MERGE_CHECKS_LOOK", 10)) // as sleep 10 || true
	}
}

// merge merges the pull request of the developer's issue, one that carries the label pr, once everything holds
// for its current head:
//   - the code review and the QA its issue's labels ask for passed it, neither recorded before the issue's
//     latest `## Technical decisions` (checkPasses);
//   - every check of the pull request is green: passed or skipped, as gh pr checks --json name,state,bucket
//     says by its bucket (pass, skipping). Checks take a moment to start: with none reported yet it waits for
//     them, looking again every 10 seconds (MERGE_CHECKS_LOOK, in seconds) for up to 5 minutes
//     (MERGE_CHECKS_WAIT, in minutes), and only a pull request on which no check starts by then counts as
//     having none, so a merge in its first seconds never skips them. It does not wait for checks that cannot
//     come: at the first look that sees none, a head with no workflow file (repo.HasWorkflow) and a base
//     branch that requires no status check (repo.RequiresChecks) merge at once; either unread, it waits. A
//     check that has not ended has not failed: while some are pending and none failed, it waits for them to
//     end, looking again every 10 seconds for up to 60 minutes (MERGE_CHECKS_PENDING, in minutes), and refuses
//     naming those still pending by then. One that failed or was cancelled (fail, cancel) refuses at once,
//     naming it, whatever the others do.
//
// Of the issues the pull request closes, the one checked is the session's own, else the one its branch is named
// after, else the first (repo.ClosedIssue); the session's own too when it closes none. The others are closed by
// GitHub's merge and are not checked.
//
// An issue without the label pr is refused: it is pushed to the default branch (team push). So is a session with
// comments written to it that it has not read yet, before anything (stopOnUnread): it reads them in the output,
// and runs team merge again if the merge still stands.
// The method is the one the repository's own instructions ask for (--rebase, --squash); without one, a merge
// commit when the repository allows it, else the method it allows.
// When gh pr merge fails, the merge may have landed all the same (GitHub failing to answer during an incident):
// its merge commit says so (repo.MergeCommitOf), and it goes on as after a merge. With none, GitHub refused it:
// when the pull request has review threads that are not resolved (repo.OpenThreads), as a ruleset that asks for
// their resolution refuses, it refuses naming them, how many and the link of each one's first comment, one per
// line; otherwise it fails, with gh's error. Once merged, the pull request's branch is deleted on the remote,
// through GitHub's API (repo.DeleteBranch), only when the pull request comes from this repository
// (isCrossRepository false): a fork's branch is the fork's, and a branch of ours with its name is not the one
// merged. When the deletion fails, one line says the work is on the branch it merged into at the merge commit,
// and how to delete the branch.
// The session's status keeps the pull request merged: team done tells the tech lead, team main-ci says how its
// run went. Its stage is pushing while it waits for the checks and merges, CI once merged. Then run team main-ci <pr> --wait in the background: it follows the CI and deploy of the merge
// commit.
//
//	team merge <pr> [--merge|--rebase|--squash] [--tag <name>]
//	--tag <name>   tags the merge commit <name> right after the merge (a release's v<version>, when the
//	               repository's instructions ask for one) and pushes the tag, through the repository's pre-push
//	               hook. The tag is annotated, its message its name, and signed where the account's git signs
//	               tags. One that exists already refuses the merge; one that cannot be pushed leaves the merge,
//	               and says how to push it.
func merge(io run.IO, args []string) error {
	const prog = "team merge"
	usage := func() error { return io.Fail(2, "usage: team merge <pr> [--merge|--rebase|--squash] [--tag <name>]") }
	pr, err := need(io, prog, args, 0, "pull request number")
	if err != nil {
		return err
	}
	if _, ok := fsx.Digits(pr); !ok {
		return usage()
	}
	asked, tag := "", ""
	for rest := args[1:]; len(rest) > 0; {
		switch rest[0] {
		case "--merge", "--rebase", "--squash":
			asked = rest[0]
			rest = rest[1:]
		case "--tag":
			v, err := need(io, prog, rest, 1, "name of the tag")
			if err != nil {
				return err
			}
			tag = v
			rest = rest[2:]
		default:
			return usage()
		}
	}
	me := session()
	if err := stopOnUnread(io, me, "NOT MERGED", prog+" "+strings.Join(args, " ")); err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	refuse := func(why string) error { return io.Fail(1, "NOT MERGED: "+why) }

	remote := r.Remote()
	method, _ := r.MergeMethod(asked)

	res := gh.Run(io.Cwd, "pr", "view", pr, "--json", "headRefOid,headRefName,baseRefName,state,mergeable,closingIssuesReferences,isCrossRepository")
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	info, err := ojson.Parse([]byte(res.Stdout))
	if err != nil {
		info = ojson.New()
	}
	if info.String("state") != "OPEN" {
		return refuse("#" + pr + " is not open")
	}
	head, branch, base := info.String("headRefOid"), info.String("headRefName"), info.String("baseRefName")
	own := state.Field(me, "issue")
	var closes []string
	refs, _ := info.Get("closingIssuesReferences").([]any)
	for _, ref := range refs {
		if o, ok := ref.(*ojson.Object); ok {
			closes = append(closes, o.String("number"))
		}
	}
	issue := repo.ClosedIssue(closes, branch, own)
	if issue == "" {
		issue = own
	}
	if issue == "" {
		return refuse("#" + pr + " closes no issue and this session has none: write Closes #<issue> in its description")
	}

	switch issueMode(io.Cwd, issue).Out() {
	case "pr":
	case "trunk":
		return refuse("issue #" + issue + " does not carry the label pr: push it to " + base + " with team push " + issue)
	default:
		return refuse("could not read the labels of #" + issue + ": try again")
	}
	if _, err := checkPasses(io, r, issue, head, refuse); err != nil {
		return err
	}
	if info.String("mergeable") == "CONFLICTING" {
		return refuse("#" + pr + " conflicts with " + base + ": bring " + base + " into your branch the way the repository's instructions say (a merge when they say nothing, a rebase with a force push of your own branch only where they ask for it), push, and start over: the new head needs its code review and its QA again, where the issue carries them")
	}
	if tag != "" {
		there := proc.Run(io.Cwd, "git", "ls-remote", remote, "refs/tags/"+tag).Out()
		here := gitOut(io, "tag", "-l", tag)
		if there+here != "" {
			return refuse("the tag " + tag + " exists already")
		}
	}
	state.SetStage(me, "pushing")
	// With no check reported yet, they may not have started: looked at again until some are, for up to 5
	// minutes, unless none can come. Pending ones, none failed, may not have ended: looked at again until they
	// do, for up to 60.
	start, pending := 5, 60
	for _, knob := range []struct {
		name    string
		minutes *int
	}{{"MERGE_CHECKS_WAIT", &start}, {"MERGE_CHECKS_PENDING", &pending}} {
		if v := os.Getenv(knob.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return io.Fail(2, knob.name+": "+v+": not a number of minutes")
			}
			*knob.minutes = n
		}
	}
	// No check can come with no workflow at the head and none the base branch requires; either unread, some may.
	cannot := func() bool {
		if has, ok := r.HasWorkflow(head); has || !ok {
			return false
		}
		requires, ok := r.RequiresChecks(base)
		return ok && !requires
	}
	bad, got := awaitChecks(io, pr, start, pending, func() (string, int) { return r.ChecksNotGreen(pr) }, cannot)
	switch got {
	case repo.ChecksGreen, repo.ChecksNone:
	case repo.ChecksFailed:
		return refuse("checks not green: " + bad)
	case repo.ChecksPending:
		return refuse("checks still pending after " + strconv.Itoa(pending) + " minutes: " + bad)
	default:
		if bad == "" {
			bad = "no answer"
		}
		return refuse("could not read the checks of #" + pr + ": " + bad)
	}

	// Only the head that was reviewed and checked: a push in between makes GitHub refuse the merge.
	merging := proc.Cmd{Dir: io.Cwd, Env: gh.Env(nil), Stdout: io.Out}.Run("gh", "pr", "merge", pr, "--"+method, "--match-head-commit", head)
	failed := merging.Code
	sha, read := r.MergeCommitOf(pr, base, head)
	if sha == "" && failed != 0 {
		// GitHub refused it: review threads not resolved are named, as checks not green are; any other refusal
		// in GitHub's words.
		if open, ok := r.OpenThreads(pr); ok && len(open) > 0 {
			return refuse(threadsNotResolved(open))
		}
	}
	io.ErrRaw(merging.Stderr)
	if sha == "" {
		if failed != 0 {
			return run.Exit(failed)
		}
		// A merge queue, or GitHub failing to say how the merge went.
		what := "GitHub has not merged #" + pr
		if !read {
			what = "the merge commit of #" + pr + " could not be read"
		}
		tagged := ""
		if tag != "" {
			tagged = ", tag its merge commit " + tag + ", push the tag"
		}
		return refuse("gh pr merge answered, but " + what + ": look at it there, and once it is merged delete its branch" + tagged + " and go on with team main-ci " + pr + " --wait")
	}
	if failed == 0 {
		io.Println("merged #" + pr + " to " + base + " (" + method + ")")
	} else {
		io.Println("merged #" + pr + " to " + base + " (" + method + "): gh pr merge failed, but the merge landed")
	}
	if me != "" {
		n, _ := ojson.ParseValue([]byte(pr))
		state.StatusSet(me, func(o *ojson.Object) {
			o.Set("merged", n)
			o.Del("pushed")
			o.Del("pushed_at")
			o.Set("stage", "CI")
		})
		state.Set(me, "working", "merged #"+pr+" to "+base+", waits for its run")
	}
	code := 0
	if tag != "" {
		git(io, "fetch", "-q", remote, base)
		switch {
		case !git(io, "tag", "-m", tag, tag, sha):
			io.Errln("#" + pr + " is merged, but its merge commit " + sha + " is not tagged " + tag + ": git says why above; tag it and push the tag yourself")
			code = 1
		case git(io, "push", "-q", remote, "refs/tags/"+tag):
			io.Println("tagged " + run.Short(sha) + " " + tag + " on " + remote)
		default:
			io.Errln("#" + pr + " is merged, but its tag " + tag + " is not pushed: git says why above; push it with git push " + remote + " refs/tags/" + tag)
			code = 1
		}
	}
	if info.String("isCrossRepository") == "false" {
		r.DeleteBranch(remote, branch, sha, base)
	}
	io.Println("next: team main-ci " + pr + " --wait, in the background")
	return run.Status(code)
}

// threadsNotResolved is why team merge refuses a pull request whose review threads are not all resolved: how
// many, then the link of each one's first comment, one per line.
func threadsNotResolved(open []string) string {
	why := strconv.Itoa(len(open)) + " review threads are not resolved"
	if len(open) == 1 {
		why = "1 review thread is not resolved"
	}
	for _, link := range open {
		if link != "" {
			why += "\n" + link
		}
	}
	return why
}
