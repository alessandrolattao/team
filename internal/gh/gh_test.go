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

func TestTransient(t *testing.T) {
	for stderr, want := range map[string]bool{
		"gh: Server Error (HTTP 500)":                                        true,
		"HTTP 502: Bad Gateway":                                              true,
		"error connecting to api.github.com":                                 true,
		`Get "https://api.github.com/user": net/http: TLS handshake timeout`: true,
		"gh: Not Found (HTTP 404)":                                           false,
		"gh: Validation Failed (HTTP 422)":                                   false,
		"could not resolve to a Repository":                                  false,
		"some text\nerror connecting to x":                                   true,
	} {
		if got := Transient(stderr); got != want {
			t.Errorf("Transient(%q) = %v, want %v", stderr, got, want)
		}
	}
}
