package gh

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
)

// fakeGH puts a gh first on PATH that fails with the lines of failures, one per call, then answers ok; it
// writes down each call in calls.
func fakeGH(t *testing.T, failures ...string) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	fails := filepath.Join(dir, "fails")
	if err := os.WriteFile(fails, []byte(strings.Join(failures, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$*" >>"` + calls + `"
line=$(head -1 "` + fails + `")
if [ -n "$line" ]; then
	sed 1d "` + fails + `" >"` + fails + `.t" && mv "` + fails + `.t" "` + fails + `"
	echo "$line" >&2
	exit 1
fi
echo ok
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REST_WAITS", "")
	t.Setenv("AGAIN_WAITS", "")
	return calls
}

// callsIn are the calls written down in calls.
func callsIn(t *testing.T, calls string) []string {
	t.Helper()
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestRestTriesAgain(t *testing.T) {
	cases := []struct {
		name     string
		failures []string
		code     int
		out      string
		err      string
		tries    int
		waits    []time.Duration
	}{
		{"a first 5xx answer: tried again 5 seconds on, the second try's answer", []string{"gh: Server Error (HTTP 502)"}, 0, "ok\n", "", 2, []time.Duration{5 * time.Second}},
		{"a connection that fails: tried again too", []string{"error connecting to api.github.com", `Post "https://api.github.com/repos/test/repo/issues/42/comments": dial tcp: connect: connection refused`}, 0, "ok\n", "", 3, []time.Duration{5 * time.Second, 15 * time.Second}},
		{"three 5xx answers: 3 tries, 5 and 15 seconds apart, then the last error", []string{"gh: Server Error (HTTP 500)", "gh: HTTP 502", "gh: Service Unavailable (HTTP 503)"}, 1, "", "gh: Service Unavailable (HTTP 503)\n", 3, []time.Duration{5 * time.Second, 15 * time.Second}},
		{"a 4xx answer: not tried again", []string{"gh: Validation Failed (HTTP 422)"}, 1, "", "gh: Validation Failed (HTTP 422)\n", 1, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := fakeGH(t, c.failures...)
			f := clock.NewFake(time.Unix(0, 0))
			defer clock.Use(f)()
			r := Rest(t.TempDir(), "repos/test/repo/issues/42/comments", "-F", "body=@x")
			if r.Code != c.code || r.Stdout != c.out || r.Stderr != c.err {
				t.Errorf("got %d %q %q, want %d %q %q", r.Code, r.Stdout, r.Stderr, c.code, c.out, c.err)
			}
			got := callsIn(t, calls)
			if len(got) != c.tries {
				t.Errorf("%d tries, want %d", len(got), c.tries)
			}
			for _, call := range got {
				if call != "api repos/test/repo/issues/42/comments -F body=@x" {
					t.Errorf("call %q, want the same every try", call)
				}
			}
			if !slices.Equal(f.Slept(), c.waits) {
				t.Errorf("waited %v, want %v", f.Slept(), c.waits)
			}
		})
	}
}

func TestRestWaits(t *testing.T) {
	fakeGH(t, "gh: HTTP 502", "gh: HTTP 502")
	t.Setenv("REST_WAITS", "0 0.5")
	f := clock.NewFake(time.Unix(0, 0))
	defer clock.Use(f)()
	Rest(t.TempDir(), "x")
	if want := []time.Duration{0, 500 * time.Millisecond}; !slices.Equal(f.Slept(), want) {
		t.Errorf("waited %v, want %v (REST_WAITS)", f.Slept(), want)
	}
}

// somethingWrong is GraphQL's own failure, as gh prints it.
const somethingWrong = "GraphQL: Something went wrong while executing your query on 2026-12-10T17:04:00Z. Please include `BB98:12E037:387F1BE:54C2238:6B1ADBAB` when reporting this issue."

func TestAgainTriesAgain(t *testing.T) {
	ten := 10 * time.Second
	cases := []struct {
		name     string
		failures []string
		code     int
		out      string
		err      string
		tries    int
		waits    []time.Duration
	}{
		{"GraphQL's failure twice: tried again 10 seconds apart, the third try's answer", []string{somethingWrong, somethingWrong}, 0, "ok\n", "", 3, []time.Duration{ten, ten}},
		{"a 5xx answer and a connection that fails: tried again too", []string{"HTTP 502: Bad Gateway", "error connecting to api.github.com"}, 0, "ok\n", "", 3, []time.Duration{ten, ten}},
		{"four failures: tried again 3 times, then the last error, its output kept", []string{somethingWrong, somethingWrong, "gh: HTTP 502", somethingWrong}, 1, "", somethingWrong + "\n", 4, []time.Duration{ten, ten, ten}},
		{"an error that is not transient: not tried again", []string{"GraphQL: Could not resolve to an Issue with the number of 9. (repository.issue)"}, 1, "", "GraphQL: Could not resolve to an Issue with the number of 9. (repository.issue)\n", 1, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := fakeGH(t, c.failures...)
			f := clock.NewFake(time.Unix(0, 0))
			defer clock.Use(f)()
			r := Again(t.TempDir(), nil, "issue", "develop", "42", "--list")
			if r.Code != c.code || r.Stdout != c.out || r.Stderr != c.err {
				t.Errorf("got %d %q %q, want %d %q %q", r.Code, r.Stdout, r.Stderr, c.code, c.out, c.err)
			}
			got := callsIn(t, calls)
			if len(got) != c.tries {
				t.Errorf("%d tries, want %d", len(got), c.tries)
			}
			for _, call := range got {
				if call != "issue develop 42 --list" {
					t.Errorf("call %q, want the same every try", call)
				}
			}
			if !slices.Equal(f.Slept(), c.waits) {
				t.Errorf("waited %v, want %v", f.Slept(), c.waits)
			}
		})
	}
}

// A call that makes something is tried again only when undone, asked after each wait, says it did not land.
func TestAgainUndone(t *testing.T) {
	const bad = "HTTP 502: Bad Gateway"
	cases := []struct {
		name     string
		failures []string
		undone   []bool
		code     int
		tries    int
	}{
		{"it did not land: tried again, the second try's answer", []string{bad}, []bool{true}, 0, 2},
		{"it landed, or it cannot be told: not tried again, the failed try's answer", []string{bad}, []bool{false}, 1, 1},
		{"it did not land, then it did: tried once again only", []string{bad, bad}, []bool{true, false}, 1, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := fakeGH(t, c.failures...)
			f := clock.NewFake(time.Unix(0, 0))
			defer clock.Use(f)()
			asked := 0
			r := Again(t.TempDir(), func() bool {
				asked++
				if len(f.Slept()) != asked {
					t.Errorf("asked after %d waits, want after each one", len(f.Slept()))
				}
				return c.undone[asked-1]
			}, "issue", "develop", "42", "--base", "main")
			if r.Code != c.code {
				t.Errorf("exit %d, want %d", r.Code, c.code)
			}
			if got := len(callsIn(t, calls)); got != c.tries {
				t.Errorf("%d tries, want %d", got, c.tries)
			}
			if asked != len(c.undone) {
				t.Errorf("undone asked %d times, want %d", asked, len(c.undone))
			}
		})
	}
}

func TestAgainWaits(t *testing.T) {
	fakeGH(t, "gh: HTTP 502", "gh: HTTP 502")
	t.Setenv("AGAIN_WAITS", "0 0.5 1")
	f := clock.NewFake(time.Unix(0, 0))
	defer clock.Use(f)()
	Again(t.TempDir(), nil, "x")
	if want := []time.Duration{0, 500 * time.Millisecond}; !slices.Equal(f.Slept(), want) {
		t.Errorf("waited %v, want %v (AGAIN_WAITS)", f.Slept(), want)
	}
}

func TestTransient(t *testing.T) {
	for stderr, want := range map[string]bool{
		"gh: Server Error (HTTP 500)":                                        true,
		"HTTP 502: Bad Gateway":                                              true,
		"error connecting to api.github.com":                                 true,
		`Get "https://api.github.com/user": net/http: TLS handshake timeout`: true,
		somethingWrong: true,
		"gh: Something went wrong while executing your query. Please include `A784:14C1EC` when reporting this issue.": true,
		"gh: Not Found (HTTP 404)":          false,
		"gh: Validation Failed (HTTP 422)":  false,
		"could not resolve to a Repository": false,
		"some text\nerror connecting to x":  true,
	} {
		if got := Transient(stderr); got != want {
			t.Errorf("Transient(%q) = %v, want %v", stderr, got, want)
		}
	}
}

// fakeEnvGH puts a gh first on PATH that prints the repository GH_REPO names in its environment, "none" without
// one.
func fakeEnvGH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\necho \"${GH_REPO:-none}\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REST_WAITS", "")
}

func TestSetRepo(t *testing.T) {
	fakeEnvGH(t)
	t.Setenv("GH_REPO", "someone/else")
	t.Cleanup(func() { SetRepo("") })
	if got := Run(t.TempDir(), "x").Out(); got != "someone/else" {
		t.Errorf("before SetRepo gh got GH_REPO %q, want the inherited one", got)
	}
	SetRepo("test/repo")
	for name, r := range map[string]func() string{
		"Run":   func() string { return Run(t.TempDir(), "x").Out() },
		"RunIn": func() string { return RunIn(t.TempDir(), strings.NewReader(""), "x").Out() },
		"Rest":  func() string { return Rest(t.TempDir(), "x").Out() },
	} {
		if got := r(); got != "test/repo" {
			t.Errorf("%s: gh got GH_REPO %q, want the repository set", name, got)
		}
	}
	if got := os.Getenv("GH_REPO"); got != "someone/else" {
		t.Errorf("this process's GH_REPO is %q, want it left as it was", got)
	}
	if got := Env([]string{"A=1", "GH_REPO=someone/else"}); !slices.Equal(got, []string{"A=1", "GH_REPO=test/repo"}) {
		t.Errorf("Env gave %q, want GH_REPO replaced and the rest kept", got)
	}
}

func TestEnvWithoutRepo(t *testing.T) {
	SetRepo("")
	if got := Env(nil); got != nil {
		t.Errorf("Env(nil) with no repository set gave %q, want nil: this process's environment", got)
	}
	if got := Env([]string{"A=1"}); !slices.Equal(got, []string{"A=1"}) {
		t.Errorf("Env gave %q, want the environment as it is", got)
	}
}

// A comment with files attached goes through gh issue comment, or gh pr comment on a pull request, run in the
// caller's folder (the files' paths are relative to it), the body on its input; the comment's link is its output.
func TestCommentAttaches(t *testing.T) {
	dir := t.TempDir()
	calls, input := filepath.Join(dir, "calls"), filepath.Join(dir, "input")
	script := `#!/bin/sh
case "$*" in
"pr view 7 -R test/repo --json number") echo '{"number":7}'; exit 0 ;;
"pr view "*) exit 1 ;;
esac
echo "$(pwd) $*" >>"` + calls + `"
cat >"` + input + `"
echo "https://github.com/test/repo/issues/$3#issuecomment-1"
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	work := t.TempDir()
	for _, c := range []struct{ n, want string }{
		{"42", work + " issue comment 42 -R test/repo --body-file - --attach ./a.png#before --attach b.mp4"},
		{"7", work + " pr comment 7 -R test/repo --body-file - --attach ./a.png#before --attach b.mp4"},
	} {
		r := Comment(work, "test/repo", c.n, "the note\n\n<!-- team · dev #42 -->\n", []string{"./a.png#before", "b.mp4"})
		if !r.OK() || r.Out() != "https://github.com/test/repo/issues/"+c.n+"#issuecomment-1" {
			t.Errorf("#%s: got %d %q %q", c.n, r.Code, r.Stdout, r.Stderr)
		}
		if got := callsIn(t, calls); got[len(got)-1] != c.want {
			t.Errorf("#%s: called %q, want %q", c.n, got[len(got)-1], c.want)
		}
		if b, err := os.ReadFile(input); err != nil || string(b) != "the note\n\n<!-- team · dev #42 -->\n" {
			t.Errorf("#%s: its input %q (%v)", c.n, b, err)
		}
	}
}
