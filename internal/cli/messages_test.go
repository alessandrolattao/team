package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/run"
)

// inUTC runs the test with the local time zone UTC, as team messages shows its times in it.
func inUTC(t *testing.T) {
	t.Helper()
	was := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = was })
}

// Who writes to whom, and the text shown, from what the reading lists of a comment: the team's header, a take,
// a note, or its author.
func TestMessageLine(t *testing.T) {
	inUTC(t)
	at := time.Date(2026, 12, 10, 14, 3, 5, 0, time.UTC).Unix()
	link := "https://github.com/test/repo/issues/42#issuecomment-7"
	for _, c := range []struct {
		name                         string
		author, signed, first, other string
		want                         string
	}{
		{"a team message", "tester", "", "**dev #42 → tech lead**", "Which port?", "dev #42 → tech lead · Which port?"},
		{"one that asks no answer", "tester", "", "**tech lead → dev #42** · fyi", "Noted.", "tech lead → dev #42 · fyi · Noted."},
		{"to the user", "tester", "", "**tech lead → @tester**", "Your call.", "tech lead → @tester · Your call."},
		{"from another repository's tech lead", "tester", "tech lead of other/repo", "**tech lead of other/repo → tech lead**", "Hello.", "tech lead of other/repo → tech lead · Hello."},
		{"a note for the record", "tester", "tech lead", "## Technical decisions", "### Decided with the user", "tech lead (note) · ## Technical decisions"},
		{"a note signed elsewhere", "tester", "tech lead of other/repo", "Found it.", "", "tech lead of other/repo (note) · Found it."},
		{"a take", "tester", "", "**dispatcher · box-a** takes #42", "A developer starts on box-a.", "dispatcher · box-a takes #42"},
		{"a release", "tester", "", "**tech lead** releases #42", "takeover", "tech lead releases #42"},
		{"the user, with no header", "tester", "", "Looks good to me.", "", "tester · Looks good to me."},
		{"someone else", "someone", "", "+1", "", "someone · +1"},
		{"a header that is none", "tester", "", "**dev #42 tech lead**", "x", "tester · **dev #42 tech lead**"},
	} {
		signed := c.signed
		if signed == "" {
			signed = "-"
		}
		m := messageOf("test/repo", []string{"7", "1796911385", c.author, "42", link, signed, c.first, c.other})
		m.At = at
		want := "2026-12-10 14:03:05 · test/repo#42 · " + c.want + " · " + link
		if got := m.line(); got != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
	}
}

// A row of the listing reads into its message, and back from messages.jsonl the same.
func TestMessageOfRow(t *testing.T) {
	m := messageOf("test/repo", []string{"9", "1796911385", "tester", "50", "https://x/50#9", "-", "**qa #42 → dev #42**", "Fails."})
	want := message{ID: "9", At: 1796911385, Repo: "test/repo", Issue: "50", Author: "tester", Link: "https://x/50#9", First: "**qa #42 → dev #42**", Second: "Fails."}
	if m != want {
		t.Errorf("got %+v, want %+v", m, want)
	}
	if signed := messageOf("test/repo", []string{"9", "1", "tester", "50", "l", "dev #42", "a", ""}).Signed; signed != "dev #42" {
		t.Errorf("signed %q", signed)
	}
}

// --since: a duration, Go's or in days, or a date, local unless it gives its zone; anything else is refused.
func TestSinceOf(t *testing.T) {
	inUTC(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for s, want := range map[string]time.Time{
		"2h":                        now.Add(-2 * time.Hour),
		"90m":                       now.Add(-90 * time.Minute),
		"1h30m":                     now.Add(-90 * time.Minute),
		"3d":                        now.Add(-72 * time.Hour),
		"0d":                        now,
		"0":                         now,
		"2026-12-09":                time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC),
		"2026-12-09 14:00":          time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC),
		"2026-12-09T14:00":          time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC),
		"2026-12-09 14:00:05":       time.Date(2026, 12, 9, 14, 0, 5, 0, time.UTC),
		"2026-12-09T14:00:05Z":      time.Date(2026, 12, 9, 14, 0, 5, 0, time.UTC),
		"2026-12-09T14:00:05+02:00": time.Date(2026, 12, 9, 12, 0, 5, 0, time.UTC),
	} {
		got, ok := sinceOf(s, now)
		if !ok || !got.Equal(want) {
			t.Errorf("%q: %v %v, want %v", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "d", "-2h", "-3d", "+3d", "+2h", "3 d", "2days", "yesterday", "2026-13-01", "12/09/2026", "2026-12-09 14", "h"} {
		if got, ok := sinceOf(s, now); ok {
			t.Errorf("%q taken as %v", s, got)
		}
	}
}

// A nudge of the daemon's log, sent or got, as team messages shows it; any other line of the log is not one, and
// --repo keeps only its repository's.
func TestNudgeOfLog(t *testing.T) {
	inUTC(t)
	for _, c := range []struct{ line, only, want string }{
		{"2026-12-10 14:03:07 nudge for tech lead of test/repo#75 to box-e: box-e reads the comments of test/repo", "",
			"2026-12-10 14:03:07 · nudge · tech lead of test/repo#75 to box-e: box-e reads the comments of test/repo"},
		{"2026-12-10 14:03:08 nudge for test/repo#75 from box-d: box-e reads the comments of test/repo", "Test/Repo",
			"2026-12-10 14:03:08 · nudge · test/repo#75 from box-d: box-e reads the comments of test/repo"},
		{"2026-12-10 14:03:09 nudge for dev #75, review #75 of test/repo#75: no machine on has them", "test/repo",
			"2026-12-10 14:03:09 · nudge · dev #75, review #75 of test/repo#75: no machine on has them"},
		{"2026-12-10 14:03:09 nudge for tech lead of other/repo#3 here: no session of other/repo on box-a: nothing to read", "test/repo", ""},
		{"2026-12-10 14:03:10 test/repo: team dispatch exited 1", "", ""},
		{"2026-12-10 14:03:10 presence not announced: nudge for nothing", "", ""},
		{"nudge for test/repo#75 from box-d: x", "", ""},
	} {
		n, ok := nudgeOfLog(c.line, c.only)
		if got := n.line; !ok && got != "" || ok != (c.want != "") || got != c.want {
			t.Errorf("%q (%q): %v %q, want %q", c.line, c.only, ok, got, c.want)
		}
	}
	n, _ := nudgeOfLog("2026-12-10 14:03:07 nudge for test/repo#1 from x: y", "")
	if !n.at.Equal(time.Date(2026, 12, 10, 14, 3, 7, 0, time.UTC)) {
		t.Errorf("at %v", n.at)
	}
}

// How team messages is called: refused with the usage before anything is read.
func TestMessagesArguments(t *testing.T) {
	for _, c := range []struct {
		args []string
		said string
	}{
		{[]string{"--loud"}, "unknown argument '--loud'\n" + messagesUsage},
		{[]string{"test/repo"}, "unknown argument 'test/repo'\n" + messagesUsage},
		{[]string{"--repo"}, "team messages: owner/name of the repository"},
		{[]string{"--repo", "repo"}, "'repo' is not a repository: owner/name\n" + messagesUsage},
		{[]string{"--since"}, "team messages: from when: a duration (2h, 3d) or a date"},
		{[]string{"--since", "yesterday"}, "--since 'yesterday': neither a duration (2h, 90m, 3d) nor a date (2026-12-09, 2026-12-09 14:00)\n" + messagesUsage},
		{[]string{"-f", "--since", "2h"}, "-f prints what the daemon reads from now on: no --since with it\n" + messagesUsage},
	} {
		var out, errs bytes.Buffer
		err := messages(run.IO{Cwd: t.TempDir(), In: strings.NewReader(""), Out: &out, Err: &errs}, c.args)
		if code := run.Code(err); code != 2 || out.Len() != 0 || strings.TrimSuffix(errs.String(), "\n") != c.said {
			t.Errorf("%q: exit %d, out %q, said %q; want exit 2, nothing out, %q", c.args, code, out.String(), errs.String(), c.said)
		}
	}
}

// A tail reads only what is added after it opened, each line once it is whole, and a file put in its place from
// after the last line it read.
func TestTail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	add := func(s string) {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	replace := func(s string) {
		if err := os.WriteFile(p+".tmp", []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			t.Fatal(err)
		}
	}
	read := func(tl *tail, want ...string) {
		t.Helper()
		if got := tl.read(); !slices.Equal(got, want) {
			t.Errorf("read %q, want %q", got, want)
		}
	}

	none := openTail(p)
	defer none.close()
	read(none)
	add("a\nb\n")
	read(none, "a", "b")

	tl := openTail(p)
	defer tl.close()
	read(tl)
	add("c\nd")
	read(tl, "c")
	add("\ne\n")
	read(tl, "d", "e")
	// The daemon starts and cuts the file to its last lines, then appends one more.
	replace("c\nd\ne\nf\n")
	read(tl, "f")
	read(none, "c", "d", "e", "f")
	// A file put in its place without the last line read: read whole.
	replace("x\ny\n")
	read(tl, "x", "y")
	// The same file emptied, then written again.
	if err := os.Truncate(p, 0); err != nil {
		t.Fatal(err)
	}
	add("z\n")
	read(tl, "z")
	// A line seen twice: read from after its last time.
	replace("z\nq\nz\nw\n")
	read(tl, "w")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	read(tl)
	add("again\n")
	read(tl, "again")
}

// The messages and the nudges in order: by time, within a second the messages by their comment's id, then the
// nudges as they were logged.
func TestInOrder(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	all := []shown{
		{at: at.Add(time.Second), id: 3, line: "later"},
		{at: at, line: "nudge one"},
		{at: at, id: 100, line: "comment 100"},
		{at: at, line: "nudge two"},
		{at: at, id: 99, line: "comment 99"},
		{at: at.Add(-time.Second), line: "earlier nudge"},
	}
	inOrder(all)
	var got []string
	for _, s := range all {
		got = append(got, s.line)
	}
	if want := []string{"earlier nudge", "comment 99", "comment 100", "nudge one", "nudge two", "later"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
