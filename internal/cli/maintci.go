package cli

import (
	"context"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// runList is the runs of a commit, as gh run list gives them.
type runList []*ojson.Object

// count is how many runs pass the test.
func (l runList) count(test func(*ojson.Object) bool) int {
	n := 0
	for _, r := range l {
		if test(r) {
			n++
		}
	}
	return n
}

func notCancelled(r *ojson.Object) bool { return r.String("conclusion") != "cancelled" }
func notCompleted(r *ojson.Object) bool { return r.String("status") != "completed" }

// failedRun tells whether the run ended in a failure that makes the branch red.
func failedRun(r *ojson.Object) bool {
	if r.String("status") != "completed" {
		return false
	}
	switch r.String("conclusion") {
	case "failure", "timed_out", "startup_failure", "action_required":
		return true
	}
	return false
}

// superseded tells whether every run was cancelled, and there was one.
func (l runList) superseded() bool { return len(l) > 0 && l.count(notCancelled) == 0 }

// ciRun is one team main-ci: what it follows and how it says it.
type ciRun struct {
	io     run.IO
	r      *repo.Repo
	me     string
	remote string // the repository's remote, where the default branch and its tags are
	base   string
	first  string          // the commit the push or the merge brought
	sha    string          // the commit followed: first, or the newest of the branch once every run of first was cancelled
	way    string          // push or merge
	did    string          // what the developer did, as its state says it
	whole  string          // what to give team main-ci again
	ctx    context.Context // with --wait, ended by a HUP, an INT or a TERM
	// since: when the 5 minutes for a first run of the commit followed start: the push or the merge for the
	// commit it brought, the moment it starts following it for a newer one.
	since int64
	// look reads the runs of the commit followed (runs), newest the newest commit of the branch on the remote:
	// the tests give their own, as for unlisted.
	look   func() (runList, bool)
	newest func() string
	// unlisted tells whether the commit followed has, or may have, a run that look misses (suites).
	unlisted func() bool
}

// said makes the developer's state say how its run went, after the commit pushed or the pull request merged;
// outside a session, nothing.
func (c *ciRun) said(how string) {
	if c.me == "" || !fsx.IsFile(state.File(c.me, "status")) {
		return
	}
	state.Set(c.me, "working", c.did+", "+how)
}

// runs are the runs of the commit followed, and whether they could be read ([] when not).
func (c *ciRun) runs() (runList, bool) {
	res := gh.Run(c.io.Cwd, "run", "list", "--commit", c.sha, "--limit", "50", "--json", "status,conclusion,workflowName,url")
	if !res.OK() {
		return nil, false
	}
	v, err := ojson.ParseValue([]byte(res.Stdout))
	list, ok := v.([]any)
	if err != nil || !ok {
		return nil, true
	}
	var out runList
	for _, e := range list {
		if o, ok := e.(*ojson.Object); ok {
			out = append(out, o)
		}
	}
	return out, true
}

// suites tells whether the commit followed has, or may have, a run of GitHub Actions: GitHub creates its check
// suite, of the app github-actions, with the run, while gh run list can miss a pending run for minutes.
func (c *ciRun) suites() bool {
	return maybeRun(gh.Run(c.io.Cwd, "api", "--paginate", "repos/"+c.r.Full+"/commits/"+c.sha+"/check-suites?per_page=100",
		"--jq", `any(.check_suites[]; .app.slug == "github-actions")`))
}

// maybeRun is what the check suites of a commit answered, a line per page, true when one of its suites is of
// GitHub Actions: false only when every page was read and none is. Suites that cannot be read are not known to
// be none.
func maybeRun(res proc.Result) bool {
	pages := strings.Fields(res.Stdout)
	return !res.OK() || len(pages) == 0 || slices.ContainsFunc(pages, func(page string) bool { return page != "false" })
}

// pushWorkflow tells whether an active workflow file of the repository (.github/workflows/*) runs on the push
// of the commit followed: its on: on the branch has a push trigger, whatever its filters (pushTrigger), but one
// on tags alone (a release's workflow) counts only when the remote has a tag on that commit (tagged): a release's
// push follows its tag's run, found by its commit, and an ordinary push gets NO CI at once. GitHub's dynamic
// workflows (Pages build, CodeQL default setup, Dependabot, Copilot) have no file and do not count. A read that
// fails counts as such a workflow: NO CI comes only from knowing there is none.
func (c *ciRun) pushWorkflow() bool {
	res := gh.Run(c.io.Cwd, "workflow", "list", "--limit", "1000", "--json", "id,path,state")
	if !res.OK() {
		return true
	}
	// No output is no workflow, as jq reads no value from it.
	if strings.TrimSpace(res.Stdout) == "" {
		return false
	}
	v, err := ojson.ParseValue([]byte(res.Stdout))
	list, ok := v.([]any)
	if err != nil || !ok {
		return true
	}
	var ids []string
	for _, e := range list {
		w, ok := e.(*ojson.Object)
		if !ok {
			return true
		}
		if w.String("state") != "active" {
			continue
		}
		p, isString := w.Get("path").(string)
		if !isString {
			return true
		}
		if strings.HasPrefix(p, ".github/workflows/") {
			ids = append(ids, w.String("id"))
		}
	}
	for _, id := range ids {
		yaml := gh.Run(c.io.Cwd, "workflow", "view", id, "--yaml", "--ref", c.base)
		if !yaml.OK() {
			return true
		}
		switch pushTrigger(yaml.Out()) {
		case "no":
		case "tags":
			if c.tagged() {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// tagged tells whether the remote has a tag on the commit followed, as git ls-remote lists them: a lightweight
// tag's line names the commit, an annotated tag's ^{} line too. A list it cannot read counts as a tag.
func (c *ciRun) tagged() bool {
	res := proc.Run(c.io.Cwd, "git", "ls-remote", "--tags", c.remote)
	if !res.OK() {
		return true
	}
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if sha, _, _ := strings.Cut(line, "\t"); sha == c.sha {
			return true
		}
	}
	return false
}

// mainCI follows the CI and deploy runs of the commit a developer pushed to the default branch (team push), or
// of its pull request's merge commit (team merge), until they finish, so it knows whether its change is
// deployed. It opens nothing and stops nobody: the default branch goes red for many reasons, most of them
// someone else's. When it is red the developer reads the failed runs: its own failure it fixes with a new
// commit, or reverts, and tells the tech lead; anyone else's it tells the tech lead, and its work is over.
//
//	team main-ci <sha> [--wait]   the runs of the pushed commit; --wait: until they all end (45 min)
//	team main-ci <pr> [--wait]    the runs of the pull request's merge commit, the same way. A number of up to 6
//	                              digits is a pull request, anything else a commit
//
// Its answer: GREEN or NO CI (exit 0), RED (exit 1); without --wait, PENDING while runs still go (exit 0).
// With --wait, exit 0 comes only with an answer that ends the developer's wait. When it stops before the runs
// end it says so, and the developer runs it again: PENDING at its time limit (exit 3), INTERRUPTED when a
// signal stops it, as a restart of the session or a kill (exit 4).
// Every answer names the branch, and everything below is about it: the default branch, or the one the pull
// request merged into (the default branch when it cannot be read). In the developer's session it also goes into
// its state ("pushed abc1234 to main, its run green", "merged #50 to main, its run green"); an INTERRUPTED one
// does not. Its stage, which the board shows, is CI from the moment it finds the commit.
// Every workflow that runs on the commit counts; a cancelled one (superseded by a newer push) does not, and
// when all of them were, the newest commit of the branch, which holds the change, is followed instead, with or
// without --wait: the answer is then that commit's (PENDING while its runs go). A commit whose runs were all
// cancelled is never GREEN.
// A repository with no workflow that runs on the push gets NO CI at once, without waiting: the work ends with
// the push or the merge, as with GREEN. A workflow on the push of tags alone (a release's) runs on it only when
// the commit carries a tag on the remote (team push --tag, team merge --tag). With --wait, so does a commit with no run 5 minutes after the
// push or the merge, whatever the workflow files say (a push trigger whose filters leave this push out): none
// will start. No run means none listed and no check suite of GitHub Actions on the commit: the list can miss a
// pending run, and then the wait goes on as for a run still going.
// The same holds for the newest commit it follows once every run of the commit was cancelled, 5 minutes after
// it started following it, even when that is near or past the end of the wait: each switch moves the end to 5
// minutes after it when that is later.
// While GitHub has not marked a merge that landed (team merge says so), the merge commit is the branch's commit
// whose second parent is the pull request's head. A squash or a rebase leaves none: not merged, until GitHub
// marks it.
func mainCI(io run.IO, args []string) error {
	const prog = "team main-ci"
	what, err := need(io, prog, args, 0, "the pushed commit, or the pull request merged")
	if err != nil {
		return err
	}
	wait := arg(args, 1) == "--wait"
	pr := ""
	if _, ok := fsx.Digits(what); ok && len(what) <= 6 {
		pr = what
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	// The default branch is read from the repository's remote.
	c := &ciRun{io: io, r: r, me: session(), remote: r.Remote()}
	// at: when the commit reached the branch, in seconds, so the 5 minutes never start before. its and fix: how
	// the answers say it.
	var at, its, fix string
	if pr != "" {
		c.base = gh.Run(io.Cwd, "pr", "view", pr, "--json", "baseRefName", "--jq", ".baseRefName // empty").Out()
		if c.base == "" {
			c.base = r.BaseBranch()
		}
		first, ok := r.MergeCommitOf(pr, c.base, "")
		if !ok {
			return run.Exit(1)
		}
		if first == "" {
			io.Println("#" + pr + " is not merged")
			return run.Exit(1)
		}
		c.first = first
		// GitHub's mergedAt, or, for a merge it has not marked, the merge commit's own date; now when neither
		// can be read.
		at = gh.Run(io.Cwd, "pr", "view", pr, "--json", "mergedAt", "--jq", ".mergedAt // empty | fromdate").Out()
		if at == "" {
			at = proc.Run(io.Cwd, "git", "log", "-1", "--format=%ct", first).Out()
		}
		c.way, its, c.did, c.whole = "merge", "#"+pr, "merged #"+pr+" to "+c.base, pr
		fix = "fix it with a new commit, or revert it, through a new pull request, and tell the tech lead"
	} else {
		c.base = r.BaseBranch()
		if r.InBase(what, c.base) {
			c.first = proc.Run(io.Cwd, "git", "rev-parse", "--verify", "-q", what+"^{commit}").Out()
		}
		if c.first == "" {
			io.Println(what + " is not on " + c.base)
			return run.Exit(1)
		}
		// As team push recorded it in this session's status; now when it recorded none for the commit.
		id := c.me
		if id == "" {
			id = "none"
		}
		if st, ok := state.ReadStatus(id); ok && st.String("pushed") == c.first && st.Get("pushed") != nil {
			at = st.String("pushed_at")
		}
		c.way, its, c.did, c.whole = "push", "your push", "pushed "+run.Short(c.first)+" to "+c.base, c.first
		fix = "fix it with a new commit, or revert it, and tell the tech lead"
	}
	since, isNumber := fsx.Digits(at)
	if !isNumber {
		since = clock.Unix()
	}
	c.sha, c.since, c.look, c.unlisted = c.first, since, c.runs, c.suites
	// The developer follows its runs: its stage is CI.
	state.SetStage(c.me, "CI")
	c.newest = func() string {
		out := proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", "ls-remote", c.remote, "refs/heads/"+c.base).Out()
		first, _, _ := strings.Cut(out, "\n")
		sha, _, _ := strings.Cut(first, "\t")
		return sha
	}

	// With --wait, a HUP, an INT or a TERM stops the wait at once, its pause with it: it says so, INTERRUPTED,
	// with exit 4, and the state stays as it was.
	c.ctx = io.Context()
	if wait {
		ctx, stop := signal.NotifyContext(c.ctx, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		c.ctx = ctx
	}
	interrupted := func() error {
		io.Println("INTERRUPTED " + c.base + " " + run.Short(c.sha) + ": run team main-ci " + c.whole + " --wait again")
		return run.Exit(4)
	}
	if !c.pushWorkflow() {
		io.Println("NO CI " + c.base + " " + run.Short(c.sha) + ": no workflow runs on " + c.base)
		c.said("no CI")
		return nil
	}

	minutes := int64(45)
	if wait {
		if v := os.Getenv("MAIN_CI_WAIT"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return io.Fail(2, "MAIN_CI_WAIT: "+v+": not a number of minutes")
			}
			minutes = n
		}
		switch c.follow(minutes) {
		case stopped:
			return interrupted()
		case answered:
			return nil
		}
	}

	list, seen := c.look()
	// Without --wait, a commit whose runs were all cancelled is answered for by the newest commit of the
	// branch, as the wait follows it.
	if !wait && list.superseded() {
		if n := c.newest(); n != "" && n != c.sha {
			c.sha = n
			var read bool
			list, read = c.look()
			if !read {
				seen = false
			}
		}
	}
	if wait {
		if c.noRun(list, seen) {
			return nil
		}
		// Stopped during the last look, or while noRun asked for the check suites.
		if c.ctx.Err() != nil {
			return interrupted()
		}
	}
	short := run.Short(c.sha)
	var failed runList
	for _, x := range list {
		if failedRun(x) {
			failed = append(failed, x)
		}
	}
	if len(failed) > 0 {
		of := run.Short(c.first)
		if pr != "" {
			of = "#" + pr
		}
		io.Println("RED " + c.base + " " + short + " (the " + c.way + " of " + of + ", or a newer commit holding it)")
		for _, x := range failed {
			io.Println("  " + x.String("workflowName") + ": " + x.String("conclusion") + " " + x.String("url"))
		}
		io.Println("Read the failed runs: when the failure is your change's, " + fix + ";")
		io.Println(`when it is not, tell the tech lead what fails (team comment <issue> "tech lead"), and your work is over.`)
		c.said("its run red")
		return run.Exit(1)
	}
	pending := list.count(notCompleted)
	// None run, or every one cancelled: nothing passed yet.
	if pending > 0 || list.count(notCancelled) == 0 {
		c.said("its run still going")
		if wait {
			io.Println("PENDING " + c.base + " " + short + ": " + strconv.Itoa(pending) + " run(s) still going after " + strconv.FormatInt(minutes, 10) + " minutes: run team main-ci " + c.whole + " --wait again")
			return run.Exit(3)
		}
		io.Println("PENDING " + c.base + " " + short + ": " + strconv.Itoa(pending) + " run(s) still going")
		return nil
	}
	io.Println("GREEN " + c.base + " " + short + ": the CI and deploy runs of " + its + " passed, your change is deployed")
	c.said("its run green")
	return nil
}

// How a wait for the runs ends: they are over or the time is up (waited), NO CI was said (answered), or a HUP,
// an INT or a TERM stopped it (stopped).
const (
	waited = iota
	answered
	stopped
)

// follow is the wait of --wait: it looks at the runs of the commit followed once a minute, for up to minutes,
// until none is still going. When every run of that commit was cancelled by a newer push, it follows the
// newest commit of the branch, whose own 5 minutes start then, even past the limit. NO CI ends it (noRun).
func (c *ciRun) follow(minutes int64) int {
	end := clock.Unix() + minutes*60
	for clock.Unix() < end {
		list, seen := c.look()
		if c.ctx.Err() != nil {
			return stopped
		}
		if list.superseded() {
			n := c.newest()
			if n != c.sha {
				c.since = clock.Unix()
				// Its 5 minutes may end past the limit: the wait goes on until they do.
				if c.since+300 > end {
					end = c.since + 300
				}
			}
			c.sha = n
			if c.pause() != nil {
				return stopped
			}
			continue
		}
		// Runs may take a moment to appear; once a minute, to spare the API.
		if len(list) > 0 && list.count(notCompleted) == 0 {
			return waited
		}
		if c.noRun(list, seen) {
			return answered
		}
		if c.pause() != nil {
			return stopped
		}
	}
	return waited
}

// noRun, with --wait: NO CI, and the end, when the runs of the commit followed were read (seen) and there are
// none 5 minutes after since, nor one the list misses (unlisted): none will start. Runs that cannot be read are
// not known to be none.
func (c *ciRun) noRun(list runList, seen bool) bool {
	if !seen || len(list) != 0 || clock.Unix() < c.since+300 || c.unlisted() {
		return false
	}
	if c.sha == c.first {
		c.io.Println("NO CI " + c.base + " " + run.Short(c.sha) + ": no workflow run started for this " + c.way)
	} else {
		c.io.Println("NO CI " + c.base + " " + run.Short(c.sha) + ": the " + c.way + "'s runs were cancelled and the newest commit started none")
	}
	c.said("no CI")
	return true
}

// pause is the wait's own pause between two looks: a minute (MAIN_CI_LOOK, in seconds, for the tests), cut
// short when the wait is stopped.
func (c *ciRun) pause() error {
	return clock.Sleep(c.ctx, envSeconds("MAIN_CI_LOOK", 60))
}
