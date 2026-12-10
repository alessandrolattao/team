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

// A nudge goes to every machine on or paused that lists its recipient, whatever the case of the repository's name;
// never to a gone one, nor to one that does not list it.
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
	}{
		{"test/repo", "tech lead", []string{"a"}},
		{"Test/Repo", "tech lead", []string{"a"}},
		{"test/repo", "dev #7", []string{"a", "b"}},
		{"test/repo", "review #7", []string{"b"}},
		{"test/repo", "dev #9", nil},
		{"test/repo", "qa #7", nil},
		{"other/repo", "tech lead", nil},
	} {
		if got := names(RouteTo(c.repo, c.to, machines)); !slices.Equal(got, c.want) {
			t.Errorf("%s %q: to %v, want %v", c.repo, c.to, got, c.want)
		}
	}
}
