package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/state"
)

// An agent's question waits until a comment of its addressee, written to it on the same thread after the question,
// answers it: not a note, nor an --fyi less than 60 seconds after the question that the plugin had not shown its
// writer yet, which crossed it.
func TestOpenQuestions(t *testing.T) {
	const asked = "100\t42\ttech lead\thttps://x/42#q1\tWhich table?\n"
	for _, c := range []struct {
		name, questions, wake, seen, want string
	}{
		{"nothing written since", asked, "", "", "Which table?"},
		{"answered", asked, "110\ttech lead on #42\tusers\thttps://x/42#c1\n", "", ""},
		{"an --fyi that crossed it", asked, "118\ttech lead on #42\tFYI\thttps://x/42#c1\tfyi\n", "", "Which table?"},
		{"an --fyi 59 seconds later", asked, "159\ttech lead on #42\tusers\thttps://x/42#c1\tfyi\n", "", "Which table?"},
		{"an --fyi a minute later", asked, "160\ttech lead on #42\tusers\thttps://x/42#c1\tfyi\n", "", ""},
		{"an --fyi after the question was shown", asked, "130\ttech lead on #42\tusers\thttps://x/42#c1\tfyi\n", "110\thttps://x/42#q1\n", ""},
		{"an --fyi before it was", asked, "118\ttech lead on #42\tFYI\thttps://x/42#c1\tfyi\n", "125\thttps://x/42#q1\n", "Which table?"},
		{"another question shown", asked, "118\ttech lead on #42\tFYI\thttps://x/42#c1\tfyi\n", "110\thttps://x/42#q0\n", "Which table?"},
		{"one that crossed it, then an answer", asked, "118\ttech lead on #42\tFYI\thttps://x/42#c1\tfyi\n300\ttech lead on #42\tusers\thttps://x/42#c2\tfyi\n", "", ""},
		{"a note", asked, "300\ttech lead on #42\tfor the record\thttps://x/42#c1\tnote\n", "", "Which table?"},
		{"written before it", asked, "90\ttech lead on #42\tFYI\thttps://x/42#c1\n", "", "Which table?"},
		{"someone else's", asked, "300\tqa #42 on #42\tpassed\thttps://x/42#c1\n", "", "Which table?"},
		{"on another thread", asked, "300\ttech lead on #43\tusers\thttps://x/43#c1\n", "", "Which table?"},
		{"two, one answered", asked + "400\t42\tqa #42\thttps://x/42#q2\tTest again\n", "300\ttech lead on #42\tusers\thttps://x/42#c1\n", "", "Test again"},
		{"none asked", "", "300\ttech lead on #42\tusers\thttps://x/42#c1\n", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := aSession(t, map[string]string{"questions": c.questions, "wake": c.wake, "status": `{"role":"dev","repo":"test/repo"}` + "\n"})
			theSeen(t, c.seen)
			var got []string
			for _, q := range openQuestions(id) {
				got = append(got, q.text)
			}
			if strings.Join(got, " | ") != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// theSeen writes what the plugin showed test/repo's tech lead on this machine.
func theSeen(t *testing.T, text string) {
	t.Helper()
	seen := filepath.Join(state.RepoDir("test_repo"), "seen")
	if err := os.MkdirAll(filepath.Dir(seen), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seen, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// What a command that stops on unread comments prints ends an agent's wait only when it answers the question: one
// that crossed it, or a note, leaves the wait, as a delivery does.
func TestEndWaitOpenQuestion(t *testing.T) {
	const waiting = `{"role":"dev","repo":"test/repo","state":"working","detail":"testing","since":40,"waits_on":"tech lead","resume_to":{"state":"others","detail":"waits for tech lead: Which table?","since":100}}`
	const answered = `{"role":"dev","repo":"test/repo","state":"working","detail":"answered by tech lead","since":400}`
	for _, c := range []struct{ name, wake, want string }{
		{"an --fyi that crossed it", "118\ttech lead on #42\tFYI\thttps://x/42#c1\tfyi\n", waiting},
		{"a note", "300\ttech lead on #42\tfor the record\thttps://x/42#c1\tnote\n", waiting},
		{"an --fyi minutes later", "300\ttech lead on #42\tusers\thttps://x/42#c1\tfyi\n", answered},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := aSession(t, map[string]string{
				"role": "dev\n", "status": waiting + "\n", "wake": c.wake,
				"questions": "100\t42\ttech lead\thttps://x/42#q1\tWhich table?\n",
			})
			endWait(id, "dev", unreadComments(id), 400)
			if got := strings.TrimSpace(string(must(os.ReadFile(state.File(id, "status"))))); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

// A note of the plugin's that an agent is stuck waits for the tech lead only while that agent is stuck: once a
// session of its address is in another state, since the note or after it, it waits no longer. Read from the
// machines' presences, a dead session left out.
func TestStuckNoteOver(t *testing.T) {
	from := "dev #56"
	note := func(text string) *mention { return &mention{time: 1000, from: &from, text: text} }
	stuck := note("Written by the plugin, not by the agent: dev #56 is stuck on box-a, waits for a permission: Bash.")
	var ms []listed
	if err := json.Unmarshal([]byte(`[
	  {"machine": "box-a", "status": "on", "here": true, "presence": {"repos": [{"repo": "acme/api", "sessions": [
	    {"role": "dev", "issue": "56", "state": "working", "since": 1100},
	    {"role": "dev", "issue": "57", "state": "stuck", "since": 1100},
	    {"role": "dev", "issue": "58", "state": "working", "since": 900},
	    {"role": "dev", "issue": "59", "state": "working", "since": 1100, "dead": true},
	    {"role": "qa", "issue": "60", "state": "others", "since": 1000},
	    {"role": "dev", "issue": "65", "state": "you", "since": 1100},
	    {"role": "dev", "issue": "66", "state": "done", "since": 1100}
	  ]}, {"repo": "acme/web", "sessions": [{"role": "dev", "issue": "61", "state": "working", "since": 1100}]}]}},
	  {"machine": "box-b", "status": "on", "presence": {"repos": [{"repo": "Acme/API", "sessions": [{"role": "review", "issue": "62", "state": "working", "since": 1100}]}]}},
	  {"machine": "box-c", "status": "gone", "presence": {"repos": [{"repo": "acme/api", "sessions": [{"role": "dev", "issue": "63", "state": "working", "since": 1100}]}]}}
	]`), &ms); err != nil {
		t.Fatal(err)
	}
	now := statesOf(ms, "acme/api")
	for _, c := range []struct {
		name, from, text string
		over             bool
	}{
		{"its agent works again", "dev #56", "", true},
		{"still stuck", "dev #57", "", false},
		{"in another state since before the note: a presence not read again yet", "dev #58", "", false},
		{"dead", "dev #59", "", false},
		{"waiting, since the second of the note", "qa #60", "", true},
		{"of another repository", "dev #61", "", false},
		{"on another machine", "review #62", "", true},
		{"on a gone machine", "dev #63", "", false},
		{"no session of it anywhere", "dev #64", "", false},
		{"waiting on the user", "dev #65", "", true},
		{"done", "dev #66", "", false},
		{"no stuck note: a question", "dev #56", "Which table?", false},
		{"another agent's note", "dev #56", "Written by the plugin, not by the agent: dev #57 is stuck on box-a, session ended.", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := note(strings.Replace(stuck.text, "dev #56", c.from, 1))
			m.from = &c.from
			if c.text != "" {
				m.text = c.text
			}
			if got := stuckNoteOver(m, now); got != c.over {
				t.Errorf("got %v, want %v", got, c.over)
			}
		})
	}
}
