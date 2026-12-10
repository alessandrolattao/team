package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alessandrolattao/team/internal/accounts"
)

// The last good accounts file: a valid one read is kept on disk, one that is not valid leaves it as it was, and
// it is there again after a restart; none is known before a valid one was ever read.
func TestGoodAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.good.json")
	g := loadGoodAccounts(path)
	if g.known || len(g.m) != 0 {
		t.Fatalf("none kept yet: %+v", g)
	}
	if err := g.take(nil, true, errors.New("not valid")); err != nil || g.known {
		t.Fatalf("a file that is not valid, with none known: %+v %v", g, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("written with nothing valid read")
	}
	if err := g.take(accounts.Map{"acme": "~/.claude-acme"}, true, nil); err != nil || !g.known || g.m["acme"] != "~/.claude-acme" {
		t.Fatalf("a valid one: %+v %v", g, err)
	}
	if err := g.take(nil, true, errors.New("not valid")); err != nil || g.m["acme"] != "~/.claude-acme" {
		t.Fatalf("not valid after a good one: %+v %v", g, err)
	}
	again := loadGoodAccounts(path)
	if !again.known || again.m["acme"] != "~/.claude-acme" || len(again.m) != 1 {
		t.Fatalf("after a restart: %+v", again)
	}
	// No accounts file lists no owner, but is no good one: the one kept goes, and a file that is not valid after it
	// finds none.
	if err := g.take(accounts.Map{}, false, nil); err != nil || g.known || len(g.m) != 0 {
		t.Fatalf("no file: %+v %v", g, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the good one kept after the file went")
	}
	if err := g.take(nil, true, errors.New("not valid")); err != nil || g.known || loadGoodAccounts(path).known {
		t.Fatalf("not valid after no file: %+v %v", g, err)
	}
	if err := g.take(accounts.Map{}, false, nil); err != nil {
		t.Fatalf("no file, with none kept: %v", err)
	}
	// An empty file that is there is a good one, listing no owner.
	if err := g.take(accounts.Map{}, true, nil); err != nil || !g.known || !loadGoodAccounts(path).known {
		t.Fatalf("an empty file: %+v %v", g, err)
	}
	if err := os.WriteFile(path, []byte(`{"acme": "relative"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if loadGoodAccounts(path).known {
		t.Fatal("a kept file that is not valid is no good one")
	}
}

// An assignment reads its account again, whatever the last cycle read; and a machine that knows no good accounts
// file starts nothing.
func TestRunAssignmentChecksTheAccountNow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("HOME", filepath.Join(dir, "home"))
	if err := os.MkdirAll(filepath.Join(dir, "home", ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	stubs := map[string]string{
		"claude":    "#!/bin/sh\n[ \"$1\" = auth ] && { echo '{\"loggedIn\": false}'; exit 1; }\nexit 0\n",
		"clessidra": "#!/bin/sh\nexit 1\n",
	}
	for name, script := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The last cycle read the default account ready; it is logged out since.
	d := &daemonState{name: "box-a", accts: accounts.Map{}, roots: map[string]string{},
		states: []accountState{{config: "", name: accounts.DefaultName, status: accounts.Status{Ready: true}}}}
	ans := d.runAssignment(assignment{Repo: "test/repo", Issue: "5"})
	if ans.OK || ans.Text != "the account ~/.claude is not ready on box-a: not logged in" {
		t.Fatalf("logged out since the last cycle: %+v", ans)
	}
	d.blocked = "the accounts file is not valid"
	ans = d.runAssignment(assignment{Repo: "test/repo", Issue: "5"})
	if ans.OK || ans.Text != "box-a starts nothing: the accounts file is not valid" {
		t.Fatalf("no good accounts file known: %+v", ans)
	}
}

// A nudge on a machine that knows no good accounts file has nothing read: reading starts sessions.
func TestReadNowStartsNothingWhileBlocked(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	d := &daemonState{name: "box-a", accts: accounts.Map{}, roots: map[string]string{}, blocked: "the accounts file is not valid"}
	if ans := d.readNow("test/repo"); ans.OK || ans.Text != "box-a starts nothing: the accounts file is not valid" {
		t.Fatalf("%+v", ans)
	}
}

// What the daemon makes of each read of the accounts file, and what its log says, once per change.
func TestAccountsRead(t *testing.T) {
	bad := errors.New("unexpected end of JSON input")
	for _, c := range []struct {
		name               string
		there              bool
		err                error
		known              bool
		was                string
		why, blocked, line string
	}{
		{name: "valid, as before", there: true},
		{name: "no file, as before"},
		{name: "valid again", there: true, was: "x", line: "f is used again"},
		{name: "gone after one not valid", was: "x", line: "f is gone: no owner is listed"},
		{name: "not valid, a good one known", there: true, err: bad, known: true,
			why: bad.Error(), line: "f is not used, the last good one stays: " + bad.Error()},
		{name: "not valid again, a good one known", there: true, err: bad, known: true, was: bad.Error(), why: bad.Error()},
		{name: "not valid, none known", there: true, err: bad, why: bad.Error(),
			blocked: "f is not valid, and no good one is known here: " + bad.Error(),
			line:    "box-a starts nothing until it is valid: f is not valid, and no good one is known here: " + bad.Error()},
		{name: "not valid again, none known", there: true, err: bad, was: bad.Error(), why: bad.Error(),
			blocked: "f is not valid, and no good one is known here: " + bad.Error()},
	} {
		why, blocked, line := accountsRead("f", "box-a", c.there, c.err, c.known, c.was)
		if why != c.why || blocked != c.blocked || line != c.line {
			t.Errorf("%s: %q %q %q, want %q %q %q", c.name, why, blocked, line, c.why, c.blocked, c.line)
		}
	}
}
