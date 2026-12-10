package cluster

import (
	"cmp"
	"slices"
	"strings"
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

// Assignment is an issue placed on a machine.
type Assignment struct {
	Issue   Issue
	Machine string
	Peer    string
}

// Place places the issues, in their order (the starts asked for first, then each repository's queue), and says
// which wait. Pure: what the machines announced in, the assignments out.
//
//   - An issue a developer already works on, on a machine on or paused, is not placed. A gone machine's issues
//     stay In progress on GitHub, out of the queue, until the user releases one (a takeover): placed then.
//   - An issue forced on a machine goes there when it is on; it waits while that machine is paused, gone or
//     unknown.
//   - Any other goes to the eligible machine with the fewest live sessions, then the lowest CPU, then the lowest
//     RAM (then the lowest peer ID, so every machine would choose alike); each issue placed counts as one more
//     live session of its machine for the next ones. Eligible: on (not paused, not gone), and the account a
//     developer of that repository starts on there has not run out its 5-hour window. With none eligible it
//     waits.
func Place(issues []Issue, machines []Seen) (placed []Assignment, waiting []Issue) {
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
		var best *Seen
		for k := range machines {
			m := &machines[k]
			if m.Status != On {
				continue
			}
			if i.On != "" {
				if m.Machine == i.On {
					best = m
				}
				continue
			}
			if a := m.AccountFor(i.Repo); a != nil && a.H5.RunOut() {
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

// lighter tells whether machine a is less loaded than b: fewer live sessions, then lower CPU, then lower RAM,
// then the lower peer ID.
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
