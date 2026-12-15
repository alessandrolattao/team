package cli

import "testing"

// sessionSettings, the --settings a session starts with, give it its repository's GH_REPO in env, as Claude
// Code's settings spell it.
func TestSessionSettings(t *testing.T) {
	if got, want := sessionSettings("test/repo"), `{"env":{"GH_REPO":"test/repo"}}`; got != want {
		t.Errorf("sessionSettings = %s, want %s", got, want)
	}
}
