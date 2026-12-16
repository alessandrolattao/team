package cli

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/state"
)

// The workspace trust is read where Claude Code keeps it: projects["<root>"].hasTrustDialogAccepted, true and on
// that exact root; a trusted parent folder is not it.
func TestTrustsIn(t *testing.T) {
	const text = `{"numStartups": 3, "projects": {
		"/src": {"hasTrustDialogAccepted": true},
		"/src/widgets": {"hasTrustDialogAccepted": true, "allowedTools": []},
		"/src/gadgets": {"hasTrustDialogAccepted": false},
		"/src/gizmos": {"allowedTools": []},
		"/src/odd": "not an object"}}`
	for root, want := range map[string]bool{
		"/src/widgets":  true,
		"/src/gadgets":  false,
		"/src/gizmos":   false,
		"/src/odd":      false,
		"/src/sprocket": false,
	} {
		if got := trustsIn([]byte(text), root); got != want {
			t.Errorf("trustsIn(%s) = %v, want %v", root, got, want)
		}
	}
	if trustsIn(nil, "/src/widgets") || trustsIn([]byte("{"), "/src/widgets") {
		t.Error("a file missing or not valid gives no trust")
	}
}

// The default account's .claude.json is in the home; another account's in its folder.
func TestClaudeJSON(t *testing.T) {
	t.Setenv("HOME", "/home/x")
	if got := claudeJSON(""); got != "/home/x/.claude.json" {
		t.Errorf("the default account: %s", got)
	}
	if got := claudeJSON("/home/x/.claude-acme"); got != "/home/x/.claude-acme/.claude.json" {
		t.Errorf("another account: %s", got)
	}
}

// For each repository with a session here or a known path: no checkout at its main checkout here, or no trust on
// it for the account its developers start on here, lists it, with why.
func TestUntrustedOf(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", filepath.Join(dir, "home"))
	checkout := func(name string) string {
		root := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		return root
	}
	widgets, gadgets, gizmos, lead := checkout("widgets"), checkout("gadgets"), checkout("gizmos"), checkout("lead")
	acme := filepath.Join(dir, "home", ".claude-acme")
	files := map[string]string{
		filepath.Join(dir, "home", ".claude.json"): `{"projects": {"` + gizmos + `": {"hasTrustDialogAccepted": true}, "` +
			lead + `": {"hasTrustDialogAccepted": true}, "` + widgets + `": {"hasTrustDialogAccepted": true}}}`,
		filepath.Join(acme, ".claude.json"): `{"projects": {"` + gadgets + `": {"hasTrustDialogAccepted": true}}}`,
	}
	var reads []string
	read := func(file string) []byte {
		reads = append(reads, file)
		if text, ok := files[file]; ok {
			return []byte(text)
		}
		return nil
	}
	m := accounts.Map{"acme": "~/.claude-acme"}
	repos := map[string]*localRepo{
		// Its tech lead here, in a checkout of its own: that one, on the default account, trusted.
		"solo/lead": {full: "solo/lead", root: lead, techLead: true},
		// A developer here: the known path, on the account the file lists, which trusts another checkout only.
		"acme/widgets": {full: "acme/widgets", root: widgets, config: acme},
	}
	known := map[string]string{
		"acme/widgets": widgets,
		"acme/gadgets": gadgets,                       // the account the file lists trusts it
		"solo/gizmos":  gizmos,                        // the default account trusts it
		"solo/away":    filepath.Join(dir, "nowhere"), // no checkout here
		"solo/lead":    filepath.Join(dir, "elsewhere"),
	}
	got := untrustedOf(repos, known, m, read)
	want := map[string]string{
		"acme/widgets": "no workspace trust on " + widgets + " for the account ~/.claude-acme",
		"solo/away":    "no checkout of it at " + filepath.Join(dir, "nowhere"),
	}
	if !maps.Equal(got, want) {
		t.Errorf("untrustedOf =\n%v\nwant\n%v", got, want)
	}
	slices.Sort(reads)
	if !slices.Equal(slices.Compact(reads), reads) {
		t.Errorf("each file read once: %v", reads)
	}
}

// A repository whose path this machine cannot host is listed among those only, not among those without workspace
// trust too: there is nothing to trust until its path is a checkout.
func TestPresenceOfCannotHost(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	p := presenceOf("box-a", nil, nil, nil, []string{"acme/widgets", "Solo/Away"}, []string{"acme/gadgets", "acme/widgets", "solo/away"})
	if !slices.Equal(p.CannotHost, []string{"acme/widgets", "Solo/Away"}) || !slices.Equal(p.Untrusted, []string{"acme/gadgets"}) {
		t.Errorf("cannot_host %v, untrusted %v", p.CannotHost, p.Untrusted)
	}
}

// The presence carries the machine's GPU use and VRAM when it has a GPU that can be read, its use alone for an
// Intel GPU, which has no video memory of its own, and neither field at all when it has none: a reader then shows
// no GPU, as for a machine on an older plugin.
func TestPresenceOfGPU(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no nvidia-smi
	drm := t.TempDir()
	t.Setenv("TEAM_DRM", drm)
	encoded := func() string {
		b, err := json.Marshal(presenceOf("box-a", nil, nil, nil, nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := encoded(); strings.Contains(got, `"gpu"`) || strings.Contains(got, `"vram"`) {
		t.Errorf("no GPU: %s", got)
	}
	dev := filepath.Join(drm, "card0", "device")
	if err := os.MkdirAll(dev, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"gpu_busy_percent": "0\n", "mem_info_vram_used": "1073741824\n", "mem_info_vram_total": "4294967296\n"} {
		if err := os.WriteFile(filepath.Join(dev, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := encoded(); !strings.Contains(got, `"gpu":0,"vram":25,`) {
		t.Errorf("an AMD card, idle: %s", got)
	}
	// An Intel card alone: its use from the second reading on, and no VRAM, as it has no video memory of its own.
	f := clock.NewFake(time.Unix(1_800_000_000, 0))
	t.Cleanup(clock.Use(f))
	drm = t.TempDir()
	t.Setenv("TEAM_DRM", drm)
	gt := filepath.Join(drm, "card0", "gt", "gt0")
	if err := os.MkdirAll(gt, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, idle := range []string{"1000", "8500"} {
		if err := os.WriteFile(filepath.Join(gt, "rc6_residency_ms"), []byte(idle+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := encoded()
		switch {
		case i == 0 && (strings.Contains(got, `"gpu"`) || strings.Contains(got, `"vram"`)):
			t.Errorf("an Intel card, its first reading: %s", got)
		case i == 1 && (!strings.Contains(got, `"gpu":25,`) || strings.Contains(got, `"vram"`)):
			t.Errorf("an Intel card, 7.5 s of 10 in RC6: %s", got)
		}
		f.Advance(10 * time.Second)
	}
}

// Under a machine, each repository it lists without workspace trust, with the command that gives it, for the
// account it starts that repository's developers on, at the main checkout it starts them in.
func TestNoTrustOf(t *testing.T) {
	p := cluster.Presence{
		Accounts:  []cluster.Account{{Hash: "d", Default: true, Folder: "~/.claude"}, {Hash: "w", Folder: "~/.claude-acme", Owners: []string{"acme"}}},
		Repos:     []cluster.RepoLoad{{Repo: "solo/lead", TechLead: true, Account: "d", Root: "/home/x/lead"}},
		Untrusted: []string{"acme/widgets", "solo/lead", "solo/unknown"},
	}
	roots := map[string]string{"acme/widgets": "/src/widgets", "solo/lead": "/src/lead"}
	got := noTrustOf(p, roots)
	want := []noTrust{
		{Repo: "acme/widgets", Command: "[ -d /src/widgets ] || git clone git@github.com:acme/widgets.git /src/widgets; cd /src/widgets && CLAUDE_CONFIG_DIR=~/.claude-acme claude"},
		{Repo: "solo/lead", Command: "[ -d /home/x/lead ] || git clone git@github.com:solo/lead.git /home/x/lead; cd /home/x/lead && claude"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("noTrustOf =\n%v\nwant\n%v", got, want)
	}
}

// The presence lists every session not done of a repository, live or not: a dead one (no heartbeat, no process in
// its account's agent list) marked dead, so it is no load; a stuck one with its detail, any other without.
func TestPresenceOfListsEverySessionNotDone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	f := clock.NewFake(time.Unix(1_800_000_000, 0))
	t.Cleanup(clock.Use(f))
	write := func(id, status string, alive bool) {
		t.Helper()
		if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(state.File(id, "status"), []byte(status+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if alive {
			if err := os.WriteFile(state.File(id, "alive"), []byte("1800000000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("live-dev", `{"role":"dev","repo":"acme/api","issue":42,"state":"working","detail":"at work","stage":"testing","since":1799999000}`, true)
	write("ended-dev", `{"role":"dev","repo":"acme/api","issue":57,"state":"stuck","detail":"session ended","stage":"in progress","since":1799990000}`, false)
	write("asking-qa", `{"role":"qa","repo":"acme/api","issue":42,"state":"stuck","detail":"waits for a permission: rm x","stage":"QA"}`, false)
	running, _ := repo.Agents(`[{"id":"q1","sessionId":"asking-qa","status":"waiting","state":"blocked"}]`)
	repos := map[string]*localRepo{"acme/api": {full: "acme/api", root: "/src/api", sessions: []string{"live-dev", "ended-dev", "asking-qa"}}}
	p := presenceOf("box-a", repos, map[string][]*ojson.Object{"": running}, nil, nil, nil)
	got, err := json.Marshal(p.Repos[0].Sessions)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"role":"dev","issue":"42","state":"working","stage":"testing","since":1799999000},` +
		`{"role":"dev","issue":"57","state":"stuck","stage":"in progress","since":1799990000,"detail":"session ended","dead":true},` +
		`{"role":"qa","issue":"42","state":"stuck","stage":"QA","detail":"waits for a permission: rm x"}]`
	if string(got) != want {
		t.Errorf("sessions =\n%s\nwant\n%s", got, want)
	}
	if n := p.Live(); n != 2 {
		t.Errorf("Live() = %d, want 2", n)
	}
}
