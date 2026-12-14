package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// aSession is a team session's folder with those files, in a state folder of the test's own.
func aSession(t *testing.T, files map[string]string) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id := "22222222-0000-0000-0000-000000000042"
	if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(state.File(id, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func linksOf(cs []wakeComment) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.link)
	}
	return strings.Join(out, " ")
}

// What stops the commands: the GitHub comments past the lines a wake read, neither carried by a request nor
// answered on GitHub, as the hooks module counts them.
func TestUnreadComments(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"none: no wake", map[string]string{"role": "dev\n"}, ""},
		{"a comment no wake read", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tstop\thttps://x/42#c1\n"}, "https://x/42#c1"},
		{"past the lines a wake read", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tone\thttps://x/42#c1\n101\tqa #42 on #42\ttwo\thttps://x/42#c2\n", "wake-read": "1\n"}, "https://x/42#c2"},
		{"every line read", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tone\thttps://x/42#c1\n", "wake-read": "1\n"}, ""},
		{"a count past the end, as after wake was emptied, counts none read", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tone\thttps://x/42#c1\n", "wake-read": "5\n"}, "https://x/42#c1"},
		{"the main checkout freed is no comment", map[string]string{"role": "dev\n", "wake": "100\tcheckout\tthe main checkout is free\t\n"}, ""},
		{"carried by a request: read", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tone\thttps://x/42#c1\n", "carried": "150\ttech lead on #42\thttps://x/42#c1\t100\n"}, ""},
		{"its note waiting for a request: not read", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tone\thttps://x/42#c1\n", "carried": "0\ttech lead on #42\thttps://x/42#c1\t100\n"}, "https://x/42#c1"},
		{"someone else's, answered on its thread after it", map[string]string{"role": "dev\n", "wake": "100\tqa #42 on #42\tfail\thttps://x/42#c1\n", "commented": "120\t42\tqa\n"}, ""},
		{"someone else's, answered on another thread", map[string]string{"role": "dev\n", "wake": "100\tqa #42 on #42\tfail\thttps://x/42#c1\n", "commented": "120\t43\tqa\n"}, "https://x/42#c1"},
		{"someone else's, written to before it", map[string]string{"role": "dev\n", "wake": "100\tqa #42 on #42\tfail\thttps://x/42#c1\n", "commented": "90\t42\tqa\n"}, "https://x/42#c1"},
		{"the tech lead's, never answered", map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tstop\thttps://x/42#c1\n", "commented": "120\t42\ttech lead\n"}, "https://x/42#c1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := aSession(t, c.files)
			if got := linksOf(unreadComments(id)); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// In a tech lead, an agent's comment is answered only by a write to that agent after it reached the tech lead.
func TestUnreadCommentsTechLead(t *testing.T) {
	id := aSession(t, map[string]string{
		"role":      "tech-lead\n",
		"status":    `{"role":"tech-lead","repo":"test/repo","state":"working"}` + "\n",
		"wake":      "100\tdev #42 on #42\tquestion\thttps://x/42#c1\n100\tdev #43 on #43\tquestion\thttps://x/43#c2\n100\tthe user on #44\tanswer\thttps://x/44#c3\n",
		"commented": "130\t42\tdev #42\n130\t43\tdev #43\n130\t44\t\n",
	})
	seen := filepath.Join(state.RepoDir("test_repo"), "seen")
	if err := os.MkdirAll(filepath.Dir(seen), 0o755); err != nil {
		t.Fatal(err)
	}
	// #42's question reached it before its write to dev #42; #43's after it.
	if err := os.WriteFile(seen, []byte("110\thttps://x/42#c1\n140\thttps://x/43#c2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := linksOf(unreadComments(id)), "https://x/43#c2"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The comments printed are recorded as carried now: a note waiting for its request gets the time, the others are
// added, and the rest of `carried` stays as it was.
func TestMarkCarried(t *testing.T) {
	id := aSession(t, map[string]string{"carried": "0\ttech lead on #42\thttps://x/42#c1\t100\n150\tqa #42 on #42\thttps://x/42#c9\t90\n0\tqa #42 on #42\thttps://x/42#c8\t95\n"})
	markCarried(id, []wakeComment{
		{time: 100, from: "tech lead on #42", link: "https://x/42#c1"},
		{time: 0, from: "the user on #42", link: "https://x/42#c2"},
	}, 200)
	got, _ := os.ReadFile(state.File(id, "carried"))
	want := "200\ttech lead on #42\thttps://x/42#c1\t100\n150\tqa #42 on #42\thttps://x/42#c9\t90\n0\tqa #42 on #42\thttps://x/42#c8\t95\n200\tthe user on #42\thttps://x/42#c2\t0\n"
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := linksOf(unreadComments(aSessionAgain(t, id, "100\ttech lead on #42\tone\thttps://x/42#c1\n100\tthe user on #42\ttwo\thttps://x/42#c2\n"))); got != "" {
		t.Errorf("printed once, still unread: %q", got)
	}
}

// aSessionAgain writes the session's wake, its other files kept.
func aSessionAgain(t *testing.T, id, wake string) string {
	t.Helper()
	if err := os.WriteFile(state.File(id, "wake"), []byte(wake), 0o644); err != nil {
		t.Fatal(err)
	}
	return id
}

// A printed comment from the one the session waits on ends the wait, as a delivery does; anyone else's, or the
// tech lead's written before the wait, leaves it.
func TestEndWait(t *testing.T) {
	tl := wakeComment{time: 100, from: "tech lead on #42", author: "tech lead", issue: "42", link: "https://x/42#c1"}
	qa := wakeComment{time: 100, from: "qa #42 on #42", author: "qa #42", issue: "42", link: "https://x/42#c2"}
	for _, c := range []struct {
		name, role, status string
		printed            []wakeComment
		want               string
	}{
		{"waiting on the tech lead, its answer", "dev", `{"state":"others","detail":"waits for tech lead","since":50,"waits_on":"tech lead"}`, []wakeComment{tl},
			`{"state":"working","detail":"answered by tech lead","since":200}`},
		{"a wait the turn's end puts back, its answer", "dev", `{"state":"working","detail":"testing","since":40,"waits_on":"tech lead","resume_to":{"state":"others","detail":"waits for tech lead","since":50}}`, []wakeComment{tl},
			`{"state":"working","detail":"answered by tech lead","since":200}`},
		{"someone else's", "dev", `{"state":"others","detail":"waits for tech lead","since":50,"waits_on":"tech lead"}`, []wakeComment{qa},
			`{"state":"others","detail":"waits for tech lead","since":50,"waits_on":"tech lead"}`},
		{"the tech lead's written before the wait", "dev", `{"state":"others","detail":"waits for tech lead","since":150,"waits_on":"tech lead"}`, []wakeComment{tl},
			`{"state":"others","detail":"waits for tech lead","since":150,"waits_on":"tech lead"}`},
		{"working, waiting on nobody", "dev", `{"state":"working","detail":"testing","since":50}`, []wakeComment{tl},
			`{"state":"working","detail":"testing","since":50}`},
		{"done", "dev", `{"state":"done","detail":"over","since":50,"waits_on":"tech lead","resume_to":{"state":"others","since":50}}`, []wakeComment{tl},
			`{"state":"done","detail":"over","since":50,"waits_on":"tech lead","resume_to":{"state":"others","since":50}}`},
		{"a tech lead that asked the user in its chat, the user's", "tech-lead", `{"state":"you","detail":"asks","since":50}`, []wakeComment{{time: 100, from: "the user on #42", author: "the user", issue: "42", link: "https://x/42#c3"}},
			`{"state":"working","detail":"answered by the user","since":200}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := aSession(t, map[string]string{"status": c.status + "\n"})
			endWait(id, c.role, c.printed, 200)
			if got := strings.TrimSpace(string(must(os.ReadFile(state.File(id, "status"))))); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// The command stops once on what the session has not read, printing it, and goes on when run again; outside a
// team session it goes on.
func TestStopOnUnread(t *testing.T) {
	defer clock.Use(clock.NewFake(time.Unix(200, 0)))()
	id := aSession(t, map[string]string{"role": "dev\n", "wake": "100\ttech lead on #42\tdo not push\thttps://x/42#c1\n"})
	var out bytes.Buffer
	io := run.IO{Out: &out, Err: &out}
	if err := stopOnUnread(io, "", "NOT PUSHED", "team push 42"); err != nil {
		t.Errorf("outside a session: %v", err)
	}
	if err := stopOnUnread(io, "33333333-0000-0000-0000-000000000000", "NOT PUSHED", "team push 42"); err != nil {
		t.Errorf("a session outside the team: %v", err)
	}
	err := stopOnUnread(io, id, "NOT PUSHED", "team push 42")
	if run.Code(err) != 1 {
		t.Fatalf("status %d, want 1", run.Code(err))
	}
	want := "NOT PUSHED: comments written to you that you have not read yet:\ntech lead on #42: do not push (https://x/42#c1)\nRead them, and run team push 42 again if it still stands.\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
	if got := string(must(os.ReadFile(state.File(id, "carried")))); got != "200\ttech lead on #42\thttps://x/42#c1\t100\n" {
		t.Errorf("carried: %q", got)
	}
	if err := stopOnUnread(io, id, "NOT PUSHED", "team push 42"); err != nil {
		t.Errorf("run again: %v", err)
	}
}
