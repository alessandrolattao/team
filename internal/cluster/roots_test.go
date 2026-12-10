package cluster

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The path kept per repository: the last one announced, a tech lead's first.
func TestKeep(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	heard := func(peerID string, after time.Duration, repos ...RepoLoad) Seen {
		return Seen{At: at.Add(after), Presence: Presence{Peer: peerID, Repos: repos}}
	}
	kept := map[string]Kept{}
	Keep(kept, []Seen{
		heard("P2", 2*time.Second, RepoLoad{Repo: "acme/api", Root: "/src/dev-api"}),
		heard("P1", time.Second, RepoLoad{Repo: "acme/api", Root: "/src/api", TechLead: true}, RepoLoad{Repo: "acme/web", Root: "relative"}),
		heard("P3", 3*time.Second, RepoLoad{Repo: "acme/web", Root: "/src/web"}),
	})
	want := map[string]Kept{"acme/api": {Root: "/src/api", TechLead: true}, "acme/web": {Root: "/src/web"}}
	if len(kept) != 2 || kept["acme/api"] != want["acme/api"] || kept["acme/web"] != want["acme/web"] {
		t.Fatalf("kept %v, want %v", kept, want)
	}
	// A tech lead's newer path replaces it; a path with no tech lead then does not.
	Keep(kept, []Seen{
		heard("P4", 5*time.Second, RepoLoad{Repo: "acme/api", Root: "/elsewhere"}),
		heard("P1", 4*time.Second, RepoLoad{Repo: "acme/api", Root: "/src/api2", TechLead: true}),
	})
	if got := kept["acme/api"]; got != (Kept{Root: "/src/api2", TechLead: true}) {
		t.Fatalf("after a tech lead's move: %v", got)
	}
	if got := Roots(kept); got["acme/api"] != "/src/api2" || got["acme/web"] != "/src/web" {
		t.Fatalf("roots %v", got)
	}
	if RootOf(Roots(kept), "ACME/Web") != "/src/web" || RootOf(Roots(kept), "acme/none") != "" {
		t.Fatal("RootOf whatever the case")
	}
}

func TestHostable(t *testing.T) {
	dir := t.TempDir()
	checkout := filepath.Join(dir, "checkout")
	full := filepath.Join(dir, "full")
	empty := filepath.Join(dir, "empty")
	locked := filepath.Join(dir, "locked")
	file := filepath.Join(dir, "file")
	for _, d := range []string{filepath.Join(checkout, ".git"), full, empty, locked} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(full, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	for _, c := range []struct {
		root string
		ok   bool
		why  string
	}{
		{checkout, true, ""},
		{empty, true, ""},
		{filepath.Join(dir, "new", "deeper", "repo"), true, ""},
		{full, false, "is there and is not a checkout"},
		{file, false, "is not a folder"},
		{filepath.Join(file, "repo"), false, "is not a folder"},
		{filepath.Join(locked, "repo"), false, "cannot be written"},
		{"relative/repo", false, "is not an absolute path"},
	} {
		ok, why := Hostable(c.root)
		if os.Geteuid() == 0 && strings.Contains(c.why, "cannot be written") {
			continue // root writes anywhere
		}
		if ok != c.ok || !strings.Contains(why, c.why) {
			t.Errorf("Hostable(%s) = %v %q, want %v %q", c.root, ok, why, c.ok, c.why)
		}
	}
}

// Eligible for a repository: on, its account ready there (the one its own accounts file lists for the owner, else
// its tech lead's, else its default one), and its checkout there or its known path one it can host.
func TestEligible(t *testing.T) {
	m := machine("a", "P1", 0, 0, 0)
	m.Accounts = []Account{
		{Hash: "d", Default: true, Folder: "~/.claude", Ready: true},
		{Hash: "x", Folder: "~/.claude-acme", Ready: false, Owners: []string{"acme"}},
		{Folder: "~/.claude-gone", Missing: true, Owners: []string{"gone"}},
	}
	for _, c := range []struct {
		repo, root string
		want       bool
	}{
		{"test/repo", "", true},            // its checkout there
		{"other/repo", "", false},          // no path known, no checkout there
		{"other/repo", "/src/other", true}, // a path it can host
		{"acme/api", "/src/acme", false},   // its listed account not ready
		{"ACME/api", "/src/acme", false},   // whatever the owner's case
		{"gone/api", "/src/gone", false},   // its listed account's folder missing
	} {
		if got := Eligible(m, c.repo, c.root); got != c.want {
			t.Errorf("Eligible(%s, %q) = %v, want %v", c.repo, c.root, got, c.want)
		}
	}
	m.CannotHost = []string{"other/repo"}
	if Eligible(m, "other/repo", "/src/other") {
		t.Error("a repository whose path it cannot host")
	}
	m.Accounts[1].Ready = true
	if !Eligible(m, "acme/api", "/src/acme") {
		t.Error("its listed account ready")
	}
	m.Status = Paused
	if Eligible(m, "test/repo", "") {
		t.Error("a paused machine")
	}
	// A machine of an older version names no folder: its account counts as ready unless its window ran out.
	old := machine("old", "P2", 0, 0, 0)
	if !Eligible(old, "acme/api", "/src/acme") {
		t.Error("an older machine's default account")
	}
	old.Accounts[0].H5 = Window{Outcome: "limit_reached"}
	if Eligible(old, "acme/api", "/src/acme") {
		t.Error("an older machine whose window ran out")
	}
	m.Accounts = nil
	m.Status = On
	if Eligible(m, "test/repo", "") {
		t.Error("a machine that announces no account")
	}
}

// The scheduler places a listed owner's issue only where its account is ready, and waits when none is.
func TestPlaceOnTheMachineWhereTheAccountIsReady(t *testing.T) {
	ready := machine("ready", "P2", 90, 90, 3)
	ready.Accounts = []Account{{Hash: "d", Default: true, Folder: "~/.claude", Ready: true}, {Folder: "~/.claude-acme", Ready: true, Owners: []string{"acme"}}}
	idle := machine("idle", "P1", 0, 0, 0)
	idle.Accounts = []Account{{Hash: "d", Default: true, Folder: "~/.claude", Ready: true}, {Folder: "~/.claude-acme", Missing: true, Owners: []string{"acme"}}}
	roots := map[string]string{"acme/api": "/src/acme-api"}
	placed, _ := Place([]Issue{{Repo: "acme/api", Number: "5"}, {Repo: "test/repo", Number: "6"}}, []Seen{idle, ready}, roots, nil, time.Time{})
	if got := where(placed); !slices.Equal(got, []string{"5@ready", "6@idle"}) {
		t.Fatalf("placed %v", got)
	}
	placed, waiting := Place([]Issue{{Repo: "acme/api", Number: "5"}}, []Seen{idle}, roots, nil, time.Time{})
	if len(placed) != 0 || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("with no machine where it is ready: placed %v waiting %v", where(placed), numbers(waiting))
	}
	// Forced on a machine where it is not ready, it waits too.
	placed, waiting = Place([]Issue{{Repo: "acme/api", Number: "5", On: "idle"}}, []Seen{idle, ready}, roots, nil, time.Time{})
	if len(placed) != 0 || !slices.Equal(numbers(waiting), []string{"5"}) {
		t.Fatalf("forced where it is not ready: placed %v waiting %v", where(placed), numbers(waiting))
	}
}
