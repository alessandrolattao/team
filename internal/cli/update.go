package cli

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// reloadsFrom is the first version whose sessions reload a new version by themselves (hooks/sessions.tsx).
const reloadsFrom = "0.5.8"

// envInt is a whole number from the environment, def when it is unset or not one.
func envInt(name string, def int64) int64 {
	if n, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
		return n
	}
	return def
}

// lastLine is the last line of a command's output, as tail -1 gives it.
func lastLine(out string) string {
	out = strings.TrimSuffix(out, "\n")
	return out[strings.LastIndex(out, "\n")+1:]
}

// stamp is now as the update's log writes it.
func stamp() string { return clock.Now().Format("2006-01-02 15:04:05") }

// updater is one run of team update.
type updater struct {
	io                                 run.IO
	env                                []string // this process's environment, no session's own variables in it
	caller                             string   // the session that started the update
	quiet, transcriptQuiet, gone, wait int64
	// The sessions step 3 waits on to reload by themselves; and, when set, a session to restart whatever its
	// version (team update restart).
	waited []string
	forced string
	// The version each team session here ran when the update started, "<session id> <version>" per line, as step
	// 1 notes it before it updates the plugin; noted says it did. A session on another version then reached the
	// newest one during the update.
	startedOn string
	noted     bool
	since     int64
}

// as is a command on that Claude Code account; an empty one is the default account (~/.claude).
func (u *updater) as(cfg, dir string) proc.Cmd {
	env := u.env
	if cfg != "" {
		env = proc.Set(env, "CLAUDE_CONFIG_DIR", cfg)
	}
	return proc.Cmd{Dir: dir, Env: env}
}

// homeOf is the account's folder.
func homeOf(cfg string) string {
	if cfg != "" {
		return cfg
	}
	return filepath.Join(os.Getenv("HOME"), ".claude")
}

// installed is each account and the newest version of the plugin installed on it, one per line.
func installed(accounts []string) string {
	var b strings.Builder
	for _, cfg := range accounts {
		b.WriteString(cfg + "\t" + filepath.Base(state.NewestPlugin(homeOf(cfg))) + "\n")
	}
	return b.String()
}

// reloads tells whether the version the session recorded reloads a new one by itself.
func reloads(id string) bool {
	return !state.Behind(fsx.Read(state.File(id, "version")), reloadsFrom)
}

// repoOfSession is the state folder of the session's repository.
func repoOfSession(id string) string {
	st, _ := state.ReadStatus(id)
	return state.RepoDir(strings.ReplaceAll(fieldOf(st, "repo"), "/", "_"))
}

// holding tells whether the session holds its repository's main checkout, the lock's first line (team
// checkout-scheduler).
func holding(id string) bool {
	return fsx.Line(filepath.Join(repoOfSession(id), "checkout"), 1) == id
}

// queued tells whether the session waits in its repository's queue for the main checkout (team
// checkout-scheduler).
func queued(id string) bool {
	return containsLine(filepath.Join(repoOfSession(id), "checkout.queue"), id)
}

// running tells whether the account's agent list shows a process behind the session; a list that cannot be
// read counts as one.
func (u *updater) running(cfg, id string) bool {
	list, ok := parseList(u.as(cfg, "").Claude("agents", "--json").Stdout)
	if !ok {
		return true
	}
	for _, a := range list {
		if a.String("sessionId") == id && a.Get("sessionId") != nil && a.Get("status") != nil {
			return true
		}
	}
	return false
}

// parseList reads an agent list, and whether it is one; an empty output is none.
func parseList(text string) ([]*ojson.Object, bool) {
	if strings.TrimSpace(text) == "" {
		return nil, false
	}
	v, err := ojson.ParseValue([]byte(text))
	if err != nil {
		return nil, false
	}
	all, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var list []*ojson.Object
	for _, e := range all {
		o, ok := e.(*ojson.Object)
		if !ok {
			if e != nil {
				return nil, false
			}
			o = ojson.New()
		}
		list = append(list, o)
	}
	return list, true
}

// goneFrom tells whether the session is gone from the account: not in its daemon's roster, no process behind it.
func (u *updater) goneFrom(cfg, id string) bool {
	if b, err := os.ReadFile(filepath.Join(homeOf(cfg), "daemon", "roster.json")); err == nil {
		if v, err := ojson.ParseValue(b); err == nil {
			if o, ok := v.(*ojson.Object); ok {
				var workers []any
				switch w := o.Get("workers").(type) {
				case []any:
					workers = w
				case *ojson.Object:
					for _, k := range w.Keys() {
						workers = append(workers, w.Get(k))
					}
				}
				for _, e := range workers {
					if w, ok := e.(*ojson.Object); ok && w.String("sessionId") == id && w.Get("sessionId") != nil {
						return false
					}
				}
			}
		}
	}
	return !u.running(cfg, id)
}

// was is the version the session ran when the update started.
func (u *updater) was(id string) string {
	for l := range strings.SplitSeq(u.startedOn, "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == id {
			if len(f) > 1 {
				return f[1]
			}
			return ""
		}
	}
	return ""
}

// transcriptOf is the session's conversation file on that account, "" when it has none.
func transcriptOf(cfg, id string) string {
	found := ""
	_ = filepath.WalkDir(filepath.Join(homeOf(cfg), "projects"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // as find 2>/dev/null: an unreadable folder is skipped, the walk goes on
		}
		if d.Name() == id+".jsonl" {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// look is done with the session (true), or leaves it for the next pass (false): one that reloads by itself
// until its version reaches the newest installed, one to restart while it is busy.
func (u *updater) look(id string) bool {
	folder := state.Dir(id)
	st, _ := state.ReadStatus(id)
	// Ended while the update waited (done, or its folder gone): the plugin removes it, nothing to restart.
	if !fsx.NonEmpty(filepath.Join(folder, "role")) || !fsx.IsFile(filepath.Join(folder, "status")) || fieldOf(st, "state") == "done" {
		return true
	}
	role := fsx.Read(filepath.Join(folder, "role"))
	cfg := fsx.Read(filepath.Join(folder, "config"))
	dir := fsx.Read(filepath.Join(folder, "cwd"))
	name := fieldOf(st, "name")
	plugin := state.NewestPlugin(homeOf(cfg))
	if plugin == "" {
		u.io.Println(name + ": left as it is (no plugin or folder)")
		return true
	}
	have := fsx.Read(filepath.Join(folder, "version"))
	if !state.Behind(have, filepath.Base(plugin)) {
		// Reached during the update: waited for, or on another version when the update started.
		how := "already"
		if slices.Contains(u.waited, id) || (u.noted && u.was(id) != have) {
			how = "now"
		}
		u.io.Println(name + ": " + how + " on " + have)
		return true
	}
	// One that reloads by itself: waited for, unless its own reload failed (team update restart).
	if id != u.forced && reloads(id) {
		if !slices.Contains(u.waited, id) {
			u.waited = append(u.waited, id)
		}
		return false
	}
	if !fsx.IsDir(dir) {
		u.io.Println(name + ": left as it is (no plugin or folder)")
		return true
	}
	// Holding the main checkout: it may be testing there, it restarts once it has given it back.
	if holding(id) {
		return false
	}
	// Quiet: between turns for UPDATE_QUIET seconds, so no turn is cut. Its idle file holds the time its last
	// turn ended, empty while one runs (hooks/sessions.tsx); its conversation file is no measure, it changes
	// while the session waits.
	if idle := filepath.Join(folder, "idle"); fsx.IsFile(idle) {
		ended, ok := fsx.Digits(fsx.Read(idle))
		if !ok || clock.Unix()-ended < u.quiet {
			return false
		}
	} else if t := transcriptOf(cfg, id); t != "" {
		// Started by a version with no idle file: its conversation unchanged for UPDATE_TRANSCRIPT_QUIET
		// seconds, long enough not to cut a turn running a long command.
		if age, ok := fsx.Age(t); ok && int64(age/time.Second) < u.transcriptQuiet {
			return false
		}
	}
	short, _, _ := strings.Cut(id, "-")
	u.as(cfg, "").Claude("stop", short)
	for n := int64(0); !u.goneFrom(cfg, id) && n < u.gone; n++ {
		_ = clock.Sleep(u.io.Context(), time.Second) // as sleep 1: a signal ends the command
	}
	var told, waiting string
	follow, whose := "it", "its"
	switch role {
	case "tech-lead":
		told = filepath.Join(plugin, "skills", "tech-lead", "SKILL.md")
		// Only a tech lead starts subagents (the others are started with the Agent tool denied).
		waiting = "Subagents you started with the Agent tool before the restart may have been stopped: if a hand-back you wait for does not come, start that subagent again. If you were waiting for the user's answer, end your turn with that question again, whole, with its options, in its last line."
	case "spike":
		told, follow, whose = roleFiles(plugin, "spike.md"), "them", "their"
		waiting = "Go on with your analysis."
	default:
		told, follow, whose = roleFiles(plugin, role+".md"), "them", "their"
		if role == "review" {
			told = roleFiles(plugin, "reviewer.md")
		}
		waiting = `If you are waiting for something (another agent, the checkout, CI), declare it with team status <waiting|working> "<what you wait for>" [--for <minutes>] and end your turn.`
	}
	// Waiting in the queue for the main checkout, which may have been freed for it around the restart.
	if queued(id) {
		waiting += " You are in the queue for the main checkout: run team checkout-scheduler checkout-request --minutes N now, N your estimate of how long you hold it (GRANTED when it is free, QUEUED otherwise)."
	}
	prompt := "The team plugin was updated to " + filepath.Base(plugin) + " and this session was restarted to load it. Your role's rules may have changed: read " + told + " again now, whole, and follow " + follow + " from here on (" + whose + " {{...}} placeholders stand for what you already know: your issue, branch, worktree, repository). Then go on from where you were. Commands you started in the background before the restart (a `team main-ci --wait`, a spike's wait) keep running and their end still reaches you: do not start them again. " + waiting
	var said bytes.Buffer
	c := u.as(cfg, dir)
	c.Stdout, c.Stderr = &said, &said
	c.Claude("--bg", "--resume", id, prompt)
	first, _, _ := strings.Cut(said.String(), "\n")
	u.io.Println(name + ": " + first)
	return true
}

// passes looks at the sessions pass after pass, every 10 seconds (UPDATE_LOOK), until none is left or
// UPDATE_WAIT seconds have passed since u.since; it reports the ones left then.
func (u *updater) passes(pending []string) {
	for {
		var left []string
		for _, p := range pending {
			if !u.look(p) {
				left = append(left, p)
			}
		}
		pending = left
		if len(pending) == 0 || clock.Unix()-u.since >= u.wait {
			break
		}
		_ = clock.Sleep(u.io.Context(), envSeconds("UPDATE_LOOK", 10)) // as sleep 10: a signal ends the command
	}
	minutes := strconv.FormatInt(u.wait/60, 10)
	for _, p := range pending {
		st, _ := state.ReadStatus(p)
		name := fieldOf(st, "name")
		switch {
		case slices.Contains(u.waited, p):
			u.io.Println(name + ": still behind after " + minutes + " minutes, on " + fsx.Read(state.File(p, "version")))
		case holding(p):
			u.io.Println(name + ": still holds the checkout after " + minutes + " minutes, left on its version")
		default:
			u.io.Println(name + ": still busy after " + minutes + " minutes, left on its version")
		}
	}
}

// update updates the team plugin on this machine and moves the team onto the new version:
//  1. updates the plugin on every Claude Code account the team uses here: the default one, every account of the
//     accounts file (the last good one, as the daemon reads it) whether or not a session ran on it here, and
//     those of the team's sessions here, each once; one of the file whose folder does not exist here, or that has
//     no team plugin installed (team setup installs it), is skipped with its line. When none of them got a new
//     version, it restarts nothing and ends ("nothing to update"); otherwise the newest installed plugin's
//     install.sh --if-needed installs that version's binary, which does the rest;
//  2. restarts the daemon on the new version, when it runs (a stopped one stays stopped);
//  3. waits for every live team session to run the new version. One on a version that reloads it by itself
//     (reloadsFrom or newer) reloads the plugin in place, between turns, and reads its role's rules again
//     (hooks/sessions.tsx): the update waits for its version to reach the new one. One on an older version, or
//     with none recorded, cannot: it is restarted on the new version once it is quiet (between turns for 5
//     seconds, so no turn is cut; one started by a version that does not record its turns, its conversation
//     unchanged for 90 seconds) and not holding its repository's main checkout (team checkout-scheduler: testing
//     there, a restart would lose what it built, a browser's signed-in sessions): the quiet ones at once, the
//     busy ones as soon as they go quiet, the ones holding the checkout as soon as they give it back, the one
//     that started the update last; resumed with no flags (a flag would start a copy) and a message with the new
//     version. One holding the checkout that reloads by itself waits for it too (hooks/sessions.tsx).
//
// In steps 2 and 3 the daemon or a session already on the newest version is left alone ("already on
// <version>"): the version the daemon runs is its binary's, in daemon.version, compared with this binary's;
// a session's is its plugin's, in its folder's version file (hooks/sessions.tsx), compared with the newest
// plugin installed for its account. A session that reached it during the update, waited for or reloaded before
// step 3 looked at it, is "now on <version>".
// A process of its own, so it goes on after the session that started it is restarted too.
//
//	team update [start]                starts it in the background; its log: <state>/team/update.log
//	team update run                    the update itself
//	team update run --plugin-updated [<versions>]
//	                                   steps 2 and 3 only: the binary that updated the plugin hands over to the
//	                                   new one, with the version each session ran when the update started
//	team update restart <session id>   restarts that session on the newest version installed, in the
//	                                   background, as step 3 restarts one (once it is quiet and holds no
//	                                   checkout), its lines in the same log: its hooks module runs it when its
//	                                   reload failed
func update(io run.IO, args []string) error {
	log := filepath.Join(state.TeamState(), "update.log")
	// The log is written in append mode, so the lines of a restart running beside the update are kept.
	action := arg(args, 0)
	if action == "" {
		action = "start"
	}
	switch action {
	case "start":
		_ = os.MkdirAll(state.TeamState(), 0o755) // the log's write tells
		_ = os.WriteFile(log, nil, 0o644)         // as : >log; the start below tells
		if err := detach(self(), io.Cwd, log, "update", "run"); err != nil {
			return io.Fail(1, "the update did not start: "+err.Error())
		}
		io.Println("the team is updating on this machine: the sessions behind the new version reload it as they go quiet (log: " + log + ")")
		return nil
	case "restart":
		if arg(args, 2) != "--now" {
			id := arg(args, 1)
			if id == "" {
				return io.Fail(2, "team update: usage: team update restart <session id>")
			}
			_ = os.MkdirAll(state.TeamState(), 0o755) // the log's write tells
			if err := detach(self(), io.Cwd, log, "update", "restart", id, "--now"); err != nil {
				return io.Fail(1, "the restart did not start: "+err.Error())
			}
			return nil
		}
	}
	// Not one of the sessions: no session's own variables.
	u := &updater{io: io, caller: os.Getenv("CLAUDE_CODE_SESSION_ID"), env: proc.Without(os.Environ()),
		quiet: envInt("UPDATE_QUIET", 5), transcriptQuiet: envInt("UPDATE_TRANSCRIPT_QUIET", 90),
		gone: envInt("UPDATE_GONE", 60), wait: envInt("UPDATE_WAIT", 1800)}
	// A session whose reload failed (hooks/sessions.tsx): restarted as step 3 restarts one too old to reload.
	if action == "restart" {
		u.forced = arg(args, 1)
		st, _ := state.ReadStatus(u.forced)
		io.Println(stamp() + " " + fieldOf(st, "name") + ": its reload failed, it restarts")
		u.since = clock.Unix()
		u.passes([]string{u.forced})
		return nil
	}
	if action != "run" {
		return io.Fail(2, "usage: team update [start|run|restart <session id>]")
	}
	if arg(args, 1) != "--plugin-updated" {
		if u.updatePlugin() {
			return nil
		}
	} else if len(args) >= 3 {
		u.startedOn = args[2]
		u.noted = true
	}
	u.daemonStep()
	u.sessions()
	io.Println(stamp() + " update done")
	return nil
}

// updatePlugin is step 1: the plugin, on every account the team uses here. It tells whether the update is over
// here: nothing to update, or handed over to the new binary.
func (u *updater) updatePlugin() bool {
	io := u.io
	io.Println(stamp() + " update starts")
	var noted []string
	seen := map[string]bool{"": true}
	for _, folder := range fsx.Glob(filepath.Join(state.SessionsDir(), "*")) {
		if !fsx.IsDir(folder) {
			continue
		}
		noted = append(noted, filepath.Base(folder)+" "+fsx.Read(filepath.Join(folder, "version")))
		if b, err := os.ReadFile(filepath.Join(folder, "config")); err == nil {
			for l := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
				seen[l] = true
			}
		}
	}
	u.startedOn = strings.Join(noted, "\n")
	u.noted = true
	list := make([]string, 0, len(seen))
	for a := range seen {
		list = append(list, a)
	}
	slices.Sort(list)
	list = u.withFileAccounts(list)
	before := installed(list)
	for _, cfg := range list {
		u.as(cfg, "").Claude("plugin", "marketplace", "update", "team")
		var said bytes.Buffer
		c := u.as(cfg, "")
		c.Stdout, c.Stderr = &said, &said
		c.Claude("plugin", "update", "team@team")
		io.Println("account " + homeOf(cfg) + ": " + lastLine(said.String()))
	}
	// No account got a new version: every session and the daemon already run what they can.
	if installed(list) == before {
		io.Println("nothing to update")
		io.Println(stamp() + " update done")
		return true
	}
	// The rest is the newest installed version's binary, on any of those accounts, unless this is that version.
	latest := ""
	for _, cfg := range list {
		p := state.NewestPlugin(homeOf(cfg))
		if p == "" {
			continue
		}
		if latest == "" || !state.VersionLess(filepath.Base(p)+"\t"+p, filepath.Base(latest)+"\t"+latest) {
			latest = p
		}
	}
	install := filepath.Join(latest, "install.sh")
	if latest == "" || filepath.Base(latest) == Version || !fsx.IsFile(install) {
		return false
	}
	// The plugin's own install.sh installs its version's binary where team is, the update goes on with it.
	if res := (proc.Cmd{Dir: io.Cwd, Env: u.env, Stdout: io.Out, Stderr: io.Err}).Run("sh", install, "--if-needed"); !res.OK() {
		io.Println("team " + filepath.Base(latest) + " could not be installed: the update goes on with team " + Version)
		return false
	}
	// The new binary is the team that every hook and agent runs: the one on PATH.
	next, err := exec.LookPath("team")
	if err != nil {
		next = self()
	}
	io.Println("continuing with team " + filepath.Base(latest))
	env := proc.Set(u.env, "CLAUDE_CODE_SESSION_ID", u.caller)
	if err := syscall.Exec(next, []string{next, "update", "run", "--plugin-updated", u.startedOn}, env); err != nil {
		io.Println("team " + filepath.Base(latest) + " did not start (" + err.Error() + "): the update goes on with team " + Version)
	}
	return false
}

// withFileAccounts is the list of accounts, sorted, with every account of the accounts file (the last good one, as
// the daemon reads it) whether or not a session ran on it here, each account once whichever way its folder is
// written. One of the file whose folder does not exist here, or that has no team plugin installed, is left out,
// with its line in the log.
func (u *updater) withFileAccounts(list []string) []string {
	for _, cfg := range accountsAsDaemon().Configs() {
		if slices.ContainsFunc(list, func(a string) bool { return accounts.Folder(a) == accounts.Folder(cfg) }) {
			continue
		}
		switch {
		case !fsx.IsDir(accounts.Folder(cfg)):
			u.io.Println("account " + homeOf(cfg) + ": skipped, its folder does not exist")
		case state.NewestPlugin(homeOf(cfg)) == "":
			u.io.Println("account " + homeOf(cfg) + ": skipped, no team plugin installed (team setup installs it)")
		default:
			list = append(list, cfg)
		}
	}
	slices.Sort(list)
	return list
}

// daemonStep is step 2: the daemon restarts on this binary, before the sessions: it does not depend on them,
// and the sessions may take a while. A daemon stopped (by hand or not) stays stopped; one already on this
// version is left as it is. The dispatchers of an older version still running here stop: the daemon does their
// work.
func (u *updater) daemonStep() {
	for _, f := range fsx.Glob(filepath.Join(state.TeamState(), "repos", "*", "dispatcher.pid")) {
		if pid, ok := fsx.Number(f); ok && pidAlive(int(pid)) {
			if p, err := os.FindProcess(int(pid)); err == nil && p.Signal(syscall.SIGTERM) == nil {
				u.io.Println("dispatcher " + filepath.Base(filepath.Dir(f)) + ": stopped, the daemon does its work")
			}
		}
		_ = os.Remove(f) // gone already is fine
	}
	if !serviceActive() && !daemonRunning() {
		u.io.Println("daemon: not running, left as it is")
		return
	}
	have := fsx.Read(clusterFile("daemon.version"))
	if !state.Behind(have, Version) {
		u.io.Println("daemon: already on " + have)
		return
	}
	if r := daemonRestart(); !r.OK() {
		u.io.Println("daemon: not restarted: " + firstLineOf(r))
		return
	}
	u.io.Println("daemon: restarted on team " + Version)
}

// sessions is step 3: the live sessions. In passes, every 10 seconds: each pass notes the sessions that reached
// the new version and restarts the quiet ones among those too old to reload it by themselves, keeping the others
// for the next, until none is left or UPDATE_WAIT seconds have passed since the step started. One too old to
// reload that started the update goes last, waited on alone, with UPDATE_WAIT seconds of its own; one that
// reloads goes with the others.
func (u *updater) sessions() {
	var others []string
	for _, folder := range fsx.Glob(filepath.Join(state.SessionsDir(), "*")) {
		if !fsx.IsDir(folder) {
			continue
		}
		id := filepath.Base(folder)
		if !fsx.NonEmpty(filepath.Join(folder, "role")) || !fsx.IsFile(filepath.Join(folder, "status")) {
			continue
		}
		if st, _ := state.ReadStatus(id); fieldOf(st, "state") == "done" {
			continue
		}
		cfg := fsx.Read(filepath.Join(folder, "config"))
		if id == u.caller && !reloads(id) {
			continue
		}
		if !state.Alive(id) && !u.running(cfg, id) {
			continue
		}
		others = append(others, id)
	}
	u.since = clock.Unix()
	u.passes(others)
	// The one that started the update, too old to reload, once every other session is on the new version, ended
	// or given up.
	if u.caller != "" && fsx.NonEmpty(state.File(u.caller, "role")) && !reloads(u.caller) {
		u.since = clock.Unix()
		u.passes([]string{u.caller})
	}
}
