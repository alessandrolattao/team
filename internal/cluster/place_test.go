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
	placed, waiting := Place(issues("5", "6", "7", "8", "9", "10", "11"), ms, nil, nil, time.Time{})
	// b, c, d have no session: d (CPU 50, RAM 10) before c (CPU 50, RAM 20) before b (CPU 90). Then each has
	// one, a two: d, c, b again by CPU and RAM. Then all four have two: a (CPU 10) first.
	want := []string{"5@d", "6@c", "7@b", "8@d", "9@c", "10@b", "11@a"}
	if got := where(placed); !slices.Equal(got, want) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v, want %v", got, numbers(waiting), want)
	}
}

// Only the developers, reviewers and QA agents weigh a machine: its tech leads and spikes do not. A machine with
// tech leads and a spike only is lighter than one with a developer; at equal developers, reviewers and QA agents,
// CPU decides, whatever the tech leads and spikes.
func TestPlaceCountsDevelopersReviewersAndQAOnly(t *testing.T) {
	leads := machine("leads", "P1", 50, 50, 0)
	leads.Repos[0].Sessions = []Session{
		{Role: "tech-lead", State: "waiting"},
		{Role: "tech-lead", State: "idle"},
		{Role: "tech-lead", State: "working"},
		{Role: "spike", State: "working"},
	}
	dev := machine("dev", "P2", 2, 14, 0)
	dev.Repos[0].Sessions = []Session{{Role: "dev", Issue: "1", State: "working"}}
	placed, waiting := Place(issues("5"), []Seen{dev, leads}, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@leads"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}

	// One of each role that counts on the busy machine, the same three and the tech leads and spike on the other:
	// three each, so the lower CPU decides.
	busy := machine("busy", "P3", 90, 10, 0)
	busy.Repos[0].Sessions = []Session{
		{Role: "dev", Issue: "1", State: "working"},
		{Role: "review", Issue: "2", State: "working"},
		{Role: "qa", Issue: "3", State: "working"},
	}
	calm := machine("calm", "P4", 10, 90, 0)
	calm.Repos[0].Sessions = append(slices.Clone(busy.Repos[0].Sessions), leads.Repos[0].Sessions...)
	placed, waiting = Place(issues("5", "6"), []Seen{busy, calm}, nil, nil, time.Time{})
	// 5 goes to calm by CPU; then calm has four, busy three: 6 goes to busy.
	if got := where(placed); !slices.Equal(got, []string{"5@calm", "6@busy"}) || len(waiting) != 0 {
		t.Fatalf("at equal developers, reviewers and QA agents: placed %v waiting %v", got, numbers(waiting))
	}
}

func TestPlaceTieGoesToTheLowestPeerID(t *testing.T) {
	placed, _ := Place(issues("5"), []Seen{machine("b", "P2", 10, 10, 0), machine("a", "P1", 10, 10, 0)}, nil, nil, time.Time{})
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
	placed, waiting := Place(issues("5"), []Seen{paused, gone, out, busy}, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@busy"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
	placed, waiting = Place(issues("5"), []Seen{paused, gone, out}, nil, nil, time.Time{})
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
	roots := map[string]string{"other/repo": "/src/other"}
	placed, waiting := Place([]Issue{{Repo: "test/repo", Number: "5"}, {Repo: "other/repo", Number: "6"}}, []Seen{m}, roots, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"6@a"}) || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
}

// An issue whose developer lives on a machine on or paused is not placed again.
func TestPlaceSkipsAnIssueWithADeveloperOnAMachineOnOrPaused(t *testing.T) {
	paused := machine("paused", "P1", 0, 0, 0)
	paused.Status = Paused
	paused.Repos[0].Sessions = []Session{{Role: "dev", Issue: "5", State: "working"}}
	placed, waiting := Place(issues("5", "6", "6"), []Seen{paused, machine("b", "P2", 0, 0, 0)}, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"6@b"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
	// On a machine that is on, the lightest one: still not placed again, on it or on another machine.
	on := machine("on", "P3", 0, 0, 0)
	on.Repos[0].Sessions = []Session{{Role: "dev", Issue: "7", State: "working"}}
	placed, waiting = Place(issues("7", "8"), []Seen{machine("c", "P4", 99, 99, 9), on}, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"8@on"}) || len(waiting) != 0 {
		t.Fatalf("with its developer on a machine on: placed %v waiting %v", got, numbers(waiting))
	}
}

// A dead session (its session stopped or ended) is listed but is no load: a machine whose only developers are
// dead is lighter than one with a live one. Nor does a dead developer hold its issue: released from it (a
// takeover), the issue is placed again, as from a gone machine.
func TestPlaceDeadSessionsAreNoLoad(t *testing.T) {
	ended := machine("ended", "P1", 50, 50, 0)
	ended.Repos[0].Sessions = []Session{
		{Role: "dev", Issue: "1", State: "stuck", Detail: "session ended", Dead: true},
		{Role: "qa", Issue: "2", State: "stuck", Detail: "session stopped", Dead: true},
	}
	busy := machine("busy", "P2", 10, 10, 1)
	placed, waiting := Place(issues("5", "1"), []Seen{busy, ended}, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@ended", "1@busy"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
	if n := ended.Live(); n != 0 {
		t.Fatalf("Live() = %d, want 0", n)
	}
}

// A gone machine's last presence still lists the developer of an issue the user released from it (a takeover):
// workable again, the issue is placed on a machine that is on.
func TestPlaceAnIssueTakenOverFromAGoneMachine(t *testing.T) {
	gone := machine("gone", "P1", 0, 0, 0)
	gone.Status = Away
	gone.Repos[0].Sessions = []Session{{Role: "dev", Issue: "5", State: "working"}}
	placed, waiting := Place(issues("5"), []Seen{gone, machine("b", "P2", 3, 90, 90)}, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@b"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
}

// An issue forced on a machine goes there, the busiest one too, and a paused one: the user picked it. It waits
// while that machine is gone, unknown or not eligible, paused or not (here its account ran out). An issue not
// forced never goes to the paused machine, even when it is the lightest.
func TestPlaceForcedOnAMachine(t *testing.T) {
	paused := machine("paused", "P1", 0, 0, 0)
	paused.Status = Paused
	busy := machine("busy", "P2", 99, 99, 9)
	out := machine("out", "P3", 0, 0, 0)
	out.Accounts[0].H5 = Window{Outcome: "limit_reached"}
	pausedOut := out
	pausedOut.Machine, pausedOut.Peer, pausedOut.Status = "paused-out", "P5", Paused
	gone := machine("gone", "P6", 0, 0, 0)
	gone.Status = Away
	ms := []Seen{paused, busy, out, machine("idle", "P4", 50, 50, 1), pausedOut, gone}
	forced := []Issue{
		{Repo: "test/repo", Number: "5", On: "busy"},
		{Repo: "test/repo", Number: "6", On: "paused"},
		{Repo: "test/repo", Number: "7", On: "nowhere"},
		{Repo: "test/repo", Number: "8", On: "gone"},
		{Repo: "test/repo", Number: "9", On: "out"},
		{Repo: "test/repo", Number: "10", On: "paused-out"},
		// Not forced: paused has one developer now (6) and CPU 0, idle one session and CPU 50.
		{Repo: "test/repo", Number: "11"},
	}
	placed, waiting := Place(forced, ms, nil, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@busy", "6@paused", "11@idle"}) || !slices.Equal(numbers(waiting), []string{"7", "8", "9", "10"}) {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
}

// A machine without workspace trust on a repository gets none of its issues, forced on it or not; it gets those of
// another repository.
func TestPlaceSkipsAMachineWithoutWorkspaceTrust(t *testing.T) {
	untrusted := machine("untrusted", "P1", 0, 0, 0)
	untrusted.Untrusted = []string{"Test/Repo"}
	ms := []Seen{untrusted, machine("busy", "P2", 99, 99, 9)}
	roots := map[string]string{"other/repo": "/src/other"}
	placed, waiting := Place([]Issue{{Repo: "test/repo", Number: "5"}, {Repo: "other/repo", Number: "6"}}, ms, roots, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@busy", "6@untrusted"}) || len(waiting) != 0 {
		t.Fatalf("placed %v waiting %v", got, numbers(waiting))
	}
	placed, waiting = Place([]Issue{{Repo: "test/repo", Number: "5", On: "untrusted"}}, ms, roots, nil, time.Time{})
	if len(placed) != 0 || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("forced on it: placed %v waiting %v", where(placed), numbers(waiting))
	}
	placed, waiting = Place(issues("5"), ms[:1], roots, nil, time.Time{})
	if len(placed) != 0 || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("the only machine has none: placed %v waiting %v", where(placed), numbers(waiting))
	}
}

// A machine that refused an issue, or lost its take, is not picked again for that issue for RefusedFor, even
// when it is the lightest; for another issue it is. An issue forced on it goes there all the same: the user
// picked it.
func TestPlaceSkipsAMachineThatRefusedTheIssue(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	ms := []Seen{machine("light", "P1", 0, 0, 0), machine("heavy", "P2", 90, 90, 3)}
	refused := Refusals{}
	refused.Refuse("test/repo#5", "P1", at)
	placed, waiting := Place(issues("5", "6"), ms, nil, refused, at.Add(RefusedFor-time.Second))
	if got := where(placed); !slices.Equal(got, []string{"5@heavy", "6@light"}) || len(waiting) != 0 {
		t.Fatalf("within %v: placed %v waiting %v", RefusedFor, got, numbers(waiting))
	}
	placed, _ = Place(issues("5"), ms, nil, refused, at.Add(RefusedFor))
	if got := where(placed); !slices.Equal(got, []string{"5@light"}) {
		t.Fatalf("after %v: placed %v", RefusedFor, got)
	}
	placed, waiting = Place(issues("5"), ms[:1], nil, refused, at.Add(time.Minute))
	if len(placed) != 0 || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("the only machine refused it: placed %v waiting %v", where(placed), numbers(waiting))
	}
	placed, _ = Place([]Issue{{Repo: "test/repo", Number: "5", On: "light"}}, ms, nil, refused, at.Add(time.Minute))
	if got := where(placed); !slices.Equal(got, []string{"5@light"}) {
		t.Fatalf("forced on it: placed %v", got)
	}
	// A new refusal takes out the ones older than RefusedFor.
	refused.Refuse("test/repo#7", "P2", at.Add(RefusedFor))
	if _, ok := refused["test/repo#5"]; ok || !refused.Holds("test/repo#7", "P2", at.Add(RefusedFor)) {
		t.Fatalf("refusals after a new one: %v", refused)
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
