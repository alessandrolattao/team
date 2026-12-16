package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
)

// The scheduler: on the machine with the lowest peer ID among those on or paused, once a cycle, it reads the
// queue of every repository with a tech lead in the cluster that the account can push to, and places each workable issue on the least-loaded
// eligible machine (cluster.Place); the machine checks the issue on GitHub, takes it with the take of team claim
// and starts its developer. A message on the network is a hint, never an order: GitHub decides.

// placedFor is how long an issue placed is not placed again while its machine starts it: the take's wait and the
// launch, then the queue says it is started.
const placedFor = 5 * time.Minute

// assignWait is how long the scheduler waits for the machine's answer: the take's 30 seconds, the launch.
const assignWait = 10 * time.Minute

// recently tells whether the issue was placed in the last placedFor, and if not, marks it placed now.
func (d *daemonState) recently(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := clock.Now()
	if at, ok := d.placed[key]; ok && now.Sub(at) < placedFor {
		return true
	}
	d.placed[key] = now
	return false
}

// unplace forgets that the issue was placed: refused or lost, the next cycle tries again, on another machine
// than the one that refused it or lost its take (cluster.RefusedFor).
func (d *daemonState) unplace(key, peerID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.placed, key)
	d.refused.Refuse(key, peerID, clock.Now())
}

// refusals are the machines that refused an issue lately, or lost its take, as of now.
func (d *daemonState) refusals() cluster.Refusals {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.refused.Clone()
}

// priorityRank orders the queue's priorities: Urgent, High, Medium, Low, none.
func priorityRank(row queueRow) int {
	switch row.String("priority") {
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

// workableIssues are the workable issues of those repositories, best first across them: each repository's queue in its
// order, merged by priority.
func workableIssues(rows map[string][]queueRow) []cluster.Issue {
	type ranked struct {
		issue cluster.Issue
		rank  int
	}
	names := make([]string, 0, len(rows))
	for full := range rows {
		names = append(names, full)
	}
	slices.Sort(names)
	var all []ranked
	for _, full := range names {
		for _, row := range rows[full] {
			if row.Truthy("workable") {
				all = append(all, ranked{cluster.Issue{Repo: full, Number: repo.ToString(row.Get("number"))}, priorityRank(row)})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b ranked) int { return a.rank - b.rank })
	out := make([]cluster.Issue, 0, len(all))
	for _, r := range all {
		out = append(out, r.issue)
	}
	return out
}

// techLeadRepos are the repositories with a tech lead on a machine on or paused.
func techLeadRepos(machines []cluster.Seen) []string {
	var out []string
	for _, m := range machines {
		if m.Status == cluster.Away {
			continue
		}
		for _, r := range m.Repos {
			if r.TechLead && !slices.Contains(out, r.Repo) {
				out = append(out, r.Repo)
			}
		}
	}
	slices.Sort(out)
	return out
}

// pushableRepos are those repositories the account can push to, as can says: one it cannot is left out, since
// the machine would take its issue on GitHub and its developer could never push. One GitHub does not answer for
// is kept: its queue is read as usual.
func pushableRepos(repos []string, can func(full string) (pushable, known bool)) (kept, left []string) {
	for _, full := range repos {
		if pushable, known := can(full); known && !pushable {
			left = append(left, full)
			continue
		}
		kept = append(kept, full)
	}
	return kept, left
}

// schedule is one round of the scheduler. Told to stop, it reads no other repository's queue and places nothing.
func (d *daemonState) schedule() {
	machines := d.node.Table.All()
	repos, left := pushableRepos(techLeadRepos(machines), repo.Pushable)
	if was := strings.Join(left, " "); was != d.leftOut {
		d.leftOut = was
		if was != "" {
			d.say("scheduler: the account cannot push to " + strings.Join(left, ", ") + ": their issues are left out")
		}
	}
	rows := map[string][]queueRow{}
	for _, full := range repos {
		if d.ctx.Err() != nil {
			return // told to stop: no other queue is read, nothing is placed
		}
		r, err := queueRowsOf(quiet(d.io, nil), full)
		if err != nil {
			d.say("scheduler: the queue of " + full + " cannot be read")
			continue
		}
		rows[full] = r
	}
	var fresh []cluster.Issue
	for _, i := range workableIssues(rows) {
		d.mu.Lock()
		at, ok := d.placed[i.Key()]
		d.mu.Unlock()
		if !ok || clock.Now().Sub(at) >= placedFor {
			fresh = append(fresh, i)
		}
	}
	if d.ctx.Err() != nil {
		return // told to stop: the next round places them
	}
	placed, _ := cluster.Place(fresh, machines, d.knownRoots(), d.refusals(), clock.Now())
	for _, a := range placed {
		if d.recently(a.Issue.Key()) {
			continue
		}
		d.say("scheduler: placed " + a.Issue.Key() + " on " + a.Machine)
		go d.assign(a, false)
	}
}

// assign sends the assignment to its machine (this one too) and waits for its answer; refused or lost, the
// issue is tried again at the next cycle, on another machine for a while.
func (d *daemonState) assign(a cluster.Assignment, requested bool) reply {
	req := assignment{Repo: a.Issue.Repo, Issue: a.Issue.Number, Requested: requested, Forced: a.Issue.On != ""}
	var ans reply
	if a.Peer == d.me {
		ans = d.runAssignment(req)
	} else if id, err := peer.Decode(a.Peer); err != nil {
		ans = reply{Text: err.Error()}
	} else {
		ctx, cancel := context.WithTimeout(d.ctx, assignWait)
		defer cancel()
		if err := d.node.Ask(ctx, id, cluster.AssignProtocol, req, &ans); err != nil {
			ans = reply{Text: a.Machine + " does not answer: " + err.Error()}
		}
	}
	if ans.OK {
		d.say("scheduler: " + a.Issue.Key() + " on " + a.Machine + ": " + ans.Text)
	} else {
		d.say("scheduler: " + a.Issue.Key() + " not started on " + a.Machine + ": " + ans.Text)
		d.unplace(a.Issue.Key(), a.Peer)
	}
	return ans
}

// onAssign answers the scheduler's assignment of an issue to this machine.
func (d *daemonState) onAssign(_ context.Context, from peer.ID, raw json.RawMessage) any {
	var req assignment
	if err := json.Unmarshal(raw, &req); err != nil || !repo.IsRepoName(req.Repo) {
		return reply{Text: "unreadable assignment"}
	}
	if _, ok := fsx.Digits(req.Issue); !ok {
		return reply{Text: "unreadable assignment"}
	}
	d.say("assigned " + req.Repo + "#" + req.Issue + " by the scheduler on " + d.machineOf(from.String()))
	return d.runAssignment(req)
}

// runAssignment starts the developer of an assigned issue on this machine: in the repository's main checkout
// here (checkoutOf), on the account accounts.Choose gives, one start at a time;
// refused while this machine is paused, unless the user forced the issue on it (team start-dev --on), when that
// account is not ready here, read again now, and while this machine starts nothing (no good accounts file known).
// The developer's start (team start-dev --here) checks the issue on GitHub and takes it first.
func (d *daemonState) runAssignment(req assignment) reply {
	if !req.Forced && fsx.IsFile(clusterFile("paused")) {
		return reply{Text: d.name + " is paused"}
	}
	d.mu.Lock()
	blocked := d.blocked
	r := localRepos(d.roots, d.accts)[req.Repo]
	config := accounts.Choose(d.accts, req.Repo, "", false)
	d.mu.Unlock()
	if blocked != "" {
		return reply{Text: d.name + " starts nothing: " + blocked}
	}
	if r != nil {
		config = r.config
	}
	if st := readAccount(config); !st.status.Ready {
		return reply{Text: "the account " + st.name + " is not ready on " + d.name + ": " + st.status.Why}
	}
	root, err := d.checkoutOf(req.Repo, r)
	if err != nil {
		return reply{Text: err.Error()}
	}
	args := []string{"start-dev", req.Issue, "--here"}
	if !req.Requested {
		args = append(args, "--workable")
	}
	return d.oneStart(func() reply {
		var out strings.Builder
		res := proc.Cmd{Dir: root, Env: envOf(config), Stdout: &out, Stderr: &out}.Run(self(), args...)
		said := strings.TrimSpace(out.String())
		first, _, _ := strings.Cut(said, "\n")
		if !res.OK() {
			return reply{Text: lastLine(said)}
		}
		// Its new developer is in this machine's presence at once: the scheduler counts it at its next round.
		d.announceNow()
		return reply{OK: true, Text: first}
	})
}

// oneStart runs a developer's start, one at a time on this machine: two assignments that arrive together (the
// scheduler's, a start the user asked for) never run their starts at once in one checkout; the second waits.
func (d *daemonState) oneStart(start func() reply) reply {
	d.starting.Lock()
	defer d.starting.Unlock()
	return start()
}

// checkoutOf is the main checkout of a repository on this machine (r is its sessions here, nil when it has none),
// as cluster.CheckoutRoot gives it: its tech lead's checkout when one is registered here; else the checkout at the
// repository's known path; else, with no path known, a checkout of one of its sessions here. Refused when it is
// not there: nothing is cloned (the command that gives the workspace trust clones it).
func (d *daemonState) checkoutOf(full string, r *localRepo) (string, error) {
	d.mu.Lock()
	known := cluster.RootOf(cluster.Roots(d.paths), full)
	d.mu.Unlock()
	own, techLead := "", false
	if r != nil {
		own, techLead = r.root, r.techLead
	}
	switch root := cluster.CheckoutRoot(own, techLead, known); {
	case root == "":
		return "", fmt.Errorf("no path of %s is known, and %s has no checkout of it", full, d.name)
	case !hasCheckout(root):
		return "", fmt.Errorf("%s has no checkout of %s at %s", d.name, full, root)
	default:
		return root, nil
	}
}

// knownRoots are the repositories' known paths, as Place takes them.
func (d *daemonState) knownRoots() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cluster.Roots(d.paths)
}

// requestedStart places a start the user asked for (team start-dev), on the scheduler's machine: ahead of the
// queue, the issue need not be workable; it is refused when the issue is closed, has a developer or is taken by
// another machine than the one it is placed on.
// When its machine (or any eligible one) is not available, it waits.
func (d *daemonState) requestedStart(req request) reply {
	if !repo.IsRepoName(req.Repo) {
		return reply{Text: "unreadable request"}
	}
	if _, ok := fsx.Digits(req.Issue); !ok {
		return reply{Text: "unreadable request"}
	}
	issue := cluster.Issue{Repo: req.Repo, Number: req.Issue, On: req.On}
	n := "#" + req.Issue
	if s := gh.Run("", "issue", "view", req.Issue, "-R", req.Repo, "--json", "state", "--jq", ".state"); !s.OK() {
		return reply{Waits: true, Text: n + " waits: GitHub cannot be read (" + firstLineOf(s) + ")"}
	} else if s.Out() == "CLOSED" {
		return reply{Text: n + " is closed: no developer starts"}
	}
	machines := d.node.Table.All()
	for _, m := range machines {
		if m.HasDeveloper(req.Repo, req.Issue) {
			return reply{Text: n + " already has a developer, on " + m.Machine}
		}
	}
	held := ""
	if t := takes(quiet(d.io, nil), &repo.Repo{Full: req.Repo}, req.Issue); len(t) > 0 {
		held = t[0].host
	}
	a, ans, ok := placeRequested(issue, held, machines, d.knownRoots(), d.refusals(), clock.Now())
	if !ok {
		return ans
	}
	d.recently(issue.Key())
	d.say("scheduler: placed " + issue.Key() + " on " + a.Machine + ", as asked")
	ans = d.assign(a, true)
	if ans.OK {
		ans.Text = n + " started on " + a.Machine + ": " + ans.Text
	} else {
		ans.Text = n + " not started on " + a.Machine + ": " + ans.Text
	}
	return ans
}

// placeRequested places a start the user asked for on the machine cluster.Place picks. A take standing (held,
// the machine that holds it) counts as that machine's own when it is the one picked: it starts the issue, as
// team claim take lets the machine that holds the take go on. Any other take refuses the start. Not placed, it
// says why (refused, or waiting for its machine, and for the workspace trust when that is what it waits for:
// noTrustOn) and false.
func placeRequested(issue cluster.Issue, held string, machines []cluster.Seen, roots map[string]string, refused cluster.Refusals, now time.Time) (cluster.Assignment, reply, bool) {
	n := "#" + issue.Number
	placed, _ := cluster.Place([]cluster.Issue{issue}, machines, roots, refused, now)
	switch {
	case held != "" && (len(placed) == 0 || placed[0].Machine != held):
		return cluster.Assignment{}, reply{Text: n + " is taken by " + held}, false
	case len(placed) == 0 && issue.On != "":
		return cluster.Assignment{}, reply{Waits: true, Text: n + " waits for " + issue.On + noTrustOn(issue, machines)}, false
	case len(placed) == 0:
		return cluster.Assignment{}, reply{Waits: true, Text: n + " waits for a machine"}, false
	}
	return placed[0], reply{}, true
}

// noTrustOn is what the start of an issue forced on a machine waits for when that is the workspace trust: the
// machine is on or paused (a paused one takes an issue forced on it), the account a developer of the issue's
// repository starts on there is ready, and it has no workspace trust on the repository: ": no workspace trust on
// <owner>/<name> for the account <folder>". "" when it waits for something else (the machine gone or not known,
// its account not ready), or not for the trust.
func noTrustOn(issue cluster.Issue, machines []cluster.Seen) string {
	for _, m := range machines {
		if m.Machine != issue.On || m.Status == cluster.Away || m.Trusts(issue.Repo) {
			continue
		}
		if a := m.AccountFor(issue.Repo); a != nil && a.Folder != "" && a.IsReady() {
			return ": no workspace trust on " + issue.Repo + " for the account " + a.Folder
		}
	}
	return ""
}

// askStart hands a start the user asked for to the scheduler's machine and returns its answer. One that waits
// for its machine is kept here (starts.json, when keep), and handed again at each cycle until it is placed.
func (d *daemonState) askStart(req request, keep bool) reply {
	sched, ok := cluster.SchedulerOf(d.node.Table.All())
	var ans reply
	switch {
	case !ok || sched.Peer == d.me:
		ans = d.requestedStart(req)
	default:
		id, err := peer.Decode(sched.Peer)
		if err == nil {
			ctx, cancel := context.WithTimeout(d.ctx, assignWait+time.Minute)
			err = d.node.Ask(ctx, id, cluster.ControlProtocol, request{Op: "start", Repo: req.Repo, Issue: req.Issue, On: req.On}, &ans)
			cancel()
		}
		if err != nil {
			ans = reply{Waits: true, Text: "#" + req.Issue + " waits: the scheduler on " + sched.Machine + " does not answer"}
		}
	}
	switch {
	case ans.Waits && keep:
		d.keepStart(req)
	case !ans.Waits:
		d.dropStart(req)
	}
	return ans
}

// startsFile is the starts asked here that wait for their machine.
func startsFile() string { return clusterFile("starts.json") }

// readStarts are the starts waiting.
func readStarts() []request {
	var out []request
	if b, err := os.ReadFile(startsFile()); err == nil {
		_ = json.Unmarshal(b, &out) // an unreadable file is none waiting
	}
	return out
}

// keepStart keeps a start waiting for its machine, in place of one for the same issue.
func (d *daemonState) keepStart(req request) {
	d.startsMu.Lock()
	defer d.startsMu.Unlock()
	starts := slices.DeleteFunc(readStarts(), func(r request) bool { return r.Repo == req.Repo && r.Issue == req.Issue })
	starts = append(starts, request{Op: "start", Repo: req.Repo, Issue: req.Issue, On: req.On})
	if err := cluster.WriteJSON(startsFile(), starts); err != nil {
		d.say("the start of " + req.Repo + "#" + req.Issue + " cannot be kept: " + err.Error())
	}
}

// dropStart takes a start out of those waiting.
func (d *daemonState) dropStart(req request) {
	d.startsMu.Lock()
	defer d.startsMu.Unlock()
	starts := readStarts()
	left := slices.DeleteFunc(slices.Clone(starts), func(r request) bool { return r.Repo == req.Repo && r.Issue == req.Issue })
	if len(left) == len(starts) {
		return
	}
	if err := cluster.WriteJSON(startsFile(), left); err != nil {
		d.say("starts.json not written: " + err.Error())
	}
}

// sendStarts hands the starts waiting to the scheduler again.
func (d *daemonState) sendStarts() {
	for _, req := range readStarts() {
		if ans := d.askStart(req, false); !ans.Waits {
			d.say("asked start of " + req.Repo + "#" + req.Issue + ": " + ans.Text)
		}
	}
}
