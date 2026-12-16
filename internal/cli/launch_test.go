package cli

import "testing"

// sessionSettings, the --settings a session starts with, give it its repository's GH_REPO and the start's own PATH
// in env, as Claude Code's settings spell it.
func TestSessionSettings(t *testing.T) {
	if got, want := sessionSettings("test/repo", "/home/u/.bun/bin:/usr/bin"), `{"env":{"GH_REPO":"test/repo","PATH":"/home/u/.bun/bin:/usr/bin"}}`; got != want {
		t.Errorf("sessionSettings = %s, want %s", got, want)
	}
}
