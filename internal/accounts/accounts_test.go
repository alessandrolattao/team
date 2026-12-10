package accounts

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	m, err := Parse([]byte(`{"acme": "~/.claude-acme", "Other": "/srv/claude-other", "me": "~/.claude"}`))
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := m.Of("ACME"); !ok || f != "~/.claude-acme" {
		t.Fatalf("an owner whatever its case: %q %v", f, ok)
	}
	if _, ok := m.Of("nobody"); ok {
		t.Fatal("an owner not listed")
	}
	for _, bad := range []string{`not json`, `[]`, `null`, `{"acme": 3}`, `{"acme": "claude-acme"}`, `{"": "~/x"}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s is not a valid accounts file", bad)
		}
	}
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if m, err := Read(); err != nil || len(m) != 0 {
		t.Fatalf("no file lists no owner: %v %v", m, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "team"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "team", "accounts.json"), []byte(`{"acme": "~/.claude-acme"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(); err == nil {
		t.Fatal("a file that is not valid JSON is an error")
	}
}

func TestNames(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	for _, c := range []struct{ config, name, folder string }{
		{"", "~/.claude", "/home/u/.claude"},
		{"/home/u/.claude-acme", "~/.claude-acme", "/home/u/.claude-acme"},
		{"/srv/claude", "/srv/claude", "/srv/claude"},
	} {
		if got := Name(c.config); got != c.name {
			t.Errorf("Name(%q) = %q, want %q", c.config, got, c.name)
		}
		if got := Folder(c.config); got != c.folder {
			t.Errorf("Folder(%q) = %q, want %q", c.config, got, c.folder)
		}
	}
	// The default account's folder starts a session with no CLAUDE_CONFIG_DIR, written either way.
	for _, f := range []string{"~/.claude", "/home/u/.claude", "~/.claude/"} {
		if got := Config(f); got != "" {
			t.Errorf("Config(%q) = %q, want the default account", f, got)
		}
	}
	if got := Config("~/.claude-acme"); got != "/home/u/.claude-acme" {
		t.Errorf("Config(~/.claude-acme) = %q", got)
	}
	m := Map{"acme": "~/.claude-acme", "acme-labs": "/home/u/.claude-acme", "me": "~/.claude"}
	if got := m.Owners("~/.claude-acme"); !slices.Equal(got, []string{"acme", "acme-labs"}) {
		t.Errorf("owners of ~/.claude-acme: %v", got)
	}
	if got := m.Configs(); !slices.Equal(got, []string{"", "/home/u/.claude-acme"}) {
		t.Errorf("configs: %v", got)
	}
}

// The account a session starts on: the listed owner's, always; else its tech lead's on the machine; else the
// default one.
func TestChoose(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	m := Map{"acme": "~/.claude-acme"}
	for _, c := range []struct {
		repo, techLead string
		hasTechLead    bool
		want           string
	}{
		{"acme/api", "/home/u/.claude-work", true, "/home/u/.claude-acme"},
		{"Acme/api", "", false, "/home/u/.claude-acme"},
		{"other/api", "/home/u/.claude-work", true, "/home/u/.claude-work"},
		{"other/api", "", true, ""},
		{"other/api", "", false, ""},
	} {
		if got := Choose(m, c.repo, c.techLead, c.hasTechLead); got != c.want {
			t.Errorf("Choose(%s, tech lead %q %v) = %q, want %q", c.repo, c.techLead, c.hasTechLead, got, c.want)
		}
	}
}

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		exists, in, out bool
		resets          string
		want            Status
	}{
		{true, true, false, "", Status{Ready: true}},
		{false, true, false, "", Status{Why: "its folder does not exist"}},
		{true, false, false, "", Status{Why: "not logged in"}},
		{true, true, true, "15:00", Status{Why: "its 5-hour window ran out, until 15:00"}},
		{true, true, true, "", Status{Why: "its 5-hour window ran out"}},
	} {
		if got := Check(c.exists, c.in, c.out, c.resets); got != c.want {
			t.Errorf("Check(%v, %v, %v, %q) = %+v, want %+v", c.exists, c.in, c.out, c.resets, got, c.want)
		}
	}
}
