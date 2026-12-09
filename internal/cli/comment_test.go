package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/run"
)

// How a comment names its recipient, from what team comment is given.
func TestRecipientAddress(t *testing.T) {
	for to, want := range map[string]string{
		"you":                     "@tester",
		"tech lead":               "tech lead",
		"dev":                     "dev #42",
		"review":                  "review #42",
		"qa":                      "qa #42",
		"dev #7":                  "dev #7",
		"qa #7":                   "qa #7",
		"tech lead of other/repo": "tech lead of other/repo",
	} {
		if got := recipientAddress(to, "42", "tester"); got != want {
			t.Errorf("recipientAddress(%q) = %q, want %q", to, got, want)
		}
	}
}

// A comment's header reads back as it was written, for every sender and recipient of the team: the dispatcher
// routes the comment by it.
func TestHeaderReadsBack(t *testing.T) {
	for _, c := range []struct{ from, to string }{
		{"dev #42", "tech lead"},
		{"tech lead", "@tester"},
		{"tech lead", "dev #42"},
		{"review #42", "tech lead"},
		{"qa #42", "dev #42"},
		{"spike flaky ci", "tech lead"},
		{"tech lead of test/repo", "tech lead"},
		{"tech lead", "tech lead of other/repo"},
		{"team", "tech lead"},
	} {
		for _, fyi := range []bool{false, true} {
			h := headerOf(c.from, c.to, fyi)
			m := commentHeader.FindStringSubmatch(h)
			if m == nil || m[1] != c.from || m[2] != c.to || (m[3] != "") != fyi {
				t.Errorf("%q read back as %q, want %q → %q, fyi %v", h, m, c.from, c.to, fyi)
			}
		}
	}
	if got := headerOf("dev #42", "tech lead", true); got != "**dev #42 → tech lead** · fyi" {
		t.Errorf("got %q", got)
	}
	for _, line := range []string{"**dev #42 → tech lead** fyi", "dev #42 → tech lead", "**dev #42 tech lead**", "**dispatcher · host** takes #46"} {
		if commentHeader.MatchString(line) {
			t.Errorf("%q read as a header", line)
		}
	}
}

// Who team comment writes to, and how it is called: refused with the usage before anything is read or written.
func TestCommentArguments(t *testing.T) {
	const usage = `usage: team comment <issue-or-pr> <you|"tech lead"|dev|review|qa|"dev #<n>"|"review #<n>"|"qa #<n>"|"tech lead of <owner/name>"> [--fyi] [--repo <owner/name>] <<'EOF' ... EOF`
	cases := []struct {
		args []string
		said string
	}{
		{[]string{"42"}, usage},
		{[]string{}, usage},
		{[]string{"42", "manager"}, "unknown recipient 'manager'\n" + usage},
		{[]string{"42", "dev#7"}, "unknown recipient 'dev#7'\n" + usage},
		{[]string{"42", "dev #x"}, "unknown recipient 'dev #x'\n" + usage},
		{[]string{"42", "Tech lead"}, "unknown recipient 'Tech lead'\n" + usage},
		{[]string{"42", "tech lead", "qa"}, "one issue or pull request and one recipient: 'qa' is one too many\n" + usage},
		{[]string{"42", "tech lead", "--loud"}, "unknown option '--loud'\n" + usage},
		{[]string{"42", "tech lead", "--repo"}, "team comment: owner/name of the other repository"},
	}
	for _, c := range cases {
		var out, errs bytes.Buffer
		err := comment(run.IO{Cwd: t.TempDir(), In: strings.NewReader("x"), Out: &out, Err: &errs}, c.args)
		if code := run.Code(err); code != 2 || out.Len() != 0 || strings.TrimSuffix(errs.String(), "\n") != c.said {
			t.Errorf("%q: exit %d, out %q, said %q; want exit 2, nothing out, %q", c.args, code, out.String(), errs.String(), c.said)
		}
	}
}
