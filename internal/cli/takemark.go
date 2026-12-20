package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// The mark of a take: team start-dev --here takes the issue on GitHub before its developer's session starts and is
// recorded, so a start that never finishes (its process killed, the machine restarted) would leave a take nothing
// here knows of. The start marks its take just before it, and removes the mark once the session is recorded or the
// take given back; the daemon gives back the take of a mark left behind.

// markEvery is how many minutes a mark waits before the daemon reads its issue on GitHub, and between two such
// readings.
const markEvery = 10

// takeMark is the mark of this machine's take of an issue: taken.<issue> in the repository's state folder, its first
// line `<when>\t<owner/name>\t<main checkout>\t<CLAUDE_CONFIG_DIR>`, its second what the tech lead was told of it,
// none when nothing was. Its modification time is when the daemon last looked at it. Who has it open holds its lock
// (holdMark).
type takeMark struct {
	path   string
	issue  string
	at     int64  // when its start marked it
	repo   string // <owner>/<name>
	root   string // the main checkout the start ran in
	config string // the account it ran on, as CLAUDE_CONFIG_DIR: "" the default
	told   string
	file   *os.File
}

// holdMark opens a mark and takes its lock, which goes when the file is closed or its process ends, however it ends:
// a start holds it until then, also through the machine's suspension. held is true, with no file, while another
// process has it.
func holdMark(path string, flags int) (f *os.File, held bool, err error) {
	for {
		f, err := os.OpenFile(path, flags, 0o644)
		if err != nil {
			return nil, false, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close() // the lock's error is the one to tell
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, true, nil
			}
			return nil, false, err
		}
		// Removed by who held it between the two: the lock is on a file nobody finds any more.
		mine, err1 := f.Stat()
		there, err2 := os.Stat(path)
		if err1 == nil && err2 == nil && os.SameFile(mine, there) {
			return f, false, nil
		}
		_ = f.Close() // not the mark
	}
}

// markTake marks this machine's take of the issue, about to be made by the caller's start, over a mark an earlier
// start left; nil while another start of it, or the daemon's look at that mark, goes on.
func markTake(r *repo.Repo, issue string) (*takeMark, error) {
	m := &takeMark{path: r.Path("taken." + issue), issue: issue, at: clock.Unix(), repo: r.Full, root: r.Root, config: os.Getenv("CLAUDE_CONFIG_DIR")}
	f, held, err := holdMark(m.path, os.O_RDWR|os.O_CREATE)
	if err != nil || held {
		return nil, err
	}
	m.file = f
	if err := m.write(); err != nil {
		m.close()
		return nil, err
	}
	return m, nil
}

// write writes the mark in its file, in place: another file under its name would not have its lock.
func (m *takeMark) write() error {
	text := strings.Join([]string{strconv.FormatInt(m.at, 10), m.repo, m.root, m.config}, "\t") + "\n"
	if m.told != "" {
		text += m.told + "\n"
	}
	if err := m.file.Truncate(0); err != nil {
		return err
	}
	_, err := m.file.WriteAt([]byte(text), 0)
	return err
}

// close lets the mark go and leaves it there.
func (m *takeMark) close() { _ = m.file.Close() } // what was written is written

// remove removes the mark, then lets it go.
func (m *takeMark) remove() {
	_ = os.Remove(m.path) // gone already is fine
	m.close()
}

// dueMark is the mark at that path, held, when its start never finished as far as this machine knows: not looked at
// for markEvery minutes, its start over, no session of its developer recorded. One whose developer is recorded, or
// that cannot be read (its machine went down as it was written, before the take), is removed. Nothing is read on
// GitHub.
func dueMark(path string) (*takeMark, bool) {
	if !fsx.OlderThan(path, markEvery) {
		return nil, false
	}
	f, held, err := holdMark(path, os.O_RDWR)
	if err != nil || held {
		return nil, false
	}
	m := &takeMark{path: path, issue: strings.TrimPrefix(filepath.Base(path), "taken."), file: f, repo: field(path, 2), root: field(path, 3), config: field(path, 4), told: fsx.Line(path, 2)}
	at, ok := fsx.Digits(field(path, 1))
	m.at = at
	if !ok || m.repo == "" || m.root == "" || m.recorded() {
		m.remove()
		return nil, false
	}
	return m, true
}

// recorded tells whether a session of the start's developer is recorded here, in any state: one of the issue, but
// for a developer that started before this start (it had ended, or this one would have been refused).
func (m *takeMark) recorded() bool {
	for _, id := range (&repo.Repo{Full: m.repo}).SessionsOf("dev", m.issue) {
		if at, ok := fsx.Digits(startedAt(id)); !ok || at >= m.at {
			return true
		}
	}
	return false
}

// unfinishedStarts gives back the takes of this repository whose start never finished, on this account.
func (c *cycle) unfinishedStarts() {
	for _, path := range fsx.Glob(c.r.Path("taken.*")) {
		m, ok := dueMark(path)
		if !ok {
			continue
		}
		if m.config != os.Getenv("CLAUDE_CONFIG_DIR") || !c.giveBackUnfinished(m) {
			m.close()
			continue
		}
		m.remove()
	}
}

// giveBackUnfinished gives back the take of a start that never finished, as team claim release does, and tells the
// tech lead: when the issue is In progress or not started yet (the take sets In progress only once it has won) and
// the take that stands is this machine's. Otherwise there is nothing to give back. It returns whether the mark is
// over: not when GitHub cannot be read or refuses the release, nor while a session of the developer may run here
// unrecorded, which the tech lead is told once: a second developer would be worse than the wait. Those are looked at
// again in markEvery minutes.
func (c *cycle) giveBackUnfinished(m *takeMark) (over bool) {
	_ = fsx.TouchNow(m.path) // looked at again at the next cycle, at worst
	free, ok := notPastStart(c.io, c.r.Full, m.issue)
	if !ok {
		return false
	}
	if !free {
		return true
	}
	standing, ok := standingTakes(c.io, c.r, m.issue)
	if !ok {
		return false
	}
	host := machineHost()
	if len(standing) == 0 || standing[0].host != host {
		return true
	}
	if why := c.unrecorded(m.issue); why != "" {
		if why == m.told {
			return false
		}
		address := "dev #" + m.issue
		if c.tellTechLead(m.issue, headerOf(address, "tech lead", false), "Written by the plugin, not by the agent: #"+m.issue+" is taken by "+host+", where the start of its developer never finished, and "+why+": the issue is not given back, or a second developer could start on it.") {
			m.told = why
			_ = m.write() // told again, at worst
		}
		return false
	}
	const why = "its developer never started on "
	if claim(muted(c.io), []string{"release", m.issue, why + host}) != nil {
		return false
	}
	c.io.Println("gave back #" + m.issue + ": " + why + host)
	c.tellTechLead(m.issue, headerOf("dispatcher · "+host, "tech lead", true), "Its developer never started on "+host+": the issue is released, Todo again, and the scheduler places it.")
	return true
}

// tellTechLead writes a comment of the plugin's own to the repository's tech lead on the issue, and whether it did.
func (c *cycle) tellTechLead(issue, header, text string) bool {
	if !gh.RestBody(c.io.Cwd, header+"\n\n"+text+"\n", "repos/"+c.r.Full+"/issues/"+issue+"/comments").OK() {
		return false
	}
	nudge(c.r.Full, issue, "tech lead")
	return true
}

// unrecorded says why a session of the issue's developer, with no record here, may run on this machine: this
// account's agent list has one by its name, or cannot be read. "" when the list has none.
func (c *cycle) unrecorded(issue string) string {
	list := c.r.Listing()
	if !c.r.ListingRead() {
		return "the agent list there cannot be read, so a session of it may run unrecorded"
	}
	for _, a := range list {
		if strings.HasPrefix(a.String("name"), c.r.Short+" · dev #"+issue+" · ") {
			return "its session runs there but was never recorded (" + a.String("id") + " in claude agents)"
		}
	}
	return ""
}

// notPastStart tells whether an issue is open and In progress, or not started yet (Todo, no status: any category but
// started and completed); ok is false when GitHub does not say.
func notPastStart(io run.IO, full, issue string) (free, ok bool) {
	owner, name, _ := strings.Cut(full, "/")
	res := gh.Run(io.Cwd, "api", "graphql", "-f", `query=query($o: String!, $n: String!, $i: Int!) { repository(owner: $o, name: $n) {
	issue(number: $i) { state status { name category { key } } } } }`, "-F", "o="+owner, "-F", "n="+name, "-F", "i="+issue,
		"--jq", `.data.repository.issue | [.state, (.status.name // ""), (.status.category.key // "")] | @tsv`)
	f := strings.Split(strings.TrimRight(res.Stdout, "\n"), "\t")
	if !res.OK() || len(f) != 3 || f[0] == "" {
		return false, false
	}
	return f[0] == "OPEN" && (f[1] == "In progress" || (f[2] != "started" && f[2] != "completed")), true
}

// unfinishedStarts has the takes whose start never finished given back (team dispatch --starts), whether or not
// their repository has a session here, each in the main checkout and on the account of its start: one run for the
// marks of one repository, checkout and account.
func (d *daemonState) unfinishedStarts() {
	ran := map[[3]string]bool{}
	for _, path := range fsx.Glob(filepath.Join(state.TeamState(), "repos", "*", "taken.*")) {
		if d.ctx.Err() != nil {
			return
		}
		m, ok := dueMark(path)
		if !ok {
			continue
		}
		m.close()
		key := [3]string{m.repo, m.root, m.config}
		if ran[key] {
			continue
		}
		ran[key] = true
		if !hasCheckout(m.root) {
			d.say("the take of " + m.repo + "#" + m.issue + " cannot be looked at: no checkout at " + m.root)
			_ = fsx.TouchNow(path) // said again at the next cycle, at worst
			continue
		}
		d.runsOf(m.repo).run(func() { d.dispatchOf(&localRepo{full: m.repo, root: m.root, config: m.config}, "--starts") })
	}
}
