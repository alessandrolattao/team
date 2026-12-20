package cli

import (
	stdio "io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// validID tells whether the text is a session id: letters, digits and dashes, at least one.
func validID(id string) bool {
	if id == "" {
		return false
	}
	for _, c := range id {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// role records what a session is in the team and gives it its name. team start-dev, team start-review and team
// start-qa run it for the developers, the reviewers and the QA agents they start, the tech lead skill for the
// tech lead, team spike for a spike.
//
//	team role <session-id> tech-lead
//	team role <session-id> dev|review|qa <issue> [<branch> [<started>]]
//	team role <session-id> spike "<topic>"
//
// <started>: when it was launched (epoch seconds), kept as the status' `started` unless it has one.
// Prints the session's name. It records the folder the session runs in (`cwd`), where the plugin starts what the
// session needs and resumes it after a restart; a tech lead's is the repository's main checkout, whichever
// worktree of it the session runs team role from, since a worktree can be removed. For a tech lead, when the
// repository already has a live one on this machine, it says so and records nothing.
func role(io run.IO, args []string) error {
	const prog = "team role"
	id, err := need(io, prog, args, 0, "session id")
	if err != nil {
		return err
	}
	roleName, err := need(io, prog, args, 1, "tech-lead, dev, review, qa or spike")
	if err != nil {
		return err
	}
	detail, branch, started := arg(args, 2), arg(args, 3), arg(args, 4)
	if !validID(id) {
		return io.Fail(2, "invalid session id")
	}
	if _, ok := fsx.Digits(started); started != "" && !ok {
		return io.Fail(2, "invalid start time")
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	place := ""
	if r.IsWorktree(io.Cwd) {
		first, _, _ := strings.Cut(filepath.Base(io.Cwd), "-")
		place = "worktree " + first
	}
	cwd := io.Cwd
	var name string
	switch roleName {
	case "tech-lead":
		// One tech lead per repository: the user talks to one, and every question about an issue goes to it.
		for _, other := range r.SessionsOf("tech-lead", "") {
			if other == id || !state.Alive(other) {
				continue
			}
			io.Println("this repository already has a tech lead on this machine: " + state.Field(other, "name") + " (" + other + ").")
			io.Println("Tell the user in one line, and stop here.")
			return nil
		}
		name = r.TechLeadName()
		// The main checkout, never a worktree of it, which can be removed under the tech lead.
		cwd = r.Root
		if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
		state.StatusSet(id, func(o *ojson.Object) {
			o.Set("role", "tech-lead")
			o.Set("repo", r.Full)
			o.Set("name", name)
			o.Set("place", place)
			o.Del("issue")
			o.Del("topic")
		})
		state.Set(id, "working", "with you")
		// Where the user cannot write, nothing can be labelled, claimed or pushed: the tech lead tells the user.
		if ro := r.ReadOnly(); ro != "" {
			io.Println(ro + ". Tell the user in one line.")
		}
	case "dev", "review", "qa":
		issue, err := need(io, prog, args, 2, "issue number")
		if err != nil {
			return err
		}
		title := ""
		if res := gh.Run(io.Cwd, "issue", "view", issue, "--json", "title", "--jq", ".title"); res.OK() {
			title = res.Out()
		}
		// A developer starts on an issue its machine just took, a reviewer and a QA agent on its developer's
		// branch before its work reaches the default branch: the issue is in progress on GitHub for all of them,
		// as their names say. Their stage, on the board, is their step: in progress, code review, QA.
		const status = "in progress"
		var stage string
		switch roleName {
		case "dev":
			name, stage = r.DevName(issue, title, status), "in progress"
		case "review":
			name, stage = r.ReviewName(issue, title, status), "code review"
		default:
			name, stage = r.QAName(issue, title, status), "QA"
		}
		if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
		// jq's --argjson: an issue that is no JSON value leaves the status as it is.
		if number, err := ojson.ParseValue([]byte(issue)); err == nil {
			state.StatusSet(id, func(o *ojson.Object) {
				o.Set("role", roleName)
				o.Set("repo", r.Full)
				o.Set("name", name)
				o.Set("issue", number)
				o.Set("title", title)
				o.Set("place", place)
				o.Set("branch", branch)
				o.Set("stage", stage)
				if n, ok := fsx.Digits(started); ok && !o.Truthy("started") {
					o.Set("started", state.Num(n))
				}
			})
		}
		state.Set(id, "working", "starting")
	case "spike":
		topic, err := need(io, prog, args, 2, "topic")
		if err != nil {
			return err
		}
		name = r.SpikeName(topic)
		if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
		state.StatusSet(id, func(o *ojson.Object) {
			o.Set("role", "spike")
			o.Set("repo", r.Full)
			o.Set("name", name)
			o.Set("topic", detail)
			o.Set("place", place)
		})
		state.Set(id, "working", "analyzing")
	default:
		return io.Fail(2, "usage: team role <session-id> tech-lead|dev|review|qa|spike ...")
	}
	for _, w := range [][2]string{{"role", roleName}, {"cwd", cwd}, {"config", os.Getenv("CLAUDE_CONFIG_DIR")}, {"name", name}} {
		if err := state.Want(id, w[0], w[1]); err != nil {
			return io.Fail(1, err.Error())
		}
	}
	io.Println(name)
	return nil
}

// pushedHead is the commit the branch has on the remote, "" when the remote has no such branch.
func pushedHead(cwd, remote, branch string) string {
	out := proc.Run(cwd, "git", "ls-remote", remote, "refs/heads/"+branch).Out()
	first, _, _ := strings.Cut(out, "\n")
	sha, _, _ := strings.Cut(first, "\t")
	return sha
}

// utcNow is the time as the records write it, 2026-01-02T15:04:05Z.
func utcNow() string { return clock.Now().UTC().Format("2006-01-02T15:04:05Z") }

// field is the n-th tab-separated field (from 1) of the file's first line, "" with none.
func field(path string, n int) string {
	f := strings.Split(fsx.Line(path, 1), "\t")
	if n-1 < len(f) {
		return f[n-1]
	}
	return ""
}

// branchHere is the developer's branch: its session's, else the one checked out here.
func branchHere(io run.IO, me string) (string, error) {
	if b := state.Field(me, "branch"); b != "" {
		return b, nil
	}
	res := proc.Run(io.Cwd, "git", "rev-parse", "--abbrev-ref", "HEAD")
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return "", run.Exit(res.Code)
	}
	return res.Out(), nil
}

// review is the code review of an issue with the label review, before its work reaches the default branch
// (team push or team merge, which refuse it without a pass on the head they push).
//
//	team review needed <issue>    yes when the issue carries the label review, no otherwise
//	team review request <issue>   the developer: once its branch is pushed, asks for a review of its head; the
//	                              daemon starts a reviewer on it. The developer's stage: code review. A session
//	                              with comments written to it that it has not read yet is stopped first
//	                              (stopOnUnread)
//	team review pass <issue> "<what the reviewer checked>"
//	                              the reviewer: records the pass on the head its round started on
//	team review fail <issue> "<what blocks>"
//	                              the reviewer: records the fail on that head, in place of a pass recorded for
//	                              it, so team push and team merge refuse it as a head with no pass
//
// The record is the repository's state folder's review/<issue>:
// `requested\t<head>\t<issue>\t<session>\t<branch>\t<remote>\t<base>` while asked for (`reviewing` once a
// reviewer is at work), `<head>\t<when>\t<summary>` once passed, `fail\t<head>\t<when>\t<what blocks>` once
// failed. <remote>/<base> is the base the reviewer reads the head against, the remote's default branch the branch
// was cut from (repo.ReviewBase).
func review(io run.IO, args []string) error {
	const prog = "team review"
	action, err := need(io, prog, args, 0, "request, pass, fail or needed")
	if err != nil {
		return err
	}
	issue, err := need(io, prog, args, 1, "issue number")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	me := session()
	record := r.Path("review", issue)
	if err := os.MkdirAll(r.Path("review"), 0o755); err != nil {
		return io.Fail(1, err.Error())
	}
	switch action {
	case "needed":
		res := labelNeeded(io.Cwd, issue, "review")
		io.OutRaw(res.Stdout)
		io.ErrRaw(res.Stderr)
		return run.Status(res.Code)
	case "request":
		if err := stopOnUnread(io, me, "NO CODE REVIEW ASKED FOR", prog+" "+strings.Join(args, " ")); err != nil {
			return err
		}
		remote := r.Remote()
		branch, err := branchHere(io, me)
		if err != nil {
			return err
		}
		head := pushedHead(io.Cwd, remote, branch)
		if head == "" {
			return io.Fail(1, branch+" is not on "+remote+": push it, then ask for the code review")
		}
		// One round at a time: a reviewer at work would record its pass over this request.
		for _, other := range r.SessionsOf("review", issue) {
			if state.Alive(other) && state.Field(other, "state") != "done" {
				return io.Fail(1, "a code review of issue #"+issue+" is at work: wait for its outcome on the issue")
			}
		}
		from, base := r.ReviewBase(head)
		if err := fsx.Write(record, "requested\t"+head+"\t"+issue+"\t"+me+"\t"+branch+"\t"+from+"\t"+base+"\n"); err != nil {
			return io.Fail(1, err.Error())
		}
		if me != "" {
			state.Set(me, "others", "waits for the code review on #"+issue)
			state.SetStage(me, "code review")
		}
		io.Println("code review requested for issue #" + issue + " on " + branch + " at " + run.Short(head) + ": the plugin starts a reviewer")
	case "pass", "fail":
		what := "one line: what the reviewer checked"
		if action == "fail" {
			what = "one line: what blocks"
		}
		summary, err := need(io, prog, args, 2, what)
		if err != nil {
			return err
		}
		// The head the reviewer read: the one its round started on (team start-review records it in its
		// status), else the one the request names; for a fail, also the one a pass or a fail already names.
		head := state.Field(me, "head")
		if head == "" {
			switch first := field(record, 1); first {
			case "requested", "reviewing":
				head = field(record, 2)
			case "":
			case "fail":
				if action == "fail" {
					head = field(record, 2)
				}
			default: // a pass, which names its head first
				if action == "fail" {
					head = first
				}
			}
		}
		if head == "" {
			return io.Fail(1, "no head to record: no code review of issue #"+issue+" was asked for (team review request "+issue+")")
		}
		if action == "pass" {
			if err := fsx.Write(record, head+"\t"+utcNow()+"\t"+summary+"\n"); err != nil {
				return io.Fail(1, err.Error())
			}
			io.Println("code review passed for issue #" + issue + " at " + run.Short(head))
			return nil
		}
		// A fail goes in place of whatever the record holds: a pass of that head is withdrawn with it, and team
		// push and team merge, which take only a pass, refuse the head.
		withdrawn := field(record, 1) == head
		if err := fsx.Write(record, "fail\t"+head+"\t"+utcNow()+"\t"+summary+"\n"); err != nil {
			return io.Fail(1, err.Error())
		}
		said := "code review failed for issue #" + issue + " at " + run.Short(head)
		if withdrawn {
			said += ": the pass recorded for it is withdrawn"
		}
		io.Println(said)
	default:
		return io.Fail(2, `usage: team review needed|request <issue> | team review pass <issue> "<what the reviewer checked>" | team review fail <issue> "<what blocks>"`)
	}
	return nil
}

// qa is the QA of an issue with the label qa: once its code review passed (for an issue with the label review),
// a QA agent tests the developer's pushed head in the main checkout.
//
//	team qa needed <issue>      yes when the issue carries the label qa, no otherwise
//	team qa request <issue>     the developer: asks for QA of its pushed head; the QA agent of an earlier round,
//	                            still there, is woken to go on, else the daemon starts one. The developer's
//	                            stage: QA. A session with comments written to it that it has not read yet is
//	                            stopped first (stopOnUnread)
//	team qa pass|fail <issue>   the QA agent: records the outcome on the head it tested
//
// The record is the repository's state folder's qa/<issue>: `requested\t<head>\t<issue>\t<session>\t<branch>`
// while asked for (`testing` once a QA agent has it), `pass|fail\t<head>\t<when>` once recorded.
func qa(io run.IO, args []string) error {
	const prog = "team qa"
	action, err := need(io, prog, args, 0, "request, pass, fail or needed")
	if err != nil {
		return err
	}
	issue, err := need(io, prog, args, 1, "issue number")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	me := session()
	record := r.Path("qa", issue)
	if err := os.MkdirAll(r.Path("qa"), 0o755); err != nil {
		return io.Fail(1, err.Error())
	}
	switch action {
	case "needed":
		res := labelNeeded(io.Cwd, issue, "qa")
		io.OutRaw(res.Stdout)
		io.ErrRaw(res.Stderr)
		return run.Status(res.Code)
	case "request":
		if err := stopOnUnread(io, me, "NO QA ASKED FOR", prog+" "+strings.Join(args, " ")); err != nil {
			return err
		}
		remote := r.Remote()
		branch, err := branchHere(io, me)
		if err != nil {
			return err
		}
		head := pushedHead(io.Cwd, remote, branch)
		if head == "" {
			return io.Fail(1, branch+" is not on "+remote+": push it, then ask for QA")
		}
		short := run.Short(head)
		// QA comes at the end: for an issue with the label review, on a head the code review passed.
		var needed strings.Builder
		_ = review(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: &needed, Err: stdio.Discard}, []string{"needed", issue}) // an answer that is neither yes nor no says it below
		reviewNeeded := strings.TrimRight(needed.String(), "\n")
		switch reviewNeeded {
		case "yes":
			if field(r.Path("review", issue), 1) != head {
				return io.Fail(1, "the code review has not passed "+branch+" at "+short+": team review request "+issue+", then QA once it passed")
			}
		case "no":
		default:
			return io.Fail(1, "could not read the labels of #"+issue+": try again")
		}
		// The QA agent of an earlier round, still there (it waits after a fail): a comment wakes it, and it tests
		// the new head. A new one only when none is left.
		tester := ""
		for _, other := range r.SessionsOf("qa", issue) {
			if state.Field(other, "state") != "done" {
				tester = other
			}
		}
		if tester != "" {
			// Taken by that agent: the daemon starts no other one.
			if err := fsx.Write(record, "testing\t"+head+"\t"+issue+"\t"+me+"\t"+branch+"\n"); err != nil {
				return io.Fail(1, err.Error())
			}
			// The comment sets your wait on it, until its outcome. It names the code review only on a `review`
			// issue.
			where := ""
			if reviewNeeded == "yes" {
				where = ", where the code review passed"
			}
			text := "QA again on `" + branch + "` at " + short + where + ". Go on from where you stopped: first what failed, then the criteria you had not reached yet; take the main checkout again (team checkout-scheduler checkout-request --minutes N).\n"
			if err := comment(sub(io, text, stdio.Discard), []string{issue, "qa"}); err != nil {
				return err
			}
			state.SetStage(me, "QA")
			io.Println("QA requested for issue #" + issue + " on " + branch + " at " + short + ": its QA agent (" + repo.AddressOf(tester) + ") is woken to go on")
			return nil
		}
		if err := fsx.Write(record, "requested\t"+head+"\t"+issue+"\t"+me+"\t"+branch+"\n"); err != nil {
			return io.Fail(1, err.Error())
		}
		if me != "" {
			state.Set(me, "others", "waits for QA on #"+issue)
			state.SetStage(me, "QA")
		}
		io.Println("QA requested for issue #" + issue + " on " + branch + " at " + short + ": the plugin starts a QA agent")
	case "pass", "fail":
		// The head the QA agent tested in the main checkout (team checkout-scheduler checkout-request records
		// it); a push made while it tested is not passed with it. Without one, the branch's pushed head: the
		// session's branch, else the one the request names.
		head := state.Field(me, "tested_head")
		if head == "" {
			branch := state.Field(me, "branch")
			if branch == "" {
				branch = field(record, 5)
			}
			if branch != "" {
				remote := r.Remote()
				head = pushedHead(io.Cwd, remote, branch)
			}
		}
		if head == "" {
			return io.Fail(1, "no head to record: take the checkout (team checkout-scheduler checkout-request --minutes N) and test there")
		}
		if err := fsx.Write(record, action+"\t"+head+"\t"+utcNow()+"\n"); err != nil {
			return io.Fail(1, err.Error())
		}
		io.Println("QA " + action + " recorded for issue #" + issue + " at " + run.Short(head))
	default:
		return io.Fail(2, "usage: team qa request|pass|fail|needed <issue>")
	}
	return nil
}

// mention is one comment of the team's account, as team mentions reads it: created as GitHub writes it, time the
// same in epoch seconds.
type mention struct {
	created, issue, link, text string
	time                       int64
	from, to                   *string
	fyi                        bool
	thread                     string
}

// mentions are the comments written to this tech lead (`**<who> → tech lead**`) in the last days that it has
// not answered yet: no comment of its own to their author on the same thread after them, written before or
// after the plugin showed it the comment; an --fyi that crossed one (crossed) does not answer it. A note of the
// plugin's that an agent is stuck waits only while that agent is stuck (stuckNoteOver). A thread closed since is not
// shown. Each one it lists has reached the
// tech lead: it goes in the repository's `seen`, which the hooks module's wakes read.
//
//	team mentions [days, 7 by default]
//
// One line each: `#<issue> · <from> · <when> · <first line> · <link>`, or `nothing waits for <address>`.
func mentions(io run.IO, args []string) error {
	const prog = "team mentions"
	days := arg(args, 0)
	if days == "" {
		days = "7"
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	me := session()
	if me == "" {
		return io.Fail(2, prog+": run it from the tech lead session")
	}
	if gh.Run(io.Cwd, "repo", "view", r.Full, "--json", "hasIssuesEnabled", "--jq", ".hasIssuesEnabled").Out() == "false" {
		return io.Fail(1, r.Full+" has issues disabled: the team cannot work there")
	}
	mine := repo.AddressOf(me)
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	io.ErrRaw(user.Stderr)
	if !user.OK() {
		return run.Exit(user.Code)
	}
	login := user.Out()
	n, perr := strconv.Atoi(days)
	if perr != nil {
		return io.Fail(1, "date: invalid date '-"+days+" days'")
	}
	since := clock.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02T15:04:05Z")
	seenFile := r.Path("seen")

	list := gh.Run(io.Cwd, "api", "--paginate", "repos/"+r.Full+"/issues/comments?since="+since+"&per_page=100")
	io.ErrRaw(list.Stderr)
	var all []*mention
	for _, c := range pages(list.Stdout) {
		if ojson.Text(path(c, "user", "login")) != login || path(c, "user", "login") == nil {
			continue
		}
		var lines []string
		for l := range strings.SplitSeq(strings.ReplaceAll(c.String("body"), "\r", ""), "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
		m := &mention{created: c.String("created_at"), link: c.String("html_url")}
		if at, err := time.Parse(time.RFC3339, m.created); err == nil {
			m.time = at.Unix()
		}
		url := c.String("issue_url")
		m.issue = url[strings.LastIndex(url, "/")+1:]
		if len(lines) > 1 {
			m.text = lines[1]
		}
		if len(lines) > 0 {
			if h := commentHeader.FindStringSubmatch(lines[0]); h != nil {
				m.from, m.to, m.fyi = &h[1], &h[2], h[3] != ""
			}
		}
		all = append(all, m)
	}
	is := func(p *string, s string) bool { return p != nil && *p == s }

	// The thread of each issue named: the issue a pull request closes.
	threads := map[string]string{}
	for _, m := range all {
		if !is(m.to, mine) && !is(m.from, mine) {
			continue
		}
		if _, done := threads[m.issue]; !done {
			threads[m.issue] = r.IssueOf(m.issue, m.link)
		}
	}
	for _, m := range all {
		m.thread = m.issue
		if t, ok := threads[m.issue]; ok && t != "" {
			m.thread = t
		}
	}

	// Answered by a comment of its own to their author on the same thread written after it, whether written
	// before or after the plugin showed it the comment: one read on the issue while busy in a turn counts too. Not
	// by an --fyi that crossed the question.
	seen := seenBy(r.Full)
	var waiting []*mention
	for _, c := range all {
		if !is(c.to, mine) || c.fyi {
			continue
		}
		answered := false
		for _, w := range all {
			if w.thread == c.thread && is(w.from, mine) && c.from != nil && is(w.to, *c.from) && w.created > c.created &&
				!crossed(w.fyi, w.time, c.time, c.link, seen) {
				answered = true
			}
		}
		if !answered {
			waiting = append(waiting, c)
		}
	}
	// A note that an agent is stuck, once that agent works or waits again: the agents' states, read only for those.
	if slices.ContainsFunc(waiting, func(c *mention) bool { return c.from != nil && strings.HasPrefix(c.text, stuckNote) }) {
		states := agentStates(r)
		waiting = slices.DeleteFunc(waiting, func(c *mention) bool { return stuckNoteOver(c, states) })
	}

	// A thread closed since waits for nobody.
	var names []string
	for _, c := range waiting {
		names = append(names, c.thread)
	}
	slices.Sort(names)
	closed := map[string]bool{}
	for _, t := range slices.Compact(names) {
		switch gh.Run(io.Cwd, "issue", "view", t, "--json", "state", "--jq", ".state").Out() {
		case "CLOSED", "MERGED":
			closed[t] = true
		}
	}
	var open []*mention
	for _, c := range waiting {
		if !closed[c.thread] {
			open = append(open, c)
		}
	}
	if len(open) == 0 {
		io.Println("nothing waits for " + mine)
		return nil
	}
	var listed strings.Builder
	now := strconv.FormatInt(state.Now(), 10)
	for _, c := range open {
		when := c.created
		if len(when) > 16 {
			when = when[:16]
		}
		when = strings.Replace(when, "T", " ", 1)
		from := ""
		if c.from != nil {
			from = *c.from
		}
		io.Println("#" + c.issue + " · " + from + " · " + when + " · " + c.text + " · " + c.link)
		listed.WriteString(now + "\t" + c.link + "\n")
	}
	if err := fsx.Append(seenFile, listed.String()); err != nil {
		return io.Fail(1, err.Error())
	}
	return nil
}
