package cli

import (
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
