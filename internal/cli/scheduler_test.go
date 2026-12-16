package cli

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
)

// The developers team resume-agents resumed are counted by its lines, whose names begin with the repository's
// short name: the dispatcher's count, by lines beginning with "resumed dev ", was always 0.
func TestResumedDevelopers(t *testing.T) {
	said := strings.Join([]string{
		"resumed repo · dev #12 · fix the parser",
		"resumed repo · review #12",
		"resumed repo · dev #13 · the board",
		"resumed repo · qa #9",
		"resumed other · dev #4 · elsewhere",
		"resumed dev #5", // never a developer's name
		"nothing to resume",
	}, "\n")
	if got := resumedDevelopers(said, "repo"); got != 2 {
		t.Errorf("resumedDevelopers = %d, want 2", got)
	}
	if got := resumedDevelopers("", "repo"); got != 0 {
		t.Errorf("resumedDevelopers of nothing = %d, want 0", got)
	}
}

// The workable issues of every repository, merged by priority, each repository's queue keeping its order
// inside a priority; the ones not workable left out.
func TestWorkableIssuesMergeByPriority(t *testing.T) {
	rows := map[string][]queueRow{
		"acme/b": {
			row(t, `{"number":7,"priority":"Urgent","workable":true}`),
			row(t, `{"number":8,"priority":"Medium","workable":true}`),
			row(t, `{"number":9,"priority":"High","workable":false}`),
		},
		"acme/a": {
			row(t, `{"number":1,"priority":"High","workable":true}`),
			row(t, `{"number":2,"priority":"","workable":true}`),
			row(t, `{"number":3,"priority":"High","workable":true}`),
		},
	}
	var got []string
	for _, i := range workableIssues(rows) {
		got = append(got, i.Key())
	}
	want := []string{"acme/b#7", "acme/a#1", "acme/a#3", "acme/b#8", "acme/a#2"}
	if !slices.Equal(got, want) {
		t.Errorf("workableIssues = %v, want %v", got, want)
	}
}

// The scheduler reads the queues of the repositories with a tech lead on a machine of the cluster: not of a
// machine gone.
func TestTechLeadRepos(t *testing.T) {
	seen := func(machine, status string, repos ...cluster.RepoLoad) cluster.Seen {
		return cluster.Seen{Presence: cluster.Presence{Machine: machine, Peer: machine, Repos: repos}, Status: status}
	}
	got := techLeadRepos([]cluster.Seen{
		seen("a", cluster.On, cluster.RepoLoad{Repo: "acme/x", TechLead: true}, cluster.RepoLoad{Repo: "acme/y"}),
		seen("b", cluster.Paused, cluster.RepoLoad{Repo: "acme/z", TechLead: true}, cluster.RepoLoad{Repo: "acme/x", TechLead: true}),
		seen("c", cluster.Away, cluster.RepoLoad{Repo: "acme/w", TechLead: true}),
	})
	if want := []string{"acme/x", "acme/z"}; !slices.Equal(got, want) {
		t.Errorf("techLeadRepos = %v, want %v", got, want)
	}
}

// team cluster list: one line per machine, its columns aligned; the load only for a machine heard, its GPU and
// VRAM after its CPU and RAM when its presence carries them, its GPU alone for an Intel one; since when as a time
// today, as a date before.
func TestClusterLines(t *testing.T) {
	now := time.Date(2026, 5, 10, 15, 0, 0, 0, time.Local)
	gpu, vram, idle, intel := 12.5, 30.4, 0.0, 3.2
	ms := []listed{
		{Machine: "box-a", Status: cluster.On, Since: now.Add(-time.Hour).Unix(), Here: true, Scheduler: true,
			Issues: []string{"repo#12", "repo#13"}, Presence: &cluster.Presence{CPU: 41.4, RAM: 62}},
		{Machine: "nuc", Status: cluster.Away, Since: now.Add(-48 * time.Hour).Unix(), Presence: &cluster.Presence{CPU: 9, GPU: &gpu, VRAM: &vram}},
		{Machine: "laptop-long", Status: cluster.Paused, Since: now.Add(-time.Minute).Unix(), Presence: &cluster.Presence{CPU: 3, RAM: 20.6, GPU: &gpu, VRAM: &vram},
			NoTrust: []noTrust{{Repo: "acme/repo", Command: "cd /src/repo && claude"}, {Repo: "acme/other", Command: "cd /src/other && claude"}}},
		{Machine: "rig", Status: cluster.On, Since: now.Add(-time.Hour).Unix(), Presence: &cluster.Presence{CPU: 7, RAM: 15, GPU: &idle, VRAM: &idle}},
		{Machine: "ultrabook", Status: cluster.On, Since: now.Add(-time.Hour).Unix(), Presence: &cluster.Presence{CPU: 9, RAM: 40, GPU: &intel}},
	}
	got := clusterLines(ms, now)
	want := []string{
		"box-a        on since 14:00      CPU 41% · RAM 62%                      repo#12 repo#13  here · scheduler",
		"nuc          gone since May 8                                           -",
		"laptop-long  paused since 14:59  CPU 3% · RAM 21% · GPU 12% · VRAM 30%  -",
		"  no trust on acme/repo: cd /src/repo && claude",
		"  no trust on acme/other: cd /src/other && claude",
		"rig          on since 14:00      CPU 7% · RAM 15% · GPU 0% · VRAM 0%    -",
		"ultrabook    on since 14:00      CPU 9% · RAM 40% · GPU 3%              -",
	}
	if !slices.Equal(got, want) {
		t.Errorf("clusterLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An issue placed is not placed again while its machine starts it, 5 minutes on the clock; refused, it is placed
// again at once.
func TestPlacedWindow(t *testing.T) {
	fake := clock.NewFake(time.Date(2026, 5, 10, 15, 0, 0, 0, time.UTC))
	defer clock.Use(fake)()
	d := &daemonState{placed: map[string]time.Time{}, refused: cluster.Refusals{}}
	if d.recently("acme/a#1") {
		t.Fatal("an issue never placed counts as placed")
	}
	fake.Advance(placedFor - time.Second)
	if !d.recently("acme/a#1") {
		t.Fatal("an issue placed 4 minutes 59 ago is placed again")
	}
	fake.Advance(time.Second)
	if d.recently("acme/a#1") {
		t.Fatal("an issue placed 5 minutes ago is still held")
	}
	d.unplace("acme/a#1", "P1")
	if d.recently("acme/a#1") {
		t.Fatal("an issue refused is still held")
	}
	// The machine that refused it is not picked again for it for a while.
	if r := d.refusals(); !r.Holds("acme/a#1", "P1", fake.Now()) || r.Holds("acme/a#1", "P2", fake.Now()) {
		t.Fatalf("refusals after one by P1: %v", r)
	}
	fake.Advance(cluster.RefusedFor)
	if d.refusals().Holds("acme/a#1", "P1", fake.Now()) {
		t.Fatal("a refusal still holds after cluster.RefusedFor")
	}
}

// A window of clessidra --json as the presence carries it: its outcome, a whole percentage and when it resets,
// empty when the usage has no such window or none was read.
func TestWindowOf(t *testing.T) {
	usage := `{"account": "/x", "windows": [
  {"window": "5h", "outcome": "lasts", "used": 41.7, "resets_at": "2026-05-10T18:00:00Z", "runs_out_at": null},
  {"window": "7d", "outcome": "too_early", "used": 3}
]}`
	if got, want := windowOf(usage, "5h"), (cluster.Window{Outcome: "lasts", Used: 41, ResetsAt: "2026-05-10T18:00:00Z"}); got != want {
		t.Fatalf("5h: %+v, want %+v", got, want)
	}
	if got, want := windowOf(usage, "7d"), (cluster.Window{Outcome: "too_early", Used: 3}); got != want {
		t.Fatalf("7d: %+v, want %+v", got, want)
	}
	if got := windowOf(usage, "1h"); got != (cluster.Window{}) {
		t.Fatalf("a window not there: %+v", got)
	}
	if got := windowOf("", "5h"); got != (cluster.Window{}) {
		t.Fatalf("no usage: %+v", got)
	}
}

// The starts waiting are handed to the scheduler beside the daemon's minute: a hand-off that hangs (a scheduler
// that does not answer) never holds the cycle, and the next cycles start no second one until it ends.
func TestHandStartsBesideTheCycle(t *testing.T) {
	d := &daemonState{}
	hung, ended := make(chan struct{}), make(chan struct{})
	if !d.handStarts(func() { <-hung; close(ended) }) {
		t.Fatal("the first hand-off did not start")
	}
	if d.handStarts(func() { t.Error("a second hand-off ran beside the first") }) {
		t.Fatal("a second hand-off started while the first hangs")
	}
	close(hung)
	<-ended
	ran := make(chan struct{})
	for !d.handStarts(func() { close(ran) }) {
		time.Sleep(time.Millisecond) // the first one's goroutine gives the hand-off back right after it ends
	}
	<-ran
}

// Two assignments that reach the machine together run their developers' starts one after the other, never at
// once in one checkout.
func TestOneStartAtATime(t *testing.T) {
	d := &daemonState{}
	var running, overlaps atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			ans := d.oneStart(func() reply {
				if running.Add(1) > 1 {
					overlaps.Add(1)
				}
				time.Sleep(2 * time.Millisecond) // a start takes a while: the take's wait, the launch
				running.Add(-1)
				return reply{OK: true, Text: "started"}
			})
			if !ans.OK || ans.Text != "started" {
				t.Errorf("answer %+v", ans)
			}
		})
	}
	wg.Wait()
	if overlaps.Load() != 0 {
		t.Fatalf("%d starts ran beside another one", overlaps.Load())
	}
}

// A start the user asked for, of an issue whose take stands: started when the take is held by the machine it is
// placed on (its own take), refused when another machine holds it; with no take, placed or waiting as usual.
func TestPlaceRequestedWithATake(t *testing.T) {
	on := func(machine, peerID string, sessions int) cluster.Seen {
		r := cluster.RepoLoad{Repo: "acme/a"}
		for range sessions {
			r.Sessions = append(r.Sessions, cluster.Session{Role: "qa", Issue: "1"})
		}
		return cluster.Seen{Status: cluster.On, Presence: cluster.Presence{Machine: machine, Peer: peerID, State: cluster.On,
			Accounts: []cluster.Account{{Hash: "default", Default: true}}, Repos: []cluster.RepoLoad{r}}}
	}
	untrusted := on("box-c", "P3", 0)
	untrusted.Accounts[0].Folder, untrusted.Accounts[0].Ready = "~/.claude", true
	untrusted.Untrusted = []string{"acme/a"}
	pausedToo := untrusted
	pausedToo.Machine, pausedToo.Peer, pausedToo.Status = "box-d", "P4", cluster.Paused
	notReadyToo := untrusted
	notReadyToo.Machine, notReadyToo.Peer = "box-e", "P5"
	notReadyToo.Accounts = []cluster.Account{{Hash: "default", Default: true, Folder: "~/.claude"}}
	paused := on("box-f", "P6", 0)
	paused.Status = cluster.Paused
	goneToo := untrusted
	goneToo.Machine, goneToo.Peer, goneToo.Status = "box-g", "P7", cluster.Away
	machines := []cluster.Seen{on("box-a", "P1", 0), on("box-b", "P2", 3), untrusted, pausedToo, notReadyToo, paused, goneToo}
	issue := cluster.Issue{Repo: "acme/a", Number: "7"}
	for _, c := range []struct {
		name, held, on string
		machine, said  string
		waits          bool
	}{
		{name: "no take", machine: "box-a"},
		{name: "its own take", held: "box-a", machine: "box-a"},
		{name: "another machine's take", held: "box-b", said: "#7 is taken by box-b"},
		{name: "forced on the machine that holds it", held: "box-b", on: "box-b", machine: "box-b"},
		{name: "forced elsewhere", held: "box-b", on: "box-a", said: "#7 is taken by box-b"},
		{name: "forced on a machine not there", on: "nowhere", said: "#7 waits for nowhere", waits: true},
		{name: "taken, its machine not there", held: "nowhere", said: "#7 is taken by nowhere"},
		{name: "forced on a machine without workspace trust", on: "box-c", said: "#7 waits for box-c: no workspace trust on acme/a for the account ~/.claude", waits: true},
		{name: "forced on a paused machine", on: "box-f", machine: "box-f"},
		{name: "forced on a paused machine without it", on: "box-d", said: "#7 waits for box-d: no workspace trust on acme/a for the account ~/.claude", waits: true},
		{name: "forced on a machine without it, its account not ready", on: "box-e", said: "#7 waits for box-e", waits: true},
		{name: "forced on a gone machine without it", on: "box-g", said: "#7 waits for box-g", waits: true},
	} {
		i := issue
		i.On = c.on
		a, ans, ok := placeRequested(i, c.held, machines, nil, nil, time.Time{})
		if ok != (c.machine != "") || a.Machine != c.machine || ans.Text != c.said || ans.Waits != c.waits {
			t.Errorf("%s: placed on %q (%v), answer %+v; want on %q, answer %q, waits %v", c.name, a.Machine, ok, ans, c.machine, c.said, c.waits)
		}
	}
	if _, ans, ok := placeRequested(issue, "", nil, nil, nil, time.Time{}); ok || ans.Text != "#7 waits for a machine" || !ans.Waits {
		t.Errorf("no machine: %+v, %v", ans, ok)
	}
}

// A daemon that just started runs no scheduler round for one presence expiry: it hears the others first.
func TestHeardOthersAfterOnePresenceExpiry(t *testing.T) {
	fake := clock.NewFake(time.Date(2026, 5, 10, 15, 0, 0, 0, time.UTC))
	defer clock.Use(fake)()
	d := &daemonState{born: clock.Now()}
	if d.heardOthers() {
		t.Fatal("a daemon just started runs the scheduler")
	}
	fake.Advance(cluster.Gone - time.Second)
	if d.heardOthers() {
		t.Fatalf("a daemon started %v ago runs the scheduler", cluster.Gone-time.Second)
	}
	fake.Advance(time.Second)
	if !d.heardOthers() {
		t.Fatalf("a daemon started %v ago still waits", cluster.Gone)
	}
}

// The scheduler leaves out the repositories the account cannot push to; one GitHub does not answer for is kept.
func TestPushableRepos(t *testing.T) {
	can := func(full string) (bool, bool) {
		switch full {
		case "acme/mine":
			return true, true
		case "acme/read":
			return false, true
		}
		return false, false
	}
	kept, left := pushableRepos([]string{"acme/mine", "acme/read", "acme/unknown"}, can)
	if !slices.Equal(kept, []string{"acme/mine", "acme/unknown"}) || !slices.Equal(left, []string{"acme/read"}) {
		t.Errorf("kept %v, left %v", kept, left)
	}
}
