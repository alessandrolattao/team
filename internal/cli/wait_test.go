package cli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
)

// The waits of team main-ci --wait and team merge, on a fake clock: how long they pause between two looks, when
// they give up, and what they say then.

// start is the fake clock's time when a wait starts.
var start = time.Unix(1_800_000_000, 0)

// onFake runs the test on a fake clock at start, with the knobs of the waits unset.
func onFake(t *testing.T) *clock.Fake {
	t.Helper()
	for _, knob := range []string{"MAIN_CI_LOOK", "MERGE_CHECKS_LOOK"} {
		t.Setenv(knob, "")
	}
	f := clock.NewFake(start)
	t.Cleanup(clock.Use(f))
	return f
}

// elapsed is the time the fake clock moved on since start, in seconds.
func elapsed(f *clock.Fake) int64 { return f.Now().Unix() - start.Unix() }

// runsOf is a run list as gh run list gives it.
func runsOf(t *testing.T, text string) runList {
	t.Helper()
	v, err := ojson.ParseValue([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var out runList
	for _, e := range v.([]any) {
		out = append(out, e.(*ojson.Object))
	}
	return out
}

// pauses are n pauses of d.
func pauses(n int, d time.Duration) []time.Duration { return slices.Repeat([]time.Duration{d}, n) }

const (
	first  = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	newer  = "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	newest = "3333333ccccccccccccccccccccccccccccccccc"
)

// ciWait is a wait of team main-ci --wait for the push of first, on main, pushed when the clock is at start.
// look answers for the runs of the commit followed, at that many seconds after start; newest is the newest
// commit of main. No commit has a run the list misses: a test that has one gives its own unlisted.
func ciWait(ctx context.Context, f *clock.Fake, look func(sha string, at int64) (runList, bool), newest func(at int64) string) (*ciRun, *bytes.Buffer) {
	out := &bytes.Buffer{}
	c := &ciRun{io: run.IO{Out: out, Err: out}, base: "main", first: first, sha: first, way: "push", ctx: ctx, since: start.Unix()}
	c.look = func() (runList, bool) { return look(c.sha, elapsed(f)) }
	c.newest = func() string { return newest(elapsed(f)) }
	c.unlisted = func() bool { return false }
	return c, out
}

// waitFor is team main-ci --wait with its 45 minutes: follow, then, when the time is up, its last look, as
// mainCI takes it.
func waitFor(c *ciRun) int {
	how := c.follow(45)
	if how != waited {
		return how
	}
	if list, seen := c.look(); c.noRun(list, seen) {
		return answered
	}
	return waited
}

func TestMainCIWait(t *testing.T) {
	const (
		going     = `[{"status":"in_progress","conclusion":"","workflowName":"ci","url":"u1"}]`
		passed    = `[{"status":"completed","conclusion":"success","workflowName":"ci","url":"u1"}]`
		cancelled = `[{"status":"completed","conclusion":"cancelled","workflowName":"ci","url":"u0"}]`
	)
	none := func(string, int64) (runList, bool) { return nil, true }
	stays := func(int64) string { return first }

	t.Run("no run 5 minutes after the push: NO CI, looking once a minute", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, none, stays)
		if how := waitFor(c); how != answered {
			t.Fatalf("got %d, want answered", how)
		}
		if got, want := out.String(), "NO CI main 1111111: no workflow run started for this push\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
		if got, want := f.Slept(), pauses(5, time.Minute); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
	})

	t.Run("a run that appears within the 5 minutes: followed until it is over", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(_ string, at int64) (runList, bool) {
			switch {
			case at < 120:
				return nil, true
			case at < 240:
				return runsOf(t, going), true
			}
			return runsOf(t, passed), true
		}, stays)
		if how := c.follow(45); how != waited || out.Len() != 0 {
			t.Fatalf("got %d %q, want waited and nothing said", how, out.String())
		}
		if got := elapsed(f); got != 240 {
			t.Errorf("ended %d s on, want 240", got)
		}
	})

	t.Run("runs that cannot be read are not known to be none: it waits to the limit", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(string, int64) (runList, bool) { return nil, false }, stays)
		if how := waitFor(c); how != waited || out.Len() != 0 {
			t.Fatalf("got %d %q, want waited and nothing said", how, out.String())
		}
		if got, want := f.Slept(), pauses(45, time.Minute); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
	})

	t.Run("no run listed and a run the list misses: it waits to the limit, never NO CI", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, none, stays)
		asked := 0
		c.unlisted = func() bool {
			if asked++; elapsed(f) < 300 {
				t.Errorf("asked %d s on, want only from 300: NO CI is not due before", elapsed(f))
			}
			return true
		}
		if how := waitFor(c); how != waited || out.Len() != 0 {
			t.Fatalf("got %d %q, want waited and nothing said", how, out.String())
		}
		if got, want := f.Slept(), pauses(45, time.Minute); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
		if asked == 0 {
			t.Error("never asked for a run the list misses")
		}
	})

	t.Run("a run listed 9 minutes after the push, missed until then: followed until it is over", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(_ string, at int64) (runList, bool) {
			switch {
			case at < 540:
				return nil, true
			case at < 720:
				return runsOf(t, going), true
			}
			return runsOf(t, passed), true
		}, stays)
		c.unlisted = func() bool { return true }
		if how := c.follow(45); how != waited || out.Len() != 0 {
			t.Fatalf("got %d %q, want waited and nothing said", how, out.String())
		}
		if got := elapsed(f); got != 720 {
			t.Errorf("ended %d s on, want 720", got)
		}
	})

	t.Run("every run cancelled and the newest commit's run missed by the list: it waits to the limit", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(sha string, _ int64) (runList, bool) {
			if sha == first {
				return runsOf(t, cancelled), true
			}
			return nil, true
		}, func(int64) string { return newer })
		c.unlisted = func() bool { return c.sha == newer }
		if how := waitFor(c); how != waited || out.Len() != 0 {
			t.Fatalf("got %d %q, want waited and nothing said", how, out.String())
		}
		if got := elapsed(f); got != 45*60 {
			t.Errorf("ended %d s on, want %d", got, 45*60)
		}
	})

	t.Run("a run still going at the limit: the wait ends at 45 minutes", func(t *testing.T) {
		f := onFake(t)
		c, _ := ciWait(context.Background(), f, func(string, int64) (runList, bool) { return runsOf(t, going), true }, stays)
		if how := waitFor(c); how != waited {
			t.Fatalf("got %d, want waited", how)
		}
		if got := elapsed(f); got != 45*60 {
			t.Errorf("ended %d s on, want %d", got, 45*60)
		}
	})

	t.Run("every run cancelled 5 minutes after the push: the newest commit gets its own 5 minutes", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(sha string, _ int64) (runList, bool) {
			if sha == first {
				return runsOf(t, cancelled), true
			}
			return nil, true
		}, func(int64) string { return newer })
		c.since = start.Unix() - 360
		if how := waitFor(c); how != answered {
			t.Fatalf("got %d, want answered", how)
		}
		if got, want := out.String(), "NO CI main 2222222: the push's runs were cancelled and the newest commit started none\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
		if got := elapsed(f); got != 300 {
			t.Errorf("ended %d s on, want 300: the newest commit's 5 minutes, from when it is followed", got)
		}
	})

	t.Run("a merge's runs cancelled: the newest commit, said as the merge's", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(sha string, _ int64) (runList, bool) {
			if sha == first {
				return runsOf(t, cancelled), true
			}
			return nil, true
		}, func(int64) string { return newer })
		c.way = "merge"
		if how := waitFor(c); how != answered {
			t.Fatalf("got %d, want answered", how)
		}
		if got, want := out.String(), "NO CI main 2222222: the merge's runs were cancelled and the newest commit started none\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	})

	t.Run("cancelled 43 minutes on: it waits past the limit, until the newest commit's 5 minutes are over", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(sha string, at int64) (runList, bool) {
			switch {
			case sha != first:
				return nil, true
			case at < 2580:
				return runsOf(t, going), true
			}
			return runsOf(t, cancelled), true
		}, func(int64) string { return newer })
		f.OnSleep = func(time.Duration, int) {
			if elapsed(f) == 2760 && out.Len() != 0 {
				t.Errorf("at 46 minutes it said %q, want it waiting", out.String())
			}
		}
		if how := waitFor(c); how != answered {
			t.Fatalf("got %d, want answered", how)
		}
		if got, want := out.String(), "NO CI main 2222222: the push's runs were cancelled and the newest commit started none\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
		if got := elapsed(f); got != 2880 {
			t.Errorf("ended %d s on, want 2880", got)
		}
	})

	t.Run("cancelled again at 47 minutes: the even newer commit gets its 5 minutes", func(t *testing.T) {
		f := onFake(t)
		c, out := ciWait(context.Background(), f, func(sha string, at int64) (runList, bool) {
			switch {
			case sha == first && at < 2580, sha == newer && at < 2820:
				return runsOf(t, going), true
			case sha == newest:
				return nil, true
			}
			return runsOf(t, cancelled), true
		}, func(at int64) string {
			if at < 2820 {
				return newer
			}
			return newest
		})
		if how := waitFor(c); how != answered {
			t.Fatalf("got %d, want answered", how)
		}
		if got, want := out.String(), "NO CI main 3333333: the push's runs were cancelled and the newest commit started none\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
		if got := elapsed(f); got != 3120 {
			t.Errorf("ended %d s on, want 3120", got)
		}
	})

	t.Run("a TERM during a pause stops the wait at once, the pause with it", func(t *testing.T) {
		f := onFake(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.OnSleep = func(_ time.Duration, n int) {
			if n == 2 {
				cancel()
			}
		}
		c, out := ciWait(ctx, f, func(string, int64) (runList, bool) { return runsOf(t, going), true }, stays)
		if how := c.follow(45); how != stopped || out.Len() != 0 {
			t.Fatalf("got %d %q, want stopped and nothing said", how, out.String())
		}
		if got := elapsed(f); got != 60 {
			t.Errorf("stopped %d s on, want 60: its second pause cut short", got)
		}
	})

	t.Run("MAIN_CI_LOOK sets the pause", func(t *testing.T) {
		f := onFake(t)
		t.Setenv("MAIN_CI_LOOK", "0.5")
		c, _ := ciWait(context.Background(), f, none, stays)
		c.since = start.Unix() - 299
		waitFor(c)
		if got, want := f.Slept(), pauses(2, 500*time.Millisecond); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
	})
}

// What the check suites of a commit, as gh api --paginate answers the filter on them (a line per page), say of a
// run the list misses: none only when every page was read and has no suite of GitHub Actions.
func TestMaybeRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  proc.Result
		want bool
	}{
		{"no suite of GitHub Actions", proc.Result{Stdout: "false\n"}, false},
		{"one", proc.Result{Stdout: "true\n"}, true},
		{"none on two pages", proc.Result{Stdout: "false\nfalse\n"}, false},
		{"one on the second page", proc.Result{Stdout: "false\ntrue\n"}, true},
		{"a failure", proc.Result{Code: 1, Stderr: "gh: Bad Gateway (HTTP 502)\n"}, true},
		{"a failure on the second page", proc.Result{Code: 1, Stdout: "false\n", Stderr: "gh: Bad Gateway (HTTP 502)\n"}, true},
		{"no answer", proc.Result{}, true},
	} {
		if got := maybeRun(tc.res); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// some is a pull request on which checks can come: a workflow at its head, or a check its base branch requires.
func some() bool { return false }

func TestMergeChecksWait(t *testing.T) {
	t.Run("none reported and none can come: said, no wait", func(t *testing.T) {
		f := onFake(t)
		out := &bytes.Buffer{}
		looks, asked := 0, 0
		_, got := awaitChecks(run.IO{Out: out}, "92", 5, 60, func() (string, int) { looks++; return "", repo.ChecksNone }, func() bool { asked++; return true })
		if got != repo.ChecksNone || looks != 1 || asked != 1 || len(f.Slept()) != 0 {
			t.Errorf("got %d after %d looks, asked %d times, paused %v; want none after 1 look, asked once, no pause", got, looks, asked, f.Slept())
		}
		if got, want := out.String(), "no workflow and no required check on #92: no checks to wait for\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	})

	t.Run("none reported and some can come: asked once, at the first look, then it waits as before", func(t *testing.T) {
		f := onFake(t)
		looks, asked := 0, 0
		_, got := awaitChecks(run.IO{Out: &bytes.Buffer{}}, "92", 5, 60, func() (string, int) {
			looks++
			if looks < 4 {
				return "", repo.ChecksNone
			}
			return "", repo.ChecksGreen
		}, func() bool { asked++; return false })
		if got != repo.ChecksGreen || asked != 1 {
			t.Errorf("got %d, asked %d times; want green, asked once", got, asked)
		}
		if got, want := f.Slept(), pauses(3, 10*time.Second); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
	})

	t.Run("checks reported at the first look: whether none can come is never asked", func(t *testing.T) {
		onFake(t)
		looks, asked := 0, 0
		_, got := awaitChecks(run.IO{Out: &bytes.Buffer{}}, "92", 5, 60, func() (string, int) {
			looks++
			if looks < 3 {
				return "build: QUEUED", repo.ChecksPending
			}
			return "", repo.ChecksGreen
		}, func() bool { asked++; return true })
		if got != repo.ChecksGreen || asked != 0 {
			t.Errorf("got %d, asked %d times; want green, never asked", got, asked)
		}
	})

	t.Run("no checks reported yet: said once, looked at again every 10 seconds until they start", func(t *testing.T) {
		f := onFake(t)
		out := &bytes.Buffer{}
		looks := 0
		bad, got := awaitChecks(run.IO{Out: out}, "92", 5, 60, func() (string, int) {
			looks++
			if looks < 4 {
				return "", repo.ChecksNone
			}
			return "lint: FAILURE", repo.ChecksFailed
		}, some)
		if bad != "lint: FAILURE" || got != repo.ChecksFailed {
			t.Errorf("got %q %d, want the last look's answer", bad, got)
		}
		if got, want := out.String(), "no checks reported on #92 yet: waiting for them to start, up to 5 minutes\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
		if got, want := f.Slept(), pauses(3, 10*time.Second); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
	})

	t.Run("none in 5 minutes: it stops looking, and says it has none", func(t *testing.T) {
		f := onFake(t)
		out := &bytes.Buffer{}
		looks := 0
		_, got := awaitChecks(run.IO{Out: out}, "92", 5, 60, func() (string, int) { looks++; return "", repo.ChecksNone }, some)
		if got != repo.ChecksNone || looks != 31 || elapsed(f) != 300 {
			t.Errorf("got %d after %d looks, %d s on; want none after 31 looks, 300 s on", got, looks, elapsed(f))
		}
		if got, want := out.String(), "no checks reported on #92 yet: waiting for them to start, up to 5 minutes\nno check started on #92 in 5 minutes: it has none\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	})

	t.Run("a wait of 0 minutes: one look", func(t *testing.T) {
		f := onFake(t)
		out := &bytes.Buffer{}
		looks := 0
		_, got := awaitChecks(run.IO{Out: out}, "92", 0, 60, func() (string, int) { looks++; return "", repo.ChecksNone }, some)
		if got != repo.ChecksNone || looks != 1 || len(f.Slept()) != 0 {
			t.Errorf("got %d after %d looks and %v; want none after 1 look and no pause", got, looks, f.Slept())
		}
		if got, want := out.String(), "no check started on #92 in 0 minutes: it has none\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	})

	t.Run("checks still pending: said once, looked at again every 10 seconds until they end", func(t *testing.T) {
		f := onFake(t)
		out := &bytes.Buffer{}
		looks := 0
		bad, got := awaitChecks(run.IO{Out: out}, "92", 5, 60, func() (string, int) {
			looks++
			if looks < 7 {
				return "build: IN_PROGRESS", repo.ChecksPending
			}
			return "", repo.ChecksGreen
		}, some)
		if bad != "" || got != repo.ChecksGreen {
			t.Errorf("got %q %d, want green", bad, got)
		}
		if got, want := out.String(), "checks of #92 still pending: waiting for them to end, up to 60 minutes\n"; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
		if got, want := f.Slept(), pauses(6, 10*time.Second); !slices.Equal(got, want) {
			t.Errorf("paused %v, want %v", got, want)
		}
	})

	t.Run("one fails while others are pending: it stops looking at once", func(t *testing.T) {
		f := onFake(t)
		looks := 0
		bad, got := awaitChecks(run.IO{Out: &bytes.Buffer{}}, "92", 5, 60, func() (string, int) {
			looks++
			if looks < 3 {
				return "build: IN_PROGRESS, lint: QUEUED", repo.ChecksPending
			}
			return "lint: FAILURE", repo.ChecksFailed
		}, some)
		if bad != "lint: FAILURE" || got != repo.ChecksFailed || elapsed(f) != 20 {
			t.Errorf("got %q %d, %d s on; want the failure, 20 s on", bad, got, elapsed(f))
		}
	})

	t.Run("still pending after 60 minutes, from the first look that saw them: it stops looking", func(t *testing.T) {
		f := onFake(t)
		out := &bytes.Buffer{}
		looks := 0
		bad, got := awaitChecks(run.IO{Out: out}, "92", 5, 60, func() (string, int) {
			looks++
			if looks < 4 {
				return "", repo.ChecksNone
			}
			return "build: IN_PROGRESS", repo.ChecksPending
		}, some)
		if bad != "build: IN_PROGRESS" || got != repo.ChecksPending {
			t.Errorf("got %q %d, want the pending ones", bad, got)
		}
		if looks != 3+361 || elapsed(f) != 30+3600 {
			t.Errorf("%d looks, %d s on; want 364 looks, %d s on", looks, elapsed(f), 30+3600)
		}
		if strings.Count(out.String(), "\n") != 2 {
			t.Errorf("said %q, want two lines: none reported, then pending", out.String())
		}
	})

	t.Run("a wait of 0 minutes for pending checks: one look", func(t *testing.T) {
		f := onFake(t)
		looks := 0
		_, got := awaitChecks(run.IO{Out: &bytes.Buffer{}}, "92", 5, 0, func() (string, int) { looks++; return "build: QUEUED", repo.ChecksPending }, some)
		if got != repo.ChecksPending || looks != 1 || len(f.Slept()) != 0 {
			t.Errorf("got %d after %d looks and %v; want pending after 1 look and no pause", got, looks, f.Slept())
		}
	})
}
