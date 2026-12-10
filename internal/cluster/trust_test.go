package cluster

import (
	"strings"
	"testing"
)

func TestCheckoutRoot(t *testing.T) {
	for _, c := range []struct {
		own      string
		techLead bool
		known    string
		want     string
	}{
		{own: "/src/own", techLead: true, known: "/src/known", want: "/src/own"},
		{own: "/src/own", known: "/src/known", want: "/src/known"},
		{own: "/src/own", want: "/src/own"},
		{known: "/src/known", want: "/src/known"},
		{techLead: true, known: "/src/known", want: "/src/known"},
		{want: ""},
	} {
		if got := CheckoutRoot(c.own, c.techLead, c.known); got != c.want {
			t.Errorf("CheckoutRoot(%q, %v, %q) = %q, want %q", c.own, c.techLead, c.known, got, c.want)
		}
	}
}

// The main checkout a machine starts a developer in, from its presence: its tech lead's checkout there, else the
// known path, whatever the case of the repository's name, else its own checkout.
func TestRootThere(t *testing.T) {
	roots := map[string]string{"Acme/Widgets": "/src/widgets"}
	lead := Presence{Repos: []RepoLoad{{Repo: "acme/widgets", TechLead: true, Root: "/home/x/widgets"}}}
	dev := Presence{Repos: []RepoLoad{{Repo: "acme/widgets", Root: "/home/x/widgets"}}}
	for _, c := range []struct {
		name  string
		p     Presence
		roots map[string]string
		want  string
	}{
		{"its tech lead there", lead, roots, "/home/x/widgets"},
		{"a session there, the path known", dev, roots, "/src/widgets"},
		{"a session there, no path known", dev, nil, "/home/x/widgets"},
		{"nothing of it there", Presence{}, roots, "/src/widgets"},
		{"nothing known", Presence{}, nil, ""},
	} {
		if got := c.p.RootThere("acme/widgets", c.roots); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTrustCommand(t *testing.T) {
	const clone = "[ -d /src/widgets ] || git clone git@github.com:acme/widgets.git /src/widgets; cd /src/widgets && "
	for _, c := range []struct {
		name string
		a    *Account
		want string
	}{
		{"the default account", &Account{Default: true, Folder: "~/.claude"}, clone + "claude"},
		{"another account", &Account{Folder: "~/.claude-acme"}, clone + "CLAUDE_CONFIG_DIR=~/.claude-acme claude"},
		{"no account known", nil, clone + "claude"},
	} {
		if got := TrustCommand("acme/widgets", "/src/widgets", c.a); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
	// A value with another character is quoted, a single quote of it too; a folder keeps its ~/ outside the quotes.
	got := TrustCommand("acme/widgets", "/Users/x/My Projects/it's", &Account{Folder: "~/claude accounts/acme"})
	want := `[ -d '/Users/x/My Projects/it'\''s' ] || git clone git@github.com:acme/widgets.git '/Users/x/My Projects/it'\''s'; ` +
		`cd '/Users/x/My Projects/it'\''s' && CLAUDE_CONFIG_DIR=~/'claude accounts/acme' claude`
	if got != want {
		t.Errorf("quoted:\n%s\nwant\n%s", got, want)
	}
	if got := TrustCommand("acme/widgets", "/src/widgets", &Account{Folder: "/opt/claude $HOME"}); !strings.HasSuffix(got, "CLAUDE_CONFIG_DIR='/opt/claude $HOME' claude") {
		t.Errorf("an absolute folder, quoted whole: %s", got)
	}
}

func TestTrusts(t *testing.T) {
	p := Presence{Untrusted: []string{"Acme/Widgets"}}
	if p.Trusts("acme/widgets") || !p.Trusts("acme/other") {
		t.Fatalf("Trusts: widgets %v, other %v", p.Trusts("acme/widgets"), p.Trusts("acme/other"))
	}
}
