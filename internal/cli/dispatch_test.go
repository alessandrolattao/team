package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/state"
)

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

// A dead session has ended only when the agent list, read whole, of the account it runs on and the folder it runs
// in has no job of it: of a session on another account or in another folder that list tells nothing.
func TestEnded(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "/home/u/.claude-acme")
	r := &repo.Repo{Root: "/src/repo", Worktrees: "/src/repo.worktrees"}
	r.SetListing(nil)
	c := &cycle{r: r}
	session := func(id, cwd, config string) string {
		for name, value := range map[string]string{"cwd": cwd, "config": config} {
			if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(state.File(id, name), []byte(value+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	for _, x := range []struct {
		name, id, job string
		want          bool
	}{
		{"in a worktree beside the main checkout, unlisted", session("a", "/src/repo.worktrees/42-x", "/home/u/.claude-acme"), "", true},
		{"in an older worktree under it", session("b", "/src/repo/.claude/worktrees/42-x", "/home/u/.claude-acme"), "", true},
		{"in the main checkout", session("c", "/src/repo", "/home/u/.claude-acme"), "", true},
		{"still listed", session("d", "/src/repo", "/home/u/.claude-acme"), "job1", false},
		{"on another account", session("e", "/src/repo", ""), "", false},
		{"in another folder", session("f", filepath.Join("/elsewhere", "42-x"), "/home/u/.claude-acme"), "", false},
	} {
		if got := c.ended(x.id, x.job); got != x.want {
			t.Errorf("%s: ended %v, want %v", x.name, got, x.want)
		}
	}
}

// The cause a comment gives for a permission is the tool alone, never what it asks: the command line, file path or
// URL stays in the local detail. With no tool recorded, the permission alone.
func TestCauseOf(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(state.Dir("a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.File("a", "permission"), []byte("Bash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ id, detail, want string }{
		{"a", "waits for a permission: curl -H 'Authorization: Bearer x' https://example.com", "waits for a permission: Bash"},
		{"b", "waits for a permission: /home/u/.ssh/config", "waits for a permission"},
		{"a", "silent for 20m with nothing to wait for", "silent for 20m with nothing to wait for"},
		{"a", "session ended", "session ended"},
		{"a", "context limit reached: the compaction failed (no summary)", "context limit reached: the compaction failed (no summary)"},
	} {
		if got := causeOf(c.id, c.detail); got != c.want {
			t.Errorf("causeOf(%s, %q) = %q, want %q", c.id, c.detail, got, c.want)
		}
	}
}
