package cli

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/repo"
)

// The nudge of a comment just written to a session of the team: the command that wrote it (team comment, team
// note, the cycle's chat question) asks the daemon here, which sends it on /team/nudge/1 to every machine on or
// paused whose presence lists a recipient of the comment (cluster.RouteTo); each one reads that repository's
// comments at once (team dispatch --comments), which wakes the session as the minute's cycle would. GitHub stays
// the only source of a comment: a nudge that does not arrive leaves it to that cycle.

// nudgeWait is how long the daemon waits for a machine to answer a nudge, and nudgeAsk how long a command waits
// for the daemon here to take one.
const (
	nudgeWait = 15 * time.Second
	nudgeAsk  = 5 * time.Second
)

// issueNumber is an issue's number as a nudge names it.
var issueNumber = regexp.MustCompile(`^[0-9]+$`)

// nudgeOf is what a nudge carries from machine to machine: the repository and the issue of the comment, not its
// text.
type nudgeOf struct {
	Repo  string `json:"repo"`
	Issue string `json:"issue"`
}

// valid tells whether a nudge can be taken: a repository's name and an issue's number.
func (n nudgeOf) valid() bool { return repo.IsRepoName(n.Repo) && issueNumber.MatchString(n.Issue) }

// nudge asks the daemon here to nudge the machines of the sessions a comment just written on that issue of that
// repository wakes (their addresses: "tech lead", "dev #42"). It never fails nor waits for those machines: with
// no daemon here, or none that answers, the minute's cycle of each machine wakes them.
func nudge(full, issue string, addresses ...string) {
	_, _ = askDaemon(request{Op: "nudge", Repo: full, Issue: issue, To: addresses}, nudgeAsk) // the cycle wakes them all the same
}

// nudgeTargets are the machines on or paused whose presence lists one of those addresses of the repository, each
// once; an address that names no session of the team is left out.
func nudgeTargets(full string, addresses []string, seen []cluster.Seen) []cluster.Seen {
	var to []cluster.Seen
	for _, a := range addresses {
		if a != "tech lead" && !recipientWithIssue.MatchString(a) {
			continue
		}
		for _, m := range cluster.RouteTo(full, a, seen) {
			if !slices.ContainsFunc(to, func(s cluster.Seen) bool { return s.Peer == m.Peer }) {
				to = append(to, m)
			}
		}
	}
	return to
}

// nudge sends the nudge of a comment to the machines of its recipients, this one reading the comments itself, no
// stream. It answers at once: the streams go on their own, and the log says where each one went.
func (d *daemonState) nudge(req request) reply {
	n := nudgeOf{Repo: req.Repo, Issue: req.Issue}
	if !n.valid() {
		return reply{Text: "unreadable nudge"}
	}
	of := strings.Join(req.To, ", ") + " of " + n.Repo + "#" + n.Issue
	to := nudgeTargets(n.Repo, req.To, d.node.Table.All())
	if len(to) == 0 {
		d.say("nudge for " + of + ": no machine on has them")
		return reply{OK: true, Text: "no machine on has " + of}
	}
	var names []string
	for _, m := range to {
		names = append(names, m.Machine)
		if m.Peer == d.me {
			d.say("nudge for " + of + " here: " + d.readNow(n.Repo).Text)
			continue
		}
		go d.sendNudge(m, n, of)
	}
	return reply{OK: true, Text: "nudged " + strings.Join(names, ", ")}
}

// sendNudge sends a nudge to another machine and logs its answer.
func (d *daemonState) sendNudge(m cluster.Seen, n nudgeOf, of string) {
	id, err := peer.Decode(m.Peer)
	if err != nil {
		d.say("nudge for " + of + " not sent to " + m.Machine + ": " + err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(d.ctx, nudgeWait)
	defer cancel()
	var ans reply
	if err := d.node.Ask(ctx, id, cluster.NudgeProtocol, n, &ans); err != nil {
		d.say("nudge for " + of + " lost on its way to " + m.Machine + ": " + err.Error())
		return
	}
	d.say("nudge for " + of + " to " + m.Machine + ": " + ans.Text)
}

// onNudge answers another machine's nudge: the comments of that repository are read here at once.
func (d *daemonState) onNudge(_ context.Context, from peer.ID, raw json.RawMessage) any {
	var n nudgeOf
	if err := json.Unmarshal(raw, &n); err != nil || !n.valid() {
		return reply{Text: "unreadable nudge"}
	}
	ans := d.readNow(n.Repo)
	d.say("nudge for " + n.Repo + "#" + n.Issue + " from " + d.machineOf(from.String()) + ": " + ans.Text)
	return ans
}

// readNow has the comments of a repository with a session here read at once (team dispatch --comments, in its
// main checkout and on its account), once the run of it going ends; a repository with no session here is left
// alone, and so is every one while this machine starts nothing (no good accounts file known).
func (d *daemonState) readNow(full string) reply {
	d.mu.Lock()
	repos := localRepos(d.roots, d.accts)
	blocked := d.blocked
	d.mu.Unlock()
	if blocked != "" {
		return reply{Text: d.name + " starts nothing: " + blocked}
	}
	var r *localRepo
	for name, l := range repos {
		if strings.EqualFold(name, full) {
			r = l
		}
	}
	if r == nil {
		return reply{Text: "no session of " + full + " on " + d.name + ": nothing to read"}
	}
	if !d.runsOf(r.full).read(func() { d.dispatchOf(r, "--comments") }) {
		return reply{OK: true, Text: d.name + " reads the comments of " + r.full + " with the nudge before"}
	}
	return reply{OK: true, Text: d.name + " reads the comments of " + r.full}
}

// runsOf is how the runs of a repository take turns on this machine.
func (d *daemonState) runsOf(full string) *oneAtATime {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := asciiLower(full)
	if d.runs[key] == nil {
		d.runs[key] = &oneAtATime{}
	}
	return d.runs[key]
}

// oneAtATime runs a repository's minute's cycle and the readings of its comments the nudges ask for, one at a
// time. A nudge that arrives while a run goes is read once that run ends; the ones that arrive while that
// reading waits for its turn are read with it, since it lists the comments only once it starts.
type oneAtATime struct {
	turn   sync.Mutex  // held while a run goes
	queued atomic.Bool // a reading waits for its turn
}

// run runs f once no other run goes, and waits for its end.
func (o *oneAtATime) run(f func()) {
	o.turn.Lock()
	defer o.turn.Unlock()
	f()
}

// read runs the reading f in the background once no other run goes; false when a reading already waits for its
// turn, which reads what this one would.
func (o *oneAtATime) read(f func()) bool {
	if !o.queued.CompareAndSwap(false, true) {
		return false
	}
	go o.run(func() {
		o.queued.Store(false) // a nudge from now on may come after the listing: one more reading for it
		f()
	})
	return true
}
