package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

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

var backgrounded = regexp.MustCompile(`^backgrounded · ([0-9a-f]{8})`)

// jqRank is the rank of a value's type in jq's order: null, false, true, numbers, strings, arrays, objects.
func jqRank(v any) int {
	switch t := v.(type) {
	case nil:
		return 0
	case bool:
		if t {
			return 2
		}
		return 1
	case json.Number, int, int64, float64:
		return 3
	case string:
		return 4
	case []any:
		return 5
	}
	return 6
}

// jqCompare orders two values as jq's sort does them, for numbers and strings; arrays and objects of one kind
// count as equal.
func jqCompare(a, b any) int {
	ra, rb := jqRank(a), jqRank(b)
	if ra != rb {
		return ra - rb
	}
	switch ra {
	case 3:
		x, _ := strconv.ParseFloat(ojson.Text(a), 64)
		y, _ := strconv.ParseFloat(ojson.Text(b), 64)
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	case 4:
		return strings.Compare(a.(string), b.(string))
	}
	return 0
}

// orElse is jq's a // b: a unless it is null or false.
func orElse(a, b any) any {
	if a == nil || a == false {
		return b
	}
	return a
}

// launch starts a background session of the repository (<owner>/<name>) in the folder dir, on the same
// Claude Code account as the caller, and returns its full session id. Its model is the account's default
// (`default`: no model the settings or the caller picked), unless one is given. It starts no subagent: the Agent
// tool is denied (--disallowedTools Agent), since every agent of the team has a role of its own and only the
// tech lead starts subagents, when the user asks. Its gh calls work on its repository, and its commands find the
// tools this start finds: its settings (sessionSettings) set GH_REPO and this process's PATH, over whatever
// environment Claude Code's background process holds. All three are saved with the session, so a resume keeps
// them. When it fails it says why and returns "". started says whether claude --bg started a session: false when
// it failed, none started; true when it did, the session found or not, since one not found may still be running.
func launch(io run.IO, repository, dir, name, prompt, model string) (id string, started bool) {
	if model == "" {
		model = "default"
	}
	// Keep CLAUDE_CONFIG_DIR, drop every other CLAUDE* variable, so the new session and its supervisor do not
	// inherit the caller's identity.
	var said strings.Builder
	res := proc.Cmd{Dir: dir, Env: proc.WithoutClaude("CLAUDE_CONFIG_DIR"), Stdout: &said, Stderr: &said}.
		Claude("--bg", "--model", model, "--disallowedTools", "Agent", "--name", name, "--settings", sessionSettings(repository, os.Getenv("PATH")), prompt)
	out := strings.TrimRight(said.String(), "\n")
	if !res.OK() {
		io.Errln(out)
		return "", false
	}
	short := ""
	for l := range strings.SplitSeq(out, "\n") {
		if m := backgrounded.FindStringSubmatch(l); m != nil {
			short = m[1]
			break
		}
	}
	full := ""
	for range 10 {
		// By the job id it printed; by name only when it printed none, and then the newest one, since an older
		// session of the same name may still be listed.
		list, _ := repo.Agents(proc.Claude(dir, "agents", "--json").Stdout)
		if short != "" {
			for _, a := range list {
				if a.String("id") == short && a.Get("id") != nil {
					full = a.String("sessionId")
					break
				}
			}
		} else {
			var newest *ojson.Object
			for _, a := range list {
				if a.String("name") != name {
					continue
				}
				if newest == nil || jqCompare(startedOf(a), startedOf(newest)) >= 0 {
					newest = a
				}
			}
			if newest != nil {
				full = newest.String("sessionId")
			}
		}
		if full != "" {
			break
		}
		_ = clock.Sleep(io.Context(), clock.Seconds(1)) // as sleep 1: a signal ends the command
	}
	if full == "" {
		io.Errln("could not find the session " + name + " just started")
		io.Errln(out)
	}
	return full, true
}

// sessionSettings are the settings a session of the repository full starts with (claude --settings, as inline
// JSON): GH_REPO naming it and PATH, the start's own path, in their env, which Claude Code writes into the
// session's environment over the one it inherited and passes to every command the session runs; the Bash tool
// adds the plugins' bin folders after that PATH.
func sessionSettings(full, path string) string {
	b, _ := json.Marshal(map[string]any{"env": map[string]string{"GH_REPO": full, "PATH": path}}) // strings always marshal
	return string(b)
}

// startedOf is when an agent of the list started, as launch orders them: startedAt // createdAt // 0.
func startedOf(a *ojson.Object) any {
	return orElse(orElse(a.Get("startedAt"), a.Get("createdAt")), json.Number("0"))
}

// brief is a brief of the plugin with its placeholders filled, and what filled them: each placeholder the brief
// names and its value, in the order the brief first names them, which the launch records in the session's folder
// (keepFill). The rules every brief shares, briefs/common.md, come right after the brief's first paragraph, its
// role: they name no placeholder.
func brief(file string, fill map[string]string) (string, *ojson.Object, error) {
	text, err := team.Brief(file)
	if err != nil {
		return "", nil, err
	}
	common, err := team.Brief("common.md")
	if err != nil {
		return "", nil, err
	}
	role, rest, _ := strings.Cut(text, "\n\n")
	text = role + "\n\n" + strings.TrimRight(common, "\n") + "\n\n" + rest
	var named []string
	for k := range fill {
		if strings.Contains(text, "{{"+k+"}}") {
			named = append(named, k)
		}
	}
	sort.Slice(named, func(i, j int) bool {
		return strings.Index(text, "{{"+named[i]+"}}") < strings.Index(text, "{{"+named[j]+"}}")
	})
	filled := ojson.New()
	for _, k := range named {
		filled.Set(k, fill[k])
	}
	for k, v := range fill {
		text = strings.ReplaceAll(text, "{{"+k+"}}", v)
	}
	return strings.TrimRight(text, "\n"), filled, nil
}

// keepFill records in the session's folder, as `placeholders`, what filled the brief it was launched with
// (brief): team hook compacted names each placeholder with its value after a compaction.
func keepFill(id string, filled *ojson.Object) error {
	return state.Want(id, "placeholders", string(ojson.Marshal(filled)))
}

// titleOf is the issue's title, "" when it cannot be read.
func titleOf(cwd, issue string) string {
	res := gh.Run(cwd, "issue", "view", issue, "--json", "title", "--jq", ".title")
	if !res.OK() {
		return ""
	}
	return res.Out()
}

// inFolder is io run in another folder.
func inFolder(io run.IO, dir string) run.IO {
	io.Cwd = dir
	return io
}

// holdDir makes the folder a lock held until the command ends, a SIGINT or a SIGTERM included; it returns what
// lets it go.
func holdDir(dir string) func() {
	unhook := atSignal(-1, func() { _ = os.Remove(dir) }) // the lock goes with the command
	return func() {
		unhook()
		_ = os.Remove(dir) // gone already is fine
	}
}

// startDev starts the developer of an issue. The cluster's scheduler places it, ahead of the queue: on the
// least-loaded machine, or on the one named; the issue need not be workable, and the start is refused only when
// the issue is closed, has a developer or is taken. The machine named takes it while paused too. When that
// machine is gone, unknown or not eligible (or, none named, no machine is), the start waits, kept by this
// machine's daemon, and is placed as soon as it can be.
//
//	team start-dev <issue> [--on <machine>]
//
// The machine it is placed on starts it with --here: it takes the issue (team claim), makes its branch and
// worktree when missing, and starts a background session there with the developer's brief. After the take, a
// GitHub call of the start that fails with a transient error is tried again (gh.Again). A start that fails
// after its take with no session started gives the take back, as team claim release does, the reason what
// failed (start failed on <machine>: ...), then says what failed, last. It marks its take in the repository's state
// folder just before it (markTake), until its session is recorded or the take given back: the daemon gives back the
// take of a start that never got there (team dispatch --starts). --workable refuses an issue that is not
// workable now (the scheduler's own placements), and reads it again once the take is confirmed: one no longer
// workable then (blocked, a question, the label removed while the take waited) is given back, the reason what
// keeps it, and starts no session.
//
//	team start-dev <issue> --here [--workable]
func startDev(io run.IO, args []string) error {
	const prog = "team start-dev"
	var issue, on string
	here, workable := false, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--here":
			here = true
		case "--workable":
			workable = true
		case "--on":
			i++
			on = arg(args, i)
			if on == "" {
				return io.Fail(2, "usage: team start-dev <issue> [--on <machine>]")
			}
		default:
			if issue != "" || strings.HasPrefix(args[i], "-") {
				return io.Fail(2, "usage: team start-dev <issue> [--on <machine>]")
			}
			issue = args[i]
		}
	}
	if issue == "" {
		return io.Fail(2, prog+": issue number")
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	if !here {
		if _, ok := fsx.Digits(issue); !ok {
			return io.Fail(2, prog+": "+issue+": not an issue number")
		}
		ans, err := askDaemon(io, request{Op: "start", Repo: r.Full, Issue: issue, On: on}, assignWait+2*time.Minute)
		if err != nil {
			return io.Fail(1, noDaemon(err))
		}
		if !ans.OK && !ans.Waits {
			return io.Fail(1, ans.Text)
		}
		io.Println(ans.Text)
		return nil
	}
	if workable {
		if ok, why := workableNow(io, r.Full, issue, false); !ok {
			return io.Fail(1, "issue "+issue+" is not started: "+why)
		}
	}
	base := r.BaseBranch()
	remote := r.Remote()
	for _, other := range r.SessionsOf("dev", issue) {
		if state.Field(other, "state") != "done" {
			return io.Fail(1, "issue "+issue+" already has a developer: "+state.Field(other, "name")+" ("+other+"). If it is dead, resume it: claude --bg --resume "+other)
		}
	}
	starting := r.Path("starting." + issue)
	if os.Mkdir(starting, 0o755) != nil && !fsx.OlderThan(starting, 5) {
		return io.Fail(1, "a developer of issue "+issue+" is being started right now")
	}
	release := holdDir(starting)
	defer release()
	mark, err := markTake(r, issue)
	if err != nil {
		return io.Fail(1, "issue "+issue+" is not started: its take cannot be marked: "+err.Error())
	}
	if mark == nil {
		return io.Fail(1, "a developer of issue "+issue+" is being started right now")
	}

	if claim(io, []string{"take", issue}) != nil {
		mark.remove() // another machine has it, or none
		return run.Exit(1)
	}
	// From the take on, what the start says on its error output is held back: when it fails with no session
	// started, the take is given back first, then what failed is said, its last line the one the scheduler logs.
	var said strings.Builder
	held := io
	held.Err = &said
	started, err := startTaken(held, r, issue, base, remote, workable)
	// A take GitHub does not let it give back, or one whose session may run unrecorded, keeps its mark.
	if err == nil || (!started && giveBack(io, issue, said.String())) {
		mark.remove()
	} else {
		mark.close()
	}
	io.ErrRaw(said.String())
	return err
}

// giveBack ends this machine's take of an issue whose start failed after it, as team claim release does (the
// issue Todo again, and its cards), the reason what failed. It says nothing but GitHub's refusal, and refused,
// the take stands: it returns whether it was given back.
func giveBack(io run.IO, issue, failed string) bool {
	why := "start failed on " + machineHost()
	if failed = strings.TrimSpace(failed); failed != "" {
		why += ": " + failed
	}
	return claim(muted(io), []string{"release", issue, why}) == nil // refused, it has said why on the error output
}

// startTaken starts the developer of an issue this machine has just taken: with workable, the issue read again
// first, still workable but for the In progress its take set; its branch and worktree when missing, then its
// session. Its GitHub calls are tried again on a transient error (gh.Again), the one that makes the branch only
// when the issue has no linked branch yet. Failed, it says why, and whether a session started all the same
// (found or not).
func startTaken(io run.IO, r *repo.Repo, issue, base, remote string, workable bool) (bool, error) {
	if workable {
		if ok, why := workableNow(io, r.Full, issue, true); !ok {
			return false, io.Fail(1, "issue "+issue+" is not started: "+why)
		}
	}
	// linked is the issue's first linked branch, "" with none or when it cannot be read, and GitHub's answer.
	linked := func() (string, proc.Result) {
		res := gh.Again(io.Cwd, nil, "issue", "develop", issue, "--list")
		first, _, _ := strings.Cut(res.Stdout, "\n")
		if f := strings.Fields(first); res.OK() && len(f) > 0 {
			return f[0], res
		}
		return "", res
	}
	branch, res := linked()
	if !res.OK() {
		io.ErrRaw(res.Stderr)
		return false, run.Exit(res.Code)
	}
	if branch == "" {
		// GitHub may make the branch and fail to answer: it is made again only once the issue reads with none.
		res = gh.Again(io.Cwd, func() bool {
			var listed proc.Result
			branch, listed = linked()
			return listed.OK() && branch == ""
		}, "issue", "develop", issue, "--base", base)
		if branch == "" {
			io.ErrRaw(res.Stderr)
			if !res.OK() {
				return false, run.Exit(res.Code)
			}
			branch, res = linked()
			io.ErrRaw(res.Stderr)
		}
	}
	if branch == "" {
		return false, io.Fail(1, "no linked branch for issue "+issue)
	}
	worktree := filepath.Join(r.Worktrees, branch)
	if older := filepath.Join(r.Root, ".claude", "worktrees", branch); fsx.IsDir(older) {
		worktree = older
	}
	loud := proc.Cmd{Dir: io.Cwd, Stdout: io.Out, Stderr: io.Err}
	if res := loud.Run("git", "-C", r.Root, "fetch", "-q", remote, branch); !res.OK() {
		return false, run.Exit(res.Code)
	}
	if !fsx.IsDir(worktree) && !proc.Run(io.Cwd, "git", "-C", r.Root, "worktree", "add", "-q", worktree, branch).OK() {
		if res := loud.Run("git", "-C", r.Root, "worktree", "add", "-q", "-b", branch, worktree, remote+"/"+branch); !res.OK() {
			return false, run.Exit(res.Code)
		}
	}
	text, filled, err := brief("dev.md", map[string]string{"ISSUE": issue, "BRANCH": branch, "REPO": r.Full, "WORKTREE": worktree, "ROOT": r.Root, "BASE": base})
	if err != nil {
		return false, io.Fail(1, err.Error())
	}
	name := r.DevName(issue, titleOf(io.Cwd, issue), "in progress")
	started := strconv.FormatInt(clock.Unix(), 10)
	id, up := launch(io, r.Full, worktree, name, text, "")
	if id == "" {
		return up, run.Exit(1)
	}
	if err := role(muted(inFolder(io, worktree)), []string{id, "dev", issue, branch, started}); err != nil {
		return true, err
	}
	if err := keepFill(id, filled); err != nil {
		return true, io.Fail(1, err.Error())
	}
	io.Println("started " + name + " (" + id + ")")
	io.Println("branch   " + branch)
	io.Println("worktree " + worktree)
	return true, nil
}

// startReview starts the reviewer of an issue whose code review was asked for (team review request), in the
// main checkout, on the head the request names, read against the base it names (<remote>/<base>); a request
// that names none, written by an older version, against the repository's default branch on origin.
//
//	team start-review <issue>
func startReview(io run.IO, args []string) error {
	const prog = "team start-review"
	issue, err := need(io, prog, args, 0, "issue number")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	for _, other := range r.SessionsOf("review", issue) {
		if state.Alive(other) && state.Field(other, "state") != "done" {
			return io.Fail(1, "issue "+issue+" already has a reviewer")
		}
	}
	record := r.Path("review", issue)
	if field(record, 1) != "requested" {
		return io.Fail(1, "no code review of issue "+issue+" is asked for")
	}
	head, branch := field(record, 2), field(record, 5)
	if head == "" || branch == "" {
		return io.Fail(1, "the code review request of issue "+issue+" names no head or branch")
	}
	remote, base := field(record, 6), field(record, 7)
	if remote == "" || base == "" {
		remote, base = r.Remote(), r.BaseBranch()
	}
	text, filled, err := brief("reviewer.md", map[string]string{"ISSUE": issue, "BRANCH": branch, "HEAD": head, "REPO": r.Full, "ROOT": r.Root, "BASE": base, "REMOTE": remote, "ORIGIN": r.Remote()})
	if err != nil {
		return io.Fail(1, err.Error())
	}
	name := r.ReviewName(issue, titleOf(io.Cwd, issue), "in progress")
	started := strconv.FormatInt(clock.Unix(), 10)
	id, _ := launch(io, r.Full, r.Root, name, text, "")
	if id == "" {
		return run.Exit(1)
	}
	if err := role(muted(inFolder(io, r.Root)), []string{id, "review", issue, branch, started}); err != nil {
		return err
	}
	if err := keepFill(id, filled); err != nil {
		return io.Fail(1, err.Error())
	}
	state.StatusSet(id, func(o *ojson.Object) { o.Set("head", head) })
	replaceFirstLine(record, "requested\t", "reviewing\t")
	io.Println("started " + name + " (" + id + ")")
	return nil
}

// startQA starts the QA agent of an issue whose QA was asked for (team qa request), in the main checkout.
//
//	team start-qa <issue>
func startQA(io run.IO, args []string) error {
	const prog = "team start-qa"
	issue, err := need(io, prog, args, 0, "issue number")
	if err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	remote := r.Remote()
	for _, other := range r.SessionsOf("qa", issue) {
		if state.Alive(other) && state.Field(other, "state") != "done" {
			return io.Fail(1, "issue "+issue+" already has a QA agent")
		}
	}
	record := r.Path("qa", issue)
	branch := field(record, 5)
	if branch == "" {
		return io.Fail(1, "the QA request of issue "+issue+" names no branch")
	}
	text, filled, err := brief("qa.md", map[string]string{"ISSUE": issue, "BRANCH": branch, "REPO": r.Full, "ROOT": r.Root, "BASE": r.BaseBranch(), "REMOTE": remote})
	if err != nil {
		return io.Fail(1, err.Error())
	}
	name := r.QAName(issue, titleOf(io.Cwd, issue), "in progress")
	started := strconv.FormatInt(clock.Unix(), 10)
	id, _ := launch(io, r.Full, r.Root, name, text, "")
	if id == "" {
		return run.Exit(1)
	}
	if err := role(muted(inFolder(io, r.Root)), []string{id, "qa", issue, branch, started}); err != nil {
		return err
	}
	if err := keepFill(id, filled); err != nil {
		return io.Fail(1, err.Error())
	}
	replaceFirstLine(record, "requested\t", "testing\t")
	io.Println("started " + name + " (" + id + ")")
	return nil
}

// resumeAgents resumes the developers, reviewers and QA agents of this repository whose session died with the
// machine (a restart, a crash): not done, no heartbeat, no process behind them, and their issue still open and
// ready for development.
//
//	team resume-agents
func resumeAgents(io run.IO, _ []string) error {
	r, err := repo.Resolve(io, "team resume-agents")
	if err != nil {
		return err
	}
	const prompt = "Your session was cut off by a restart of the machine or a crash, and it is now resumed: go on with your work from where you stopped."
	const queued = "You are in the queue for the main checkout: run team checkout-scheduler checkout-request --minutes N now, N your estimate of how long you hold it (GRANTED when it is free, QUEUED otherwise)."
	listing := r.Listing()
	var ids []string
	for _, kind := range []string{"dev", "review", "qa"} {
		ids = append(ids, r.SessionsOf(kind, "")...)
	}
	for _, id := range ids {
		st := state.Status(id)
		if st.String("state") == "done" || state.Alive(id) {
			continue
		}
		// Dead means no process behind it, whatever its last turn left: failed, cut off while working, or
		// between turns waiting on someone (blocked, done) when the machine went down. Left alone: one stopped
		// on purpose (`claude stop`), one removed (`claude rm`), one running.
		how := "gone"
		for _, a := range listing {
			if a.String("sessionId") == id && a.Get("sessionId") != nil {
				how = a.String("state")
				if a.Get("status") != nil {
					how = "running"
				}
				break
			}
		}
		switch how {
		case "stopped", "gone", "running":
			continue
		}
		issue := repo.ToString(st.Get("issue"))
		open := gh.Run(io.Cwd, "issue", "view", issue, "--json", "state,labels", "--jq", `.state == "OPEN" and any(.labels[]; .name == "ready for development")`)
		if !open.OK() || open.Out() != "true" {
			continue
		}
		dir := fsx.Read(state.File(id, "cwd"))
		if dir == "" || !fsx.IsDir(dir) {
			continue
		}
		name := st.String("name")
		told := prompt
		if containsLine(r.Path("checkout.queue"), id) {
			told = prompt + " " + queued
		}
		// No flags: a background session keeps its own saved options, its settings among them (its repository's
		// GH_REPO and its start's PATH, launch), and any flag passed here (even --name) would start a copy of it
		// under a new id instead of continuing it. The module renames it anyway.
		res := proc.Cmd{Dir: dir, Env: proc.WithoutClaude("CLAUDE_CONFIG_DIR")}.Claude("--bg", "--resume", id, told)
		if res.OK() {
			state.Set(id, "working", "resumed after an interruption")
			io.Println("resumed " + name)
		} else {
			io.Errln("could not resume " + name + ": resume it from claude agents")
		}
	}
	return nil
}

// containsLine tells whether the file has that line.
func containsLine(path, line string) bool {
	for _, l := range fsx.Lines(path) {
		if l == line {
			return true
		}
	}
	return false
}

// spikeSlug is the topic as a report's file name: each run of other characters than letters and digits one
// dash, none at its ends, 40 characters at most.
func spikeSlug(topic string) string {
	var b strings.Builder
	dash := false
	for i := 0; i < len(topic); i++ {
		c := topic[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.TrimPrefix(b.String(), "-")
	s = strings.TrimSuffix(s, "-")
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// spike starts a spike for a tech lead: a read-only background session "<repo> · spike · <topic>", for a
// technical analysis or an opinion the user asked for. It writes its report to a file; this command waits for
// the session to end and prints the report. Run it with the Bash tool in the background: its end wakes you
// with the report. The question comes last in the spike's brief, inside <question> tags.
//
//	team spike [--fable] "<topic>" [minutes] <<'EOF'
//	<the question: what to find out, what is already known or decided, what the user wants back>
//	EOF
//
// It runs on the account's default model; --fable runs it on Fable, only when the user chose that for this
// analysis.
//
//	team spike --wait <id> <report> [minutes]    wait again for a spike still at work
//
// Run it from the main checkout. <minutes> (default 60) bounds the wait, not the spike.
// A spike waiting on a permission prompt in its own session (blocked) has not ended: the wait stops there and
// says so, for the user to answer the prompt in that session, and the spike is not marked done, so its session
// stays and writes its report once the permission is granted; then wait again with --wait.
func spike(io run.IO, args []string) error {
	const prog = "team spike"
	if arg(args, 0) == "--wait" {
		id, err := need(io, prog, args, 1, "spike id")
		if err != nil {
			return err
		}
		report, err := need(io, prog, args, 2, "report file")
		if err != nil {
			return err
		}
		minutes := arg(args, 3)
		if minutes == "" {
			minutes = "60"
		}
		return waitSpike(io, id, report, minutes)
	}
	model := "default"
	if arg(args, 0) == "--fable" {
		model = "fable"
		args = args[1:]
	}
	topic, err := need(io, prog, args, 0, "topic")
	if err != nil {
		return err
	}
	minutes := arg(args, 1)
	if minutes == "" {
		minutes = "60"
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	base := r.BaseBranch()
	// The spike reads the default branch from the repository's remote: with none, it is not started.
	remote := r.Remote()
	question := io.ReadAll()
	if question == "" {
		return io.Fail(2, "the question comes on stdin")
	}
	name := r.SpikeName(topic)
	dir := filepath.Join(state.TeamData(), "spikes", r.Key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return io.Fail(1, err.Error())
	}
	slug := spikeSlug(topic)
	if slug == "" {
		slug = "spike"
	}
	report := filepath.Join(dir, clock.Now().Format("20060102T150405")+"-"+slug+".md")
	text, filled, err := brief("spike.md", map[string]string{"REPO": r.Full, "TECH_LEAD": repo.AddressOf(session()), "REPORT": report, "BASE": base, "REMOTE": remote})
	if err != nil {
		return io.Fail(1, err.Error())
	}
	// The question last, inside <question> tags, as the brief says.
	text += "\n\n<question>\n" + question + "\n</question>"
	full, _ := launch(io, r.Full, r.Root, name, text, model)
	if full == "" {
		return run.Exit(1)
	}
	if err := role(muted(inFolder(io, r.Root)), []string{full, "spike", topic}); err != nil {
		return err
	}
	if err := keepFill(full, filled); err != nil {
		return io.Fail(1, err.Error())
	}
	id, _, _ := strings.Cut(full, "-")
	io.Println("spike " + id + " started as " + name + "; report in " + report)
	return waitSpike(inFolder(io, r.Root), id, report, minutes)
}

// listedAgent is the first agent of the whole list (claude agents --json --all, completed sessions included)
// whose job id or session id is id, nil when none is listed; read tells whether the list was read, a list
// that could not be read telling nothing of the session.
func listedAgent(io run.IO, id string) (agent *ojson.Object, read bool) {
	res := proc.Claude(io.Cwd, "agents", "--json", "--all")
	if !res.OK() {
		return nil, false
	}
	list, isList := repo.Agents(res.Stdout)
	if !isList {
		return nil, false
	}
	for _, a := range list {
		if (a.String("id") == id && a.Get("id") != nil) || (a.String("sessionId") == id && a.Get("sessionId") != nil) {
			return a, true
		}
	}
	return nil, true
}

// waitSpike waits until the spike's session ends, then prints its report. A session waiting on a permission
// prompt (blocked) stops the wait without ending the spike. A session Claude Code no longer lists is over, as
// one done: the daemon removes a spike's session once it has run team done.
func waitSpike(io run.IO, id, report, minutes string) error {
	m, err := strconv.ParseInt(minutes, 10, 64)
	if err != nil {
		return io.Fail(2, "team spike: "+minutes+": not a number of minutes")
	}
	end := clock.Unix() + m*60
	// how is the spike's state at the last look that read the list, "gone" once it lists it no more, "" while
	// no look read it.
	how, full := "", ""
	for clock.Unix() < end {
		_ = clock.Sleep(io.Context(), envSeconds("SPIKE_LOOK", 20)) // as sleep 20: a signal ends the command
		a, read := listedAgent(io, id)
		if !read {
			continue
		}
		if a == nil {
			how = "gone"
			break
		}
		how, full = a.String("state"), a.String("sessionId")
		if how == "done" || how == "blocked" || how == "failed" || how == "stopped" {
			break
		}
	}
	again := "  team spike --wait " + id + ` "` + report + `"`
	switch how {
	case "done", "failed", "stopped":
		io.Println("spike " + id + ": " + how)
		// Its work is over: the board drops it and the daemon removes the session.
		if full != "" {
			state.Set(full, "done", "report ready")
		}
	case "gone":
		io.Println("spike " + id + ": over, its session no longer listed")
	case "blocked":
		io.Println("spike " + id + " waits on a permission prompt in its own session: only the user can answer it there. It is not over:")
		io.Println("its session stays, and writes its report once the permission is granted; then wait again with:")
		io.Println(again)
		return nil
	case "":
		io.Println("spike " + id + ": the agent list could not be read in " + minutes + " minutes; wait again with:")
		io.Println(again)
		return nil
	default:
		io.Println("spike " + id + " still at work after " + minutes + " minutes; wait again with:")
		io.Println(again)
		return nil
	}
	if fsx.NonEmpty(report) {
		io.Println("report " + report)
		io.Println("")
		b, _ := os.ReadFile(report)
		io.OutRaw(string(b))
		return nil
	}
	io.Println("it wrote no report; its last output:")
	logs := strings.Split(strings.TrimSuffix(proc.Claude(io.Cwd, "logs", id).Stdout, "\n"), "\n")
	if len(logs) > 40 {
		logs = logs[len(logs)-40:]
	}
	if text := strings.Join(logs, "\n"); text != "" {
		io.Println(text)
	}
	return nil
}
