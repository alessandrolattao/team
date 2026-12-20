package cli

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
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

// commentRows is each comment of the repository's listing as a row: id, when it was written (epoch seconds),
// author, issue, link, who signed it (team note's hidden signature line, "-" when none), its first two non-empty
// lines. The listing also returns the comments edited since the cursor: one written before it is an edit.
const commentRows = `.[]
	| select(.created_at >= env.since) | [
		(.id | tostring), (.created_at | fromdateiso8601 | tostring), .user.login, (.issue_url | split("/") | last), .html_url,
		([.body | capture("<!-- team · (?<f>[^<>]+) -->") | .f][0] // "-"),
		((.body | gsub("\r"; "") | split("\n") | map(select(length > 0))) as $l | ($l[0] // ""), ($l[1] // ""))
	] | map(gsub("\t"; " ")) | @tsv`

// issueRows is each issue opened since the cursor as a row (pull requests left out): number, when it was
// opened (epoch seconds), author, link, who signed it, title.
const issueRows = `.[]
	| select(.pull_request == null and .created_at >= env.isince) | [
		(.number | tostring), (.created_at | fromdateiso8601 | tostring), .user.login, .html_url,
		([(.body // "") | capture("<!-- team · (?<f>[^<>]+) -->") | .f][0] // "-"), .title
	] | map(gsub("[\t\n]"; " ")) | @tsv`

var (
	tsvEscaping = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)
	flattened   = strings.NewReplacer("\t", " ", "\n", " ")
)

// cycle is one run of team dispatch.
type cycle struct {
	io    run.IO
	r     *repo.Repo
	login string
	now   int64
}

// dispatch is one cycle of a repository on this machine. The daemon (team daemon) runs it every minute for each
// repository with a session here; one run at a time per repository and machine (a lock). No model: it only
// does what follows from the state.
//
//  1. hands each new GitHub comment of the repository (not an edit of an older one) to the session it is
//     written to, but not to a developer, reviewer or QA agent started after it, and what another repository's
//     tech lead writes here (a comment or a new issue, signed `<!-- team · tech lead of <owner/name> -->`) to
//     this repository's tech lead; every comment it reads, whoever wrote it, it keeps in messages.jsonl, for team
//     messages -f;
//
//  2. turns a question an agent left in its own chat, unanswered for 5 minutes, into a comment to the
//     repository's tech lead;
//
//  3. marks dead sessions stuck (red, in the agent list too), or done when they are spikes, or developers,
//     reviewers or QA agents whose issue is closed, and removes finished ones with their worktree, unless a live
//     session is in it;
//
//  4. resumes dead developers, reviewers and QA agents, and starts the reviewers and QA agents asked for;
//
//  5. tells the repository's tech lead about each developer, reviewer and QA agent here still stuck, once per
//     spell;
//
//  6. writes the board's summary: queue, main CI, how long the plan usage lasts.
//
// The developers are started by the cluster's scheduler (team daemon), on the machine it places each issue on.
//
//	team dispatch               (from the main checkout)
//	team dispatch --comments    only 1, the new comments: what a nudge runs at once (team daemon)
//	team dispatch --starts      none of them: gives back the takes whose start never finished (takemark.go), which
//	                            the daemon runs when there is one, with a session of the repository here or not
func dispatch(io run.IO, args []string) error {
	onlyComments := len(args) == 1 && args[0] == "--comments"
	onlyStarts := len(args) == 1 && args[0] == "--starts"
	if len(args) > 0 && !onlyComments && !onlyStarts {
		return io.Fail(2, "usage: team dispatch [--comments | --starts]")
	}
	r, err := repo.Resolve(io, "team dispatch")
	if err != nil {
		return err
	}
	lock := r.Path("dispatch.lock")
	if os.Mkdir(lock, 0o755) != nil {
		// A run that died leaves its lock behind: it expires after 10 minutes.
		if !fsx.OlderThan(lock, 10) {
			return nil
		}
		_ = os.RemoveAll(lock) // the next mkdir tells
		if os.Mkdir(lock, 0o755) != nil {
			return nil
		}
	}
	defer func() { _ = os.RemoveAll(lock) }()              // gone already is fine
	defer atSignal(1, func() { _ = os.RemoveAll(lock) })() // gone already is fine
	// The team's GitHub account, asked once a day.
	loginFile := filepath.Join(state.TeamState(), "login")
	login := ""
	if fsx.NewerThan(loginFile, 1440) {
		login = fsx.Read(loginFile)
	}
	if login == "" {
		res := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
		if !res.OK() {
			return nil
		}
		login = res.Out()
		_ = fsx.Write(loginFile, login+"\n") // asked again at the next run
	}
	c := &cycle{io: io, r: r, login: login, now: clock.Unix()}
	if onlyStarts {
		c.unfinishedStarts()
		return nil
	}
	r.Listing() // the agent list, read once for the whole cycle

	c.comments()
	if onlyComments {
		return nil
	}
	c.issues()
	c.chatQuestions()
	c.sessions()
	resumed := c.startAsked()
	c.tellStuck()
	c.board(resumed)
	return nil
}

// liveOf are the sessions of that role (and issue) live (repo.Live): alive or running, and not done.
func (c *cycle) liveOf(role, issue string) []string {
	var ids []string
	for _, id := range c.r.SessionsOf(role, issue) {
		if c.r.Live(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// openOf are the sessions of that role (and issue) not done, alive or not: a comment for one that is dead waits
// in its wake file and is delivered when it is resumed.
func (c *cycle) openOf(role, issue string) []string {
	var ids []string
	for _, id := range c.r.SessionsOf(role, issue) {
		if state.Field(id, "state") != "done" {
			ids = append(ids, id)
		}
	}
	return ids
}

// inUse tells whether another session than that one, live (repo.Live), is in the folder or under it (its cwd,
// team role).
func (c *cycle) inUse(dir, id string) bool {
	for _, f := range fsx.Glob(filepath.Join(state.SessionsDir(), "*", "cwd")) {
		if !fsx.IsFile(f) {
			continue
		}
		other := filepath.Base(filepath.Dir(f))
		if other == id {
			continue
		}
		if cwd := fsx.Read(f); (cwd == dir || strings.HasPrefix(cwd, dir+"/")) && c.r.Live(other) {
			return true
		}
	}
	return false
}

// techLeadHere is the repository's tech lead, the live one, else the last known; "" with none.
func (c *cycle) techLeadHere() string {
	if t := c.liveOf("tech-lead", ""); len(t) > 0 {
		return t[0]
	}
	if t := c.openOf("tech-lead", ""); len(t) > 0 {
		return t[0]
	}
	return ""
}

// fromElsewhere tells whether a signature is another repository's tech lead's ("tech lead of <owner/name>"),
// not this repository's own.
func (c *cycle) fromElsewhere(signer string) bool {
	other, ok := strings.CutPrefix(signer, "tech lead of ")
	return ok && asciiLower(other) != asciiLower(c.r.Full)
}

// wake leaves a message for the session, which its hooks module delivers between turns. at is the comment's
// time (epoch seconds): a session that answered on its thread after it is not woken. kind is the comment's, when it
// has one (kindFyi, kindNote): what answers the session's question is neither a note nor an --fyi that crossed it.
func (c *cycle) wake(id, at, from, text, link, kind string) {
	text = flattened.Replace(text)
	if t := []rune(text); len(t) > 200 {
		text = string(t[:200])
	}
	line := at + "\t" + from + "\t" + text + "\t" + link
	if kind != "" {
		line += "\t" + kind
	}
	_ = fsx.Append(state.File(id, "wake"), line+"\n") // a session gone meanwhile
}

// rows are the lines of a listing as read reads them, n fields each split at tabs, the last one taking the rest.
func rows(text string, n int) [][]string {
	var out [][]string
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		f := make([]string, n)
		rest := strings.Trim(line, "\t")
		for i := 0; i < n-1 && rest != ""; i++ {
			k := strings.IndexByte(rest, '\t')
			if k < 0 {
				f[i], rest = rest, ""
				break
			}
			f[i], rest = rest[:k], strings.TrimLeft(rest[k:], "\t")
		}
		f[n-1] = rest
		out = append(out, f)
	}
	return out
}

// keepLast keeps the file's last n lines.
func keepLast(path string, n int) {
	lines := fsx.Lines(path)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	writeLines(path, lines)
}

// cursorOf is when the last listing was read, 10 minutes ago the first time.
func cursorOf(path string) string {
	if b, err := os.ReadFile(path); err == nil {
		return strings.TrimRight(string(b), "\n")
	}
	return clock.Now().Add(-10 * time.Minute).UTC().Format("2006-01-02T15:04:05Z")
}

// listing reads one of the repository's listings since its cursor, through the filter, the cursor given to it
// in the environment variable named env. The cursor moves only when the listing was read, so a failed one loses
// nothing.
func (c *cycle) listing(cursor, env, endpoint, filter string) (string, bool) {
	since := cursorOf(cursor)
	_ = fsx.Write(cursor+".next", utcNow()+"\n") // the rename below then fails, and the cursor stays
	res := listSince(c.io.Cwd, c.r.Full, env, endpoint, filter, since)
	if !res.OK() {
		_ = os.Remove(cursor + ".next") // none is fine
		return "", false
	}
	_ = os.Rename(cursor+".next", cursor) // read again next time
	return res.Stdout, true
}

// listSince reads one of a repository's listings since that time (UTC, as GitHub writes it), through the
// filter, the time given to it in the environment variable named env.
func listSince(dir, full, env, endpoint, filter, since string) proc.Result {
	return proc.Cmd{Dir: dir, Env: proc.Set(gh.Env(os.Environ()), env, since)}.
		Run("gh", "api", "--paginate", "repos/"+full+"/"+endpoint+"since="+since+"&per_page=100", "--jq", filter)
}

// seenBefore tells whether the id is in the file of those handled, and adds it when it is not.
func seenBefore(seen, id string) bool {
	if containsLine(seen, id) {
		return true
	}
	_ = fsx.Append(seen, id+"\n") // handled again next time
	return false
}

// comments hands the new GitHub comments to the sessions they are written to.
func (c *cycle) comments() {
	seen := c.r.Path("comments.seen")
	_ = fsx.Touch(seen) // read as empty otherwise
	text, ok := c.listing(c.r.Path("comments.since"), "since", "issues/comments?", commentRows)
	if !ok {
		return
	}
	for _, f := range rows(text, 8) {
		cid, created, author, issue, link, signed, first, second := f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7]
		if cid == "" || seenBefore(seen, cid) {
			continue
		}
		// Every comment read is a message of the team, whoever wrote it: team messages -f prints it.
		keepMessage(messageOf(c.r.Full, f))
		// The team writes and reads with the user's own account: only its comments are listened to, so nobody
		// else can pass for a session or the user. Anyone else's comment wakes nobody.
		if author != c.login {
			continue
		}
		issue = c.r.IssueOf(issue, link)
		// A machine taking or releasing the issue (team claim): no message for anyone.
		if isTake(first) {
			continue
		}
		from, to, text, kind := "", "", first, ""
		header := commentHeader.FindStringSubmatch(first) // "**from → to**", with " · fyi" when no answer is owed
		if header != nil && header[3] != "" {
			kind = kindFyi
		}
		switch {
		case c.fromElsewhere(signed):
			// Another repository's tech lead (team comment or team note --repo there): to this repository's tech
			// lead, whatever its header says.
			from, to = signed, "tech lead"
			if header != nil {
				text = second
			}
		case header != nil:
			from, to, text = header[1], header[2], second
		case signed != "-":
			// A session's comment for the record (team note): not the user's, and to nobody in particular. It
			// tells the issue's developer; one that holds the issue's technical decisions, its reviewer and QA
			// agent too, whom the decisions concern.
			from, to, kind = signed, "(record)", kindNote
			if holdsDecisions(first) {
				to = "(decisions)"
			}
		default:
			from = "the user"
		}
		for _, id := range c.targets(to, issue) {
			if repo.AddressOf(id) == from {
				continue
			}
			// A developer, reviewer or QA agent reads the issue with all its comments when it starts: one written
			// before its launch (started, team role) it has read already.
			if started := startedAt(id); started != "" {
				at, err1 := strconv.ParseInt(created, 10, 64)
				since, err2 := strconv.ParseInt(started, 10, 64)
				if err1 != nil || err2 != nil || at < since {
					continue
				}
			}
			c.wake(id, created, from+" on #"+issue, text, link, kind)
		}
	}
	keepLast(seen, 2000)
}

// decisionsHeading opens a comment that holds an issue's technical decisions (team note).
const decisionsHeading = "## Technical decisions"

// holdsDecisions tells whether a comment, by its first non-empty line, holds an issue's technical decisions.
func holdsDecisions(first string) bool { return strings.HasPrefix(first, decisionsHeading) }

// firstNonEmpty is a comment's first line that is not empty, its carriage returns removed: its first line as
// the dispatcher reads it (commentRows).
func firstNonEmpty(body string) string {
	for l := range strings.SplitSeq(strings.ReplaceAll(body, "\r", ""), "\n") {
		if l != "" {
			return l
		}
	}
	return ""
}

// targets are the sessions a comment to that address on that issue goes to: "(record)" is a note for the
// record, "(decisions)" one that holds the issue's technical decisions.
func (c *cycle) targets(to, issue string) []string {
	switch {
	case to == "@"+c.login:
		return nil
	case strings.HasPrefix(to, "tech lead"):
		if t := c.techLeadHere(); t != "" {
			return []string{t}
		}
		return nil
	case strings.HasPrefix(to, "dev #"), strings.HasPrefix(to, "review #"), strings.HasPrefix(to, "qa #"):
		kind, _, _ := strings.Cut(to, " ")
		_, n, _ := strings.Cut(to, "#")
		return c.openOf(kind, n)
	case to == "(record)":
		return c.openOf("dev", issue)
	case to == "(decisions)":
		return append(append(c.openOf("dev", issue), c.openOf("review", issue)...), c.openOf("qa", issue)...)
	case to == "":
		// Written on GitHub by the user, without a header: to whoever waits on the user for that issue (asked
		// there, or in its own chat about it), else to its developer, else to the tech lead.
		var targets []string
		for _, id := range append(append(c.openOf("dev", issue), c.openOf("qa", issue)...), c.openOf("tech-lead", "")...) {
			if waitsOnUser(id, issue) {
				targets = append(targets, id)
			}
		}
		if len(targets) == 0 {
			targets = c.openOf("dev", issue)
		}
		if len(targets) == 0 {
			if t := c.liveOf("tech-lead", ""); len(t) > 0 {
				targets = t[:1]
			}
		}
		return targets
	}
	return nil
}

// startedAt is when a developer, reviewer or QA agent was started (team role), "" for any other session.
func startedAt(id string) string {
	st, ok := state.ReadStatus(id)
	if !ok {
		return ""
	}
	switch st.String("role") {
	case "dev", "review", "qa":
		return ojson.Text(orElse(st.Get("started"), nil))
	}
	return ""
}

// isNumber tells whether the JSON value is the number n.
func isNumber(v any, n string) bool {
	num, ok := v.(json.Number)
	if !ok {
		return false
	}
	a, err1 := num.Float64()
	b, err2 := strconv.ParseFloat(n, 64)
	return err1 == nil && err2 == nil && a == b
}

// waitsOnUser tells whether the session waits on the user about that issue: asked on it, or in its own chat
// while working on it.
func waitsOnUser(id, issue string) bool {
	st, ok := state.ReadStatus(id)
	if !ok || st.String("state") != "you" {
		return false
	}
	return isNumber(st.Get("asked_on"), issue) || (st.Get("asked_on") == nil && isNumber(st.Get("issue"), issue))
}

// issues wakes the tech lead with a new issue another repository's tech lead opened here (team open-issue --repo
// there). Its own cursor, so a failed listing of comments or of issues loses neither.
func (c *cycle) issues() {
	seen := c.r.Path("issues.seen")
	_ = fsx.Touch(seen) // read as empty otherwise
	text, ok := c.listing(c.r.Path("issues.since"), "isince", "issues?state=all&", issueRows)
	if !ok {
		return
	}
	for _, f := range rows(text, 6) {
		number, created, author, link, signed, title := f[0], f[1], f[2], f[3], f[4], f[5]
		if number == "" || seenBefore(seen, number) {
			continue
		}
		// Only the team's own account, as for comments.
		if author != c.login || !c.fromElsewhere(signed) {
			continue
		}
		if t := c.techLeadHere(); t != "" {
			c.wake(t, created, signed+" on #"+number, title, link, "")
		}
	}
	keepLast(seen, 2000)
}

// chatQuestions sends the questions an agent left in its own chat, which nobody reads, to the tech lead on the
// issue.
func (c *cycle) chatQuestions() {
	for _, kind := range []string{"dev", "review", "qa"} {
		for _, id := range c.r.SessionsOf(kind, "") {
			asked := state.File(id, "asked")
			if !state.WaitingInChat(id) || fsx.IsFile(asked+".told") {
				continue
			}
			at, ok := fsx.Digits(fsx.Line(asked, 1))
			if !ok || c.now-at < 30 {
				continue
			}
			issue := repo.ToString(state.Status(id).Get("issue"))
			question := ""
			if lines := fsx.Lines(asked); len(lines) > 3 {
				question = strings.TrimRight(strings.Join(lines[3:], "\n"), "\n")
			}
			body := "**" + repo.AddressOf(id) + " → tech lead**\n\nAsked in its own chat:\n\n" + question + "\n"
			posted := gh.RestBody(c.io.Cwd, body, "repos/"+c.r.Full+"/issues/"+issue+"/comments")
			if !posted.OK() {
				continue
			}
			nudge(c.r.Full, issue, "tech lead")
			_ = fsx.Touch(asked + ".told") // asked again next time
			first := fsx.Line(asked, 4)
			state.Set(id, "others", waitOn("tech lead", first))
			// The same wait as team comment's: the tech lead's answer ends it (hooks/sessions.tsx).
			state.StatusSet(id, func(o *ojson.Object) { o.Set("waits_on", "tech lead") })
			recordQuestion(id, issue, "tech lead", linkOf(posted.Stdout), first)
		}
	}
}

// jobOf is the short id the agent list knows the session by, "" when it does not list it.
func (c *cycle) jobOf(id string) string {
	for _, a := range c.r.Listing() {
		if a.String("sessionId") == id && a.Get("sessionId") != nil {
			return ojson.Text(orElse(a.Get("id"), nil))
		}
	}
	return ""
}

// fieldOf is a field of a JSON object as jq -r '.<key> // ""' gives it.
func fieldOf(o *ojson.Object, key string) string {
	if o == nil {
		return ""
	}
	return ojson.Text(orElse(o.Get(key), ""))
}

// sessions turns dead sessions red, or done when they are spikes or their issue is closed; finished ones go
// away, with a developer's worktree. A dead session is stuck: its session stopped while Claude Code still lists
// its job (one that died is resumed, one stopped on purpose stays), its session ended once Claude Code lists it
// no more, even over another stuck detail, in the same spell (tellStuck).
func (c *cycle) sessions() {
	jobs := filepath.Join(configDir(), "jobs")
	for _, f := range fsx.Glob(filepath.Join(state.SessionsDir(), "*", "status")) {
		if !fsx.IsFile(f) {
			continue
		}
		var st *ojson.Object
		if b, err := os.ReadFile(f); err == nil {
			if v, err := ojson.ParseValue(b); err == nil {
				st, _ = v.(*ojson.Object)
			}
		}
		if fieldOf(st, "repo") != c.r.Full {
			continue
		}
		id := filepath.Base(filepath.Dir(f))
		now := fieldOf(st, "state")
		job := c.jobOf(id)
		dead := !state.Alive(id) && !c.r.Running(id)
		// A dead developer, reviewer or QA agent whose issue is closed is done, even when it died before team
		// done, and goes at once: no turn of its own is left to end. A live one is left alone: a developer
		// closes its issue itself, or its pull request's merge does, then follows the run and ends with team
		// done. An issue whose state cannot be read is not closed. A dead spike, stopped (claude stop) or
		// removed (claude rm), is done too and goes at once: it has no issue and nothing to take over.
		over := ""
		if now != "done" && dead {
			switch fieldOf(st, "role") {
			case "dev", "review", "qa":
				if issue := fieldOf(st, "issue"); issue != "" &&
					gh.Run(c.io.Cwd, "issue", "view", issue, "--json", "state", "--jq", ".state").Out() == "CLOSED" {
					over = "its issue is closed"
				}
			case "spike":
				over = "its session is over"
			}
		}
		if over != "" {
			state.Set(id, "done", over)
			now = "done"
		}
		if now == "done" {
			since, _ := strconv.ParseInt(ojson.Text(orElse(st.Get("since"), json.Number("0"))), 10, 64)
			if over == "" && c.now-since < 120 {
				continue
			}
			if job != "" {
				proc.Claude(c.io.Cwd, "stop", job)
				proc.Claude(c.io.Cwd, "rm", job)
			}
			dir := fsx.Read(state.File(id, "cwd"))
			// A developer of the same issue started after this one ended works in its worktree (team start-dev
			// reuses the issue's worktree when its folder is there): neither goes while a live session is in it.
			if st.String("role") == "dev" && c.r.IsWorktree(dir) && !c.inUse(dir, id) {
				// Neither goes with work that was not pushed: remove refuses a dirty worktree, -d a branch ahead
				// of what was pushed.
				proc.Run(c.io.Cwd, "git", "-C", c.r.Root, "worktree", "remove", dir)
				if branch := fieldOf(st, "branch"); branch != "" {
					proc.Run(c.io.Cwd, "git", "-C", c.r.Root, "branch", "-d", branch)
				}
			}
			_ = os.RemoveAll(state.Dir(id)) // gone already is fine
			continue
		}
		switch {
		case !dead:
		case c.ended(id, job):
			if now == "stuck" && fieldOf(st, "detail") == sessionEnded {
				continue
			}
			told := now == "stuck" && fsx.IsFile(state.File(id, stuckTold)) && fsx.Read(state.File(id, stuckTold)) == fieldOf(st, "since")
			state.Set(id, "stuck", sessionEnded)
			if told {
				_ = fsx.Write(state.File(id, stuckTold), fieldOf(state.Status(id), "since")+"\n") // told again, at worst
			}
		case now != "stuck":
			state.Set(id, "stuck", "session stopped")
			if job != "" {
				redden(filepath.Join(jobs, job, "state.json"))
			}
		}
	}
}

// sessionEnded is the stuck detail of a session Claude Code has ended.
const sessionEnded = "session ended"

// stuckTold is the file of a session's folder that records the stuck spell told to the tech lead: the since of
// its stuck state.
const stuckTold = "stuck.told"

// ended tells whether Claude Code has ended the dead session for good: the agent list, read whole, has no job of
// it. That list is the one of this cycle's account, in the main checkout and the worktrees: of a session on
// another account or in another folder it tells nothing.
func (c *cycle) ended(id, job string) bool {
	dir := fsx.Read(state.File(id, "cwd"))
	return job == "" && c.r.ListingRead() && fsx.Read(state.File(id, "config")) == os.Getenv("CLAUDE_CONFIG_DIR") &&
		(dir == c.r.Root || c.r.IsWorktree(dir))
}

// tellStuck tells the repository's tech lead about each developer, reviewer and QA agent here that is stuck, once
// per spell: a comment on its issue in the agent's name, as chatQuestions writes, that says the plugin wrote it,
// the machine and the cause (causeOf); the tech lead's comment to the agent answers it (team mentions). A spell is the
// stuck state from when it was set, its since, which every change of state or detail moves (state.Set, the hooks
// module's setState); the move to session ended keeps the spell (sessions). Run after the resumes, a dead agent
// resumed is not stuck any more. The usage limit is not told: the hooks module wakes the session once the limit
// resets, and every agent of the account stops at once; a turn ended on an error the hooks module has not read
// yet in the session's transcript waits for that reading.
func (c *cycle) tellStuck() {
	for _, kind := range []string{"dev", "review", "qa"} {
		for _, id := range c.r.SessionsOf(kind, "") {
			st := state.Status(id)
			detail, since := st.String("detail"), fieldOf(st, "since")
			if st.String("state") != "stuck" || detail == usageLimit || detail == errorUnread {
				continue
			}
			told := state.File(id, stuckTold)
			if fsx.IsFile(told) && fsx.Read(told) == since {
				continue
			}
			address, issue := repo.AddressOfStatus(st), repo.ToString(st.Get("issue"))
			body := "**" + address + " → tech lead**\n\nWritten by the plugin, not by the agent: " + address + " is stuck on " +
				machineHost() + ", " + causeOf(id, detail) + ".\n"
			if !gh.RestBody(c.io.Cwd, body, "repos/"+c.r.Full+"/issues/"+issue+"/comments").OK() {
				continue
			}
			nudge(c.r.Full, issue, "tech lead")
			_ = fsx.Write(told, since+"\n") // told again next time
		}
	}
}

// causeOf is the cause a comment to the tech lead gives for a stuck agent: its detail, but for a permission the
// tool alone (team hook session-blocked records it), never the command line, file path or URL it asks for, which
// can carry a token or a private path and stays in the detail team agents and the board show.
func causeOf(id, detail string) string {
	if !strings.HasPrefix(detail, permissionWait) {
		return detail
	}
	if tool := fsx.Read(state.File(id, "permission")); tool != "" {
		return permissionWait + tool
	}
	return strings.TrimSuffix(permissionWait, ": ")
}

// The stuck details the hooks module sets at a turn that ends on an error: the usage limit, an API error, and
// one it has not told apart yet from the session's transcript.
const (
	usageLimit  = "usage limit"
	errorUnread = "API error or usage limit"
)

// redden turns the session red in the agent list: its job's state file, color "red".
func redden(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	v, err := ojson.ParseValue(b)
	o, ok := v.(*ojson.Object)
	if err != nil || !ok {
		return
	}
	o.Set("color", "red")
	tmp := path + ".team"
	if os.WriteFile(tmp, append(ojson.Indent(o), '\n'), 0o600) != nil || os.Chmod(tmp, 0o600) != nil || os.Rename(tmp, path) != nil {
		_ = os.Remove(tmp) // none is fine
	}
}

// configDir is the Claude Code account's folder: CLAUDE_CONFIG_DIR, else ~/.claude.
func configDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(os.Getenv("HOME"), ".claude")
}

// startAsked resumes dead agents and starts the reviewers and QA agents asked for; it returns how many
// developers it resumed.
func (c *cycle) startAsked() int {
	resumed := resumedDevelopers(answer(c.io, resumeAgents), c.r.Short)
	// A review or QA record is keyed by its issue.
	for _, kind := range []struct {
		role  string
		start fn
	}{{"review", startReview}, {"qa", startQA}} {
		for _, record := range fsx.Glob(c.r.Path(kind.role, "*")) {
			if !fsx.IsFile(record) || field(record, 1) != "requested" {
				continue
			}
			if issue := filepath.Base(record); len(c.liveOf(kind.role, issue)) == 0 {
				_ = kind.start(quiet(c.io, nil), []string{issue}) // tried again at the next cycle
			}
		}
	}
	return resumed
}

// resumedDevelopers is how many developers team resume-agents said it resumed: its lines "resumed <name>", a
// developer's name "<repo> · dev #<n> · ...".
func resumedDevelopers(said, short string) int {
	n := 0
	for l := range strings.SplitSeq(said, "\n") {
		if strings.HasPrefix(l, "resumed "+short+" · dev #") {
			n++
		}
	}
	return n
}

// usage is the plan usage of this account (CLAUDE_CONFIG_DIR), only shown on the board (usageOf).
func usage() string { return usageOf(os.Getenv("CLAUDE_CONFIG_DIR")) }

// usageAt is a time of clessidra's as the board shows it: the hour within the 5-hour window, the day of the
// week and the hour within the weekly one; "" when it cannot be read.
func usageAt(t, window string) string {
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05Z07:00", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		at, err := time.ParseInLocation(layout, t, time.Local)
		if err != nil {
			continue
		}
		if window == "5h" {
			return at.Local().Format("15:04")
		}
		return at.Local().Format("Mon 15:04")
	}
	return ""
}

// jqNumber is a number as jq prints it.
func jqNumber(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e17 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'g', 17, 64)
}

// usageRow is the window of clessidra --json: outcome, used (a whole percentage), resets_at and runs_out_at
// ("-" when none); nil when the usage has no such window.
func usageRow(usage, window string) []string {
	v, err := ojson.ParseValue([]byte(usage))
	o, ok := v.(*ojson.Object)
	if err != nil || !ok {
		return nil
	}
	var all []any
	switch w := o.Get("windows").(type) {
	case []any:
		all = w
	case *ojson.Object:
		for _, k := range w.Keys() {
			all = append(all, w.Get(k))
		}
	}
	for _, e := range all {
		w, ok := e.(*ojson.Object)
		if !ok {
			return nil // as jq failing on it
		}
		if name, ok := w.Get("window").(string); !ok || name != window {
			continue
		}
		used, ok := orElse(w.Get("used"), json.Number("0")).(json.Number)
		if !ok {
			return nil
		}
		f, err := used.Float64()
		if err != nil {
			return nil
		}
		row := []string{ojson.Text(w.Get("outcome")), jqNumber(math.Floor(f)), ojson.Text(orElse(w.Get("resets_at"), "-")), ojson.Text(orElse(w.Get("runs_out_at"), "-"))}
		for i := range row {
			row[i] = tsvEscaping.Replace(row[i])
		}
		return row
	}
	return nil
}

// usageWindow is that window of clessidra --json as {text, alt, tone}. text: "33% · lasts" (ok), "99% · runs
// out Wed 08:00" (alert), "100% · resets Tue 17:00" (alert), "2% · too early" (text). Above 90% the board
// alternates text with alt, "93% · resets 00:10": when the window starts again.
func usageWindow(usage, window string) *ojson.Object {
	o := ojson.New()
	row := usageRow(usage, window)
	if row == nil {
		o.Set("text", "unreadable")
		o.Set("alt", "")
		o.Set("tone", "text")
		return o
	}
	outcome, used, resets, out := row[0], row[1], row[2], row[3]
	text, tone, alt := "no data", "text", ""
	switch outcome {
	case "lasts":
		text, tone = used+"% · lasts", "ok"
	case "runs_out":
		text, tone = used+"% · runs out "+usageAt(out, window), "alert"
	case "limit_reached":
		text, tone = used+"% · resets "+usageAt(resets, window), "alert"
	case "too_early":
		text = used + "% · too early"
	case "not_started":
		text = "not started"
	}
	if n, err := strconv.Atoi(used); err == nil && n >= 90 && outcome != "limit_reached" && resets != "-" {
		alt = used + "% · resets " + usageAt(resets, window)
	}
	o.Set("text", text)
	o.Set("alt", alt)
	o.Set("tone", tone)
	return o
}

// mainCI is the default branch's CI, asked at most every 5 minutes: every machine shares one GitHub account and
// its hourly API allowance.
func (c *cycle) mainCI(base string) string {
	file := c.r.Path("ci")
	if fsx.NewerThan(file, 5) {
		return fsx.Read(file)
	}
	// Through the repository's remote.
	var heads []string
	for l := range strings.SplitSeq(strings.TrimRight(proc.Run(c.io.Cwd, "git", "ls-remote", c.r.Remote(), "refs/heads/"+base).Stdout, "\n"), "\n") {
		h, _, _ := strings.Cut(l, "\t")
		heads = append(heads, h)
	}
	sha := strings.TrimRight(strings.Join(heads, "\n"), "\n")
	ci := ciOf(gh.Run(c.io.Cwd, "run", "list", "--branch", base, "--commit", sha, "--limit", "50", "--json", "status,conclusion").Stdout)
	if ci != "?" {
		_ = fsx.Write(file, ci+"\n") // asked again next time
	}
	return ci
}

// ciOf is the state of a commit's runs: no runs, red (one failed), running, green; "?" when they cannot be
// read; "" when gh printed none.
func ciOf(out string) string {
	if strings.TrimSpace(out) == "" {
		return ""
	}
	v, err := ojson.ParseValue([]byte(out))
	if err != nil {
		return "?"
	}
	if v == nil {
		return "no runs"
	}
	list, ok := v.([]any)
	if !ok {
		return "?"
	}
	if len(list) == 0 {
		return "no runs"
	}
	var runs []*ojson.Object
	for _, e := range list {
		o, ok := e.(*ojson.Object)
		if !ok {
			if e != nil {
				return "?"
			}
			o = ojson.New()
		}
		runs = append(runs, o)
	}
	for _, o := range runs {
		if s, _ := o.Get("status").(string); s == "completed" {
			switch o.Get("conclusion") {
			case "failure", "timed_out", "startup_failure":
				return "red"
			}
		}
	}
	for _, o := range runs {
		if s, ok := o.Get("status").(string); !ok || s != "completed" {
			return "running"
		}
	}
	return "green"
}

// board keeps the checkout's schedule and writes the board's summary.
func (c *cycle) board(resumed int) {
	r := c.r
	// The usage first, as the script read it before the next developer starts.
	use := usage()
	// Busy: the live developers, and the ones resumed in this run, which have no heartbeat yet.
	busy := len(c.liveOf("dev", "")) + resumed
	queue, _ := queueRowsOf(quiet(c.io, nil), c.r.Full) // a queue that cannot be read shows none
	var workable []string
	backlog, questions := 0, 0
	for _, row := range queue {
		if row.Truthy("workable") {
			if n := ojson.Text(row.Get("number")); n != "" {
				workable = append(workable, n)
			}
		}
		if row.Truthy("backlog") {
			backlog++
		}
		if row.Truthy("question") {
			questions++
		}
	}
	// The next workable issue, which the scheduler places on a machine of the cluster (team daemon): any session
	// of the issue here holds it, a done one too until it is removed with its worktree, and so does a developer
	// being started (team start-dev).
	next := ""
	for _, issue := range workable {
		if len(r.SessionsOf("dev", issue)) > 0 || fsx.NewerThan(r.Path("starting."+issue), 5) {
			continue
		}
		next = issue
		break
	}
	// The checkout: the time it is kept for the one chosen runs out, and a free one with someone waiting is kept
	// for the next chosen (team checkout-scheduler checkout-schedule); then the board's summary.
	_ = checkoutScheduler(quiet(c.io, nil), []string{"checkout-schedule"}) // tried again at the next cycle
	ci := c.mainCI(r.BaseBranch())
	q := ojson.New()
	q.Set("ready", state.Num(int64(len(workable))))
	if next != "" {
		q.Set("next", "#"+next)
	} else {
		q.Set("next", "")
	}
	q.Set("backlog", state.Num(int64(backlog)))
	q.Set("questions", state.Num(int64(questions)))
	developers := ojson.New()
	developers.Set("busy", state.Num(int64(busy)))
	plan := ojson.New()
	plan.Set("h5", usageWindow(use, "5h"))
	plan.Set("d7", usageWindow(use, "7d"))
	b := ojson.New()
	b.Set("updated", state.Num(c.now))
	b.Set("queue", q)
	b.Set("ci", ci)
	b.Set("developers", developers)
	b.Set("usage", plan)
	_ = fsx.WriteAtomic(r.Path("board.json"), r.Path("board.json.tmp"), string(ojson.Indent(b))+"\n") // written again at the next cycle
}
