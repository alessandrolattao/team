package cli

import (
	stdio "io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// commentHeader is the first line of a comment of the team, `**<from> → <to>**`, ` · fyi` after it for one that
// asks no answer.
var commentHeader = regexp.MustCompile(`^\*\*(.*) → (.*)\*\*( · fyi)?$`)

// recipientWithIssue is a recipient named with its issue: "dev #12", "review #12", "qa #12".
var recipientWithIssue = regexp.MustCompile(`^(dev|review|qa) #[0-9]+$`)

// blankLine is a line of blanks only.
var blankLine = regexp.MustCompile(`^[ \t\n\v\f\r]*$`)

// postComment writes body as a comment on the issue or pull request n of the repository full (team comment, team
// note): through the REST API, or through gh with the files attached (gh.Comment). Its output is the comment's link.
func postComment(dir, full, n, body string, attach []string) proc.Result {
	if len(attach) > 0 {
		return gh.Comment(dir, full, n, body, attach)
	}
	return gh.RestBody(dir, body, "repos/"+full+"/issues/"+n+"/comments", "--jq", ".html_url")
}

// recipientAddress is how a comment names its recipient <to>: @<login> for the user, "dev #<issue>" (review,
// qa) for the agent of the comment's issue, any other as it is given.
func recipientAddress(to, issue, login string) string {
	switch to {
	case "you":
		return "@" + login
	case "dev", "review", "qa":
		return to + " #" + issue
	}
	return to
}

// headerOf is a comment's first line, as commentHeader reads it: from whom, to whom, and whether it asks no
// answer.
func headerOf(from, to string, fyi bool) string {
	h := "**" + from + " → " + to + "**"
	if fyi {
		h += " · fyi"
	}
	return h
}

// comment writes a comment to a session of the team, on an issue or a pull request of this repository. The team
// talks there: the comment wakes its recipient (hooks/sessions.tsx), and stays on the issue for whoever comes
// next. A session's machine reads it at once, nudged by the daemon here (daemonnudge.go), or at its minute's
// cycle.
//
//	team comment <issue-or-pr> <to> [--fyi] [--repo <owner/name>] [--attach '<file>#<alt text>']... <<'EOF'
//	the message
//	EOF
//
// <to>: you (the user, from a tech lead only), "tech lead", dev, review or qa (the developer, reviewer or QA
// agent of that issue), "dev #<n>", "review #<n>" or "qa #<n>" (of another issue), "tech lead of <owner/name>"
// (another repository's, from a tech lead only: also left in its inbox, team tell).
// --fyi: an answer is not expected; the comment sets no wait. Without it the writer waits on its recipient
// (others, or you for the user): at once between turns; written during a turn, from when the turn ends. An agent's
// turns end waiting on it until it is answered (recordQuestion).
// --repo <owner/name>: on ANOTHER repository's issue, from a tech lead only, to its tech lead only.
// --attach '<file>#<alt text>': an image or a video in the comment, its path relative to the current folder, the
// alt text optional; repeatable. gh uploads it (gh.Comment).
// Prints the comment's link. A comment to a developer with no session on this machine says where it runs, as the
// cluster's presence says it, or, when it runs nowhere, whether one starts.
func comment(io run.IO, args []string) error {
	const prog = "team comment"
	usage := func() error {
		return io.Fail(2, `usage: team comment <issue-or-pr> <you|"tech lead"|dev|review|qa|"dev #<n>"|"review #<n>"|"qa #<n>"|"tech lead of <owner/name>"> [--fyi] [--repo <owner/name>] [--attach '<file>#<alt text>']... <<'EOF' ... EOF`)
	}
	target, to, fyi, elsewhere := "", "", false, ""
	var attach []string
	for rest := args; len(rest) > 0; {
		a := rest[0]
		switch {
		case a == "--fyi":
			fyi = true
			rest = rest[1:]
		case a == "--repo":
			v, err := need(io, prog, rest, 1, "owner/name of the other repository")
			if err != nil {
				return err
			}
			elsewhere = v
			rest = rest[2:]
		case a == "--attach":
			v, err := need(io, prog, rest, 1, "file to attach, '<file>#<alt text>'")
			if err != nil {
				return err
			}
			attach = append(attach, v)
			rest = rest[2:]
		case strings.HasPrefix(a, "-"):
			io.Errln("unknown option '" + a + "'")
			return usage()
		case target == "":
			target = a
			rest = rest[1:]
		case to == "":
			to = a
			rest = rest[1:]
		default:
			io.Errln("one issue or pull request and one recipient: '" + a + "' is one too many")
			return usage()
		}
	}
	if target == "" || to == "" {
		return usage()
	}
	switch {
	case to == "you", to == "tech lead", to == "dev", to == "review", to == "qa", strings.HasPrefix(to, "tech lead of "):
	case recipientWithIssue.MatchString(to):
	default:
		io.Errln("unknown recipient '" + to + "'")
		return usage()
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	body := io.ReadAll()
	if body == "" {
		return io.Fail(2, "the message comes on stdin")
	}
	me := session()
	from := repo.AddressOf(me)
	myRole := state.Field(me, "role")
	if to == "you" && myRole != "tech-lead" {
		return io.Fail(2, "the user talks only with the tech leads: write to the tech lead (team comment "+target+` "tech lead"), who answers or brings it to the user`)
	}
	other := ""
	if o, ok := strings.CutPrefix(to, "tech lead of "); ok {
		other = o
		if !repo.IsRepoName(other) {
			io.Errln("unknown recipient '" + to + `': another repository's tech lead is "tech lead of <owner>/<name>"`)
			return usage()
		}
		if myRole != "tech-lead" {
			return io.Fail(2, "only a tech lead writes to another repository's tech lead: write to your tech lead (team comment "+target+` "tech lead")`)
		}
		// Named as GitHub spells it, as that tech lead signs (its repository's name): the header, the wait and
		// its inbox match the name it writes with.
		res := gh.Run(io.Cwd, "repo", "view", other, "--json", "nameWithOwner", "--jq", ".nameWithOwner")
		if !res.OK() || !repo.IsRepoName(res.Out()) {
			return io.Fail(2, "unknown recipient '"+to+"': GitHub has no repository "+other+" this account can read")
		}
		other = res.Out()
		to = "tech lead of " + other
		if asciiLower(other) == asciiLower(r.Full) {
			return io.Fail(2, r.Full+" is this repository: write to its tech lead with team comment "+target+` "tech lead"`)
		}
	}
	marker := ""
	if fyi {
		marker = " · fyi"
	}

	if elsewhere != "" {
		if err := r.MayWriteElsewhere(me, elsewhere); err != nil {
			return err
		}
		if to != "tech lead" {
			return io.Fail(2, "on another repository you write to its tech lead only: team comment "+target+` "tech lead" --repo `+elsewhere)
		}
		signer := r.SignerElsewhere()
		res := postComment(io.Cwd, elsewhere, target, headerOf(signer, "tech lead", fyi)+"\n\n"+body+"\n\n<!-- team · "+signer+" -->\n", attach)
		io.OutRaw(res.Stdout)
		io.ErrRaw(res.Stderr)
		if res.OK() {
			nudge(elsewhere, target, "tech lead")
		}
		return run.Status(res.Code)
	}

	issue := r.ThreadOf(target, state.Field(me, "issue"))
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	io.ErrRaw(user.Stderr)
	if !user.OK() {
		return run.Exit(user.Code)
	}
	login := user.Out()
	address := recipientAddress(to, issue, login)

	res := postComment(io.Cwd, r.Full, target, headerOf(from, address, fyi)+"\n\n"+body+"\n", attach)
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	link := res.Out()
	io.Println(link)
	state.CommentedOn(me, issue, address)
	// Its recipient, a session of the team: the user reads GitHub, another repository's tech lead its inbox.
	if to != "you" && other == "" {
		nudge(r.Full, issue, address)
	}

	first := ""
	for l := range strings.SplitSeq(body, "\n") {
		if !blankLine.MatchString(l) {
			first = l
			break
		}
	}
	if to == "you" {
		if err := ensureLabel(io, r, "question", "d876e3", "Waiting for an answer from the assignee"); err != nil {
			return err
		}
		_ = gh.Rest(io.Cwd, "repos/"+r.Full+"/issues/"+issue+"/labels", "-f", "labels[]=question") // the question is asked all the same
	}
	if me != "" && !fyi {
		// During a turn the session goes on working: the state stays as it is, and the wait is kept for the
		// turn's end (resume_to), which puts it back (hooks/sessions.tsx, markTurn). Between turns, at once.
		inTurn := state.InTurn(me)
		wait := func(s, d string) {
			if !inTurn {
				state.Set(me, s, d)
				return
			}
			back := ojson.New()
			back.Set("state", s)
			back.Set("detail", d)
			back.Set("since", state.Num(state.Now()))
			state.StatusSet(me, func(o *ojson.Object) { o.Set("resume_to", back) })
		}
		if to == "you" {
			wait("you", first)
			// Asked on GitHub, so the answer comes on GitHub: the plugin wakes the session with it.
			if n, err := ojson.ParseValue([]byte(issue)); err == nil {
				state.StatusSet(me, func(o *ojson.Object) {
					o.Set("asked_on", n)
					o.Set("waits_on", "the user")
				})
			}
		} else {
			wait("others", waitOn(address, first))
			recordQuestion(me, issue, address, link, first)
			state.StatusSet(me, func(o *ojson.Object) { o.Set("waits_on", address) })
		}
	}
	if other != "" {
		text := "Wrote to you on " + r.Full + "#" + target + marker + ": " + link + "\n"
		if err := tell(sub(io, text, io.Out), []string{other, "info"}); err != nil {
			return err
		}
	}

	n, ok := strings.CutPrefix(address, "dev #")
	if !ok {
		return nil
	}
	for _, id := range r.SessionsOf("dev", n) {
		if r.Live(id) {
			return nil
		}
	}
	// The sessions folder is this machine's: whether a developer of the issue runs on another machine is what the
	// cluster's presence says (team agents), whatever the issue's take, released or not. A daemon that restarts
	// here is waited for; with none answering, no other machine is known.
	if ans, err := askDaemon(io, request{Op: "list"}, nudgeAsk); err == nil {
		if on := developerOn(r.Full, n, ans.Machines); on != "" {
			io.Println("NOT READ HERE: no developer session of #" + n + " on this machine; its developer runs on " + on + ", whose daemon delivers it there.")
			return nil
		}
	}
	nobody := "NOT READ YET: no developer session of #" + n + " is running, so nobody reads this comment now"
	rows, err := queueRowsOf(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: stdio.Discard, Err: stdio.Discard}, r.Full)
	if err != nil {
		io.Println(nobody + "; whether the scheduler starts one could not be read (team queue failed).")
		return nil
	}
	want, _ := strconv.ParseInt(n, 10, 64)
	var row queueRow
	for _, q := range rows {
		if v, ok := q.Int("number"); ok && v == want {
			row = q
			break
		}
	}
	if row != nil && row.Get("workable") == true {
		io.Println(nobody + ". The scheduler starts one, which reads it: #" + n + " is workable.")
		return nil
	}
	// Why not: what the queue says of the issue, or why it does not list it (it lists only the open issues
	// assigned to the user, and the open ones with the label ready for development).
	var why string
	switch {
	case row != nil:
		why = whyNotWorkable(row, login)
	case gh.Run(io.Cwd, "issue", "view", n, "--json", "state", "--jq", ".state").Out() == "CLOSED":
		why = "closed"
	default:
		why = "not assigned to " + login
	}
	io.Println(nobody + ", and the scheduler does not start one (" + why + ": not workable); team start-dev " + n + " starts one.")
	return nil
}

// developerOn is the machine of the cluster, another one than this and not gone, whose presence has a developer
// of that issue of that repository (<owner>/<name>) not done, as team agents lists them; "" when none has.
func developerOn(full, issue string, ms []listed) string {
	for _, m := range ms {
		if m.Here || m.Status == cluster.Away || m.Presence == nil {
			continue
		}
		for _, r := range m.Presence.Repos {
			if !strings.EqualFold(r.Repo, full) {
				continue
			}
			for _, s := range r.Sessions {
				if s.Role == "dev" && s.Issue == issue && s.State != "done" {
					return m.Machine
				}
			}
		}
	}
	return ""
}

// whyNotWorkable is what keeps a row of the queue from being workable, as its parts say it; login is the team's
// account, the one a workable issue is assigned to, whose technical decisions the issue lacks when nothing else
// keeps it.
func whyNotWorkable(row queueRow, login string) string {
	var parts []string
	var assignees []string
	list, _ := row.Get("assignees").([]any)
	for _, a := range list {
		assignees = append(assignees, ojson.Text(a))
	}
	switch {
	case len(assignees) == 0:
		parts = append(parts, "assigned to nobody")
	case !slices.Contains(assignees, login):
		parts = append(parts, "assigned to "+strings.Join(assignees, ", ")+", not to "+login)
	}
	if row.Truthy("backlog") {
		parts = append(parts, "not ready for development")
	}
	if blocked, _ := row.Get("blockedBy").([]any); len(blocked) > 0 {
		var names []string
		for _, b := range blocked {
			if s, ok := b.(string); ok {
				names = append(names, s)
			} else {
				names = append(names, "#"+ojson.Text(b))
			}
		}
		parts = append(parts, "blocked by "+strings.Join(names, ", "))
	}
	if row.Truthy("question") {
		parts = append(parts, "label question")
	}
	if s := row.String("status"); s == "started" || s == "completed" {
		if row.Truthy("statusName") {
			parts = append(parts, row.String("statusName"))
		} else {
			parts = append(parts, s)
		}
	}
	// Its comments are read only when nothing else keeps it: decisions is null for any other.
	if len(parts) == 0 && !row.Truthy("decisions") {
		parts = append(parts, "no technical decisions from "+login)
	}
	return strings.Join(parts, ", ")
}
