package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// The daemon's files, in <team state>/cluster/:
//
//	key           the machine's ed25519 key (mode 0600): its public part, the peer ID, is on the members list
//	daemon.sock   where the team commands reach the daemon (mode 0600): one JSON request, one JSON answer; there
//	              from right after its lock is taken until its process ends
//	daemon.pid    the daemon's process; daemon.lock, held while it runs, keeps a second one out
//	daemon.alive  its last cycle (epoch); daemon.version  its binary's version
//	daemon.log    its log, cut to its last 1000 lines at each start
//	paused        when the machine is paused (team cluster pause): it gets no new issue from the scheduler,
//	              team start-dev --on still starts one there; a restart keeps it
//	stopped       when the daemon was stopped by hand (team daemon stop), until it is started again by hand
//	starts.json   the starts asked here (team start-dev) that wait for their machine
//	peers.json    the last known addresses of the other machines
//	cluster.json  the members with their presence and the scheduler's machine, for the board, and each
//	              repository's path, the last one announced, a tech lead's first, kept across restarts
//	accounts.good.json  the last valid accounts file read, which the daemon goes by while the file is not valid
//	memory.json   the memory sync's index: each memory file's hash and modification time, the hash last agreed
//	              with each machine, its removal for 30 days, and each account's last sync with each machine

// clusterDir is <team state>/cluster.
func clusterDir() string { return filepath.Join(state.TeamState(), "cluster") }

// clusterFile is one file of <team state>/cluster.
func clusterFile(name string) string { return filepath.Join(clusterDir(), name) }

// The user service that runs the daemon: a systemd user unit on Linux, a launch agent on macOS (install.sh
// registers it).
const (
	unitName    = "team.service"
	launchLabel = "team.daemon"
)

// daemonRunning tells whether the daemon's process exists and its last cycle is recent: within two cycles and
// a minute (a cycle runs every repository's cycle, which may take a while).
func daemonRunning() bool {
	pid, ok := fsx.Number(clusterFile("daemon.pid"))
	if !ok || !pidAlive(int(pid)) {
		return false
	}
	at, ok := fsx.Number(clusterFile("daemon.alive"))
	return ok && clock.Unix()-at <= int64(2*envSeconds("DAEMON_CYCLE", 60)/time.Second)+60
}

// daemon is the one long-running process of the team on this machine, for every repository: this machine in
// the cluster (its presence, the scheduler when it is its turn, the issues assigned to it) and, for each
// repository with a session here, today's cycle (team dispatch: the comments to its sessions, the inbox, the
// board's summary) and the readings of its comments the nudges ask for (daemonnudge.go). The user service runs it (team daemon, no argument): it starts at login and goes on with
// no Claude Code session open.
//
//	team daemon           the daemon itself, as the service runs it
//	team daemon start     starts the service, and keeps it started at login: what a stop by hand stopped too
//	                      (an empty argument too: /team:daemon with none)
//	team daemon stop      stops the service, until a start by hand (the tech lead then leaves it stopped)
//	team daemon status    running, stopping (its process still there, its socket closed), starting (the
//	                      service starts it again), stopped, or stopped (by hand)
//
// At each cycle it reads the version of the binary at its own path: when an update put a newer one there, it
// exits ("now on team <version>" in its log) and the service starts the new one. A signal (SIGTERM, SIGINT) stops
// it at the next step of its cycle (cycleSteps); its socket answers until its process ends.
func daemon(io run.IO, args []string) error {
	if len(args) == 0 {
		return daemonRun(io)
	}
	switch args[0] {
	case "", "start":
		return daemonStart(io)
	case "stop":
		return daemonStop(io)
	case "status":
		io.Println(daemonStatus())
		return nil
	}
	return io.Fail(2, "usage: team daemon [start|stop|status]")
}

// daemonStatus is how the daemon stands: stopping (pid, version) while its process lives and its socket does not
// answer, running (pid, version, last cycle), starting while none runs and the service starts it again, stopped
// (by hand), or stopped.
func daemonStatus() string {
	if pid := daemonPid(); pid != 0 && !socketAnswers() {
		return "stopping (pid " + strconv.Itoa(pid) + ", team " + fsx.Read(clusterFile("daemon.version")) + ")"
	}
	if serviceActive() || daemonRunning() {
		at, _ := fsx.Number(clusterFile("daemon.alive"))
		last := "none yet"
		if at > 0 {
			last = time.Unix(at, 0).Format("15:04:05")
		}
		return "running (pid " + fsx.Read(clusterFile("daemon.pid")) + ", team " + fsx.Read(clusterFile("daemon.version")) + ", last cycle " + last + ")"
	}
	if serviceStarting() {
		return "starting"
	}
	if fsx.IsFile(clusterFile("stopped")) {
		return "stopped (by hand)"
	}
	return "stopped"
}

// daemonPid is the daemon's process, from daemon.pid, when it lives; 0 when none does.
func daemonPid() int {
	if pid, ok := fsx.Number(clusterFile("daemon.pid")); ok && pid > 0 && pidAlive(int(pid)) {
		return int(pid)
	}
	return 0
}

// socketAnswers tells whether the daemon's socket takes a connection: a daemon that starts opens it first and
// answers once it has started, one that stops closes it last, as its process ends.
func socketAnswers() bool {
	c, err := dialDaemon()
	if err != nil {
		return false
	}
	_ = c.Close() // a connection that asks nothing: the daemon reads none and closes it
	return true
}

// daemonRestarting tells whether the daemon restarts on this machine, its socket not answering: one stops, its
// process still there, or the service starts it again.
func daemonRestarting() bool { return daemonPid() != 0 || serviceStarting() }

// service runs the service manager with those arguments, its output and error output in the result.
func service(name string, args ...string) proc.Result {
	return proc.Run("", name, args...)
}

// launchDomain is the launchd domain of the user's own session, gui/<uid>.
func launchDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// launchPlist is the launch agent's file.
func launchPlist() string {
	return filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents", launchLabel+".plist")
}

// serviceActive tells whether the service manager says the daemon's service runs.
func serviceActive() bool {
	if runtime.GOOS == "darwin" {
		r := service("launchctl", "print", launchDomain()+"/"+launchLabel)
		return r.OK() && strings.Contains(r.Stdout, "state = running")
	}
	return service("systemctl", "--user", "is-active", "--quiet", unitName).OK()
}

// serviceStarting tells whether the service manager starts the daemon's service again, no daemon running: systemd
// says activating (the seconds of RestartSec after the daemon exits, or a start under way); launchd has the launch
// agent loaded but not running, which it starts again (KeepAlive).
func serviceStarting() bool {
	if runtime.GOOS == "darwin" {
		r := service("launchctl", "print", launchDomain()+"/"+launchLabel)
		return r.OK() && !strings.Contains(r.Stdout, "state = running")
	}
	return service("systemctl", "--user", "is-active", unitName).Out() == "activating"
}

// firstLineOf is the first non-empty line of a command's error output, else of its output.
func firstLineOf(r proc.Result) string {
	for _, text := range []string{r.Stderr, r.Stdout} {
		for l := range strings.SplitSeq(text, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				return l
			}
		}
	}
	return "exit " + strconv.Itoa(r.Code)
}

// daemonStart starts the service, and enables it at login.
func daemonStart(io run.IO) error {
	_ = os.Remove(clusterFile("stopped")) // not stopped by hand is fine
	if runtime.GOOS == "darwin" {
		if !fsx.IsFile(launchPlist()) {
			return io.Fail(1, "the daemon's launch agent is not installed ("+launchPlist()+"): run the plugin's install.sh")
		}
		service("launchctl", "enable", launchDomain()+"/"+launchLabel)
		if r := service("launchctl", "bootstrap", launchDomain(), launchPlist()); !r.OK() && !serviceActive() {
			if k := service("launchctl", "kickstart", launchDomain()+"/"+launchLabel); !k.OK() {
				return io.Fail(1, "the daemon did not start: "+firstLineOf(r))
			}
		}
	} else if r := service("systemctl", "--user", "enable", "--now", unitName); !r.OK() {
		return io.Fail(1, "the daemon did not start: "+firstLineOf(r))
	}
	io.Println("the daemon runs on this machine, and starts at login")
	return nil
}

// daemonStop stops the service and keeps it from starting at login, until a start by hand.
func daemonStop(io run.IO) error {
	_ = os.MkdirAll(clusterDir(), 0o700) // the write below tells
	if err := fsx.Write(clusterFile("stopped"), strconv.FormatInt(clock.Unix(), 10)+"\n"); err != nil {
		return io.Fail(1, err.Error())
	}
	if runtime.GOOS == "darwin" {
		service("launchctl", "bootout", launchDomain()+"/"+launchLabel)
		service("launchctl", "disable", launchDomain()+"/"+launchLabel)
	} else if r := service("systemctl", "--user", "disable", "--now", unitName); !r.OK() {
		return io.Fail(1, "the daemon did not stop: "+firstLineOf(r))
	}
	io.Println("the daemon is stopped on this machine, until you start it again")
	return nil
}

// daemonRestart restarts the service, when it runs: team update, on a new version.
func daemonRestart() proc.Result {
	if runtime.GOOS == "darwin" {
		return service("launchctl", "kickstart", "-k", launchDomain()+"/"+launchLabel)
	}
	return service("systemctl", "--user", "restart", unitName)
}
