package cli

import "testing"

// A note holds an issue's technical decisions when its first non-empty line, as the dispatcher reads it, starts
// with the heading: team note's nudge and the dispatcher's targets tell it the same way.
func TestHoldsDecisions(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"the heading first", "## Technical decisions\n- use the users table\n", true},
		{"empty lines before it", "\n\n## Technical decisions\n- x\n", true},
		{"written with carriage returns", "\r\n## Technical decisions\r\n- x\r\n", true},
		{"a heading that goes on", "## Technical decisions (updated)\n", true},
		{"any other note", "Tried: e2e green\n", false},
		{"the heading further down", "Found it.\n\n## Technical decisions\n", false},
		{"another heading", "## Decisions\n", false},
		{"nothing", "", false},
	} {
		if got := holdsDecisions(firstNonEmpty(c.body)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
