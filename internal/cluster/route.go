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

// RouteTo are the machines a nudge for that address of that repository goes to: every one on or paused that
// lists it (two machines with a tech lead of the repository both get it, as each wakes its own tech lead for a
// comment). A gone machine gets none: its cycle reads the comment once it is back.
func RouteTo(repo, address string, machines []Seen) []Seen {
	var to []Seen
	for _, m := range machines {
		if m.Status != Away && m.Lists(repo, address) {
			to = append(to, m)
		}
	}
	return to
}
