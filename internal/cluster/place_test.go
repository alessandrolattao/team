package cluster

import (
	"slices"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
)

// machine is a machine on, with its load and that many live sessions of test/repo.
func machine(name, peerID string, cpu, ram float64, sessions int) Seen {
	r := RepoLoad{Repo: "test/repo"}
	for range sessions {
		r.Sessions = append(r.Sessions, Session{Role: "qa", Issue: "1", State: "working"})
	}
	return Seen{Status: On, Presence: Presence{Machine: name, Peer: peerID, State: On, CPU: cpu, RAM: ram,
		Accounts: []Account{{Hash: "default", Default: true}}, Repos: []RepoLoad{r}}}
}

func issues(numbers ...string) []Issue {
	var out []Issue
	for _, n := range numbers {
		out = append(out, Issue{Repo: "test/repo", Number: n})
	}
	return out
}

// where is each placed issue's machine, as "<number>@<machine>".
func where(placed []Assignment) []string {
	var out []string
	for _, a := range placed {
		out = append(out, a.Issue.Number+"@"+a.Machine)
	}
	return out
}

func numbers(waiting []Issue) []string {
	var out []string
	for _, i := range waiting {
		out = append(out, i.Number)
	}
	return out
}

func TestPlaceFewestSessionsThenCPUThenRAM(t *testing.T) {
	ms := []Seen{
		machine("a", "P1", 10, 10, 2),
		machine("b", "P2", 90, 90, 0),
		machine("c", "P3", 50, 20, 0),
		machine("d", "P4", 50, 10, 0),
	}
	placed, waiting := Place(issues("5", "6", "7", "8", "9", "10", "11"), ms)
	// b, c, d have no session: d (CPU 50, RAM 10) before c (CPU 50, RAM 20) before b (CPU 90). Then each has
	// one, a two: d, c, b again by CPU and RAM. Then all four have two: a (CPU 10) first.
	want := []string{"5@d", "6@c", "7@b", "8@d", "9@c", "10@b", "11@a"}
	if got := where(placed); !slices.Equal(got, want) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v, want %v", got, numbers(waiting), want)
	}
}

func TestPlaceTieGoesToTheLowestPeerID(t *testing.T) {
	placed, _ := Place(issues("5"), []Seen{machine("b", "P2", 10, 10, 0), machine("a", "P1", 10, 10, 0)})
	if got := where(placed); !slices.Equal(got, []string{"5@a"}) {
		t.Fatalf("placed %v", got)
	}
}

func TestPlaceSkipsPausedGoneAndRunOut(t *testing.T) {
	paused := machine("paused", "P1", 0, 0, 0)
	paused.Status = Paused
	gone := machine("gone", "P2", 0, 0, 0)
	gone.Status = Away
	out := machine("out", "P3", 0, 0, 0)
	out.Accounts[0].H5 = Window{Outcome: "limit_reached", Used: 100}
	busy := machine("busy", "P4", 99, 99, 5)
	placed, waiting := Place(issues("5"), []Seen{paused, gone, out, busy})
	if got := where(placed); !slices.Equal(got, []string{"5@busy"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
	placed, waiting = Place(issues("5"), []Seen{paused, gone, out})
	if len(placed) != 0 || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("with no eligible machine: placed %v waiting %v", where(placed), numbers(waiting))
	}
}

func TestPlaceUsesTheTechLeadsAccount(t *testing.T) {
	// The tech lead's account has run out, the default one has not: a developer of test/repo would start on
	// the tech lead's, so the machine is not eligible for test/repo, but it is for another repository.
	m := machine("a", "P1", 0, 0, 0)
	m.Accounts = []Account{{Hash: "default", Default: true}, {Hash: "work", H5: Window{Outcome: "limit_reached"}}}
	m.Repos[0].TechLead, m.Repos[0].Account = true, "work"
	placed, waiting := Place([]Issue{{Repo: "test/repo", Number: "5"}, {Repo: "other/repo", Number: "6"}}, []Seen{m})
	if got := where(placed); !slices.Equal(got, []string{"6@a"}) || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
}

// An issue whose developer lives on a machine on or paused is not placed again.
func TestPlaceSkipsAnIssueWithADeveloperOnAMachineOnOrPaused(t *testing.T) {
	paused := machine("paused", "P1", 0, 0, 0)
	paused.Status = Paused
	paused.Repos[0].Sessions = []Session{{Role: "dev", Issue: "5", State: "working"}}
	placed, waiting := Place(issues("5", "6", "6"), []Seen{paused, machine("b", "P2", 0, 0, 0)})
	if got := where(placed); !slices.Equal(got, []string{"6@b"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
	// On a machine that is on, the lightest one: still not placed again, on it or on another machine.
	on := machine("on", "P3", 0, 0, 0)
	on.Repos[0].Sessions = []Session{{Role: "dev", Issue: "7", State: "working"}}
	placed, waiting = Place(issues("7", "8"), []Seen{machine("c", "P4", 99, 99, 9), on})
	if got := where(placed); !slices.Equal(got, []string{"8@on"}) || len(waiting) != 0 {
		t.Fatalf("with its developer on a machine on: placed %v waiting %v", got, numbers(waiting))
	}
}

// A gone machine's last presence still lists the developer of an issue the user released from it (a takeover):
// workable again, the issue is placed on a machine that is on.
func TestPlaceAnIssueTakenOverFromAGoneMachine(t *testing.T) {
	gone := machine("gone", "P1", 0, 0, 0)
	gone.Status = Away
	gone.Repos[0].Sessions = []Session{{Role: "dev", Issue: "5", State: "working"}}
	placed, waiting := Place(issues("5"), []Seen{gone, machine("b", "P2", 3, 90, 90)})
	if got := where(placed); !slices.Equal(got, []string{"5@b"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
}

func TestPlaceForcedOnAMachine(t *testing.T) {
	paused := machine("paused", "P1", 0, 0, 0)
	paused.Status = Paused
	busy := machine("busy", "P2", 99, 99, 9)
	out := machine("out", "P3", 0, 0, 0)
	out.Accounts[0].H5 = Window{Outcome: "limit_reached"}
	ms := []Seen{paused, busy, out, machine("idle", "P4", 0, 0, 0)}
	forced := []Issue{
		{Repo: "test/repo", Number: "5", On: "busy"},
		{Repo: "test/repo", Number: "6", On: "paused"},
		{Repo: "test/repo", Number: "7", On: "nowhere"},
	}
	placed, waiting := Place(forced, ms)
	if got := where(placed); !slices.Equal(got, []string{"5@busy"}) || !slices.Equal(numbers(waiting), []string{"6", "7"}) {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
}

func TestSchedulerIsTheLowestPeerOnOrPaused(t *testing.T) {
	a, b, c := machine("a", "P1", 0, 0, 0), machine("b", "P2", 0, 0, 0), machine("c", "P3", 0, 0, 0)
	if s, ok := SchedulerOf([]Seen{c, b, a}); !ok || s.Machine != "a" {
		t.Fatalf("scheduler %q", s.Machine)
	}
	a.Status = Paused
	if s, _ := SchedulerOf([]Seen{c, b, a}); s.Machine != "a" {
		t.Fatalf("a paused machine still runs it: %q", s.Machine)
	}
	a.Status = Away
	if s, _ := SchedulerOf([]Seen{c, b, a}); s.Machine != "b" {
		t.Fatalf("with a gone, b runs it: %q", s.Machine)
	}
	b.Status, c.Status = Away, Away
	if _, ok := SchedulerOf([]Seen{c, b, a}); ok {
		t.Fatal("no machine up, no scheduler")
	}
}

func TestPresenceExpiry(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	f := clock.NewFake(at)
	t.Cleanup(clock.Use(f))
	tb := NewTable()
	tb.Heard(Presence{Machine: "a", Peer: "P1", State: On})
	tb.Heard(Presence{Machine: "b", Peer: "P2", State: Paused})
	status := func() []string {
		var out []string
		for _, s := range tb.All() {
			out = append(out, s.Machine+" "+s.Status)
		}
		return out
	}
	if got := status(); !slices.Equal(got, []string{"a on", "b paused"}) {
		t.Fatalf("at first %v", got)
	}
	f.Advance(Gone)
	if got := status(); !slices.Equal(got, []string{"a on", "b paused"}) {
		t.Fatalf("after exactly %v still there: %v", Gone, got)
	}
	tb.Heard(Presence{Machine: "b", Peer: "P2", State: On})
	f.Advance(time.Second)
	if got := status(); !slices.Equal(got, []string{"a gone", "b on"}) {
		t.Fatalf("a silent for more than %v is gone, b announced: %v", Gone, got)
	}
	if s := tb.All()[0]; !s.Since.Equal(at.Add(Gone)) {
		t.Fatalf("a gone since its last presence plus %v, not %v", Gone, s.Since)
	}
	tb.Dropped("P2")
	if got := status(); !slices.Equal(got, []string{"a gone", "b gone"}) {
		t.Fatalf("a dropped connection is gone at once: %v", got)
	}
	tb.Heard(Presence{Machine: "a", Peer: "P1", State: On})
	if got := status(); !slices.Equal(got, []string{"a on", "b gone"}) {
		t.Fatalf("a presence brings it back: %v", got)
	}
	tb.Forget(func(id string) bool { return id == "P1" })
	if got := status(); !slices.Equal(got, []string{"a on"}) {
		t.Fatalf("a machine off the list is forgotten: %v", got)
	}
}
