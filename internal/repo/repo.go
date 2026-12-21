// Package repo is the repository a command runs in (its main checkout or a worktree), the names of its
// sessions, and a few counts.
package repo

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// Repo is the repository a command runs in.
type Repo struct {
	IO        run.IO
	Full      string // <owner>/<name>, the one origin names, as GitHub spells it
	Short     string // <name>
	Key       string // <owner>_<name>
	Dir       string // its state folder, <team state>/repos/<key>
	Root      string // the main checkout, from any worktree of it
	Worktrees string // the developers' worktrees: <main checkout>.worktrees

	listing     []*ojson.Object
	listingRead bool
	listingOK   bool
}

// Origin is the git remote of the team's repository, in every clone of it: the repository is the one its URL
// names (Resolve), and every fetch, pull and remote branch the CLI, the briefs and the hooks module read of it
// goes through it.
const Origin = "origin"

// Resolve is the repository of io.Cwd: the <owner>/<name> its git remote origin's URL names (OfURL), never the
// repository gh would pick here, which in a fork's clone is the forked one, nor the one GH_REPO names, which a
// session can carry from another repository (launch); spelled as GitHub spells it (gh repo view <owner>/<name>),
// so a URL in another case, or with a renamed repository's old name, keeps the repository's key and state. For a
// URL on github.com (OnGitHub), GitHub's spelling is asked once on the machine and kept (Spelled): from then on
// it is read with no call to GitHub, so a command resolves its repository while GitHub cannot answer (its GraphQL
// limit spent, no network); any other URL (a GitHub Enterprise host, an SSH host alias) asks GitHub each time.
// With no origin, or one whose URL names no <owner>/<name>, or when GitHub's spelling is not kept and gh cannot
// resolve it (no network, no login, no such repository, the limit spent), it says so and fails before any state
// is read or written: with no repository its key would be empty, and every path of its state folder repos//...
// prog names the command in that line ("team comment"). Resolved, every gh command the process runs from then on
// works on that repository (gh.SetRepo: GH_REPO in that command's own environment), but gh repo view, which does
// not read GH_REPO: its calls name the repository. A --repo or a path that names another repository still wins.
// GH_REPO stays out of this process's environment, so no other process it starts inherits it: a session gets its
// repository through its settings (launch).
func Resolve(io run.IO, prog string) (*Repo, error) {
	url := proc.Run(io.Cwd, "git", "remote", "get-url", Origin)
	io.ErrRaw(url.Stderr)
	if !url.OK() {
		return nil, io.Fail(1, prog+": "+io.Cwd+" has no git remote "+Origin+", the team's repository: stopped before reading or writing any state")
	}
	named := OfURL(url.Out())
	if !IsRepoName(named) {
		return nil, io.Fail(1, prog+": the git remote "+Origin+" of "+io.Cwd+", "+url.Out()+", names no GitHub repository <owner>/<name>: stopped before reading or writing any state")
	}
	onGitHub := OnGitHub(url.Out())
	full := ""
	if onGitHub {
		full = fsx.Read(Spelled(named))
	}
	if !IsRepoName(full) {
		r := gh.Run(io.Cwd, "repo", "view", named, "--json", "nameWithOwner", "--jq", ".nameWithOwner")
		io.ErrRaw(r.Stderr)
		full = ""
		if r.OK() {
			full = r.Out()
		}
		if !IsRepoName(full) {
			return nil, io.Fail(1, prog+": the GitHub repository of "+io.Cwd+" cannot be resolved (gh repo view failed): stopped before reading or writing any state")
		}
		// Kept for the next command: the answer stands without it.
		if f := Spelled(named); onGitHub && os.MkdirAll(filepath.Dir(f), 0o755) == nil {
			_ = fsx.WriteAtomic(f, f+"."+strconv.Itoa(os.Getpid()), full+"\n")
		}
	}
	_, short, _ := strings.Cut(full, "/")
	rp := &Repo{IO: io, Full: full, Short: short, Key: state.Key(full)}
	rp.Dir = state.RepoDir(rp.Key)
	common := proc.Run(io.Cwd, "git", "rev-parse", "--git-common-dir")
	io.ErrRaw(common.Stderr)
	c := common.Out()
	if !filepath.IsAbs(c) {
		c = filepath.Join(io.Cwd, c)
	}
	rp.Root = filepath.Clean(filepath.Join(c, ".."))
	rp.Worktrees = rp.Root + ".worktrees"
	if err := os.MkdirAll(rp.Dir, 0o755); err != nil {
		return nil, io.Fail(1, err.Error())
	}
	gh.SetRepo(full)
	// The hooks module's copy of the remote's name: the answer stands without it.
	if f := rp.Path("remote"); fsx.Read(f) != Origin {
		_ = fsx.WriteAtomic(f, f+"."+strconv.Itoa(os.Getpid()), Origin+"\n")
	}
	return rp, nil
}

// Path is a file of the repository's state folder.
func (r *Repo) Path(name ...string) string { return filepath.Join(append([]string{r.Dir}, name...)...) }

// IsWorktree tells whether the folder is a developer's worktree, beside the main checkout or an older one under
// it (<main checkout>/.claude/worktrees/).
func (r *Repo) IsWorktree(dir string) bool {
	return strings.HasPrefix(dir, r.Worktrees+"/") || strings.HasPrefix(dir, r.Root+"/.claude/worktrees/")
}

// AgentsHere is the agent list (claude agents --json --all) of the sessions started in the main checkout, an
// older worktree under it included, or in a worktree beside it. --cwd takes one folder, and the CLI matches a
// session in <main checkout>/.claude/worktrees/<x> by the main checkout but any other by its own cwd: the main
// checkout's listing has the older worktrees' sessions, and only the second one has those beside it. ok tells
// whether both were read: a listing that failed counts as empty, and lists nobody.
func (r *Repo) AgentsHere() (list []*ojson.Object, ok bool) {
	var all []*ojson.Object
	ok = true
	for _, dir := range []string{r.Root, r.Worktrees} {
		res := proc.Claude(r.IO.Cwd, "agents", "--json", "--all", "--cwd", dir)
		text := "[]"
		if res.OK() {
			text = res.Stdout
		} else {
			ok = false
		}
		list, isList := Agents(text)
		if !isList {
			return nil, false
		}
		all = append(all, list...)
	}
	return all, ok
}

// Agents reads an agent list, and whether it is one.
func Agents(text string) ([]*ojson.Object, bool) {
	v, err := ojson.ParseValue([]byte(text))
	if err != nil {
		return nil, false
	}
	if v == nil {
		return nil, true
	}
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []*ojson.Object
	for _, e := range list {
		if o, ok := e.(*ojson.Object); ok {
			out = append(out, o)
		}
	}
	return out, true
}

// Listing is the agent list (AgentsHere), read once per command, the first time it is needed.
func (r *Repo) Listing() []*ojson.Object {
	if !r.listingRead {
		r.listing, r.listingOK = r.AgentsHere()
		r.listingRead = true
	}
	return r.listing
}

// ListingRead tells whether the agent list (Listing) was read whole: a session it does not list is not known
// to Claude Code any more. Read when it was not yet.
func (r *Repo) ListingRead() bool {
	r.Listing()
	return r.listingOK
}

// SetListing is the agent list to use from now on, read whole.
func (r *Repo) SetListing(l []*ojson.Object) {
	r.listing = l
	r.listingRead = true
	r.listingOK = true
}

// BaseBranch is the default branch: the one origin's HEAD names in git (refs/remotes/origin/HEAD, which a clone
// sets), else the one kept, else GitHub's, asked once and kept. The hooks module reads the one kept (base), so it
// follows git's.
func (r *Repo) BaseBranch() string {
	f := r.Path("base")
	if branch := OriginHead(r.IO.Cwd); branch != "" {
		if fsx.Read(f) != branch {
			_ = fsx.WriteAtomic(f, f+"."+strconv.Itoa(os.Getpid()), branch+"\n") // the answer stands without it
		}
		return branch
	}
	if !fsx.NonEmpty(f) {
		res := gh.Run(r.IO.Cwd, "repo", "view", r.Full, "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
		r.IO.ErrRaw(res.Stderr)
		_ = os.WriteFile(f, []byte(res.Stdout), 0o644) // as the shell's redirect: what gh printed, or nothing
	}
	return fsx.Read(f)
}

var (
	trailingSlashes = regexp.MustCompile(`/*$`)
	dotGit          = regexp.MustCompile(`\.git$`)
	ownerName       = regexp.MustCompile(`^.*[:/]([^:/]*/[^:/]*)$`)
)

// OfURL is the <owner>/<name> a git remote's URL names, in its SSH (git@<host>:<owner>/<name>,
// ssh://git@<host>/<owner>/<name>) or HTTPS (https://<host>/<owner>/<name>) form, with or without .git.
func OfURL(url string) string {
	s := trailingSlashes.ReplaceAllString(url, "")
	s = dotGit.ReplaceAllString(s, "")
	return ownerName.ReplaceAllString(s, "$1")
}

var gitHubURL = regexp.MustCompile(`^(?:git@github\.com:|ssh://git@github\.com/|https://github\.com/)[^:/]+/[^:/]+$`)

// OnGitHub tells whether a git remote's URL names a repository on github.com, in one of the forms OfURL reads:
// git@github.com:<owner>/<name>, ssh://git@github.com/<owner>/<name> or https://github.com/<owner>/<name>, with or
// without .git and trailing slashes. A URL on another host (GitHub Enterprise, an SSH host alias) does not.
func OnGitHub(url string) bool {
	s := trailingSlashes.ReplaceAllString(url, "")
	return gitHubURL.MatchString(dotGit.ReplaceAllString(s, ""))
}

// Spelled is the file that keeps how GitHub spells the repository a URL on github.com names as <owner>/<name>
// (Resolve): one per repository on the machine, whatever the case of the name asked, <team
// state>/repo-names/<owner>_<name> in lower case.
func Spelled(named string) string {
	return filepath.Join(state.TeamState(), "repo-names", state.Key(strings.ToLower(named)))
}

// OriginHead is the branch origin's HEAD names in the git repository of dir (refs/remotes/origin/HEAD, which a
// clone sets and git remote set-head changes), "" when git has none, or one that names a branch git does not have.
func OriginHead(dir string) string {
	ref := proc.Run(dir, "git", "rev-parse", "-q", "--verify", "--symbolic-full-name", "refs/remotes/"+Origin+"/HEAD")
	if !ref.OK() {
		return ""
	}
	branch, ok := strings.CutPrefix(ref.Out(), "refs/remotes/"+Origin+"/")
	if !ok || branch == "" || branch == "HEAD" {
		return ""
	}
	return branch
}

// Remote is the name of the git remote of the repository: origin (Origin).
func (r *Repo) Remote() string { return Origin }

// InBase tells whether the commit is in the branch (the default branch when empty), as the repository's remote
// has it now: <remote>/<branch>, fetched first. It does not when the fetch fails.
func (r *Repo) InBase(commit, branch string) bool {
	if branch == "" {
		branch = r.BaseBranch()
	}
	remote := r.Remote()
	if !proc.Run(r.IO.Cwd, "git", "fetch", "-q", remote, branch).OK() {
		return false
	}
	return proc.Run(r.IO.Cwd, "git", "merge-base", "--is-ancestor", commit, remote+"/"+branch).OK()
}

// Base is a remote's default branch, as a code review may read a head against it: Ahead is the number of the
// head's commits since their merge base.
type Base struct {
	Remote, Branch string
	Ahead          int
}

// Nearest is the base a head was cut from: of the bases, the one with the fewest commits up to the head, origin
// on a tie, else the first listed. ok is false with none.
func Nearest(bases []Base) (Base, bool) {
	best, found := Base{}, false
	for _, b := range bases {
		if !found || b.Ahead < best.Ahead || b.Ahead == best.Ahead && b.Remote == Origin && best.Remote != Origin {
			best, found = b, true
		}
	}
	return best, found
}

// DefaultBranchOf is the branch a remote's HEAD names, in the output of git ls-remote --symref <remote> HEAD
// ("ref: refs/heads/<branch>\tHEAD"); "" when it names none.
func DefaultBranchOf(lsRemote string) string {
	for l := range strings.SplitSeq(lsRemote, "\n") {
		ref, name, ok := strings.Cut(strings.TrimSuffix(l, "\r"), "\t")
		if !ok || name != "HEAD" {
			continue
		}
		if branch, ok := strings.CutPrefix(ref, "ref: refs/heads/"); ok && branch != "" {
			return branch
		}
	}
	return ""
}

// ReviewBase is the base a code review reads the head against: of <remote>/<its default branch> for each git
// remote of the clone, the one whose merge base with the head has the fewest commits up to the head, origin on a
// tie (Nearest), so a branch cut from another remote's default branch is read against it. A remote's default
// branch is the one its HEAD names (git ls-remote --symref), which a remote added after the clone, with no
// <remote>/HEAD, has too; fetched, so <remote>/<branch> is the remote's own now. A remote whose default branch
// cannot be read or fetched, or that shares no commit with the head, does not count; with none left, the base is
// origin's default branch (BaseBranch).
func (r *Repo) ReviewBase(head string) (remote, branch string) {
	git := func(args ...string) proc.Result {
		return proc.Run(r.IO.Cwd, "git", append([]string{"-C", r.Root}, args...)...)
	}
	var bases []Base
	for name := range strings.FieldsSeq(git("remote").Stdout) {
		branch := DefaultBranchOf(git("ls-remote", "--symref", name, "HEAD").Stdout)
		if branch == "" || !git("fetch", "-q", name, branch).OK() {
			continue
		}
		since := git("merge-base", name+"/"+branch, head)
		if !since.OK() {
			continue
		}
		count := git("rev-list", "--count", since.Out()+".."+head)
		ahead, err := strconv.Atoi(count.Out())
		if !count.OK() || err != nil {
			continue
		}
		bases = append(bases, Base{Remote: name, Branch: branch, Ahead: ahead})
	}
	if b, ok := Nearest(bases); ok {
		return b.Remote, b.Branch
	}
	return r.Remote(), r.BaseBranch()
}

// ReadOnly is the line that says the user cannot write on the repository (gh's viewerPermission is not ADMIN,
// MAINTAIN or WRITE), so nothing of the team's flow (labels, claims, pushes) goes through there; "" when they
// can.
func (r *Repo) ReadOnly() string {
	res := gh.Run(r.IO.Cwd, "repo", "view", r.Full, "--json", "viewerPermission", "--jq", ".viewerPermission")
	if !res.OK() || writes(res.Out()) {
		return ""
	}
	return "the user can only read " + r.Full + " here, so the plugin's flow cannot run"
}

// writes tells whether a viewerPermission of gh lets the user write on the repository, and push to it.
func writes(permission string) bool {
	switch permission {
	case "ADMIN", "MAINTAIN", "WRITE":
		return true
	}
	return false
}

// Pushable tells whether the account can push to the repository <owner>/<name>: gh's viewerPermission is ADMIN,
// MAINTAIN or WRITE. known is false when GitHub does not answer.
func Pushable(full string) (pushable, known bool) {
	res := gh.Run("", "repo", "view", full, "--json", "viewerPermission", "--jq", ".viewerPermission")
	if !res.OK() {
		return false, false
	}
	return writes(res.Out()), true
}

// The names of the sessions, without counters, so an address never goes stale. Every name is "<repo> · <role>
// · <detail>", so the agent list keeps a project's sessions together; a developer's, a reviewer's and a QA
// agent's also say the issue's GitHub status (in progress, in review), not their stage on the board.

// TechLeadName is the tech lead's name.
func (r *Repo) TechLeadName() string { return r.Short + " · tech lead" }

// DevName is a developer's name.
func (r *Repo) DevName(issue, title, status string) string {
	return r.agentName("dev", issue, title, status)
}

// QAName is a QA agent's name.
func (r *Repo) QAName(issue, title, status string) string {
	return r.agentName("qa", issue, title, status)
}

// ReviewName is a reviewer's name.
func (r *Repo) ReviewName(issue, title, status string) string {
	return r.agentName("review", issue, title, status)
}

// SpikeName is a spike's name.
func (r *Repo) SpikeName(topic string) string { return r.Short + " · spike · " + topic }

func (r *Repo) agentName(role, issue, title, status string) string {
	s := ""
	if status != "" {
		s = status + " · "
	}
	return r.Short + " · " + role + " #" + issue + " · " + s + ShortTitle(title)
}

// ShortTitle is an issue title cut to about 40 characters at a word, without Markdown marks.
func ShortTitle(title string) string {
	t, _, _ := strings.Cut(title, "\n")
	t = strings.Map(func(c rune) rune {
		if c == '`' || c == '*' || c == '_' {
			return -1
		}
		return c
	}, t)
	if utf8.RuneCountInString(t) <= 40 {
		return t
	}
	s := string([]rune(t)[:40])
	if i := strings.LastIndex(s, " "); i >= 0 {
		s = s[:i]
	}
	return s + "…"
}

// AddressOf is how comments name the session: "tech lead", "dev #<n>", "review #<n>", "qa #<n>", "spike
// <topic>", "team" for one outside the team.
func AddressOf(id string) string {
	o, ok := state.ReadStatus(id)
	if !ok {
		return "team"
	}
	return AddressOfStatus(o)
}

// AddressOfStatus is AddressOf of a status.
func AddressOfStatus(o *ojson.Object) string {
	role, _ := o.Get("role").(string)
	switch role {
	case "tech-lead":
		return "tech lead"
	case "dev", "review", "qa":
		return role + " #" + ToString(o.Get("issue"))
	case "spike":
		return "spike " + o.String("topic")
	}
	return "team"
}

// ToString is a value as jq's tostring makes it: a string as it is, anything else as JSON ("null" for null).
func ToString(v any) string {
	if v == nil {
		return "null"
	}
	return ojson.Text(v)
}

// The main checkout's files (team checkout-scheduler), in the repository's state folder:
//
//	checkout              the lock: holder, since, branch, as-is (an empty line when taken otherwise), its minutes
//	checkout.queue        the waiting ones, one id per line, in the scheduler's order
//	checkout.queue.times  <id> TAB <when it joined> TAB <its minutes>, one line per waiting id
//	checkout.woken        the one the free checkout is kept for, and when it was woken

// KeptS is how long the free checkout is kept for the one the scheduler chose: 5 minutes.
const KeptS = 300

// Clock is the time of day the checkout's lines show, 14:05.
func Clock(epoch int64) string { return time.Unix(epoch, 0).Format("15:04") }

// HolderShown is the main checkout's holder as `team checkout-scheduler checkout-status` shows it,
// "dev #42 as-is (30m) since 14:05": as-is after its name when it got the checkout as it is, then its minutes
// (none in a lock of an older version). "" when the checkout is free.
func (r *Repo) HolderShown() string {
	lock := r.Path("checkout")
	id := fsx.Line(lock, 1)
	if id == "" {
		return ""
	}
	shown := AddressOf(id)
	if fsx.Line(lock, 4) == "as-is" {
		shown += " as-is"
	}
	if m := fsx.Line(lock, 5); m != "" {
		shown += " (" + m + "m)"
	}
	return shown + " since " + clockOf(fsx.Line(lock, 2))
}

// clockOf is Clock of an epoch written as text, the text itself when it is none.
func clockOf(t string) string {
	n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
	if err != nil {
		return t
	}
	return Clock(n)
}

// WaitingShown is one waiting in the queue for the main checkout, with its minutes, "qa #3 (5m)"; without them
// for one an older version queued.
func (r *Repo) WaitingShown(id string) string {
	for _, l := range fsx.Lines(r.Path("checkout.queue.times")) {
		f := strings.Split(l, "\t")
		if f[0] == id {
			if len(f) > 2 && f[2] != "" {
				return AddressOf(id) + " (" + f[2] + "m)"
			}
			break
		}
	}
	return AddressOf(id)
}

// SessionsOf are the ids of this repository's sessions with that role (and issue, unless empty), from their
// status files, alive or not.
func (r *Repo) SessionsOf(role, issue string) []string {
	var ids []string
	for _, f := range fsx.Glob(filepath.Join(state.SessionsDir(), "*", "status")) {
		if !fsx.IsFile(f) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		o, err := ojson.Parse(b)
		if err != nil {
			continue
		}
		if o.String("role") != role || o.Get("role") == nil {
			continue
		}
		if repo, ok := o.Get("repo").(string); !ok || repo != r.Full {
			continue
		}
		if issue != "" && ToString(o.Get("issue")) != issue {
			continue
		}
		ids = append(ids, filepath.Base(filepath.Dir(f)))
	}
	return ids
}

// ClosedIssue is the issue of a pull request that closes those, in GitHub's order, "" with none. Its closing
// keywords may name several, so it is, in this order: the session's own (own, "" for a session with none), when it
// closes it; the one its branch is named after ("<n>-...", as gh issue develop names an issue's branch), the same
// for every session of every machine; the first.
func ClosedIssue(closes []string, branch, own string) string {
	if len(closes) == 0 {
		return ""
	}
	if slices.Contains(closes, own) {
		return own
	}
	if n, _, named := strings.Cut(branch, "-"); named && slices.Contains(closes, n) {
		return n
	}
	return closes[0]
}

// closedBy is the issue of that pull request (ClosedIssue), as GitHub has it: "" when it closes none or cannot be
// read.
func (r *Repo) closedBy(pr, own string) string {
	res := gh.Run(r.IO.Cwd, "pr", "view", pr, "--json", "headRefName,closingIssuesReferences", "--jq", ".headRefName, .closingIssuesReferences[].number")
	if !res.OK() {
		return ""
	}
	branch, numbers, _ := strings.Cut(res.Out(), "\n")
	return ClosedIssue(strings.Fields(numbers), branch, own)
}

// IssueOf is the issue a comment belongs to. A comment on a pull request carries the pull request's number: the
// issue is the one it closes (ClosedIssue), remembered for every session that asks, so no session's own issue
// counts in it: the dispatcher and the tech lead, who ask, have none.
func (r *Repo) IssueOf(number, link string) string {
	if !strings.Contains(link, "/pull/") {
		return number
	}
	known := r.Path("pr-issue", number)
	if !fsx.NonEmpty(known) {
		_ = os.MkdirAll(r.Path("pr-issue"), 0o755) // the answer stands without the memory
		if n, ok := fsx.Digits(r.closedBy(number, "")); ok {
			_ = os.WriteFile(known, []byte(strconv.FormatInt(n, 10)+"\n"), 0o644) // the answer stands without the memory
		}
	}
	if fsx.IsFile(known) {
		return fsx.Read(known)
	}
	return number
}

// ThreadOf is the issue a number belongs to, for a session whose own issue is own: the number itself, or the issue
// a pull request closes (ClosedIssue).
func (r *Repo) ThreadOf(n, own string) string {
	if gh.Run(r.IO.Cwd, "pr", "view", n, "--json", "number").OK() {
		if issue := r.closedBy(n, own); issue != "" {
			return issue
		}
	}
	return n
}

// Running tells whether the agent list (Listing) shows a process behind the session, idle between turns too.
func (r *Repo) Running(id string) bool {
	return RunningIn(r.Listing(), id)
}

// RunningIn tells whether that agent list shows a process behind the session.
func RunningIn(list []*ojson.Object, id string) bool {
	for _, a := range list {
		if a.String("sessionId") == id && a.Get("sessionId") != nil && a.Get("status") != nil {
			return true
		}
	}
	return false
}

// Live tells whether the session is live as the dispatcher counts it: its heartbeat (state.Alive), which an
// idle session can let pass 3 minutes, or a process behind it (Running); and it is not done.
func (r *Repo) Live(id string) bool {
	return (state.Alive(id) || r.Running(id)) && state.Field(id, "state") != "done"
}

// MergeMethod is the method a merge in this repository uses (team merge): the one asked for (--merge, --rebase,
// --squash), which the repository's own instructions name; without one, a merge commit when the repository
// allows it, else the method it allows. ok is false for anything else.
func (r *Repo) MergeMethod(asked string) (string, bool) {
	switch asked {
	case "--merge", "--rebase", "--squash":
		return strings.TrimPrefix(asked, "--"), true
	case "":
		res := gh.Run(r.IO.Cwd, "api", "repos/"+r.Full, "--jq", `[if .allow_merge_commit then "merge" else empty end, if .allow_rebase_merge then "rebase" else empty end, if .allow_squash_merge then "squash" else empty end] | join(" ")`)
		allowed := ""
		if res.OK() {
			allowed = res.Out()
		}
		if strings.Contains(" "+allowed+" ", " merge ") || " "+allowed+" " == "  " {
			return "merge", true
		}
		first, _, _ := strings.Cut(allowed, " ")
		return first, true
	}
	return "", false
}

// What a pull request's checks say, as ChecksNotGreen answers.
const (
	ChecksGreen   = 0 // every check passed or was skipped
	ChecksUnread  = 1 // they could not be read: the text says why
	ChecksNone    = 2 // none reported: none started yet, or none at all
	ChecksPending = 3 // some have not ended and none failed: the text names those still pending
	ChecksFailed  = 4 // one failed or was cancelled: the text names those, whatever the others do
)

// ChecksNotGreen are the pull request's checks that are not green, as "<name>: <state>, ...", and what they say
// (ChecksGreen, ChecksPending, ChecksFailed, ChecksNone, ChecksUnread), read with gh pr checks --json
// name,state,bucket.
func (r *Repo) ChecksNotGreen(pr string) (string, int) {
	res := gh.Run(r.IO.Cwd, "pr", "checks", pr, "--json", "name,state,bucket")
	return checksOf(res.Stdout, res.Stderr)
}

// checksOf is what gh pr checks --json name,state,bucket answered, by gh's bucket of each check: pass and
// skipping are green, pending has not ended; fail and cancel, or a bucket gh does not name, fail them all at
// once, naming only those.
func checksOf(stdout, stderr string) (string, int) {
	// gh exits non-zero for pending or failing checks too: only an answer that is not a list, other than "no
	// checks reported", is a failure to read them.
	v, err := ojson.ParseValue([]byte(stdout))
	list, isList := v.([]any)
	if err != nil || !isList {
		if strings.Contains(strings.ToLower(stderr), "no checks reported") {
			return "", ChecksNone
		}
		first, _, _ := strings.Cut(stderr, "\n")
		return first, ChecksUnread
	}
	if len(list) == 0 {
		return "", ChecksNone
	}
	var failed, pending []string
	for _, e := range list {
		c, ok := e.(*ojson.Object)
		if !ok {
			continue
		}
		named := c.String("name") + ": " + c.String("state")
		switch c.String("bucket") {
		case "pass", "skipping":
		case "pending":
			pending = append(pending, named)
		default:
			failed = append(failed, named)
		}
	}
	switch {
	case len(failed) > 0:
		return strings.Join(failed, ", "), ChecksFailed
	case len(pending) > 0:
		return strings.Join(pending, ", "), ChecksPending
	}
	return "", ChecksGreen
}

// MergeCommitOf is the commit a pull request was merged as, "" while it is not merged. The one GitHub has; while
// GitHub has not marked a merge that landed (team merge), the commit of the branch it merges into whose second
// parent is the pull request's head: a squash or a rebase leaves none until GitHub marks it. ok is false when
// GitHub cannot be read.
func (r *Repo) MergeCommitOf(pr, base, head string) (string, bool) {
	res := gh.Run(r.IO.Cwd, "pr", "view", pr, "--json", "mergeCommit", "--jq", ".mergeCommit.oid // empty")
	r.IO.ErrRaw(res.Stderr)
	if !res.OK() {
		return "", false
	}
	sha := res.Out()
	if sha != "" {
		return sha, true
	}
	if head == "" {
		h := gh.Run(r.IO.Cwd, "pr", "view", pr, "--json", "headRefOid", "--jq", ".headRefOid")
		if h.OK() {
			head = h.Out()
		}
	}
	if head == "" {
		return "", true
	}
	if !r.InBase(head, base) {
		return "", true
	}
	remote := r.Remote()
	list := proc.Run(r.IO.Cwd, "git", "rev-list", "--merges", "--parents", head+".."+remote+"/"+base)
	sc := bufio.NewScanner(strings.NewReader(list.Stdout))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 3 && f[2] == head {
			sha = f[0]
		}
	}
	return sha, true
}

// OpenThreads are the pull request's review threads that are not resolved, one per thread: the link of its first
// comment, "" for one with none. Read with GitHub's GraphQL API (reviewThreads { isResolved }), every page. ok is
// false when they cannot be read.
func (r *Repo) OpenThreads(pr string) ([]string, bool) {
	owner, name, _ := strings.Cut(r.Full, "/")
	const query = `query($o: String!, $n: String!, $p: Int!, $endCursor: String) { repository(owner: $o, name: $n) {
	pullRequest(number: $p) { reviewThreads(first: 100, after: $endCursor) { pageInfo { hasNextPage endCursor }
		nodes { isResolved comments(first: 1) { nodes { url } } } } } } }`
	res := gh.Run(r.IO.Cwd, "api", "graphql", "--paginate", "-f", "query="+query, "-F", "o="+owner, "-F", "n="+name, "-F", "p="+pr,
		"--jq", `.data.repository.pullRequest.reviewThreads.nodes[] | select(.isResolved | not) | .comments.nodes[0].url // ""`)
	if !res.OK() {
		return nil, false
	}
	if res.Stdout == "" {
		return nil, true
	}
	return strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n"), true
}

// HasWorkflow tells whether the commit has a workflow file: a .yml or .yaml file in .github/workflows, the only
// files GitHub Actions runs, read with GitHub's contents API at that commit (workflowsOf). ok is false when it
// cannot be read.
func (r *Repo) HasWorkflow(commit string) (has, ok bool) {
	return workflowsOf(gh.Run(r.IO.Cwd, "api", "repos/"+r.Full+"/contents/.github/workflows?ref="+URI(commit), "--jq", `.[] | select(.type == "file") | .name`))
}

// workflowsOf is what the contents API answered for .github/workflows, the names of its files one per line: has
// one of them ends in .yml or .yaml; with no such folder GitHub answers 404 (gh: Not Found (HTTP 404)), and there
// is none. Any other failure is not ok.
func workflowsOf(res proc.Result) (has, ok bool) {
	if !res.OK() {
		return false, strings.Contains(res.Stderr, "(HTTP 404)")
	}
	for name := range strings.Lines(res.Stdout) {
		name = strings.TrimRight(name, "\r\n")
		if strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml") {
			return true, true
		}
	}
	return false, true
}

// RequiresChecks tells whether merging into the branch requires a status check: one named by a
// required_status_checks rule of the rulesets that apply to it (rules/branches/<branch>: every active one, the
// repository's and its organization's alike, and none on a plan with no rulesets: rulesOf), or by its branch
// protection (branches/<branch>: protection.required_status_checks). ok is false when either cannot be read.
func (r *Repo) RequiresChecks(branch string) (requires, ok bool) {
	at := "repos/" + r.Full + "/"
	if requires, ok = rulesOf(gh.Run(r.IO.Cwd, "api", "--paginate", at+"rules/branches/"+branchPath(branch), "--jq", `.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[].context`)); requires || !ok {
		return requires, ok
	}
	res := gh.Run(r.IO.Cwd, "api", at+"branches/"+branchPath(branch), "--jq", `.protection.required_status_checks | .contexts[]?, .checks[]?.context`)
	if !res.OK() {
		return false, false
	}
	return strings.TrimSpace(res.Stdout) != "", true
}

// rulesOf is what the rules API answered for a branch, the checks its rulesets' required_status_checks rules name
// one per line: requires names one. On a private repository whose plan has no rulesets GitHub answers 403 asking
// for an upgrade (gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)),
// and none applies. Any other failure, another 403 among them, is not ok.
func rulesOf(res proc.Result) (requires, ok bool) {
	if !res.OK() {
		return false, strings.Contains(res.Stderr, "Upgrade to GitHub Pro or make this repository public") && strings.Contains(res.Stderr, "(HTTP 403)")
	}
	return strings.TrimSpace(res.Stdout) != "", true
}

// URI is the text percent-encoded as jq's @uri does: every byte but A-Z, a-z, 0-9, -, _, . and ~.
func URI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// BranchRef is the REST path of a branch: its name in the URL's path each part percent-encoded, its / kept, so
// a # or a % in it (fix#12) never names another ref (fix).
func (r *Repo) BranchRef(branch string) string {
	return "repos/" + r.Full + "/git/refs/heads/" + branchPath(branch)
}

// branchPath is a branch's name in a REST path: each part percent-encoded, its / kept.
func branchPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = URI(p)
	}
	return strings.Join(parts, "/")
}

// DeleteBranch deletes an issue's branch on the remote, done with once its work is on into (the default branch,
// or the branch a pull request merged into) at commit (pushed, or merged); its code review and its QA read it
// there. Through GitHub's REST API, not a second git push, so the repository's pre-push hook runs once. When the
// deletion fails, one line says the work is on into at commit, why it failed, and how to delete the branch.
func (r *Repo) DeleteBranch(remote, branch, commit, into string) {
	if proc.Run(r.IO.Cwd, "git", "ls-remote", remote, "refs/heads/"+branch).Out() == "" {
		return
	}
	ref := r.BranchRef(branch)
	res := gh.Rest(r.IO.Cwd, "-X", "DELETE", ref)
	if res.OK() {
		r.IO.Println("deleted " + branch + " on " + remote)
		return
	}
	first, _, _ := strings.Cut(res.Stderr, "\n")
	r.IO.Errln("the work is on " + into + " at " + run.Short(commit) + ", but " + branch + " could not be deleted on " + remote + " (" + first + "): delete it with gh api -X DELETE " + ref)
}

// InboxDir is the inbox of a repository's tech leads, for what belongs on none of its issues.
func InboxDir(full string) string {
	return filepath.Join(state.TeamData(), "inbox", strings.ReplaceAll(full, "/", "_"))
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// IsRepoName tells whether the text names a repository as <owner>/<name> and nothing more (the CLI writes under
// repos/<owner>/<name>/issues).
func IsRepoName(s string) bool { return repoName.MatchString(s) }

// SignerElsewhere is how a tech lead signs what it writes on another repository, `<!-- team · tech lead of <this
// repository> -->`, so that repository's dispatcher wakes its own tech lead with it. On another repository a
// tech lead reads and writes issues and comments, never its code (the tech lead skill).
func (r *Repo) SignerElsewhere() string { return "tech lead of " + r.Full }

// MayWriteElsewhere fails with status 2, saying why, unless the session is a tech lead and the repository is
// another one, named <owner>/<name> and nothing more (IsRepoName).
func (r *Repo) MayWriteElsewhere(id, other string) error {
	if !IsRepoName(other) {
		return r.IO.Fail(2, "--repo takes a repository as <owner>/<name>, not '"+other+"'")
	}
	if state.Field(id, "role") != "tech-lead" {
		return r.IO.Fail(2, `only a tech lead writes on another repository: write to your tech lead on the issue (team comment <n> "tech lead")`)
	}
	if strings.EqualFold(other, r.Full) {
		return r.IO.Fail(2, "--repo names another repository: inside "+r.Full+" write without it")
	}
	return nil
}
