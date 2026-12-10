package cli

import (
	stdio "io"
	"regexp"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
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

// comment writes to a session of the team about an issue or a pull request of this repository: a message
// between the cluster's machines (messages.go) for the questions to the tech lead from a developer, a reviewer or
// a QA agent, the tech lead's to them, and what a reviewer and its developer say each other; a comment on GitHub
// for any other, which stays on the issue for whoever comes next. Either wakes its recipient
// (hooks/sessions.tsx).
//
//	team comment <issue-or-pr> <to> [--fyi] [--repo <owner/name>] <<'EOF'
//	the message
//	EOF
//
// <to>: you (the user, from a tech lead only), "tech lead", dev, review or qa (the developer, reviewer or QA
// agent of that issue), "dev #<n>", "review #<n>" or "qa #<n>" (of another issue), "tech lead of <owner/name>"
// (another repository's, from a tech lead only: also left in its inbox, team tell).
// --fyi: an answer is not expected; the comment sets no wait.
// --repo <owner/name>: on ANOTHER repository's issue, from a tech lead only, to its tech lead only.
// Prints the comment's link; for a message, how it is read whole (team messages <issue> · <id>) and where it
// went or what it waits for. A comment or a message to a developer no session reads says whether one starts.
func comment(io run.IO, args []string) error {
	const prog = "team comment"
	usage := func() error {
		return io.Fail(2, `usage: team comment <issue-or-pr> <you|"tech lead"|dev|review|qa|"dev #<n>"|"review #<n>"|"qa #<n>"|"tech lead of <owner/name>"> [--fyi] [--repo <owner/name>] <<'EOF' ... EOF`)
	}
	target, to, fyi, elsewhere := "", "", false, ""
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
		res := gh.RestBody(io.Cwd, headerOf(signer, "tech lead", fyi)+"\n\n"+body+"\n\n<!-- team · "+signer+" -->\n",
			"repos/"+elsewhere+"/issues/"+target+"/comments", "--jq", ".html_url")
		io.OutRaw(res.Stdout)
		io.ErrRaw(res.Stderr)
		return run.Status(res.Code)
	}

	issue := r.ThreadOf(target)
	// Between the machines, not on GitHub: the questions to the tech lead and its answers, a reviewer and its
	// developer.
	if address := recipientAddress(to, issue, ""); to != "you" && overP2P(myRole, repo.ToString(state.Status(me).Get("issue")), address) {
		return commentOverP2P(io, r, me, from, address, issue, body, fyi)
	}
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	io.ErrRaw(user.Stderr)
	if !user.OK() {
		return run.Exit(user.Code)
	}
	login := user.Out()
	address := recipientAddress(to, issue, login)

	res := gh.RestBody(io.Cwd, headerOf(from, address, fyi)+"\n\n"+body+"\n", "repos/"+r.Full+"/issues/"+target+"/comments", "--jq", ".html_url")
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	link := res.Out()
	io.Println(link)
	state.CommentedOn(me, issue, address)

	first := firstFilled(body)
	if to == "you" {
		if err := ensureLabel(io, r, "question", "d876e3", "Waiting for an answer from the assignee"); err != nil {
			return err
		}
		_ = gh.Rest(io.Cwd, "repos/"+r.Full+"/issues/"+issue+"/labels", "-f", "labels[]=question") // the question is asked all the same
	}
	if me != "" && !fyi {
		if to == "you" {
			state.Set(me, "you", first)
			// Asked on GitHub, so the answer comes on GitHub: the plugin wakes the session with it.
			if n, err := ojson.ParseValue([]byte(issue)); err == nil {
				state.StatusSet(me, func(o *ojson.Object) {
					o.Set("asked_on", n)
					o.Set("waits_on", "the user")
				})
			}
		} else {
			waitOn(me, address, first)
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
	return whoReads(io, n, login, "comment")
}

// firstFilled is the text's first line with something on it, "" with none.
func firstFilled(text string) string {
	for l := range strings.SplitSeq(text, "\n") {
		if !blankLine.MatchString(l) {
			return l
		}
	}
	return ""
}

// waitOn sets the session's wait on that address, which its answer ends (hooks/sessions.tsx).
func waitOn(me, address, first string) {
	state.Set(me, "others", "waits for "+address+": "+first)
	state.StatusSet(me, func(o *ojson.Object) { o.Set("waits_on", address) })
}

// commentOverP2P sends the message to its recipient's machines instead of GitHub (messages.go): it is kept here
// and the daemon delivers it, or keeps it until a machine of its recipient is on. It prints how the message is
// read whole (team messages <issue> · <id>) and where it went; for one to a developer no machine has, whether one
// starts.
func commentOverP2P(io run.IO, r *repo.Repo, me, from, address, issue, body string, fyi bool) error {
	m, err := newMessage(r, issue, from, address, body, fyi)
	if err != nil {
		return io.Fail(1, err.Error())
	}
	ans, err := sendMessage(m)
	if err != nil {
		return io.Fail(1, "the message is not sent: "+err.Error())
	}
	io.Println(m.Link())
	io.Println(ans.Text)
	state.CommentedOn(me, issue, address)
	if me != "" && !fyi {
		waitOn(me, address, firstFilled(body))
	}
	n, ok := strings.CutPrefix(address, "dev #")
	if !ok || !ans.Nobody {
		return nil
	}
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	return whoReads(io, n, user.Out(), "message")
}

// whoReads says, of a comment or a message (what) to the developer of issue n that no session reads now,
// whether the scheduler starts one, which reads it: as team queue says of the issue.
func whoReads(io run.IO, n, login, what string) error {
	// The sessions folder is this machine's: an issue another machine took (team claim) has its developer there.
	var who strings.Builder
	_ = claim(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: &who, Err: stdio.Discard}, []string{"who", n}) // nobody named when it cannot be read
	if taken := strings.TrimRight(who.String(), "\n"); taken != "" && taken != machineHost() {
		io.Println("NOT READ HERE: no developer session of #" + n + " on this machine; #" + n + " is taken by " + taken + ", whose daemon delivers it to its developer there.")
		return nil
	}
	nobody := "NOT READ YET: no developer session of #" + n + " is running, so nobody reads this " + what + " now"
	rows, err := queueRows(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: stdio.Discard, Err: stdio.Discard})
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
	// assigned to the user).
	var why string
	switch {
	case row != nil:
		why = whyNotWorkable(row)
	case gh.Run(io.Cwd, "issue", "view", n, "--json", "state", "--jq", ".state").Out() == "CLOSED":
		why = "closed"
	default:
		why = "not assigned to " + login
	}
	io.Println(nobody + ", and the scheduler does not start one (" + why + ": not workable); team start-dev " + n + " starts one.")
	return nil
}

// whyNotWorkable is what keeps a row of the queue from being workable, as its parts say it.
func whyNotWorkable(row queueRow) string {
	var parts []string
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
	return strings.Join(parts, ", ")
}
