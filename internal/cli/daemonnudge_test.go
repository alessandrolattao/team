package cli

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/cluster"
)

// seenWith is a machine with that status whose presence lists those addresses of test/repo.
func seenWith(name, status string, addresses ...string) cluster.Seen {
	return cluster.Seen{Status: status, Presence: cluster.Presence{Machine: name, Peer: "peer-" + name,
		Repos: []cluster.RepoLoad{{Repo: "test/repo", Addresses: addresses}}}}
}

// A nudge goes to each machine on or paused that lists one of its addresses, once even when it lists several, this
// machine among them; never to a gone one, and an address that names no session of the team is left out.
func TestNudgeTargets(t *testing.T) {
	seen := []cluster.Seen{
		seenWith("here", cluster.On, "tech lead"),
		seenWith("a", cluster.On, "dev #7", "review #7"),
		seenWith("b", cluster.Paused, "qa #7"),
		seenWith("c", cluster.Away, "dev #7", "tech lead"),
		seenWith("d", cluster.On, "dev #9", "@tester"),
	}
	for _, c := range []struct {
		repo      string
		addresses []string
		want      []string
	}{
		{"test/repo", []string{"tech lead"}, []string{"here"}},
		{"test/repo", []string{"dev #7"}, []string{"a"}},
		{"test/repo", []string{"dev #7", "review #7", "qa #7"}, []string{"a", "b"}},
		{"Test/Repo", []string{"dev #9"}, []string{"d"}},
		{"test/repo", []string{"@tester", "tech lead of other/repo", "dev"}, nil},
		{"test/repo", []string{"dev #8"}, nil},
		{"other/repo", []string{"tech lead"}, nil},
		{"test/repo", nil, nil},
	} {
		var got []string
		for _, m := range nudgeTargets(c.repo, c.addresses, seen) {
			got = append(got, m.Machine)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s %q: to %v, want %v", c.repo, c.addresses, got, c.want)
		}
	}
}

// A nudge that names no repository or no issue is not taken: neither from a command nor from another machine.
func TestNudgeUnreadable(t *testing.T) {
	for _, n := range []nudgeOf{{"", "7"}, {"test", "7"}, {"test/repo", ""}, {"test/repo", "7a"}, {"test/repo", "#7"}, {"../x/y", "7"}} {
		if n.valid() {
			t.Errorf("%+v taken", n)
		}
	}
	if !(nudgeOf{"test/repo", "289"}).valid() {
		t.Error("test/repo#289 not taken")
	}
	d := &daemonState{}
	for _, raw := range []string{`not json`, `{"repo":"test/repo"}`, `{"repo":"x","issue":"7"}`, `[]`} {
		if ans, _ := d.onNudge(context.Background(), "", json.RawMessage(raw)).(reply); ans.OK || ans.Text != "unreadable nudge" {
			t.Errorf("%s: answered %+v", raw, ans)
		}
	}
	if ans := d.nudge(request{Op: "nudge", Repo: "test/repo", Issue: "x", To: []string{"tech lead"}}); ans.OK || ans.Text != "unreadable nudge" {
		t.Errorf("a command's nudge with no issue: answered %+v", ans)
	}
}

// runs records what ran, in order.
type runs struct {
	mu  sync.Mutex
	ran []string
}

func (r *runs) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ran = append(r.ran, s)
}

func (r *runs) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ran)
}

// none fails when something ends on done within a moment.
func none(t *testing.T, done chan string, while string) {
	t.Helper()
	select {
	case s := <-done:
		t.Fatalf("%s ran while %s", s, while)
	case <-time.After(50 * time.Millisecond):
	}
}

// One run at a time per repository: the nudges that arrive during the minute's cycle are read once it ends, in one
// reading; one that arrives once that reading has started is read after it, and the minute's cycle that comes
// meanwhile waits for it.
func TestOneAtATime(t *testing.T) {
	var o oneAtATime
	var r runs
	done := make(chan string, 8)
	// A run that records itself, then waits for release.
	held := func(name string, release chan struct{}) func() {
		return func() {
			r.add(name)
			done <- name + " started"
			<-release
			done <- name
		}
	}

	cycleEnds := make(chan struct{})
	go o.run(held("cycle", cycleEnds))
	if s := <-done; s != "cycle started" {
		t.Fatalf("got %q, want the cycle started", s)
	}
	firstEnds := make(chan struct{})
	if !o.read(held("first reading", firstEnds)) {
		t.Fatal("the first nudge during the cycle makes no reading")
	}
	if o.read(held("second reading", nil)) {
		t.Fatal("a second nudge while the first one's reading waits makes another reading")
	}
	none(t, done, "the cycle runs")
	close(cycleEnds)
	if s := <-done; s != "cycle" {
		t.Fatalf("got %q, want the cycle ended", s)
	}
	if s := <-done; s != "first reading started" {
		t.Fatalf("got %q, want the first reading started", s)
	}

	thirdEnds := make(chan struct{})
	if !o.read(held("third reading", thirdEnds)) {
		t.Fatal("a nudge once the reading started makes no reading of its own")
	}
	cycle2Ends := make(chan struct{})
	go o.run(held("next cycle", cycle2Ends))
	none(t, done, "the first reading runs")
	close(firstEnds)
	if s := <-done; s != "first reading" {
		t.Fatalf("got %q, want the first reading ended", s)
	}
	// The third reading and the next cycle, in the order they take their turn.
	close(thirdEnds)
	close(cycle2Ends)
	for range 4 {
		<-done
	}
	got := r.list()
	if !slices.Equal(got[:2], []string{"cycle", "first reading"}) || len(got) != 4 ||
		!slices.Contains(got[2:], "third reading") || !slices.Contains(got[2:], "next cycle") {
		t.Errorf("ran %v, want the cycle, the first reading, then the third reading and the next cycle", got)
	}
}
