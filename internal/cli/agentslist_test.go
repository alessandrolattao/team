package cli

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/cluster"
)

// The lines of team agents, from the machines the daemon answers list with: each machine's name and status, as
// team cluster list writes it, then its live sessions, one per line, sorted by repository, then by role as the
// board orders them, then by issue; their columns aligned across the machines. A done session is left out, and a
// gone machine shows no session, its last presence's or not.
func TestAgentLines(t *testing.T) {
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.Local)
	ago := func(d time.Duration) string { return strconv.FormatInt(now.Add(-d).Unix(), 10) }
	fixture := `[
	  {"machine": "box-a", "peer": "P1", "status": "on", "since": ` + ago(2*time.Hour) + `, "here": true,
	   "presence": {"machine": "box-a", "state": "on", "repos": [
	     {"repo": "acme/web", "sessions": [
	       {"role": "dev", "issue": "9", "state": "done", "stage": "CI", "since": ` + ago(time.Minute) + `},
	       {"role": "qa", "issue": "7", "state": "you", "stage": "QA", "since": ` + ago(time.Hour) + `}
	     ]},
	     {"repo": "acme/api", "sessions": [
	       {"role": "review", "issue": "42", "state": "others", "stage": "code review", "since": ` + ago(80*time.Minute) + `},
	       {"role": "dev", "issue": "42", "state": "working", "stage": "testing", "since": ` + ago(9*time.Minute) + `},
	       {"role": "tech-lead", "state": "idle", "since": ` + ago(3*time.Hour) + `}
	     ]}
	   ]}},
	  {"machine": "box-b", "peer": "P2", "status": "paused", "since": ` + ago(5*time.Minute) + `,
	   "presence": {"machine": "box-b", "state": "paused", "repos": [
	     {"repo": "acme/api", "sessions": [{"role": "spike", "state": "stuck"}]}
	   ]}},
	  {"machine": "box-c", "peer": "P3", "status": "gone", "since": ` + ago(30*time.Minute) + `,
	   "presence": {"machine": "box-c", "state": "on", "repos": [
	     {"repo": "acme/api", "sessions": [{"role": "dev", "issue": "50", "state": "working", "stage": "in progress"}]}
	   ]}},
	  {"machine": "box-d", "peer": "P4", "status": "gone"}
	]`
	var ms []listed
	if err := json.Unmarshal([]byte(fixture), &ms); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"box-a  on since 13:00",
		"  acme/api  tech lead   idle                               3h",
		"  acme/api  dev #42     working            testing         9m",
		"  acme/api  review #42  waiting on others  code review  1h20m",
		"  acme/web  qa #7       waiting on you     QA              1h",
		"box-b  paused since 14:55",
		"  acme/api  spike       stuck",
		"box-c  gone since 14:30",
		"box-d  gone",
	}
	if got := agentLines(ms, now); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("agentLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The sessions of one role are sorted by their issue as a number, as the board sorts them: #9 before #10. A
// session whose machine announces no state is working, as the board takes it; a machine with no since has none
// in its status, nor a session with no since an age.
func TestAgentLinesIssuesByNumber(t *testing.T) {
	p := cluster.Presence{Repos: []cluster.RepoLoad{{Repo: "acme/api", Sessions: []cluster.Session{
		{Role: "dev", Issue: "10", State: "working"},
		{Role: "dev", Issue: "9"},
	}}}}
	want := []string{
		"box-a  on",
		"  acme/api  dev #9   working",
		"  acme/api  dev #10  working",
	}
	if got := agentLines([]listed{{Machine: "box-a", Status: "on", Presence: &p}}, time.Now()); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("agentLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A stuck session shows what it is stuck on after its stage, a dead one too (its session ended): listed, live or
// not. A session in another state shows no detail, whatever its machine sent.
func TestAgentLinesStuckDetail(t *testing.T) {
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.Local)
	ago := func(d time.Duration) int64 { return now.Add(-d).Unix() }
	p := cluster.Presence{Repos: []cluster.RepoLoad{{Repo: "acme/api", Sessions: []cluster.Session{
		{Role: "tech-lead", State: "idle", Since: ago(3 * time.Hour)},
		{Role: "dev", Issue: "42", State: "working", Stage: "testing", Since: ago(9 * time.Minute), Detail: "at work"},
		{Role: "dev", Issue: "57", State: "stuck", Stage: "in progress", Since: ago(2 * time.Hour), Detail: "session ended", Dead: true},
	}}}}
	want := []string{
		"box-a  on",
		"  acme/api  tech lead  idle                                 3h",
		"  acme/api  dev #42    working  testing                     9m",
		"  acme/api  dev #57    stuck    in progress  session ended  2h",
	}
	if got := agentLines([]listed{{Machine: "box-a", Status: "on", Presence: &p}}, now); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("agentLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
