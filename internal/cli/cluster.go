package cli

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/run"
)

// askDaemon sends a request to this machine's daemon on its socket and reads its answer, within the time given,
// waiting for the daemon when it restarts (waitDaemon): team agents, team cluster list, pause and resume, team
// start-dev, team comment's lookup of a developer on another machine.
func askDaemon(io run.IO, req request, within time.Duration) (reply, error) {
	c, err := waitDaemon(io, dialDaemon, daemonRestarting)
	if err != nil {
		return reply{}, err
	}
	return askOn(c, req, within)
}

// tellDaemon sends a request to this machine's daemon on its socket, best effort: it does not wait for a restart,
// and the answer, read within the time given, is not used (a comment's nudge, team cluster remove's request to read
// the members again).
func tellDaemon(req request, within time.Duration) error {
	c, err := dialDaemon()
	if err != nil {
		return err
	}
	_, err = askOn(c, req, within)
	return err
}

// dialDaemon connects to this machine's daemon on its socket.
func dialDaemon() (net.Conn, error) {
	return net.DialTimeout("unix", clusterFile("daemon.sock"), 5*time.Second)
}

// askOn sends a request on a connection to the daemon and reads its answer, within the time given; it closes the
// connection.
func askOn(c net.Conn, req request, within time.Duration) (reply, error) {
	var ans reply
	defer func() { _ = c.Close() }()           // answered, or the error says why not
	_ = c.SetDeadline(clock.Now().Add(within)) // a socket without deadlines still answers
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return ans, err
	}
	err := json.NewDecoder(c).Decode(&ans)
	return ans, err
}

// restartWait is how long a command waits for the daemon that restarts on this machine: RESTART_WAIT, in
// seconds, for the tests.
func restartWait() time.Duration { return envSeconds("RESTART_WAIT", 60) }

// restartLook is how often a command waiting for the daemon's restart tries its socket again.
const restartLook = time.Second

// waitDaemon connects to the daemon with dial. When its socket does not answer and the daemon restarts on this
// machine (restarting: one stops, or the service starts it again), it says so once on the error output and tries
// again every restartLook, for up to restartWait; then, or when the command is told to stop, it gives the last
// error, as dial gave it.
func waitDaemon(io run.IO, dial func() (net.Conn, error), restarting func() bool) (net.Conn, error) {
	c, err := dial()
	if err == nil || !restarting() {
		return c, err
	}
	wait := restartWait()
	io.Errln("the daemon is restarting on this machine: waiting for it (up to " + strconv.Itoa(int(wait/time.Second)) + " seconds)")
	until := clock.Now().Add(wait)
	for clock.Now().Before(until) {
		if clock.Sleep(io.Context(), restartLook) != nil {
			return nil, err
		}
		if c, err = dial(); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// noDaemon is the line that says the daemon does not answer on this machine.
func noDaemon(err error) string {
	return "the daemon does not answer on this machine (" + err.Error() + "): team daemon status says how it stands, team daemon start starts it"
}

// clusterCmd is the cluster of the team's machines: one daemon per machine (team daemon), for every
// repository. From any machine of the cluster:
//
//	team cluster list                  each machine: on, paused or gone (and since when), its CPU and RAM (and
//	                                   its GPU and VRAM, when it has a GPU that can be read; an Intel GPU, which
//	                                   has no video memory of its own, its use alone), its developers'
//	                                   issues; here marks this machine, scheduler the one that runs it; under it,
//	                                   each repository without workspace trust there, with the command that gives
//	                                   it, run there
//	team cluster pause [<machine>]     the machine gets no new issue from the scheduler (team start-dev --on still
//	                                   starts one there); its sessions finish their work (this machine when none
//	                                   is named); a restart keeps it paused
//	team cluster resume [<machine>]    it gets new issues again
//	team cluster remove <machine>      takes it off the members list on GitHub: no machine talks to it any longer
//	                                   (its daemon adds it back when it starts again)
func clusterCmd(io run.IO, args []string) error {
	const prog = "team cluster"
	action, err := need(io, prog, args, 0, "list, pause, resume or remove")
	if err != nil {
		return err
	}
	switch action {
	case "list":
		ans, err := askDaemon(io, request{Op: "list"}, 30*time.Second)
		if err != nil {
			return io.Fail(1, noDaemon(err))
		}
		for _, l := range clusterLines(ans.Machines, clock.Now()) {
			io.Println(l)
		}
	case "pause", "resume":
		ans, err := askDaemon(io, request{Op: action, Machine: arg(args, 1)}, time.Minute)
		if err != nil {
			return io.Fail(1, noDaemon(err))
		}
		if !ans.OK {
			return io.Fail(1, ans.Text)
		}
		io.Println(ans.Text)
	case "remove":
		machine, err := need(io, prog, args, 1, "the machine to take off the list")
		if err != nil {
			return err
		}
		removed, err := cluster.RemoveMember(api, machine)
		if err != nil {
			return io.Fail(1, "the members list cannot be changed: "+err.Error())
		}
		if !removed {
			return io.Fail(1, machine+" is not on the members list")
		}
		// The daemon here reads the list again now; the others within a minute.
		_ = tellDaemon(request{Op: "members"}, 30*time.Second) // a daemon that does not run reads it when it starts
		io.Println(machine + " is off the members list: the machines stop talking to it within a minute")
	default:
		return io.Fail(2, "usage: team cluster list | pause [<machine>] | resume [<machine>] | remove <machine>")
	}
	return nil
}

// machineStatus is a machine's status as team cluster list writes it: on, paused or gone, and since when (its
// time within the last 24 hours, its day before).
func machineStatus(m listed, now time.Time) string {
	if m.Since <= 0 {
		return m.Status
	}
	at := time.Unix(m.Since, 0)
	if now.Sub(at) < 24*time.Hour {
		return m.Status + " since " + at.Format("15:04")
	}
	return m.Status + " since " + at.Format("Jan 2")
}

// percent is a load in %, rounded to a whole number: "41%".
func percent(f float64) string { return strconv.FormatFloat(f, 'f', 0, 64) + "%" }

// clusterLines are the lines of team cluster list, one per machine, its columns aligned (its load: its CPU and
// RAM, then its GPU and VRAM when its presence carries them, its GPU alone for a GPU without video memory of its
// own), and under it one per repository without workspace trust there, with the command that gives it, run there:
//
//	box-1a2b     on                 CPU 41% · RAM 62% · GPU 12% · VRAM 30%  team#283  here · scheduler
//	nuc-9f30     gone since 14:05                                           team#281
//	thinkpad     on since 14:02     CPU 9% · RAM 40% · GPU 3%               team#284
//	  no trust on acme/team: [ -d /src/team ] || git clone git@github.com:acme/team.git /src/team; cd /src/team && claude
func clusterLines(ms []listed, now time.Time) []string {
	rows := make([][]string, 0, len(ms))
	for _, m := range ms {
		status := machineStatus(m, now)
		load := ""
		if p := m.Presence; p != nil && m.Status != cluster.Away {
			load = "CPU " + percent(p.CPU) + " · RAM " + percent(p.RAM)
			if p.GPU != nil {
				load += " · GPU " + percent(*p.GPU)
				if p.VRAM != nil {
					load += " · VRAM " + percent(*p.VRAM)
				}
			}
		}
		var marks []string
		if m.Here {
			marks = append(marks, "here")
		}
		if m.Scheduler {
			marks = append(marks, "scheduler")
		}
		issues := strings.Join(m.Issues, " ")
		if issues == "" {
			issues = "-"
		}
		rows = append(rows, []string{m.Machine, status, load, issues, strings.Join(marks, " · ")})
	}
	width := make([]int, 5)
	for _, r := range rows {
		for i, c := range r {
			width[i] = max(width[i], len([]rune(c)))
		}
	}
	out := make([]string, 0, len(rows))
	for k, r := range rows {
		var b strings.Builder
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", width[i]-len([]rune(c))+2))
			}
		}
		out = append(out, strings.TrimRight(b.String(), " "))
		for _, n := range ms[k].NoTrust {
			out = append(out, "  no trust on "+n.Repo+": "+n.Command)
		}
	}
	return out
}
