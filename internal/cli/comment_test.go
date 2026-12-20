package cli

import (
	"bytes"
	"encoding/json"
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

// A comment's header reads back as it was written, for every sender and recipient of the team: the daemon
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
	const usage = `usage: team comment <issue-or-pr> <you|"tech lead"|dev|review|qa|"dev #<n>"|"review #<n>"|"qa #<n>"|"tech lead of <owner/name>"> [--fyi] [--repo <owner/name>] [--attach '<file>#<alt text>']... <<'EOF' ... EOF`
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
		{[]string{"42", "tech lead", "--attach"}, "team comment: file to attach, '<file>#<alt text>'"},
	}
	for _, c := range cases {
		var out, errs bytes.Buffer
		err := comment(run.IO{Cwd: t.TempDir(), In: strings.NewReader("x"), Out: &out, Err: &errs}, c.args)
		if code := run.Code(err); code != 2 || out.Len() != 0 || strings.TrimSuffix(errs.String(), "\n") != c.said {
			t.Errorf("%q: exit %d, out %q, said %q; want exit 2, nothing out, %q", c.args, code, out.String(), errs.String(), c.said)
		}
	}
}

// Where a developer of an issue runs, as team comment reads it from the machines the daemon answers list with:
// another machine than this, not gone, whose presence has that issue's developer not done, whatever the issue's
// take; none when no machine has one.
func TestDeveloperOn(t *testing.T) {
	var ms []listed
	if err := json.Unmarshal([]byte(`[
	  {"machine": "box-a", "peer": "P1", "status": "on", "here": true,
	   "presence": {"repos": [{"repo": "acme/api", "sessions": [{"role": "dev", "issue": "1", "state": "working"}]}]}},
	  {"machine": "box-b", "peer": "P2", "status": "paused",
	   "presence": {"repos": [
	     {"repo": "acme/web", "sessions": [{"role": "dev", "issue": "42", "state": "working"}]},
	     {"repo": "Acme/API", "sessions": [
	       {"role": "review", "issue": "7", "state": "working"},
	       {"role": "dev", "issue": "9", "state": "done"},
	       {"role": "dev", "issue": "42", "state": "others"}
	     ]}
	   ]}},
	  {"machine": "box-c", "peer": "P3", "status": "gone",
	   "presence": {"repos": [{"repo": "acme/api", "sessions": [{"role": "dev", "issue": "50", "state": "working"}]}]}},
	  {"machine": "box-d", "peer": "P4", "status": "gone"}
	]`), &ms); err != nil {
		t.Fatal(err)
	}
	for issue, want := range map[string]string{
		"42": "box-b", // a paused machine's, the repository named in another case
		"1":  "",      // this machine's: its sessions folder says it
		"7":  "",      // a reviewer is no developer
		"9":  "",      // a done developer runs no longer
		"50": "",      // a gone machine's last presence says nothing of its issues now
		"99": "",
	} {
		if got := developerOn("acme/api", issue, ms); got != want {
			t.Errorf("developerOn(#%s) = %q, want %q", issue, got, want)
		}
	}
}

// What keeps an issue of the queue from being workable, as the line of a comment to its developer says it: first
// whom it is assigned to, when it is not the team's account, then what else keeps it; its decisions only when
// nothing else does.
func TestWhyNotWorkable(t *testing.T) {
	for text, want := range map[string]string{
		`{"assignees":[],"backlog":false,"blockedBy":[],"decisions":null}`:                        "assigned to nobody",
		`{"assignees":["octocat"],"backlog":false,"blockedBy":[],"decisions":null}`:               "assigned to octocat, not to tester",
		`{"assignees":["octocat","hubot"],"backlog":false,"blockedBy":[12],"decisions":null}`:     "assigned to octocat, hubot, not to tester, blocked by #12",
		`{"assignees":["octocat","tester"],"backlog":false,"blockedBy":[],"decisions":false}`:     "no technical decisions from tester",
		`{"assignees":["tester"],"backlog":true,"blockedBy":[],"question":true,"decisions":null}`: "not ready for development, label question",
	} {
		if got := whyNotWorkable(row(t, text), "tester"); got != want {
			t.Errorf("whyNotWorkable(%s) = %q, want %q", text, got, want)
		}
	}
}
