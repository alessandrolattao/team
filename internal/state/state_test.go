package state

import (
	"os"
	"testing"

	"github.com/alessandrolattao/team/internal/ojson"
)

// What is set for a session already removed, or one outside the team, leaves nothing behind: only team role
// makes a session's folder.
func TestSetNeverMakesAFolder(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const ghost = "99999999-0000-0000-0000-000000000099"
	Set(ghost, "stuck", "session stopped")
	StatusSet(ghost, func(o *ojson.Object) { o.Set("waits_on", "tech lead") })
	SetStage(ghost, "testing")
	if _, err := os.Stat(Dir(ghost)); !os.IsNotExist(err) {
		t.Errorf("a folder for %s: %v", ghost, err)
	}
}

// Done is final: a state set after it leaves the session done.
func TestSetKeepsDone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id = "11111111-0000-0000-0000-000000000001"
	if err := os.MkdirAll(Dir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	Set(id, "done", "pushed")
	Set(id, "working", "a comment after")
	if got := Field(id, "state") + " " + Field(id, "detail"); got != "done pushed" {
		t.Errorf("got %q, want done pushed", got)
	}
}

// A stage is set beside the state, which it leaves as it was.
func TestSetStageKeepsTheState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id = "11111111-0000-0000-0000-000000000002"
	if err := os.MkdirAll(Dir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	Set(id, "others", "waits for the code review on #42")
	since := Field(id, "since")
	SetStage(id, "code review")
	if got := Field(id, "stage") + " | " + Field(id, "state") + " | " + Field(id, "since"); got != "code review | others | "+since {
		t.Errorf("got %q", got)
	}
}
