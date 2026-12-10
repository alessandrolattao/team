package cluster

import (
	"slices"
	"testing"
)

// at is a machine with that status whose presence lists those addresses of test/repo.
func at(name, peerID, status string, addresses ...string) Seen {
	return Seen{Status: status, Presence: Presence{Machine: name, Peer: peerID, Repos: []RepoLoad{{Repo: "test/repo", Addresses: addresses}}}}
}

func names(ms []Seen) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Machine)
	}
	return out
}

// A message goes to every machine that lists its recipient, a gone one too once one of them is on or paused; with
// none on or paused, or none listing it, it waits.
func TestRouteTo(t *testing.T) {
	machines := []Seen{
		at("a", "P1", On, "tech lead", "dev #7"),
		at("b", "P2", Paused, "review #7", "dev #7"),
		at("c", "P3", Away, "tech lead", "dev #9"),
		at("d", "P4", On),
	}
	for _, c := range []struct {
		repo, to string
		want     []string
		ready    bool
	}{
		{"test/repo", "tech lead", []string{"a", "c"}, true},
		{"Test/Repo", "tech lead", []string{"a", "c"}, true},
		{"test/repo", "dev #7", []string{"a", "b"}, true},
		{"test/repo", "review #7", []string{"b"}, true},
		{"test/repo", "dev #9", nil, false},
		{"test/repo", "qa #7", nil, false},
		{"other/repo", "tech lead", nil, false},
	} {
		to, ready := RouteTo(c.repo, c.to, machines)
		if got := names(to); !slices.Equal(got, c.want) || ready != c.ready {
			t.Errorf("%s %q: to %v ready %v, want %v %v", c.repo, c.to, got, ready, c.want, c.ready)
		}
	}
}
