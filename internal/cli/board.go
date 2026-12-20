package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	stdio "io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// issueMode is pr when the issue carries the label pr, trunk otherwise, as gh answers it.
func issueMode(cwd, issue string) proc.Result {
	return gh.Run(cwd, "issue", "view", issue, "--json", "labels", "--jq", `if any(.labels[]; .name == "pr") then "pr" else "trunk" end`)
}

// labelNeeded is yes when the issue carries the label, no otherwise, as gh answers it.
func labelNeeded(cwd, issue, label string) proc.Result {
	return gh.Run(cwd, "issue", "view", issue, "--json", "labels", "--jq", `if any(.labels[]; .name == "`+label+`") then "yes" else "no" end`)
}

// queueRow is one issue of the queue, its keys in the order the queue prints them.
type queueRow = *ojson.Object

// queue lists the open issues of this repository assigned to you, and the open ones with the label "ready for
// development" assigned to nobody or to other accounts only, which no developer takes, best first, as one JSON
// object per line:
//
//	{"number":12,"title":"...","assignees":["octocat"],"priority":"High","effort":"Low","blockedBy":[34],"question":false,"ready":true,"status":"planned","backlog":false,"decisions":null,"workable":false}
//
// assignees are the logins the issue is assigned to, [] for nobody. ready is true when the issue carries the label
// "ready for development"; without it the issue is in the backlog. status is the category of the issue's own
// status (backlog, planned, started, completed, ...; null when unset). decisions is true when a comment of the
// issue that starts with `## Technical decisions` was written by the team's account (the one the issues are
// assigned to), false when none was: one by any other author counts as none. Its comments are read only for an
// issue the rest makes workable, so decisions is null for any other (not read: it says nothing of its decisions),
// never false.
// workable is true when it is assigned to you, ready, not started (its status is not started or completed: a
// machine takes it by setting In progress), no open issue blocks it, it does not carry the question label and it
// has decisions.
// On a repository with issues disabled it says so and exits 1.
// Order: Priority Urgent, High, Medium, Low, then none (Priority only orders, it does not make an issue
// ready); oldest first.
func queue(io run.IO, _ []string) error {
	r, err := repo.Resolve(io, "team queue")
	if err != nil {
		return err
	}
	rows, err := queueRowsOf(io, r.Full)
	if err != nil {
		return err
	}
	for _, r := range rows {
		io.Println(string(ojson.Marshal(r)))
	}
	return nil
}

// queueRowsOf are the rows of the queue of that repository (<owner>/<name>), in its order.
func queueRowsOf(io run.IO, of string) ([]queueRow, error) {
	res := gh.Run(io.Cwd, "repo", "view", of, "--json", "nameWithOwner,hasIssuesEnabled", "--jq", `if .hasIssuesEnabled then .nameWithOwner else "disabled " + .nameWithOwner end`)
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return nil, run.Exit(res.Code)
	}
	full := res.Out()
	if name, ok := strings.CutPrefix(full, "disabled "); ok {
		return nil, io.Fail(1, name+" has issues disabled: the team cannot work there")
	}
	owner, name, _ := strings.Cut(full, "/")
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	io.ErrRaw(user.Stderr)
	if !user.OK() {
		return nil, run.Exit(user.Code)
	}
	// The issues assigned to the team's account, then the ones with the label that no developer takes: assigned to
	// nobody, or to other accounts only.
	mine := issuesOf(io, owner, name, user.Out())
	labelled := issuesOf(io, owner, name, "")
	decided := func(issue string) bool {
		res := decisions(io.Cwd, full, issue, user.Out())
		io.ErrRaw(res.Stderr)
		return res.Out() != ""
	}
	var rows []queueRow
	for _, node := range mine {
		rows = append(rows, rowOf(node, full, user.Out(), decided))
	}
	for _, node := range labelled {
		if !assignedTo(node, user.Out()) { // listed with the issues assigned to it
			rows = append(rows, rowOf(node, full, user.Out(), decided))
		}
	}
	sortQueue(rows)
	return rows, nil
}

// issuesOf are open issues of that repository as the queue reads them, every page: the ones assigned to me, or with
// me "" the ones with the label "ready for development", whoever they are assigned to. What gh fails to read it
// prints, and lists what it read.
func issuesOf(io run.IO, owner, name, me string) []*ojson.Object {
	// GitHub refuses a query that declares a variable it does not use: $me only where the filter names it.
	vars, filter, args := "", `filterBy: {labels: ["ready for development"]}`, []string(nil)
	if me != "" {
		vars, filter, args = ", $me: String!", "filterBy: {assignee: $me}", []string{"-F", "me=" + me}
	}
	query := `query($owner: String!, $name: String!` + vars + `, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    issues(states: OPEN, first: 50, after: $endCursor, ` + filter + `) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number
        title
        assignees(first: 20) { nodes { login } }
        labels(first: 30) { nodes { name } }
        status { name category { key } }
        blockedBy(first: 20) { nodes { number state repository { nameWithOwner } } }
        issueFieldValues(first: 10) {
          nodes { ... on IssueFieldSingleSelectValue { name field { ... on IssueFieldSingleSelect { name } } } }
        }
      }
    }
  }
}`
	call := append([]string{"api", "graphql", "--paginate", "-f", "query=" + query, "-F", "owner=" + owner, "-F", "name=" + name}, args...)
	nodes := gh.Run(io.Cwd, append(call, "--jq", ".data.repository.issues.nodes[]")...)
	io.ErrRaw(nodes.Stderr)
	var out []*ojson.Object
	dec := json.NewDecoder(bytes.NewReader([]byte(nodes.Stdout)))
	dec.UseNumber()
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			if !errors.Is(err, stdio.EOF) {
				io.ErrRaw("jq: error: " + err.Error() + "\n")
			}
			break
		}
		if node, err := ojson.Parse(raw); err == nil {
			out = append(out, node)
		}
	}
	return out
}

// assignedTo tells whether the issue, as GraphQL gives it, is assigned to login, among its other assignees or not.
func assignedTo(n *ojson.Object, login string) bool {
	for _, a := range children(n.Get("assignees")) {
		if a.String("login") == login {
			return true
		}
	}
	return false
}

// decisions is when the latest comment of that issue of that repository (<owner>/<name>) that starts with
// `## Technical decisions` and was written by login, the team's account (the one the issues are assigned to),
// was posted, as gh answers it: GitHub's time, nothing when it has none. A comment that starts so by any other
// author counts as none.
func decisions(cwd, full, issue, login string) proc.Result {
	return decisionsBy(gh.Run, cwd, full, issue, login)
}

// decisionsBy is decisions read through call: gh.Run, or a call tried again on a transient error.
func decisionsBy(call func(dir string, args ...string) proc.Result, cwd, full, issue, login string) proc.Result {
	who, _ := json.Marshal(login)
	return call(cwd, "issue", "view", issue, "-R", full, "--json", "comments", "--jq",
		`[.comments[] | select(.author.login == `+string(who)+` and (.body | startswith("## Technical decisions"))) | .createdAt] | max // empty`)
}

// workableNow tells whether an issue of that repository (<owner>/<name>) is workable as the queue says it
// (workable, open and assigned to the team's account), read on GitHub now; why says why not. taken is for the
// start of a machine that has just taken the issue, which reads it again since its take waited 30 seconds: the
// In progress status the take set does not count, why names what keeps it (blocked by #12, label question,
// ...), and each call is tried again on a transient error (gh.Again), a technical decisions comment that
// cannot be read included.
func workableNow(io run.IO, full, issue string, taken bool) (ok bool, why string) {
	call := gh.Run
	if taken {
		call = func(dir string, args ...string) proc.Result { return gh.Again(dir, nil, args...) }
	}
	owner, name, _ := strings.Cut(full, "/")
	user := call(io.Cwd, "api", "user", "--jq", ".login")
	if !user.OK() {
		return false, "GitHub cannot be read: " + firstLineOf(user)
	}
	const query = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) {
    issue(number: $n) {
      number
      title
      state
      assignees(first: 20) { nodes { login } }
      labels(first: 30) { nodes { name } }
      status { name category { key } }
      blockedBy(first: 20) { nodes { number state repository { nameWithOwner } } }
      issueFieldValues(first: 10) {
        nodes { ... on IssueFieldSingleSelectValue { name field { ... on IssueFieldSingleSelect { name } } } }
      }
    }
  }
}`
	res := call(io.Cwd, "api", "graphql", "-f", "query="+query, "-F", "owner="+owner, "-F", "name="+name, "-F", "n="+issue,
		"--jq", ".data.repository.issue")
	if !res.OK() {
		return false, "the issue cannot be read: " + firstLineOf(res)
	}
	node, err := ojson.Parse([]byte(res.Stdout))
	if err != nil {
		return false, "the issue cannot be read"
	}
	switch {
	case node.String("state") != "OPEN":
		return false, "it is closed"
	case !assignedTo(node, user.Out()):
		return false, "it is not assigned to " + user.Out()
	}
	if s, _ := path(node, "status", "name").(string); taken && s == "In progress" {
		node.Del("status") // its own take set it
	}
	var unread proc.Result
	decided := func(issue string) bool {
		d := decisionsBy(call, io.Cwd, full, issue, user.Out())
		if !d.OK() {
			unread = d
		}
		return d.Out() != ""
	}
	row := rowOf(node, full, user.Out(), decided)
	switch {
	case taken && !unread.OK():
		return false, "the issue cannot be read: " + firstLineOf(unread)
	case taken && !row.Truthy("workable"):
		return false, "it is not workable (" + whyNotWorkable(row, user.Out()) + ")"
	case !row.Truthy("workable"):
		return false, "it is not workable (not ready for development, started, blocked, with a question or with no technical decisions from " + user.Out() + ")"
	}
	return true, ""
}

// sortQueue puts the rows in the queue's order: Priority Urgent, High, Medium, Low, then none; oldest first.
func sortQueue(rows []queueRow) {
	rank := func(r queueRow) int {
		switch r.String("priority") {
		case "Urgent":
			return 0
		case "High":
			return 1
		case "Medium":
			return 2
		case "Low":
			return 3
		}
		return 4
	}
	slices.SortStableFunc(rows, func(a, b queueRow) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		na, _ := a.Int("number")
		nb, _ := b.Int("number")
		switch {
		case na < nb:
			return -1
		case na > nb:
			return 1
		}
		return 0
	})
}

// children are the objects of v.nodes, for v an object.
func children(v any) []*ojson.Object {
	o, ok := v.(*ojson.Object)
	if !ok {
		return nil
	}
	list, _ := o.Get("nodes").([]any)
	var out []*ojson.Object
	for _, e := range list {
		if c, ok := e.(*ojson.Object); ok {
			out = append(out, c)
		}
	}
	return out
}

// path is the value at that path of objects, nil where one is missing.
func path(v any, keys ...string) any {
	for _, k := range keys {
		o, ok := v.(*ojson.Object)
		if !ok {
			return nil
		}
		v = o.Get(k)
	}
	return v
}

// rowOf is the queue's row of an issue as GraphQL gives it; login is the team's account, which only an issue assigned
// to can be workable. decided tells whether the issue (its number) has technical decisions written by that
// account: it is asked only for an issue the rest makes workable, and decisions is null for any other.
func rowOf(n *ojson.Object, full, login string, decided func(issue string) bool) queueRow {
	field := func(name string) any {
		for _, f := range children(n.Get("issueFieldValues")) {
			if s, ok := path(f, "field", "name").(string); ok && s == name {
				return f.Get("name")
			}
		}
		return nil
	}
	var labels []string
	for _, l := range children(n.Get("labels")) {
		labels = append(labels, l.String("name"))
	}
	blocked := []any{}
	for _, b := range children(n.Get("blockedBy")) {
		if b.String("state") != "OPEN" {
			continue
		}
		if s, ok := path(b, "repository", "nameWithOwner").(string); ok && s == full {
			blocked = append(blocked, b.Get("number"))
		} else {
			blocked = append(blocked, ojson.Text(path(b, "repository", "nameWithOwner"))+"#"+repo.ToString(b.Get("number")))
		}
	}
	assignees := []any{}
	for _, a := range children(n.Get("assignees")) {
		assignees = append(assignees, a.Get("login"))
	}
	row := ojson.New()
	row.Set("number", n.Get("number"))
	row.Set("title", n.Get("title"))
	row.Set("assignees", assignees)
	row.Set("priority", field("Priority"))
	row.Set("effort", field("Effort"))
	row.Set("blockedBy", blocked)
	question := slices.Contains(labels, "question")
	isReady := slices.Contains(labels, "ready for development")
	row.Set("question", question)
	row.Set("ready", isReady)
	st := path(n, "status", "category", "key")
	row.Set("status", st)
	row.Set("statusName", path(n, "status", "name"))
	row.Set("backlog", !isReady)
	s, _ := st.(string)
	// The issue's comments are read only when the rest makes it workable: one request each, none for the others,
	// whose decisions stay null (not read), never false.
	var decision any
	workable := false
	if assignedTo(n, login) && isReady && len(blocked) == 0 && !question && s != "started" && s != "completed" {
		workable = decided(repo.ToString(n.Get("number")))
		decision = workable
	}
	row.Set("decisions", decision)
	row.Set("workable", workable)
	return row
}

// issueStatus sets an issue's own status on GitHub (not a project's), and keeps the Status of every project
// board the issue is on in line with it, when the board has the matching option.
//
//	team issue-status <issue> todo|in_progress|in_review
//
// todo: Todo (Todo on boards); in_progress: In progress (In Progress); in_review: In review (In Review). A
// board that lacks the option is named on the same line, with the status its card stays in:
//
//	issue 42: In review (board "Roadmap" has no "In Review" status: its card stays in "In Progress")
//
// Cards that cannot be read or moved are said on the error output, after that line, as team project says them;
// the issue's own status is set all the same, and it exits 0.
// The developer, the reviewer and the QA agent of the issue on this machine are renamed with the new status.
// in_progress also sets the developer's stage back to in progress: it fixes what a code review or a QA failed.
func issueStatus(io run.IO, args []string) error {
	const prog = "team issue-status"
	issue, err := need(io, prog, args, 0, "issue number")
	if err != nil {
		return err
	}
	want, err := need(io, prog, args, 1, "todo, in_progress or in_review")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	var name, board, status string
	switch want {
	case "todo":
		name, board, status = "Todo", "Todo", "todo"
	case "in_progress":
		name, board, status = "In progress", "In Progress", "in progress"
	case "in_review":
		name, board, status = "In review", "In Review", "in review"
	default:
		return io.Fail(2, "usage: team issue-status <issue> todo|in_progress|in_review")
	}
	owner, rname, _ := strings.Cut(r.Full, "/")
	// The repository's statuses, asked once.
	statuses := r.Path("issue-statuses.json")
	if !fsx.NonEmpty(statuses) {
		res := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!) { repository(owner: $o, name: $n) {
	planningStatuses(first: 30) { nodes { id name } } } }`, "-F", "o="+owner, "-F", "n="+rname,
			"--jq", ".data.repository.planningStatuses.nodes")
		io.ErrRaw(res.Stderr)
		if res.OK() {
			_ = fsx.WriteAtomic(statuses, statuses+"."+strconv.Itoa(os.Getpid()), res.Stdout) // asked again next time when it cannot be kept
		}
	}
	statusID := ""
	if v, err := ojson.ParseValue([]byte(fsx.Read(statuses))); err == nil {
		list, _ := v.([]any)
		for _, e := range list {
			if o, ok := e.(*ojson.Object); ok && o.String("name") == name {
				statusID = o.String("id")
				break
			}
		}
	}
	if statusID == "" {
		_ = os.Remove(statuses) // asked again next time
		return io.Fail(1, "this repository has no issue status '"+name+"'")
	}
	id := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!, $i: Int!) { repository(owner: $o, name: $n) {
	issue(number: $i) { id } } }`, "-F", "o="+owner, "-F", "n="+rname, "-F", "i="+issue, "--jq", ".data.repository.issue.id")
	io.ErrRaw(id.Stderr)
	if !id.OK() {
		return run.Exit(id.Code)
	}
	set := gh.Run(io.Cwd, "api", "graphql", "-f", `query=mutation($i: ID!, $s: ID!) { setIssueStatus(input: {issueId: $i, statusId: $s}) {
	issue { number } } }`, "-F", "i="+id.Out(), "-F", "s="+statusID)
	io.ErrRaw(set.Stderr)
	if !set.OK() {
		return run.Exit(set.Code)
	}
	var moves, unmoved bytes.Buffer
	_ = project(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: &moves, Err: &unmoved}, []string{issue, board}) // what moved is in its output, what did not in its error output
	// The boards that lack the option, one part each, inside the parentheses of the same line.
	var lacks, others []string
	for l := range strings.SplitSeq(moves.String(), "\n") {
		switch {
		case strings.HasPrefix(l, `board "`):
			lacks = append(lacks, l)
		case l != "":
			others = append(others, l)
		}
	}
	line := "issue " + issue + ": " + name
	if len(lacks) > 0 {
		line += " (" + strings.Join(lacks, "; ") + ")"
	}
	io.Println(line)
	for _, l := range others {
		io.Println(l)
	}
	io.ErrRaw(unmoved.String())
	// The developer, reviewer and QA agent of the issue on this machine say the new status in their names; back
	// in progress, the developer's stage is too.
	for _, roleName := range []string{"dev", "review", "qa"} {
		for _, sid := range r.SessionsOf(roleName, issue) {
			st := state.Status(sid)
			if st.String("state") == "done" {
				continue
			}
			title := st.String("title")
			var n string
			switch st.String("role") {
			case "dev":
				n = r.DevName(issue, title, status)
			case "review":
				n = r.ReviewName(issue, title, status)
			default:
				n = r.QAName(issue, title, status)
			}
			state.StatusSet(sid, func(o *ojson.Object) {
				if want == "in_progress" && roleName == "dev" {
					o.Set("stage", "in progress")
				}
				o.Set("name", n)
			})
			_ = state.Want(sid, "name", n) // the module renames it from its status too
		}
	}
	return nil
}

// project is the GitHub project boards of the repository and their Status field.
//
//	team project <issue-number> "<status, e.g. In Progress>"
//	    sets the issue's Status on every board it is on, when the board has that option; for a board that
//	    lacks it, says so with the status its card stays in. When its cards cannot be read, or one cannot be
//	    moved, it says so on the error output with GitHub's words and exits 1: with a GitHub token that lacks the
//	    project scope, with the command that adds it
//	team project check
//	    prints each board linked to the repository whose Status field lacks one of the statuses the plugin
//	    sets (Todo, In Progress, In Review, Done), with what it lacks and, when the user was already asked
//	    about it, their answer: (asked: yes|no); otherwise what to do: ask the user, then team project asked.
//	    Nothing when every board has them or there is no board. When the boards cannot be read it says why and
//	    exits 1: with a GitHub token that lacks the read:project scope, in one line with the command that adds it
//	team project asked <project number> yes|no
//	    records the user's answer about adding a board's missing statuses, so it is asked once
//	team project add-status <project number> "<status>"
//	    adds the option to the board's Status field, keeping every existing option and every card's value
//
// Option names are compared without case.
func project(io run.IO, args []string) error {
	const prog = "team project"
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	switch a := arg(args, 0); a {
	case "check":
		return projectCheck(io, r)
	case "asked":
		return projectAsked(io, r, arg(args, 1), arg(args, 2))
	case "add-status":
		st, err := need(io, prog, args, 2, "status")
		if err != nil {
			return err
		}
		return projectAddStatus(io, r, arg(args, 1), st)
	default:
		if _, ok := fsx.Digits(a); !ok {
			return io.Fail(2, `usage: team project <issue> "<status>" | check | asked <project number> yes|no | add-status <project number> "<status>"`)
		}
		st, err := need(io, prog, args, 1, "status")
		if err != nil {
			return err
		}
		return projectMove(io, r, a, st)
	}
}

func projectMove(io run.IO, r *repo.Repo, issue, status string) error {
	owner, name, _ := strings.Cut(r.Full, "/")
	res := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!, $i: Int!) { repository(owner: $o, name: $n) {
	issue(number: $i) { projectItems(first: 10) { nodes { id
		fieldValueByName(name: "Status") { ... on ProjectV2ItemFieldSingleSelectValue { name } }
		project { id title field(name: "Status") { ... on ProjectV2SingleSelectField { id options { id name } } } } } } } } }`,
		"-F", "o="+owner, "-F", "n="+name, "-F", "i="+issue)
	// A token without the project scope, or GitHub failing: gh fails printing GitHub's words, and the answer it
	// printed holds no cards.
	data, err := ojson.ParseValue([]byte(res.Stdout))
	items, ok := path(data, "data", "repository", "issue", "projectItems", "nodes").([]any)
	if !res.OK() || err != nil || !ok {
		return cardsNotMoved(io, "issue "+issue+`: its cards on the project boards cannot be read, so none moved to "`+status+`"`, res)
	}
	for _, e := range items {
		item, ok := e.(*ojson.Object)
		if !ok {
			continue
		}
		opts, _ := path(item, "project", "field", "options").([]any)
		var opt any
		for _, oe := range opts {
			if o, ok := oe.(*ojson.Object); ok && asciiLower(o.String("name")) == asciiLower(status) {
				opt = o.Get("id")
				break
			}
		}
		title := ojson.Text(path(item, "project", "title"))
		if opt != nil && opt != false {
			// The ids as strings (-f): an option id can be all digits ("98236657"), which -F would send as a
			// number, and GitHub refuses a number for $o.
			mv := gh.Run(io.Cwd, "api", "graphql", "-f", `query=mutation($p: ID!, $i: ID!, $f: ID!, $o: String!) { updateProjectV2ItemFieldValue(input: {
	projectId: $p, itemId: $i, fieldId: $f, value: {singleSelectOptionId: $o}}) { clientMutationId } }`,
				"-f", "p="+ojson.Text(path(item, "project", "id")), "-f", "i="+item.String("id"),
				"-f", "f="+ojson.Text(path(item, "project", "field", "id")), "-f", "o="+ojson.Text(opt))
			if !mv.OK() {
				return cardsNotMoved(io, "issue "+issue+`: its card on "`+title+`" cannot be moved to "`+status+`"`, mv)
			}
			io.Println("issue " + issue + ": " + status + " on " + title)
			continue
		}
		if now := ojson.Text(path(item, "fieldValueByName", "name")); now != "" {
			io.Println(`board "` + title + `" has no "` + status + `" status: its card stays in "` + now + `"`)
		} else {
			io.Println(`board "` + title + `" has no "` + status + `" status: its card has no status`)
		}
	}
	return nil
}

// cardsNotMoved says on the error output, in one line, what was not done and GitHub's words, gh's first line of
// error; when GitHub refused for the token's scopes, the command that adds the project scope first. It exits 1.
func cardsNotMoved(io run.IO, what string, res proc.Result) error {
	words := strings.TrimPrefix(firstLineOf(res), "gh: ")
	if lacksProjectScope(res) {
		io.Errln(what + ": the GitHub token lacks the project scope, add it with gh auth refresh -h github.com -s project (GitHub: " + words + ")")
	} else {
		io.Errln(what + ": " + words)
	}
	return run.Exit(1)
}

// lacksProjectScope tells whether GitHub refused a call on the project boards for the token's scopes: its error is
// of the type INSUFFICIENT_SCOPES, or names the scope it asks for, read:project or project.
func lacksProjectScope(res proc.Result) bool {
	text := res.Stderr + res.Stdout
	return strings.Contains(text, "INSUFFICIENT_SCOPES") || strings.Contains(text, "'read:project'") || strings.Contains(text, "'project'")
}

func projectCheck(io run.IO, r *repo.Repo) error {
	owner, name, _ := strings.Cut(r.Full, "/")
	res := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!) { repository(owner: $o, name: $n) {
	projectsV2(first: 50) { nodes { number title
		field(name: "Status") { ... on ProjectV2SingleSelectField { options { name } } } } } } }`,
		"-F", "o="+owner, "-F", "n="+name)
	if !res.OK() {
		// A token without the read:project scope: gh prints GitHub's error for each field the query asks.
		if strings.Contains(res.Stderr, "read:project") {
			io.Errln("the GitHub token lacks the read:project scope, so the boards cannot be read: add it with gh auth refresh -s read:project")
		} else {
			io.ErrRaw(res.Stderr)
		}
		return run.Exit(1)
	}
	data, err := ojson.ParseValue([]byte(res.Stdout))
	if err != nil {
		return nil
	}
	boards, _ := path(data, "data", "repository", "projectsV2", "nodes").([]any)
	for _, e := range boards {
		b, ok := e.(*ojson.Object)
		if !ok {
			continue
		}
		number := repo.ToString(b.Get("number"))
		var line, what string
		opts, isList := path(b, "field", "options").([]any)
		if path(b, "field", "options") == nil {
			line, what = "board "+number+` "`+b.String("title")+`" has no Status field`, "it"
		} else {
			var have []string
			if isList {
				for _, oe := range opts {
					if o, ok := oe.(*ojson.Object); ok {
						have = append(have, asciiLower(o.String("name")))
					}
				}
			}
			var lack []string
			for _, w := range []string{"Todo", "In Progress", "In Review", "Done"} {
				if !slices.Contains(have, asciiLower(w)) {
					lack = append(lack, w)
				}
			}
			if len(lack) == 0 {
				continue
			}
			what = "them"
			if len(lack) == 1 {
				what = "it"
			}
			line = "board " + number + ` "` + b.String("title") + `" lacks: ` + strings.Join(lack, ", ")
		}
		// A board never asked about says what to do with it.
		if answer := fsx.Read(r.Path("board-asked." + number)); answer != "" {
			io.Println(line + " (asked: " + answer + ")")
		} else {
			io.Println(line + ". Ask the user whether to add " + what + ", then: team project asked " + number + " yes|no")
		}
	}
	return nil
}

func projectAsked(io run.IO, r *repo.Repo, number, answer string) error {
	if _, ok := fsx.Digits(number); !ok || (answer != "yes" && answer != "no") {
		return io.Fail(2, "usage: team project asked <project number> yes|no")
	}
	if err := os.WriteFile(r.Path("board-asked."+number), []byte(answer+"\n"), 0o644); err != nil {
		return io.Fail(1, err.Error())
	}
	io.Println("board " + number + ": the user's answer is recorded (" + answer + ")")
	return nil
}

func projectAddStatus(io run.IO, r *repo.Repo, number, status string) error {
	if _, ok := fsx.Digits(number); !ok {
		return io.Fail(2, `usage: team project add-status <project number> "<status>"`)
	}
	owner, name, _ := strings.Cut(r.Full, "/")
	res := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!, $p: Int!) { repository(owner: $o, name: $n) {
	projectV2(number: $p) { title field(name: "Status") { ... on ProjectV2SingleSelectField { id
		options { id name color description } } } } } }`,
		"-F", "o="+owner, "-F", "n="+name, "-F", "p="+number, "--jq", ".data.repository.projectV2")
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	boardText := res.Out()
	board, err := ojson.Parse([]byte(boardText))
	if boardText == "" || boardText == "null" || err != nil {
		return io.Fail(1, "the repository has no board "+number)
	}
	title := board.String("title")
	fieldID := ojson.Text(path(board, "field", "id"))
	if fieldID == "" {
		return io.Fail(1, "board "+number+` "`+title+`" has no Status field`)
	}
	opts, _ := path(board, "field", "options").([]any)
	var old []*ojson.Object
	for _, oe := range opts {
		o, ok := oe.(*ojson.Object)
		if !ok {
			continue
		}
		if asciiLower(o.String("name")) == asciiLower(status) {
			io.Println("board " + number + ` "` + title + `" already has "` + status + `"`)
			return nil
		}
		kept := ojson.New()
		for _, k := range []string{"id", "name", "color", "description"} {
			kept.Set(k, o.Get(k))
		}
		old = append(old, kept)
	}
	// The whole list goes back: the existing options with their ids (so no card loses its value), and the new
	// one before the first existing one that comes after it in the plugin's order (Todo, In Progress, In
	// Review, Done), otherwise at the end. GitHub shows a board's columns in this order.
	const query = `mutation($f: ID!, $o: [ProjectV2SingleSelectFieldOptionInput!]) {
		updateProjectV2Field(input: {fieldId: $f, singleSelectOptions: $o}) {
			projectV2Field { ... on ProjectV2SingleSelectField { options { id name } } } } }`
	order := []string{"todo", "in progress", "in review", "done"}
	at := len(old)
	if rank := slices.Index(order, asciiLower(status)); rank >= 0 {
		for i, o := range old {
			if k := slices.Index(order, asciiLower(o.String("name"))); k >= 0 && k > rank {
				at = i
				break
			}
		}
	}
	added := ojson.New()
	added.Set("name", status)
	added.Set("color", "GRAY")
	added.Set("description", "")
	var list []any
	for _, o := range old[:at] {
		list = append(list, o)
	}
	list = append(list, added)
	for _, o := range old[at:] {
		list = append(list, o)
	}
	vars := ojson.New()
	vars.Set("f", path(board, "field", "id"))
	vars.Set("o", list)
	sent := ojson.New()
	sent.Set("query", query)
	sent.Set("variables", vars)
	after := gh.RunIn(io.Cwd, bytes.NewReader(ojson.Marshal(sent)), "api", "graphql", "--input", "-", "--jq", ".data.updateProjectV2Field.projectV2Field.options")
	io.ErrRaw(after.Stderr)
	if !after.OK() {
		return run.Exit(after.Code)
	}
	// Every option it had keeps its id, and the new one is there.
	got := map[string]bool{}
	hasNew := false
	if v, err := ojson.ParseValue([]byte(after.Stdout)); err == nil {
		list, _ := v.([]any)
		for _, e := range list {
			if o, ok := e.(*ojson.Object); ok {
				got[o.String("id")] = true
				hasNew = hasNew || o.String("name") == status
			}
		}
	}
	okIDs := true
	for _, o := range old {
		okIDs = okIDs && got[o.String("id")]
	}
	if !okIDs || !hasNew {
		return io.Fail(1, "board "+number+` "`+title+`": the Status field did not come back as expected: `+after.Out())
	}
	io.Println("board " + number + ` "` + title + `": "` + status + `" added to its Status`)
	return nil
}
