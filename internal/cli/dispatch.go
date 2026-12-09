package cli

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	stdio "io"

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
// author, issue, link, who signed it (team note's hidden last line, "-" when none), its first two non-empty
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
	takesHost   = regexp.MustCompile(`^\*\*dispatcher · ([a-z0-9-]*)\*\* takes #[0-9]*$`)
	asksOthers  = regexp.MustCompile(`^(dev|review|qa) #`)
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

// dispatch is one cycle of the team's dispatcher. team dispatcher, a process of its own, runs it every minute;
// one run at a time per repository and machine (a lock). No model: it only does what follows from the state.
//
//  1. hands each new GitHub comment of the repository (not an edit of an older one) to the session it is
//     written to, but not to a developer, reviewer or QA agent started after it, and what another repository's
//     tech lead writes here (a comment or a new issue, signed `<!-- team · tech lead of <owner/name> -->`) to
//     this repository's tech lead;
//
//  2. turns a question an agent left in its own chat, unanswered for 5 minutes, into a comment to the
//     repository's tech lead;
//
//  3. marks dead sessions stuck (red, in the agent list too), or done when they are developers, reviewers or QA
//     agents whose issue is closed, and removes finished ones with their worktree, unless a live session is in
//     it;
//
//  4. resumes dead developers, reviewers and QA agents, and starts the reviewers and QA agents asked for;
//
//  5. starts a developer for the next workable issue (no cap: the user decides what is ready);
//
//  6. writes the board's summary: checkout, queue, main CI, how long the plan usage lasts.
//
//     team dispatch      (from the main checkout)
func dispatch(io run.IO, _ []string) error {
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
	r.Listing() // the agent list, read once for the whole cycle

	c.comments()
	c.issues()
	c.chatQuestions()
	c.sessions()
	resumed := c.startAsked()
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
// time (epoch seconds): a session that answered on its thread after it is not woken.
func (c *cycle) wake(id, at, from, text, link string) {
	text = flattened.Replace(text)
	if t := []rune(text); len(t) > 200 {
		text = string(t[:200])
	}
	_ = fsx.Append(state.File(id, "wake"), at+"\t"+from+"\t"+text+"\t"+link+"\n") // a session gone meanwhile
}

// note keeps what last happened on an issue, from the comments read here (which machine took it, the last team
// message and when), for the board's agents of other machines.
func (c *cycle) note(issue string, change func(*ojson.Object)) {
	dir := c.r.Path("activity")
	_ = os.MkdirAll(dir, 0o755) // the write below tells
	f := filepath.Join(dir, issue+".json")
	o := ojson.New()
	if b, err := os.ReadFile(f); err == nil {
		v, err := ojson.ParseValue(b)
		obj, ok := v.(*ojson.Object)
		if err != nil || !ok {
			return // as jq failing on it: left as it is
		}
		o = obj
	}
	change(o)
	o.Set("at", state.Num(c.now))
	_ = fsx.WriteAtomic(f, f+"."+strconv.Itoa(os.Getpid()), string(ojson.Marshal(o))+"\n") // the next comment tries again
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
	res := proc.Cmd{Dir: c.io.Cwd, Env: proc.Set(os.Environ(), env, since)}.
		Run("gh", "api", "--paginate", "repos/"+c.r.Full+"/"+endpoint+"since="+since+"&per_page=100", "--jq", filter)
	if !res.OK() {
		_ = os.Remove(cursor + ".next") // none is fine
		return "", false
	}
	_ = os.Rename(cursor+".next", cursor) // read again next time
	return res.Stdout, true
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
		// The team writes and reads with the user's own account: only its comments are listened to, so nobody
		// else can pass for a session or the user. Anyone else's comment wakes nobody.
		if author != c.login {
			continue
		}
		issue = c.r.IssueOf(issue, link)
		// A machine taking or releasing the issue (team claim): no message for anyone, a note for the board.
		if rest, ok := strings.CutPrefix(first, "**dispatcher · "); ok && strings.Contains(rest, "** takes #") {
			if m := takesHost.FindStringSubmatch(first); m != nil && m[1] != "" {
				c.note(issue, func(o *ojson.Object) { o.Set("host", m[1]) })
			}
			continue
		}
		if strings.HasPrefix(first, "**") && strings.Contains(first[2:], "** releases #") {
			c.note(issue, func(o *ojson.Object) { o.Set("host", nil) })
			continue
		}
		from, to, text := "", "", first
		header := commentHeader.FindStringSubmatch(first) // "**from → to**", with " · fyi" when no answer is owed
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
			fyi := strings.HasSuffix(first, "** · fyi")
			c.note(issue, func(o *ojson.Object) {
				o.Set("from", from)
				o.Set("to", to)
				o.Set("fyi", fyi)
			})
		case signed != "-":
			// A session's comment for the record (team note): not the user's, and to nobody in particular.
			from, to = signed, "(record)"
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
			c.wake(id, created, from+" on #"+issue, text, link)
		}
	}
	keepLast(seen, 2000)
}

// targets are the sessions a comment to that address on that issue goes to.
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
			c.wake(t, created, signed+" on #"+number, title, link)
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
			if !gh.RestBody(c.io.Cwd, body, "repos/"+c.r.Full+"/issues/"+issue+"/comments").OK() {
				continue
			}
			_ = fsx.Touch(asked + ".told") // asked again next time
			state.Set(id, "others", "waits for tech lead: "+fsx.Line(asked, 4))
			// The same wait as team comment's: the tech lead's answer ends it (hooks/sessions.tsx).
			state.StatusSet(id, func(o *ojson.Object) { o.Set("waits_on", "tech lead") })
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

// sessions turns dead sessions red, or done when their issue is closed; finished ones go away, with a
// developer's worktree.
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
		// done. An issue whose state cannot be read is not closed.
		closed := false
		if now != "done" && dead {
			switch fieldOf(st, "role") {
			case "dev", "review", "qa":
				if issue := fieldOf(st, "issue"); issue != "" {
					closed = gh.Run(c.io.Cwd, "issue", "view", issue, "--json", "state", "--jq", ".state").Out() == "CLOSED"
				}
			}
		}
		if closed {
			state.Set(id, "done", "its issue is closed")
			now = "done"
		}
		if now == "done" {
			since, _ := strconv.ParseInt(ojson.Text(orElse(st.Get("since"), json.Number("0"))), 10, 64)
			if !closed && c.now-since < 120 {
				continue
			}
			if job != "" {
				proc.Run(c.io.Cwd, "claude", "stop", job)
				proc.Run(c.io.Cwd, "claude", "rm", job)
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
		if dead && now != "stuck" {
			state.Set(id, "stuck", "session stopped")
			if job != "" {
				redden(filepath.Join(jobs, job, "state.json"))
			}
		}
	}
}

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
	resumed := 0
	for l := range strings.SplitSeq(answer(c.io, resumeAgents), "\n") {
		if strings.HasPrefix(l, "resumed dev ") {
			resumed++
		}
	}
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

// usage is the plan usage of this account, only shown on the board: read at most every 5 minutes for all its
// repositories (the usage API rate-limits frequent readers); when a read fails, the last good one holds for 30
// minutes.
func usage() string {
	dir := filepath.Join(state.TeamState(), "usage")
	file := filepath.Join(dir, strings.ReplaceAll(configDir(), "/", "_")+".json")
	_ = os.MkdirAll(dir, 0o755) // the reads below then find nothing
	if fsx.NewerThan(file, 5) {
		return fsx.Read(file)
	}
	if _, err := exec.LookPath("clessidra"); err == nil {
		if res := proc.Run("", "clessidra", "--json"); res.OK() {
			fresh := res.Out()
			if v, err := ojson.ParseValue([]byte(fresh)); err == nil {
				if o, ok := v.(*ojson.Object); ok && o.Truthy("windows") {
					_ = fsx.WriteAtomic(file, file+"."+strconv.Itoa(os.Getpid()), fresh+"\n") // read again next time
					return fresh
				}
			}
		}
	}
	if fsx.NewerThan(file, 30) {
		return fsx.Read(file)
	}
	return ""
}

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
	// Through the repository's remote; with none, as a read that failed.
	sha := ""
	silent := *c.r
	silent.IO.Err = stdio.Discard
	if remote, ok := silent.Remote(); ok && remote != "" {
		var heads []string
		for l := range strings.SplitSeq(strings.TrimRight(proc.Run(c.io.Cwd, "git", "ls-remote", remote, "refs/heads/"+base).Stdout, "\n"), "\n") {
			h, _, _ := strings.Cut(l, "\t")
			heads = append(heads, h)
		}
		sha = strings.TrimRight(strings.Join(heads, "\n"), "\n")
	}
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

// elsewhere are the agents of other machines: the started issues another machine took, their state guessed from
// the notes of the comments read here: stuck when nothing happened on the issue for an hour, waiting when the
// agent's last message is still unanswered, working otherwise.
func (c *cycle) elsewhere(queue []queueRow) []any {
	me := answer(c.io, claim, "host")
	all := []any{}
	for _, row := range queue {
		if s, ok := row.Get("status").(string); !ok || s != "started" {
			continue
		}
		b, err := os.ReadFile(c.r.Path("activity", ojson.Text(row.Get("number"))+".json"))
		if err != nil {
			continue
		}
		v, err := ojson.ParseValue(b)
		act, ok := v.(*ojson.Object)
		if err != nil || !ok {
			continue
		}
		host := fieldOf(act, "host")
		if host == "" || host == me {
			continue
		}
		at, ok := orElse(act.Get("at"), state.Num(c.now)).(json.Number)
		if !ok {
			continue
		}
		atF, err := at.Float64()
		if err != nil {
			continue
		}
		quietFor := float64(c.now) - atF
		from, ok := orElse(act.Get("from"), "").(string)
		if !ok {
			continue
		}
		asks := asksOthers.MatchString(from) && act.Get("fyi") != true
		stage, ok := orElse(row.Get("statusName"), "in progress").(string)
		if !ok {
			continue
		}
		o := ojson.New()
		o.Set("issue", row.Get("number"))
		o.Set("title", row.Get("title"))
		o.Set("host", act.Get("host"))
		o.Set("since", at)
		o.Set("stage", asciiLower(stage))
		switch {
		case quietFor > 3600:
			o.Set("state", "stuck")
			o.Set("detail", "quiet "+jqNumber(math.Floor(quietFor/3600))+"h, on "+host)
		case asks:
			o.Set("state", "others")
			o.Set("detail", "waits for "+repo.ToString(act.Get("to"))+", on "+host)
		default:
			o.Set("state", "working")
			o.Set("detail", "on "+host)
		}
		all = append(all, o)
	}
	return all
}

// board starts the next developer, keeps the checkout's schedule, and writes the board's summary.
func (c *cycle) board(resumed int) {
	r := c.r
	// The usage first, as the script read it before the next developer starts.
	use := usage()
	// Busy: the live developers, and the ones resumed in this run, which have no heartbeat yet.
	busy := len(c.liveOf("dev", "")) + resumed
	queue, _ := queueRows(quiet(c.io, nil)) // a queue that cannot be read starts nobody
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
	// The next workable issue gets a developer: no cap, the user decides what is ready.
	next := ""
	for _, issue := range workable {
		// Any session of the issue holds it, a done one too until it is removed with its worktree, and so does
		// a developer being started (team start-dev).
		if len(r.SessionsOf("dev", issue)) > 0 || fsx.NewerThan(r.Path("starting."+issue), 5) {
			continue
		}
		next = issue
		break
	}
	if next != "" && startDev(quiet(c.io, nil), []string{next}) == nil {
		busy++
		next = ""
	}
	// The checkout: the time it is kept for the one chosen runs out, and a free one with someone waiting is kept
	// for the next chosen (team checkout-scheduler checkout-schedule); then the board's summary.
	_ = checkoutScheduler(quiet(c.io, nil), []string{"checkout-schedule"}) // tried again at the next cycle
	ci := c.mainCI(r.BaseBranch())
	elsewhere := c.elsewhere(queue)
	// The checkout's holder, "dev #42 as-is (30m) since 14:05"; whom the free checkout is kept for, "qa #3 until
	// 14:10"; the waiting ones in the order they would be chosen, "qa #3 (5m), dev #9 (150m)".
	var waiting []string
	for _, w := range fsx.Lines(r.Path("checkout.queue")) {
		if w = strings.Trim(w, " \t"); w != "" {
			waiting = append(waiting, r.WaitingShown(w))
		}
	}
	checkout := ojson.New()
	checkout.Set("holder", r.HolderShown())
	checkout.Set("since", fsx.Line(r.Path("checkout"), 2))
	checkout.Set("kept", r.KeptShown())
	checkout.Set("waiting", strings.Join(waiting, ", "))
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
	b.Set("checkout", checkout)
	b.Set("queue", q)
	b.Set("ci", ci)
	b.Set("developers", developers)
	b.Set("usage", plan)
	b.Set("elsewhere", elsewhere)
	_ = fsx.WriteAtomic(r.Path("board.json"), r.Path("board.json.tmp"), string(ojson.Indent(b))+"\n") // written again at the next cycle
}
