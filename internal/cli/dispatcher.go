package cli

import (
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// self is the path of this binary, as it was when the command started: a binary replaced on disk since (an
// update) keeps running from the old file, and its path names the new one.
func self() string {
	p, err := os.Executable()
	if err != nil {
		return "team"
	}
	return strings.TrimSuffix(p, " (deleted)")
}

// detach starts the binary at path with those arguments in dir, in a session of its own (setsid), its input
// none and its output appended to log, and leaves it running.
func detach(path, dir, log string, args ...string) error {
	out, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }() // the child has its own copy
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// pidAlive tells whether a process with that pid exists, as kill -0.
func pidAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

// dispatcherFiles are the dispatcher's files in the repository's state folder.
type dispatcherFiles struct {
	pid, alive, version, log, stopped string
}

// running tells whether the dispatcher's process exists and its last cycle is from the last 11 minutes (a
// cycle may take a few minutes; team dispatch gives up its own lock after 10).
func (f dispatcherFiles) running() bool {
	pid, ok := fsx.Number(f.pid)
	if !ok || !pidAlive(int(pid)) {
		return false
	}
	at, ok := fsx.Number(f.alive)
	if !ok {
		at = 0
	}
	return clock.Unix()-at <= 660
}

// dispatcher is the team's dispatcher for one repository on this machine: a process of its own that runs team
// dispatch every minute (it starts developers on ready issues, wakes the sessions with the comments written to
// them, keeps the board's summary). A tech lead of the repository on this machine keeps it running: stopped (a
// restart of the machine, a crash), its hooks module starts it again. A stop by hand (this command,
// /team:dispatcher stop) holds until a start by hand (a click on its row in the board's summary,
// /team:dispatcher, this command): the tech lead leaves it stopped.
//
//	team dispatcher [start]   starts it, in the background, unless it already runs; refuses where the user can
//	                          only read the repository (repo.ReadOnly)
//	team dispatcher stop      stops it
//	team dispatcher status    running, stopped, or stopped (by hand)
//	team dispatcher run       the loop itself (start runs it)
//
// At each cycle it reads the version of the binary on disk at its own path: when an update put a newer one
// there, it starts that binary's loop for the same repository and leaves ("now on team <version>" in its log),
// so one started before an update ends up on the new binary. No network call: the update installs the binary.
// Its files, in the repository's state folder: dispatcher.pid, dispatcher.alive (the last cycle, epoch),
// dispatcher.version (the binary's), dispatcher.log (cut to its last 1000 lines at each start),
// dispatcher.stopped (when it was stopped by hand, until it is started again).
// Run it from the repository's main checkout or one of its worktrees; it works on the Claude Code account of
// CLAUDE_CONFIG_DIR, as the sessions it starts.
func dispatcher(io run.IO, args []string) error {
	const prog = "team dispatcher"
	action := arg(args, 0)
	if action == "" {
		action = "start"
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	f := dispatcherFiles{pid: r.Path("dispatcher.pid"), alive: r.Path("dispatcher.alive"), version: r.Path("dispatcher.version"),
		log: r.Path("dispatcher.log"), stopped: r.Path("dispatcher.stopped")}
	runsLine := func(how string) string {
		return "the dispatcher of " + r.Full + " " + how + " on this machine (pid " + fsx.Read(f.pid) + ", team " + fsx.Read(f.version) + ")"
	}
	switch action {
	case "start":
		// Where the user cannot write, no issue can ever be claimed or pushed: it does not start there.
		if ro := r.ReadOnly(); ro != "" {
			return io.Fail(1, ro)
		}
		_ = os.Remove(f.stopped) // not stopped by hand is fine
		if f.running() {
			io.Println(runsLine("already runs"))
			return nil
		}
		// A stale process (stopped cycling) goes first.
		if old, ok := fsx.Number(f.pid); ok {
			if p, err := os.FindProcess(int(old)); err == nil {
				_ = p.Signal(syscall.SIGTERM) // one already gone is fine
			}
		}
		// Where and on which account it runs, so team update can restart it on a new version of the plugin.
		_ = fsx.Write(r.Path("dispatcher.root"), r.Root+"\n")                           // the update then skips it
		_ = fsx.Write(r.Path("dispatcher.config"), os.Getenv("CLAUDE_CONFIG_DIR")+"\n") // the update then skips it
		if lines := fsx.Lines(f.log); fsx.IsFile(f.log) {
			if len(lines) > 1000 {
				lines = lines[len(lines)-1000:]
			}
			writeLines(f.log, lines)
		}
		if err := detach(self(), r.Root, f.log, "dispatcher", "run"); err != nil {
			return io.Fail(1, "the dispatcher of "+r.Full+" did not start: "+err.Error())
		}
		for n := 0; !f.running() && n < 20; n++ {
			_ = clock.Sleep(io.Context(), time.Second) // as sleep 1: a signal ends the command
		}
		if !f.running() {
			return io.Fail(1, "the dispatcher of "+r.Full+" did not start: see "+f.log)
		}
		io.Println(runsLine("runs"))
	case "stop":
		if pid, ok := fsx.Number(f.pid); ok {
			// Gone before this returns, so a start right after never meets it.
			if p, err := os.FindProcess(int(pid)); err == nil {
				_ = p.Signal(syscall.SIGTERM) // one already gone is fine
			}
			for n := 0; pidAlive(int(pid)) && n < 20; n++ {
				_ = clock.Sleep(io.Context(), 500*time.Millisecond) // as sleep 0.5: a signal ends the command
			}
		}
		_ = os.Remove(f.pid)   // none is fine
		_ = os.Remove(f.alive) // none is fine
		if err := fsx.Write(f.stopped, strconv.FormatInt(clock.Unix(), 10)+"\n"); err != nil {
			return io.Fail(1, err.Error())
		}
		io.Println("the dispatcher of " + r.Full + " is stopped on this machine, until you start it again")
	case "status":
		switch {
		case f.running():
			at, _ := fsx.Number(f.alive)
			io.Println("running (pid " + fsx.Read(f.pid) + ", team " + fsx.Read(f.version) + ", last cycle " + time.Unix(at, 0).Format("15:04:05") + ")")
		case fsx.IsFile(f.stopped):
			io.Println("stopped (by hand)")
		default:
			io.Println("stopped")
		}
	case "run":
		return dispatcherRun(io, r, f)
	default:
		return io.Fail(2, "usage: team dispatcher [start|stop|status]")
	}
	return nil
}

// dispatcherRun is the dispatcher's loop.
func dispatcherRun(io run.IO, r *repo.Repo, f dispatcherFiles) error {
	// Not one of the sessions: no session's own variables, only the account.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); proc.IsClaudeVar(name) && name != "CLAUDE_CONFIG_DIR" {
			_ = os.Unsetenv(name) // as unset, which cannot fail on a name the environment has
		}
	}
	me := strconv.Itoa(os.Getpid())
	if err := fsx.Write(f.pid, me+"\n"); err != nil {
		return io.Fail(1, err.Error())
	}
	path := self()
	_ = fsx.Write(f.version, Version+"\n") // the board shows no version then
	// On its way out it removes the pid file only while it is still its own: a dispatcher started meanwhile
	// keeps its own.
	defer func() {
		if fsx.Read(f.pid) == me {
			_ = os.Remove(f.pid) // gone already is fine
		}
	}()
	ctx, stop := signal.NotifyContext(io.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stamp := func() string { return clock.Now().Format("2006-01-02 15:04:05") }
	for {
		// Another dispatcher took this repository over (its pid in the file), or it was stopped by hand
		// meanwhile: this one leaves.
		if fsx.Read(f.pid) != me || fsx.IsFile(f.stopped) || ctx.Err() != nil {
			return nil
		}
		// A newer binary at its own path (an update installed it): its loop goes on for this repository,
		// detached as a start runs it, and this one leaves. Its pid file goes first, so its way out never
		// removes the new one's.
		if disk := proc.Run(r.Root, path, "version").Out(); disk != "" && state.Newer(disk, Version) {
			io.Println(stamp() + " now on team " + disk)
			_ = os.Remove(f.pid) // the new one writes its own
			if err := detach(path, r.Root, f.log, "dispatcher", "run"); err != nil {
				io.Println(stamp() + " the dispatcher of team " + disk + " did not start: " + err.Error())
			}
			return nil
		}
		now := func() { _ = fsx.Write(f.alive, strconv.FormatInt(clock.Unix(), 10)+"\n") } // the next cycle writes it again
		now()
		if res := (proc.Cmd{Dir: io.Cwd, Stdout: io.Out, Stderr: io.Err}).Run(path, "dispatch"); !res.OK() {
			io.Println(stamp() + " team dispatch exited " + strconv.Itoa(res.Code))
		}
		now()
		// A minute between two cycles (DISPATCHER_CYCLE, in seconds, for the tests); a stop does not wait for it
		// to end.
		if clock.Sleep(ctx, envSeconds("DISPATCHER_CYCLE", 60)) != nil {
			return nil
		}
	}
}
