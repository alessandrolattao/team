package cli

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// The update of the default branch a checkout-release makes, on a fake clock: git fetch of it, then a fast-forward
// to its remote-tracking branch, never FETCH_HEAD; when either fails, two more tries, 3 seconds apart.
func TestUpdateBase(t *testing.T) {
	three := pauses(2, 3*time.Second)
	cases := []struct {
		name string
		// fails tells whether the git command fails, at its try (from 1).
		fails  func(cmd string, try int) bool
		failed string
		calls  []string
		slept  []time.Duration
	}{
		{
			name:  "both pass: updated at once, no wait",
			fails: func(string, int) bool { return false },
			calls: []string{"fetch -q origin main", "merge -q --ff-only origin/main"},
		},
		{
			name:  "the fetch fails twice, as when another fetch locks the ref: updated on the third try",
			fails: func(cmd string, try int) bool { return cmd == "fetch" && try < 3 },
			calls: []string{"fetch -q origin main", "fetch -q origin main", "fetch -q origin main", "merge -q --ff-only origin/main"},
			slept: three,
		},
		{
			name:  "the fast-forward fails once: the fetch and the fast-forward again",
			fails: func(cmd string, try int) bool { return cmd == "merge" && try == 1 },
			calls: []string{"fetch -q origin main", "merge -q --ff-only origin/main", "fetch -q origin main", "merge -q --ff-only origin/main"},
			slept: pauses(1, 3*time.Second),
		},
		{
			name:   "the fetch always fails: three tries, then the fetch failed",
			fails:  func(cmd string, _ int) bool { return cmd == "fetch" },
			failed: "git fetch of main from origin",
			calls:  []string{"fetch -q origin main", "fetch -q origin main", "fetch -q origin main"},
			slept:  three,
		},
		{
			name:   "the fast-forward always fails, as on a default branch with commits of its own: three tries, then it failed",
			fails:  func(cmd string, _ int) bool { return cmd == "merge" },
			failed: "git merge --ff-only of origin/main",
			calls:  slices.Repeat([]string{"fetch -q origin main", "merge -q --ff-only origin/main"}, 3),
			slept:  three,
		},
		{
			name:   "the last failure is the one told: a fetch that fails, then fast-forwards that fail",
			fails:  func(cmd string, try int) bool { return cmd == "fetch" && try == 1 || cmd == "merge" },
			failed: "git merge --ff-only of origin/main",
			calls:  []string{"fetch -q origin main", "fetch -q origin main", "merge -q --ff-only origin/main", "fetch -q origin main", "merge -q --ff-only origin/main"},
			slept:  three,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := onFake(t)
			var calls []string
			tries := map[string]int{}
			git := func(args ...string) bool {
				calls = append(calls, strings.Join(args, " "))
				tries[args[0]]++
				return !c.fails(args[0], tries[args[0]])
			}
			if got := updateBase(context.Background(), git, "origin", "main"); got != c.failed {
				t.Errorf("failed %q, want %q", got, c.failed)
			}
			if !slices.Equal(calls, c.calls) {
				t.Errorf("git ran\n  %q\nwant\n  %q", calls, c.calls)
			}
			if got := f.Slept(); !slices.Equal(got, c.slept) {
				t.Errorf("waited %v, want %v", got, c.slept)
			}
		})
	}
}

// A signal during a wait between two tries ends it: no further try, the last failure stands.
func TestFetchedAgainSignal(t *testing.T) {
	f := onFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.OnSleep = func(time.Duration, int) { cancel() }
	tries := 0
	if fetchedAgain(ctx, func() bool { tries++; return false }) {
		t.Error("passed, want failed")
	}
	if tries != 1 || len(f.Slept()) != 1 {
		t.Errorf("%d tries and waits %v, want 1 try and the wait it was stopped in", tries, f.Slept())
	}
}
