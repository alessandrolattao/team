package cluster

import (
	"slices"
	"strings"
)

// Lists tells whether the machine has a session of that repository with that address ("tech lead", "dev #42"),
// not done, live or not.
func (p Presence) Lists(repo, address string) bool {
	for _, r := range p.Repos {
		if strings.EqualFold(r.Repo, repo) && slices.Contains(r.Addresses, address) {
			return true
		}
	}
	return false
}

// RouteTo are the machines a message to that address of that repository goes to: every one that lists it, a
// gone one too, which gets it once it is back (two machines with a tech lead of the repository both get it, as
// each machine woke its own tech lead for a comment). ready is false while none of them is on or paused: the
// message waits on the sender's machine, unrouted.
func RouteTo(repo, address string, machines []Seen) (to []Seen, ready bool) {
	for _, m := range machines {
		if m.Lists(repo, address) {
			to = append(to, m)
			ready = ready || m.Status != Away
		}
	}
	if !ready {
		return nil, false
	}
	return to, true
}
