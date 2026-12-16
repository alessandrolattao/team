package cli

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/cluster"
)

// A cycle's steps run in their order; told to stop during one, the daemon ends that step and starts no other.
func TestCycleStepsStop(t *testing.T) {
	var ran []int
	step := func(n int, also func()) func() {
		return func() {
			ran = append(ran, n)
			if also != nil {
				also()
			}
		}
	}
	if !cycleSteps(context.Background(), step(1, nil), step(2, nil), step(3, nil)) || !slices.Equal(ran, []int{1, 2, 3}) {
		t.Errorf("a whole cycle ran %v", ran)
	}
	ran = nil
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if cycleSteps(ctx, step(1, nil), step(2, cancel), step(3, nil), step(4, nil)) || !slices.Equal(ran, []int{1, 2}) {
		t.Errorf("a cycle told to stop during its second step ran %v", ran)
	}
	ran = nil
	if cycleSteps(ctx, step(1, nil)) || len(ran) != 0 {
		t.Errorf("a cycle told to stop before it ran %v", ran)
	}
}

// heard is a machine heard, on, since the time given.
func heard(machine, peer string, since time.Time) cluster.Seen {
	return cluster.Seen{Presence: cluster.Presence{Machine: machine, Peer: peer, State: cluster.On}, Status: cluster.On, Since: since, At: since}
}

// statuses are each machine's name, status and since, here and scheduler marks, in the list's order.
func statuses(ms []listed) []string {
	var out []string
	for _, m := range ms {
		s := m.Machine + " " + m.Status + " " + time.Unix(m.Since, 0).UTC().Format("15:04")
		if m.Here {
			s += " here"
		}
		if m.Scheduler {
			s += " scheduler"
		}
		out = append(out, s)
	}
	return out
}

// A daemon that just started (before given) shows the members it has not heard yet as the previous daemon last
// wrote them, gone only when they were gone there or are not in it; a machine heard shows as heard. After its
// first presence intervals (no before), every member not heard is gone. The scheduler's mark goes to the lowest
// peer ID on or paused among the machines shown.
func TestListMachinesAfterRestart(t *testing.T) {
	at := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	members := []cluster.Member{{Machine: "box-a", Peer: "peer-a"}, {Machine: "box-b", Peer: "peer-b"},
		{Machine: "box-c", Peer: "peer-c"}, {Machine: "box-d", Peer: "peer-d"}, {Machine: "box-e", Peer: "peer-e"}}
	seen := []cluster.Seen{heard("box-c", "peer-c", at.Add(30*time.Minute))}
	dev := &cluster.Presence{Machine: "box-a", Peer: "peer-a", State: cluster.On,
		Repos: []cluster.RepoLoad{{Repo: "test/repo", Sessions: []cluster.Session{{Role: "dev", Issue: "42", State: "working"}}}}}
	before := map[string]listed{
		"peer-a": {Machine: "box-a", Peer: "peer-a", Status: cluster.On, Since: at.Unix(), Scheduler: true, Issues: []string{"repo#42"}, Presence: dev},
		"peer-b": {Machine: "box-b", Peer: "peer-b", Status: cluster.Paused, Since: at.Add(time.Hour).Unix()},
		"peer-c": {Machine: "box-c", Peer: "peer-c", Status: cluster.On, Since: at.Unix(), Here: true},
		"peer-d": {Machine: "box-d", Peer: "peer-d", Status: cluster.Away, Since: at.Add(2 * time.Hour).Unix()},
	}
	got := listMachines(seen, members, before, "peer-c", nil)
	want := []string{"box-a on 14:00 scheduler", "box-b paused 15:00", "box-c on 14:30 here", "box-d gone 00:00", "box-e gone 00:00"}
	if !slices.Equal(statuses(got), want) {
		t.Errorf("just started: %q, want %q", statuses(got), want)
	}
	if p := got[0].Presence; p == nil || len(p.Repos) != 1 || !slices.Equal(got[0].Issues, []string{"repo#42"}) {
		t.Errorf("box-a without its presence and sessions as written before: %+v", got[0])
	}
	got = listMachines(seen, members, nil, "peer-c", nil)
	want = []string{"box-a gone 00:00", "box-b gone 00:00", "box-c on 14:30 here scheduler", "box-d gone 00:00", "box-e gone 00:00"}
	if !slices.Equal(statuses(got), want) {
		t.Errorf("later: %q, want %q", statuses(got), want)
	}
}
