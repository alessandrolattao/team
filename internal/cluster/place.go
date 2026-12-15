package cluster

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
)

// Issue is an issue to place: its repository (<owner>/<name>) and number, and for a start the user asked for,
// the machine it is forced on ("" for none).
type Issue struct {
	Repo   string `json:"repo"`
	Number string `json:"issue"`
	On     string `json:"on,omitempty"`
}

// Key is the issue as <owner>/<name>#<number>.
func (i Issue) Key() string { return i.Repo + "#" + i.Number }

// RefusedFor is how long a machine that refused an issue, or lost its take, is not picked again for that issue.
const RefusedFor = 10 * time.Minute

// Refusals are the machines that refused an issue, or lost its take, and when: by the issue's key, then by peer ID.
type Refusals map[string]map[string]time.Time

// Refuse records that the machine refused the issue, or lost its take, at that time; the refusals older than
// RefusedFor go.
func (r Refusals) Refuse(key, peerID string, at time.Time) {
	for k, by := range r {
		for p, t := range by {
			if at.Sub(t) >= RefusedFor {
				delete(by, p)
			}
		}
		if len(by) == 0 {
			delete(r, k)
		}
	}
	if r[key] == nil {
		r[key] = map[string]time.Time{}
	}
	r[key][peerID] = at
}

// Holds tells whether the machine refused the issue, or lost its take, less than RefusedFor before now.
func (r Refusals) Holds(key, peerID string, now time.Time) bool {
	at, ok := r[key][peerID]
	return ok && now.Sub(at) < RefusedFor
}

// Clone is a copy of the refusals, for a reader while the writer goes on.
func (r Refusals) Clone() Refusals {
	out := Refusals{}
	for k, by := range r {
		out[k] = maps.Clone(by)
	}
	return out
}

// Assignment is an issue placed on a machine.
type Assignment struct {
	Issue   Issue
	Machine string
	Peer    string
}

// Place places the issues, in their order (the starts asked for first, then each repository's queue), and says
// which wait. Pure: what the machines announced, each repository's known path (roots: <owner>/<name> -> its main
// checkout's path, absolute) and the refusals as of now in, the assignments out.
//
//   - An issue a developer already works on, on a machine on or paused, is not placed. A gone machine's issues
//     stay In progress on GitHub, out of the queue, until the user releases one (a takeover): placed then.
//   - An issue forced on a machine (team start-dev --on) goes there when that machine is on or paused and
//     eligible otherwise, whatever the refusals: the user picked it. It waits while that machine is gone, unknown
//     or not eligible.
//   - Any other goes to the eligible machine with the fewest developers, reviewers and QA agents (Live), then the
//     lowest CPU, then the lowest RAM (then the lowest peer ID, so every machine would choose alike); each issue
//     placed counts as one more developer of its machine for the next ones. Eligible (Eligible): on, never paused,
//     its account for that repository ready there and trusting the repository's checkout there, its checkout there
//     or its known path one it can host; and the machine has not refused the issue, or lost its take, in the last
//     RefusedFor. With none eligible it waits.
func Place(issues []Issue, machines []Seen, roots map[string]string, refused Refusals, now time.Time) (placed []Assignment, waiting []Issue) {
	live := map[string]int{}
	for _, m := range machines {
		live[m.Peer] = m.Live()
	}
	taken := func(i Issue) bool {
		for _, m := range machines {
			if m.HasDeveloper(i.Repo, i.Number) {
				return true
			}
		}
		for _, a := range placed {
			if a.Issue.Key() == i.Key() {
				return true
			}
		}
		return false
	}
	for _, i := range issues {
		if taken(i) {
			continue
		}
		root := RootOf(roots, i.Repo)
		var best *Seen
		for k := range machines {
			m := &machines[k]
			if i.On != "" {
				if m.Machine == i.On && Eligible(pausedAsOn(*m), i.Repo, root) {
					best = m
				}
				continue
			}
			if !Eligible(*m, i.Repo, root) || refused.Holds(i.Key(), m.Peer, now) {
				continue
			}
			if best == nil || lighter(m, best, live) {
				best = m
			}
		}
		if best == nil {
			waiting = append(waiting, i)
			continue
		}
		placed = append(placed, Assignment{Issue: i, Machine: best.Machine, Peer: best.Peer})
		live[best.Peer]++
	}
	return placed, waiting
}

// pausedAsOn is the machine read as on when it is paused: an issue forced on it goes there all the same.
func pausedAsOn(m Seen) Seen {
	if m.Status == Paused {
		m.Status = On
	}
	return m
}

// Eligible tells whether the machine can take an issue of that repository (<owner>/<name>), whose known path is
// root ("" when none is known): it is on, the account a developer of that repository starts on there is ready
// there and trusts the repository's main checkout there (Trusts), and it has the repository's checkout (none
// known) or can host the known path (it does not list the repository among those it cannot).
func Eligible(m Seen, repo, root string) bool {
	if m.Status != On {
		return false
	}
	if a := m.AccountFor(repo); a == nil || !a.IsReady() {
		return false
	}
	if !m.Trusts(repo) {
		return false
	}
	if root == "" {
		return m.Has(repo)
	}
	return m.CanHost(repo)
}

// RootOf is the known path of that repository, whatever the case of its name (GitHub's names are); "" when none
// is known.
func RootOf(roots map[string]string, repo string) string {
	if r, ok := roots[repo]; ok {
		return r
	}
	for k, r := range roots {
		if strings.EqualFold(k, repo) {
			return r
		}
	}
	return ""
}

// lighter tells whether machine a is less loaded than b: fewer developers, reviewers and QA agents, then lower
// CPU, then lower RAM, then the lower peer ID.
func lighter(a, b *Seen, live map[string]int) bool {
	if c := cmp.Compare(live[a.Peer], live[b.Peer]); c != 0 {
		return c < 0
	}
	if c := cmp.Compare(a.CPU, b.CPU); c != 0 {
		return c < 0
	}
	if c := cmp.Compare(a.RAM, b.RAM); c != 0 {
		return c < 0
	}
	return a.Peer < b.Peer
}

// SchedulerOf is the machine that runs the scheduler: the one with the lowest peer ID among those on or paused.
// false when none is.
func SchedulerOf(machines []Seen) (Seen, bool) {
	var up []Seen
	for _, m := range machines {
		if m.Status == On || m.Status == Paused {
			up = append(up, m)
		}
	}
	if len(up) == 0 {
		return Seen{}, false
	}
	return slices.MinFunc(up, func(a, b Seen) int { return strings.Compare(a.Peer, b.Peer) }), true
}
