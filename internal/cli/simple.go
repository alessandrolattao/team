package cli

import (
	stdio "io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team"
	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// status sets this session's state, which its color and the board show. Most of the time the other commands
// set it (comment, checkout-scheduler, review, qa, push, merge, done); call it yourself only for what they do
// not cover.
//
//	team status working "<what you are doing>" [--for <minutes>]
//	    --for: a wait of yours in the background (CI, a long build) that may last that long; until then a
//	    silent session is not taken for a stuck one
//	team status waiting "<who or what you wait for>"
//	    others is accepted too, the state's own name; either answers state: waiting
func status(io run.IO, args []string) error {
	const prog = "team status"
	st, err := need(io, prog, args, 0, "working or waiting")
	if err != nil {
		return err
	}
	detail, err := need(io, prog, args, 1, "a few words")
	if err != nil {
		return err
	}
	id := session()
	if id == "" {
		return io.Fail(2, prog+": run it from a session")
	}
	switch st {
	case "working", "others":
	case "waiting":
		st = "others"
	default:
		return io.Fail(2, "unknown state '"+st+"': working or waiting")
	}
	state.Set(id, st, oneLine(detail))
	if arg(args, 2) == "--for" {
		m, err := need(io, prog, args, 3, "minutes")
		if err != nil {
			return err
		}
		minutes, perr := strconv.ParseInt(m, 10, 64)
		if perr != nil {
			return io.Fail(2, prog+": minutes")
		}
		until := state.Now() + minutes*60
		state.StatusSet(id, func(o *ojson.Object) { o.Set("busy_until", state.Num(until)) })
	}
	// The state it is in now, others by the name its help gives it, waiting: a done session stays done
	// (state.Set).
	now := state.Field(id, "state")
	if now == "others" {
		now = "waiting"
	}
	io.Println("state: " + now)
	return nil
}

// stage sets this session's stage, the step of its issue's work, which the board shows beside its state. The
// commands that mark a step set it themselves (team role, team review request, team qa request, team push);
// a developer calls it when it starts testing.
//
//	team stage in progress|testing|code review|QA|pushing|CI
func stage(io run.IO, args []string) error {
	const prog = "team stage"
	stages := strings.Join(state.Stages, ", ")
	want := strings.Join(args, " ")
	if want == "" {
		return io.Fail(2, prog+": "+stages)
	}
	id := session()
	if id == "" {
		return io.Fail(2, prog+": run it from a session")
	}
	i := slices.IndexFunc(state.Stages, func(s string) bool { return strings.EqualFold(s, want) })
	if i < 0 {
		return io.Fail(2, "unknown stage '"+want+"': "+stages)
	}
	state.SetStage(id, state.Stages[i])
	io.Println("stage: " + state.Field(id, "stage"))
	return nil
}

// inbox shows the messages other repositories left for this repository's tech leads (team tell).
//
//	team inbox read   prints the unread ones in full, oldest first, and marks them read (new/ to cur/)
func inbox(io run.IO, args []string) error {
	action, err := need(io, "team inbox", args, 0, "read")
	if err != nil {
		return err
	}
	if action != "read" {
		return io.Fail(2, "usage: team inbox read")
	}
	r, err := repo.Resolve(io, "team inbox")
	if err != nil {
		return err
	}
	box := repo.InboxDir(r.Full)
	_ = os.MkdirAll(filepath.Join(box, "new"), 0o755) // a box that cannot be made has nothing to list
	_ = os.MkdirAll(filepath.Join(box, "cur"), 0o755) // nor anywhere to move a message read
	var files []string
	_ = filepath.WalkDir(filepath.Join(box, "new"), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files = append(files, p)
		}
		return nil
	}) // what cannot be walked is not listed, as find said
	if len(files) == 0 {
		io.Println("no new messages")
		return nil
	}
	for _, f := range files {
		io.Printf("=== %s · %s\n", header(f, "Kind: "), header(f, "From: "))
		if lines := fsx.Lines(f); len(lines) >= 5 {
			io.Println(strings.Join(lines[4:], "\n"))
		}
		_ = os.Rename(f, filepath.Join(box, "cur", filepath.Base(f))) // left unread when it cannot move
	}
	return nil
}

// header is the value of the file's first line that starts with prefix, "" with none.
func header(f, prefix string) string {
	for _, l := range fsx.Lines(f) {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v
		}
	}
	return ""
}

// setFields sets the issue fields Priority and Effort of an issue, the repository's own (its issueFields, what team
// queue reads), for a repository of a personal account and of an organization alike.
//
//	team set-fields <issue-number> <Urgent|High|Medium|Low> <High|Medium|Low>
//
// A repository with no issue fields: it says so and changes nothing. When the fields cannot be read, it prints
// gh's error and exits with its status.
func setFields(io run.IO, args []string) error {
	const prog = "team set-fields"
	issue, err := need(io, prog, args, 0, "issue number")
	if err != nil {
		return err
	}
	priority, err := need(io, prog, args, 1, "Urgent, High, Medium or Low")
	if err != nil {
		return err
	}
	effort, err := need(io, prog, args, 2, "High, Medium or Low")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	full := r.Full
	owner, name, _ := strings.Cut(full, "/")
	fres := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!) { repository(owner: $o, name: $n) {
	issueFields(first: 20) { nodes { ... on IssueFieldSingleSelect { id name options { id name } } } } } }`,
		"-F", "o="+owner, "-F", "n="+name, "--jq", ".data.repository.issueFields.nodes")
	io.ErrRaw(fres.Stderr)
	if !fres.OK() {
		return run.Exit(fres.Code)
	}
	fields := fres.Out()
	if fields == "null" || fields == "" || fields == "[]" {
		io.Println(full + " has no issue fields: Priority and Effort not set")
		return nil
	}
	v, _ := ojson.ParseValue([]byte(fields))
	list, _ := v.([]any)
	pick := func(field, option string) (string, string) {
		for _, e := range list {
			f, ok := e.(*ojson.Object)
			if !ok || f.String("name") != field {
				continue
			}
			opts, _ := f.Get("options").([]any)
			for _, oe := range opts {
				if o, ok := oe.(*ojson.Object); ok && o.String("name") == option {
					return f.String("id"), o.String("id")
				}
			}
		}
		return "", ""
	}
	pf, po := pick("Priority", priority)
	ef, eo := pick("Effort", effort)
	if pf == "" || ef == "" {
		return io.Fail(1, "unknown Priority '"+priority+"' or Effort '"+effort+"'")
	}
	id := gh.Run(io.Cwd, "issue", "view", issue, "-R", full, "--json", "id", "--jq", ".id")
	io.ErrRaw(id.Stderr)
	if !id.OK() {
		return run.Exit(id.Code)
	}
	set := gh.Run(io.Cwd, "api", "graphql", "-f", `query=mutation($i: ID!, $pf: ID!, $po: ID!, $ef: ID!, $eo: ID!) {
	setIssueFieldValue(input: {issueId: $i, issueFields: [
		{fieldId: $pf, singleSelectOptionId: $po}, {fieldId: $ef, singleSelectOptionId: $eo}]}) { clientMutationId } }`,
		"-F", "i="+id.Out(), "-F", "pf="+pf, "-F", "po="+po, "-F", "ef="+ef, "-F", "eo="+eo)
	io.ErrRaw(set.Stderr)
	if !set.OK() {
		return run.Exit(set.Code)
	}
	io.Println("issue " + issue + ": Priority " + priority + ", Effort " + effort)
	return nil
}

// block adds or removes a GitHub "blocked by" relationship between two issues of this repository.
//
//	team block <issue> <blocking-issue>           issue is blocked by blocking-issue
//	team block --remove <issue> <blocking-issue>  takes the relationship away
//
// --remove may come anywhere among the arguments. Any other argument is refused with the usage, and no
// relationship changes.
func block(io run.IO, args []string) error {
	usage := func() error { return io.Fail(2, "usage: team block [--remove] <issue> <blocking-issue>") }
	mutation, issue, blocking := "addBlockedBy", "", ""
	for _, a := range args {
		switch {
		case a == "--remove":
			mutation = "removeBlockedBy"
		case strings.HasPrefix(a, "-"):
			io.Errln("unknown option '" + a + "'")
			return usage()
		case issue == "":
			issue = a
		case blocking == "":
			blocking = a
		default:
			io.Errln("two issues: '" + a + "' is one too many")
			return usage()
		}
	}
	if issue == "" || blocking == "" {
		return usage()
	}
	id := func(n string) string {
		res := gh.Run(io.Cwd, "issue", "view", n, "--json", "id", "--jq", ".id")
		io.ErrRaw(res.Stderr)
		return res.Out()
	}
	i, b := id(issue), id(blocking)
	res := gh.Run(io.Cwd, "api", "graphql", "-f",
		"query=mutation($i: ID!, $b: ID!) { "+mutation+"(input: {issueId: $i, blockingIssueId: $b}) { clientMutationId } }",
		"-F", "i="+i, "-F", "b="+b)
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	if mutation == "addBlockedBy" {
		io.Println("issue " + issue + " is now blocked by " + blocking)
	} else {
		io.Println("issue " + issue + " is no longer blocked by " + blocking)
	}
	return nil
}

// openIssue opens an issue in this repository's backlog (no "ready for development"): a new topic the work
// brought up, or a bug of the default branch's CI. The tech leads prepare it with the user.
//
//	team open-issue "<title>" <assignee login or @me> [--repo <owner/name>] <<'EOF'
//	the body, written with the repository's conventions
//	EOF
//	--repo <owner/name>   on ANOTHER repository, from a tech lead only: what must become true there, its body
//	                      signed `<!-- team · tech lead of <this repository> -->`, so its daemon wakes its
//	                      tech lead with it. Its technical analysis stays with that tech lead.
//
// Prints the new issue's URL.
func openIssue(io run.IO, args []string) error {
	const prog = "team open-issue"
	title, err := need(io, prog, args, 0, "title")
	if err != nil {
		return err
	}
	assignee, err := need(io, prog, args, 1, "assignee login or @me")
	if err != nil {
		return err
	}
	elsewhere := ""
	for rest := args[2:]; len(rest) > 0; {
		if rest[0] != "--repo" {
			return io.Fail(2, "unknown option '"+rest[0]+"'")
		}
		v, err := need(io, prog, rest, 1, "owner/name of the other repository")
		if err != nil {
			return err
		}
		elsewhere = v
		rest = rest[2:]
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	body := io.ReadAll()
	if body == "" {
		return io.Fail(2, "the body comes on stdin")
	}
	// The REST API takes a login: @me is the team's GitHub account.
	if assignee == "@me" {
		res := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
		io.ErrRaw(res.Stderr)
		if !res.OK() {
			return run.Exit(res.Code)
		}
		assignee = res.Out()
	}
	var res proc.Result
	if elsewhere != "" {
		if err := r.MayWriteElsewhere(session(), elsewhere); err != nil {
			return err
		}
		res = gh.RestBody(io.Cwd, body+"\n\n<!-- team · "+r.SignerElsewhere()+" -->\n", "repos/"+elsewhere+"/issues", "-f", "title="+title, "-f", "assignees[]="+assignee, "--jq", ".html_url")
	} else {
		res = gh.RestBody(io.Cwd, body+"\n", "repos/"+r.Full+"/issues", "-f", "title="+title, "-f", "assignees[]="+assignee, "--jq", ".html_url")
	}
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	io.Println(res.Out())
	return nil
}

// ready marks an issue ready for development (label "ready for development", created when missing), or takes
// it back.
//
//	team ready <issue-number>           the issue enters the queue: the scheduler starts a developer on it
//	team ready --remove <issue-number>  back to the backlog
//
// It refuses an issue no developer would take, and says what to do: one assigned to nobody, or not to the team's
// account (gh's), and one with no `## Technical decisions` comment written by that account.
//
// --remove may come anywhere among the arguments. Any other argument is refused with the usage, and nothing
// changes on the issue.
func ready(io run.IO, args []string) error {
	usage := func() error { return io.Fail(2, "usage: team ready [--remove] <issue-number>") }
	action, issue := "add", ""
	for _, a := range args {
		switch {
		case a == "--remove":
			action = "remove"
		case strings.HasPrefix(a, "-"):
			io.Errln("unknown option '" + a + "'")
			return usage()
		case issue != "":
			io.Errln("one issue: '" + a + "' is one too many")
			return usage()
		default:
			issue = a
		}
	}
	if issue == "" {
		return usage()
	}
	r, err := repo.Resolve(io, "team ready")
	if err != nil {
		return err
	}
	const label = "ready for development"
	if action == "remove" {
		// An issue without the label is already in the backlog: GitHub answers "Label does not exist" (404).
		res := gh.Rest(io.Cwd, "-X", "DELETE", "repos/"+r.Full+"/issues/"+issue+"/labels/"+repo.URI(label))
		if !res.OK() && !strings.Contains(res.Stderr, "Label does not exist") {
			io.Errln(strings.TrimRight(res.Stderr, "\n"))
			return run.Exit(1)
		}
		io.Println("issue " + issue + ": back to the backlog")
		return nil
	}
	// The label lets a developer take the issue: only one assigned to the team's account (gh's), which the scheduler
	// reads the queue of, among other assignees or not; one assigned to nobody, or to other accounts only, no
	// developer ever takes.
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	io.ErrRaw(user.Stderr)
	if !user.OK() {
		return run.Exit(user.Code)
	}
	who := gh.Run(io.Cwd, "issue", "view", issue, "-R", r.Full, "--json", "assignees", "--jq", "[.assignees[].login] | join(\" \")")
	io.ErrRaw(who.Stderr)
	if !who.OK() {
		return run.Exit(who.Code)
	}
	if logins := strings.Fields(who.Out()); !slices.Contains(logins, user.Out()) {
		to := "nobody"
		if len(logins) > 0 {
			to = strings.Join(logins, ", ") + ", not to " + user.Out()
		}
		return io.Fail(1, "issue "+issue+" is assigned to "+to+", so no developer will take it: assign it with gh issue edit "+issue+" --add-assignee "+user.Out()+", then mark it ready")
	}
	// Never before its technical decisions are posted by the team's account; decisions by any other author count as
	// none.
	res := decisions(io.Cwd, r.Full, issue, user.Out())
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	if res.Out() == "" {
		return io.Fail(1, "issue "+issue+" has no '## Technical decisions' comment written by "+user.Out()+" yet: post the decisions first, then mark it ready")
	}
	if err := ensureLabel(io, r, label, "0E8A16", "Technical decisions taken: a developer may build it"); err != nil {
		return err
	}
	add := gh.Rest(io.Cwd, "repos/"+r.Full+"/issues/"+issue+"/labels", "-f", "labels[]="+label)
	io.ErrRaw(add.Stderr)
	if !add.OK() {
		return run.Exit(add.Code)
	}
	io.Println("issue " + issue + ": ready for development")
	return nil
}

// ensureLabel creates the label in the repository when its labels lack it.
func ensureLabel(io run.IO, r *repo.Repo, name, color, description string) error {
	list := gh.Run(io.Cwd, "label", "list", "--limit", "200", "--json", "name", "--jq", ".[].name")
	io.ErrRaw(list.Stderr)
	for l := range strings.SplitSeq(list.Stdout, "\n") {
		if l == name {
			return nil
		}
	}
	res := gh.Rest(io.Cwd, "repos/"+r.Full+"/labels", "-f", "name="+name, "-f", "color="+color, "-f", "description="+description)
	io.ErrRaw(res.Stderr)
	return run.Status(res.Code)
}

// asciiLower is the text with its ASCII letters in lower case, as jq's ascii_downcase.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// report reports a problem of the team plugin itself, as an issue on the plugin's own repository: a command
// that failed in a way it should not, a step that left a session stuck, a rule of the flow that did not fit.
// The plugin's repository is public and the projects are not, so the report describes the plugin only: no
// project or company name, no code, path, issue text, secret or link of the project, nothing the user said in
// their words. Say what was expected, what happened, which command or step, and how to see it again, with a
// test that shows it is real (a command and its output): never an analysis of the plugin's code, a cause or a
// proposed fix.
// An open report with the same title gets a comment instead of a second issue. Both go out with the user's
// GitHub account, so both end with the hidden line team note signs with (`<!-- team · <address> -->`): the
// plugin repository's daemon then knows they are not the user's.
//
//	team report "<title: what went wrong, in English>" <<'EOF'
//	<what was expected, what happened, which command or step, how to see it again>
//	EOF
func report(io run.IO, args []string) error {
	title, err := need(io, "team report", args, 0, "title")
	if err != nil {
		return err
	}
	// It runs from any folder, so the session comes from the state folder, not the repository.
	body := io.ReadAll()
	if body == "" {
		return io.Fail(2, "the report comes on stdin")
	}
	plugin := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(team.Repository(), "https://github.com/"), "http://github.com/"), ".git")
	if plugin == "" {
		return io.Fail(1, "the plugin's repository is not in plugin.json")
	}
	me := session()
	if me == "" {
		me = "none"
	}
	role := "?"
	if b, err := os.ReadFile(state.File(me, "role")); err == nil {
		role = strings.TrimRight(string(b), "\n")
	}
	from := repo.AddressOf(me)
	// The REST listing, not `gh issue list --label`: that one goes through the search index, which misses an
	// issue opened seconds earlier. The REST listing counts pull requests among the issues: they are no reports.
	same := ""
	list := gh.Run(io.Cwd, "api", "repos/"+plugin+"/issues?labels=flow-report&state=open&per_page=100")
	if v, err := ojson.ParseValue([]byte(list.Stdout)); err == nil {
		items, _ := v.([]any)
		for _, e := range items {
			o, ok := e.(*ojson.Object)
			if !ok || o.Truthy("pull_request") {
				continue
			}
			if asciiLower(o.String("title")) == asciiLower(title) {
				same = o.String("number")
				break
			}
		}
	}
	note := body + "\n\n_Reported by a " + role + " session, plugin " + Version + "._\n\n<!-- team · " + from + " -->\n"
	if same != "" {
		res := gh.RestBody(io.Cwd, note, "repos/"+plugin+"/issues/"+same+"/comments", "--jq", ".html_url")
		io.OutRaw(res.Stdout)
		io.ErrRaw(res.Stderr)
		return run.Status(res.Code)
	}
	labels := gh.Run(io.Cwd, "label", "list", "-R", plugin, "--limit", "200", "--json", "name", "--jq", ".[].name")
	io.ErrRaw(labels.Stderr)
	has := false
	for l := range strings.SplitSeq(labels.Stdout, "\n") {
		has = has || l == "flow-report"
	}
	if !has {
		res := gh.Rest(io.Cwd, "repos/"+plugin+"/labels", "-f", "name=flow-report", "-f", "color=d73a4a", "-f", "description=A problem a session met in the plugin's flow")
		io.ErrRaw(res.Stderr)
		if !res.OK() {
			return run.Exit(res.Code)
		}
	}
	res := gh.RestBody(io.Cwd, note, "repos/"+plugin+"/issues", "-f", "title="+title, "-f", "labels[]=flow-report", "--jq", ".html_url")
	io.OutRaw(res.Stdout)
	io.ErrRaw(res.Stderr)
	return run.Status(res.Code)
}

// tell leaves a message for the tech leads of ANOTHER repository, for what belongs on none of its issues (there
// a tech lead writes with team comment --repo), or for this repository's own from outside the team (a Pulse
// check, with --from). Inside one repository the team talks on its issues (team comment), never here.
// The message is a file, written atomically (Maildir: tmp/ then new/); the first tech lead of that repository
// to read its inbox takes it.
//
//	team tell <owner/name> <question|info> [--from "<sender>"] <<'EOF'
//	the message
//	EOF
//
// Prints NOT READ YET when no tech lead of that repository is running: the message waits until one starts.
func tell(io run.IO, args []string) error {
	const prog = "team tell"
	target, err := need(io, prog, args, 0, "owner/name of the other repository")
	if err != nil {
		return err
	}
	kind, err := need(io, prog, args, 1, "question or info")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	sender := ""
	for rest := args[2:]; len(rest) > 0; {
		if rest[0] != "--from" {
			return io.Fail(2, "unknown option '"+rest[0]+"'")
		}
		v, err := need(io, prog, rest, 1, "sender")
		if err != nil {
			return err
		}
		sender = v
		rest = rest[2:]
	}
	if kind != "question" && kind != "info" {
		return io.Fail(2, "unknown kind '"+kind+"': question or info")
	}
	// Inside one repository the sessions talk on its issues; only a sender outside the team (--from, such as a
	// Pulse check) writes to this repository's own tech leads.
	if target == r.Full && sender == "" {
		return io.Fail(2, "inside "+r.Full+" the team talks on the issues: team comment <issue> <to>")
	}
	body := io.ReadAll()
	if body == "" {
		return io.Fail(2, "the message comes on stdin")
	}
	from := sender
	if from == "" {
		from = repo.AddressOf(session()) + " of " + r.Full
	}
	if err := leave(target, kind, from, body); err != nil {
		return io.Fail(1, err.Error())
	}
	io.Println("message left for the tech leads of " + target + " (" + kind + ")")
	// Read yet? A tech lead of that repository is alive when its heartbeat is recent, on any account.
	wanted := asciiLower(target)
	for _, f := range fsx.Glob(filepath.Join(state.SessionsDir(), "*", "status")) {
		id := filepath.Base(filepath.Dir(f))
		o, ok := state.ReadStatus(id)
		if !ok || o.String("role") != "tech-lead" || asciiLower(o.String("repo")) != wanted {
			continue
		}
		if state.Alive(id) {
			return nil
		}
	}
	io.Println("NOT READ YET: no tech lead of " + target + " is running, the message waits in its inbox until one starts. If it cannot wait, tell the user.")
	return nil
}

// leave writes a message in a repository's inbox: tmp/ then new/.
func leave(target, kind, from, body string) error {
	box := repo.InboxDir(target)
	for _, d := range []string{"tmp", "new", "cur"} {
		if err := os.MkdirAll(filepath.Join(box, d), 0o755); err != nil {
			return err
		}
	}
	now := clock.Now()
	file := now.Format("20060102T150405") + "-" + strconv.Itoa(os.Getpid()) + "-" + kind + ".md"
	text := "From: " + from + "\nKind: " + kind + "\nDate: " + now.Format("2006-01-02 15:04") + "\n\n" + body + "\n"
	tmp := filepath.Join(box, "tmp", file)
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(box, "new", file))
}

// note is a comment for the record, written to nobody in particular: an issue's `## Technical decisions`,
// findings, what was settled. It goes out with the user's GitHub account, as every comment of the team, so a
// hidden line after its text signs it (`<!-- team · <address> -->`), the last one but for the files --attach puts
// after it: the plugin then knows it is not the user's, wakes nobody for its author, and tells the developer of
// that issue; one that starts with `## Technical decisions` also its reviewer and QA agent, whom the decisions
// concern. Their machines are nudged (daemonnudge.go). The session's `commented` records it (state.CommentedOn):
// a wake for a comment written on that thread before is not delivered, unless the tech lead wrote it, always
// delivered to the other sessions; in a tech lead, only for one of the user's.
//
//	team note <issue-or-pr> [--repo <owner/name>] [--close | --reply-to <id>] [--attach '<file>#<alt text>']... <<'EOF'
//	## Technical decisions
//	...
//	EOF
//	--repo <owner/name>   on ANOTHER repository, from a tech lead only: signed `<!-- team · tech lead of <this
//	                      repository> -->`, so its daemon wakes its tech lead with it. Never a `## Technical
//	                      decisions` there: that repository's technical analysis is its own tech lead's.
//	--close               then closes the issue as completed: a developer's last note, what was tried, once the
//	                      run of its push on the default branch is GREEN or NO CI (team main-ci). Not with --repo.
//	--reply-to <id>       answers inside a review thread of the pull request <issue-or-pr>, signed the same way:
//	                      a reply to that review comment, the id of the thread's top-level comment (GitHub's
//	                      "Create a reply for a review comment"); with --repo, on that repository's pull request.
//	                      The plugin reads no review comment, so it records nothing on the session and nudges
//	                      nobody. Not with --close.
//	--attach '<file>#<alt text>'
//	                      an image or a video in the note, its path relative to the current folder, the alt text
//	                      optional; repeatable. gh uploads it (gh.Comment) and puts it where the note references
//	                      it (`![<alt text>](<file>)`), else after the signature. Not with --reply-to: no
//	                      documented way puts a file in a reply inside a review thread.
//
// Prints the comment's link, then `closed #<issue>`.
func note(io run.IO, args []string) error {
	const prog = "team note"
	target, err := need(io, prog, args, 0, "issue or pull request number")
	if err != nil {
		return err
	}
	elsewhere, closeIt, replyTo := "", false, ""
	var attach []string
	for rest := args[1:]; len(rest) > 0; {
		switch rest[0] {
		case "--attach":
			v, err := need(io, prog, rest, 1, "file to attach, '<file>#<alt text>'")
			if err != nil {
				return err
			}
			attach = append(attach, v)
			rest = rest[2:]
		case "--repo":
			v, err := need(io, prog, rest, 1, "owner/name of the other repository")
			if err != nil {
				return err
			}
			elsewhere = v
			rest = rest[2:]
		case "--close":
			closeIt = true
			rest = rest[1:]
		case "--reply-to":
			v, err := need(io, prog, rest, 1, "id of the review comment")
			if err != nil {
				return err
			}
			if _, ok := fsx.Digits(v); !ok {
				return io.Fail(2, "--reply-to takes the id of a review comment, not '"+v+"'")
			}
			replyTo = v
			rest = rest[2:]
		default:
			return io.Fail(2, "unknown option '"+rest[0]+"'")
		}
	}
	if replyTo != "" && closeIt {
		return io.Fail(2, "--reply-to answers in a review thread: not with --close")
	}
	if replyTo != "" && len(attach) > 0 {
		return io.Fail(2, "--attach is not with --reply-to: no documented way puts a file in a reply inside a review thread; put it in a top-level comment of the pull request, team note "+target+" --attach")
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	body := io.ReadAll()
	if body == "" {
		return io.Fail(2, "the comment comes on stdin")
	}
	me := session()
	if elsewhere != "" {
		if closeIt {
			return io.Fail(2, "--close closes an issue of this repository: not with --repo")
		}
		if err := r.MayWriteElsewhere(me, elsewhere); err != nil {
			return err
		}
		if replyTo != "" {
			return replyInThread(io, elsewhere, target, replyTo, body, r.SignerElsewhere())
		}
		res := postComment(io.Cwd, elsewhere, target, body+"\n\n<!-- team · "+r.SignerElsewhere()+" -->\n", attach)
		io.OutRaw(res.Stdout)
		io.ErrRaw(res.Stderr)
		if res.OK() {
			nudge(elsewhere, target, "tech lead")
		}
		return run.Status(res.Code)
	}
	if replyTo != "" {
		return replyInThread(io, r.Full, target, replyTo, body, repo.AddressOf(me))
	}
	res := postComment(io.Cwd, r.Full, target, body+"\n\n<!-- team · "+repo.AddressOf(me)+" -->\n", attach)
	io.OutRaw(res.Stdout)
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	issue := r.ThreadOf(target, state.Field(me, "issue"))
	state.CommentedOn(me, issue, "")
	// A note for the record wakes the issue's developer; one that holds its technical decisions, its reviewer
	// and QA agent too. Never its author.
	to := []string{"dev #" + issue}
	if holdsDecisions(firstNonEmpty(body)) {
		to = append(to, "review #"+issue, "qa #"+issue)
	}
	to = slices.DeleteFunc(to, func(a string) bool { return a == repo.AddressOf(me) })
	if len(to) > 0 {
		nudge(r.Full, issue, to...)
	}
	if !closeIt {
		return nil
	}
	cl := gh.Rest(io.Cwd, "-X", "PATCH", "repos/"+r.Full+"/issues/"+target, "-f", "state=closed", "-f", "state_reason=completed")
	io.ErrRaw(cl.Stderr)
	if !cl.OK() {
		return io.Fail(1, "the note is posted, but #"+target+" is still open: close it with gh issue close "+target+" --reason completed")
	}
	io.Println("closed #" + target)
	return nil
}

// replyInThread posts a note, signed by signer, as a reply to the review comment id of the pull request pr of the
// repository full (team note --reply-to), and prints its link. Nothing else: no session reads a review thread.
func replyInThread(io run.IO, full, pr, id, body, signer string) error {
	res := gh.RestBody(io.Cwd, body+"\n\n<!-- team · "+signer+" -->\n", "repos/"+full+"/pulls/"+pr+"/comments/"+id+"/replies", "--jq", ".html_url")
	io.OutRaw(res.Stdout)
	io.ErrRaw(res.Stderr)
	return run.Status(res.Code)
}

// done ends this session's work: its state becomes done (no color) and the plugin removes the session soon
// after, with its worktree. The conversation stays: `claude --resume` finds it.
// A developer that pushed its work to the default branch (team push), or merged its pull request (team merge),
// tells the tech lead first, "pushed as <sha>" or "merged as #<pr>" (team comment --fyi): the plugin wakes the
// tech lead with it, as with any comment written to it.
//
//	team done "<how it ended, one line>"
func done(io run.IO, args []string) error {
	detail, err := need(io, "team done", args, 0, "how it ended")
	if err != nil {
		return err
	}
	me := session()
	if me == "" {
		return io.Fail(2, "team done: run it from the session")
	}
	for _, lock := range fsx.Glob(filepath.Join(state.TeamState(), "repos", "*", "checkout")) {
		if fsx.IsFile(lock) && fsx.Line(lock, 1) == me {
			return io.Fail(1, "you still hold the main checkout: team checkout-scheduler checkout-release first")
		}
	}
	st := state.Status(me)
	// A QA agent ends only with its outcome recorded, or its developer would wait on it forever.
	if st.String("role") == "qa" {
		issue := st.String("issue")
		rec := filepath.Join(state.RepoDir(state.Key(st.String("repo"))), "qa", issue)
		first, _, _ := strings.Cut(fsx.Line(rec, 1), "\t")
		if first != "pass" && first != "fail" {
			return io.Fail(1, "record the outcome first: team qa pass "+issue+" or team qa fail "+issue)
		}
	}
	if st.String("role") == "dev" {
		issue := st.String("issue")
		// The last of the two: each command leaves the other's record out of the status.
		how := ""
		if p := st.String("pushed"); p != "" {
			how = "pushed as " + run.Short(p)
		}
		if m := st.String("merged"); m != "" {
			how = "merged as #" + m
		}
		if issue != "" && how != "" {
			if err := comment(sub(io, how+"\n", stdio.Discard), []string{issue, "tech lead", "--fyi"}); err != nil {
				io.Errln("could not tell the tech lead '" + how + "': tell it with team comment " + issue + ` "tech lead" --fyi`)
			}
		}
	}
	state.Set(me, "done", oneLine(detail))
	io.Println("done: this session goes away in a few minutes")
	return nil
}

// sub is a command run by this one with its output captured: the caller's folder, that input, the output into
// out and the error output passed on.
func sub(io run.IO, in string, out stdio.Writer) run.IO {
	return run.IO{Cwd: io.Cwd, In: strings.NewReader(in), Out: out, Err: io.Err}
}
