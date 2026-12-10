package cli

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/messages"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/state"
)

// Which messages travel between the machines and which stay GitHub comments, by the sender's role and issue and
// the recipient's address.
func TestOverP2P(t *testing.T) {
	for _, c := range []struct {
		role, issue, to string
		want            bool
	}{
		{"dev", "42", "tech lead", true},
		{"review", "42", "tech lead", true},
		{"qa", "42", "tech lead", true},
		{"tech-lead", "", "dev #42", true},
		{"tech-lead", "", "review #42", true},
		{"tech-lead", "", "qa #42", true},
		{"review", "42", "dev #42", true},
		{"dev", "42", "review #42", true},
		{"tech-lead", "", "@tester", false},
		{"tech-lead", "", "tech lead of other/repo", false},
		{"qa", "42", "dev #42", false},
		{"dev", "42", "qa #42", false},
		{"review", "42", "dev #7", false},
		{"dev", "42", "review #7", false},
		{"dev", "42", "dev #7", false},
		{"spike", "", "tech lead", false},
		{"", "", "tech lead", false},
		{"", "", "dev #42", false},
	} {
		if got := overP2P(c.role, c.issue, c.to); got != c.want {
			t.Errorf("%s of #%s to %q: over P2P %v, want %v", c.role, c.issue, c.to, got, c.want)
		}
	}
}

// makeSession makes a session's folder as team role leaves it: its role, repository, issue and state.
func makeSession(t *testing.T, id, role, full, issue, now string) {
	t.Helper()
	if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	state.StatusSet(id, func(o *ojson.Object) {
		o.Set("role", role)
		o.Set("repo", full)
		if issue != "" {
			n, _ := strconv.Atoi(issue)
			o.Set("issue", state.Num(int64(n)))
		}
		o.Set("state", now)
	})
}

// The sessions of this machine a message to an address goes to: the tech lead, the live one, else the last known;
// every developer, reviewer or QA agent of the issue not done, live or not; none of another repository.
func TestRecipientsHere(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	makeSession(t, "a-tl-dead", "tech-lead", "acme/a", "", "working")
	makeSession(t, "b-tl-live", "tech-lead", "acme/a", "", "working")
	makeSession(t, "c-dev-7", "dev", "acme/a", "7", "others")
	makeSession(t, "d-dev-7-done", "dev", "acme/a", "7", "done")
	makeSession(t, "e-review-7", "review", "acme/a", "7", "working")
	makeSession(t, "f-dev-7-other", "dev", "acme/other", "7", "working")
	if err := fsx.Write(state.File("b-tl-live", "alive"), strconv.FormatInt(state.Now(), 10)+"\n"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		full, to string
		want     []string
	}{
		{"acme/a", "tech lead", []string{"b-tl-live"}},
		{"acme/a", "dev #7", []string{"c-dev-7"}},
		{"acme/a", "review #7", []string{"e-review-7"}},
		{"acme/a", "qa #7", nil},
		{"acme/other", "tech lead", nil},
		{"acme/other", "dev #7", []string{"f-dev-7-other"}},
		{"acme/a", "spike x", nil},
	} {
		if got := recipientsHere(c.full, c.to, nil); !slices.Equal(got, c.want) {
			t.Errorf("%s %q: %v, want %v", c.full, c.to, got, c.want)
		}
	}
	// With no live one, the last known tech lead.
	if err := os.Remove(state.File("b-tl-live", "alive")); err != nil {
		t.Fatal(err)
	}
	if got := recipientsHere("acme/a", "tech lead", nil); !slices.Equal(got, []string{"a-tl-dead"}) {
		t.Errorf("no tech lead live: %v", got)
	}
}

// A message's wake line, as the cycle writes one for a comment: its time, its sender on its issue, its first
// line, and how it is read whole; never to its sender.
func TestWakeHere(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	makeSession(t, "tl", "tech-lead", "acme/a", "", "working")
	makeSession(t, "dev", "dev", "acme/a", "7", "others")
	d := &daemonState{}
	long := strings.Repeat("x", 250)
	d.wakeHere(messages.Message{ID: "0123456789ab", Repo: "acme/a", Issue: "7", Sender: "dev #7", Recipient: "tech lead", Body: "\nWhich port?\tNow\nmore", Created: 1800000000})
	d.wakeHere(messages.Message{ID: "ba9876543210", Repo: "acme/a", Issue: "7", Sender: "tech lead", Recipient: "dev #7", Body: long, Created: 1800000060})
	if got := fsx.Read(state.File("tl", "wake")); got != "1800000000\tdev #7 on #7\tWhich port? Now\tteam messages 7 · 0123456789ab" {
		t.Errorf("the tech lead's wake: %q", got)
	}
	if got := fsx.Read(state.File("dev", "wake")); got != "1800000060\ttech lead on #7\t"+long[:200]+"\tteam messages 7 · ba9876543210" {
		t.Errorf("the developer's wake: %q", got)
	}
	d.wakeHere(messages.Message{ID: "aaaaaaaaaaaa", Repo: "acme/a", Issue: "7", Sender: "tech lead", Recipient: "tech lead", Body: "x", Created: 1})
	if got := fsx.Lines(state.File("tl", "wake")); len(got) != 1 {
		t.Errorf("a message to its own sender wakes it: %q", got)
	}
}

// What another machine sends is kept only when it reads as a message of the team.
func TestValidMessage(t *testing.T) {
	ok := messages.Message{ID: "0123456789ab", Repo: "acme/a", Issue: "7", Sender: "dev #7", Recipient: "tech lead", Body: "x"}
	if !validMessage(ok) {
		t.Fatal("a message of the team refused")
	}
	for name, change := range map[string]func(*messages.Message){
		"id":        func(m *messages.Message) { m.ID = "../../etc" },
		"repo":      func(m *messages.Message) { m.Repo = "acme" },
		"issue":     func(m *messages.Message) { m.Issue = "7; rm" },
		"recipient": func(m *messages.Message) { m.Recipient = "you" },
		"sender":    func(m *messages.Message) { m.Sender = "spike x" },
	} {
		m := ok
		change(&m)
		if validMessage(m) {
			t.Errorf("a message with a wrong %s kept: %+v", name, m)
		}
	}
}

// The machines' messages of an issue, once each, in the order written; within a second, as each machine kept them.
func TestMergeMessages(t *testing.T) {
	m := func(id string, at int64) messages.Message { return messages.Message{ID: id, Created: at} }
	got := mergeMessages([]messages.Message{m("b", 20), m("c", 20), m("a", 10), m("b", 20), m("d", 15), m("a", 10)})
	var ids []string
	for _, x := range got {
		ids = append(ids, x.ID)
	}
	if want := []string{"a", "d", "b", "c"}; !slices.Equal(ids, want) {
		t.Errorf("merged %v, want %v", ids, want)
	}
}
