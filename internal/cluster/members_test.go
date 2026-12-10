package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/alessandrolattao/team/internal/proc"
)

// fakeGists is GitHub's gists API as gh api answers it, for the members list: the gists by id, and the writes
// made.
type fakeGists struct {
	content map[string]string // gist id -> members.json
	writes  int
	// lose, when set, is a write of another machine that lands right after each of ours, n times.
	lose func(content string) string
	n    int
}

func (f *fakeGists) api(args ...string) proc.Result {
	joined := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(joined, "--paginate gists?per_page=100"):
		var out []string
		for id := range f.content {
			out = append(out, "2026-01-0"+id+"T00:00:00Z\t"+id)
		}
		slices.Sort(out)
		return proc.Result{Stdout: strings.Join(out, "\n") + "\n"}
	case strings.HasPrefix(args[0], "gists/") && len(args) > 1 && args[1] == "--jq":
		return proc.Result{Stdout: f.content[strings.TrimPrefix(args[0], "gists/")] + "\n"}
	case args[0] == "gists" || strings.HasPrefix(args[0], "gists/"):
		f.writes++
		var file string
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "files["+GistFile+"][content]=@"); ok {
				file = v
			}
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return proc.Result{Code: 1, Stderr: err.Error()}
		}
		id := strings.TrimPrefix(args[0], "gists/")
		if args[0] == "gists" {
			if !slices.Contains(args, "public=false") || !slices.Contains(args, "description="+GistDescription) {
				return proc.Result{Code: 1, Stderr: "not a secret gist named " + GistDescription}
			}
			id = "9"
		}
		f.content[id] = string(b)
		if f.lose != nil && f.n > 0 {
			f.n--
			f.content[id] = f.lose(f.content[id])
		}
		return proc.Result{Stdout: "{}"}
	}
	return proc.Result{Code: 1, Stderr: "unexpected gh api " + joined}
}

func members(t *testing.T, f *fakeGists) []Member {
	t.Helper()
	_, m, err := ReadMembers(f.api)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAddMemberMakesTheSecretGistThenAddsToIt(t *testing.T) {
	f := &fakeGists{content: map[string]string{}}
	if err := AddMember(f.api, Member{"a", "P1"}); err != nil {
		t.Fatal(err)
	}
	if got := members(t, f); !slices.Equal(got, []Member{{"a", "P1"}}) {
		t.Fatalf("members %v", got)
	}
	if err := AddMember(f.api, Member{"b", "P2"}); err != nil {
		t.Fatal(err)
	}
	writes := f.writes
	if err := AddMember(f.api, Member{"b", "P2"}); err != nil {
		t.Fatal(err)
	}
	if got := members(t, f); !slices.Equal(got, []Member{{"a", "P1"}, {"b", "P2"}}) || f.writes != writes {
		t.Fatalf("members %v, %d writes for one already there", got, f.writes-writes)
	}
	// The same machine with a new key: its entry is replaced.
	if err := AddMember(f.api, Member{"a", "P3"}); err != nil {
		t.Fatal(err)
	}
	if got := members(t, f); !slices.Equal(got, []Member{{"b", "P2"}, {"a", "P3"}}) {
		t.Fatalf("members %v", got)
	}
}

func TestAddMemberWritesAgainWhenAnotherMachineOverwroteIt(t *testing.T) {
	f := &fakeGists{content: map[string]string{"1": `[{"machine":"a","peer":"P1"}]`}}
	f.lose = func(string) string { return `[{"machine":"a","peer":"P1"},{"machine":"c","peer":"P3"}]` }
	f.n = 1
	if err := AddMember(f.api, Member{"b", "P2"}); err != nil {
		t.Fatal(err)
	}
	if got := members(t, f); !slices.Equal(got, []Member{{"a", "P1"}, {"c", "P3"}, {"b", "P2"}}) {
		t.Fatalf("members %v", got)
	}
	f.n = 10
	if err := AddMember(f.api, Member{"d", "P4"}); err == nil {
		t.Fatal("an entry lost at every write is an error")
	}
}

func TestTheOldestGistIsTheList(t *testing.T) {
	f := &fakeGists{content: map[string]string{"2": `[{"machine":"b","peer":"P2"}]`, "1": `[{"machine":"a","peer":"P1"}]`}}
	if got := members(t, f); !slices.Equal(got, []Member{{"a", "P1"}}) {
		t.Fatalf("members %v", got)
	}
}

func TestRemoveMember(t *testing.T) {
	f := &fakeGists{content: map[string]string{"1": `[{"machine":"a","peer":"P1"},{"machine":"b","peer":"P2"}]`}}
	if ok, err := RemoveMember(f.api, "a"); !ok || err != nil {
		t.Fatalf("removed %v %v", ok, err)
	}
	if got := members(t, f); !slices.Equal(got, []Member{{"b", "P2"}}) {
		t.Fatalf("members %v", got)
	}
	if ok, err := RemoveMember(f.api, "zzz"); ok || err != nil {
		t.Fatalf("removed %v %v", ok, err)
	}
}

func TestParseMembers(t *testing.T) {
	if m, err := ParseMembers("  \n"); err != nil || m != nil {
		t.Fatalf("empty: %v %v", m, err)
	}
	if _, err := ParseMembers("{"); err == nil {
		t.Fatal("not a list is an error")
	}
}

func TestLoadKeyMakesItOnceWithMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cluster", "key")
	k, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v %v", st, err)
	}
	again, err := LoadKey(path)
	if err != nil || !k.Equals(again) {
		t.Fatalf("the key read again is another one: %v", err)
	}
	if err := os.WriteFile(path, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKey(path); err == nil {
		t.Fatal("a key that cannot be read is an error, never replaced")
	}
}

func TestInNets(t *testing.T) {
	nets := func(cidrs ...string) []net.Addr {
		var out []net.Addr
		for _, c := range cidrs {
			ip, n, err := net.ParseCIDR(c)
			if err != nil {
				t.Fatal(err)
			}
			n.IP = ip
			out = append(out, n)
		}
		return out
	}
	local := nets("192.168.1.10/24", "fd12:3456::7/64", "203.0.113.5/24", "127.0.0.1/8", "10.8.0.2/24")
	for ip, want := range map[string]bool{
		"192.168.1.77":  true,
		"192.168.2.77":  false, // private, but another LAN
		"10.8.0.9":      true,
		"10.9.0.9":      false,
		"fd12:3456::99": true,
		"fd99::1":       false,
		"203.0.113.9":   false, // the interface's network is public
		"127.0.0.1":     false,
		"8.8.8.8":       false,
	} {
		if got := InNets(net.ParseIP(ip), local); got != want {
			t.Errorf("%s: %v, want %v", ip, got, want)
		}
	}
}

func TestGater(t *testing.T) {
	lan := func(ip net.IP) bool { return ip.Equal(net.ParseIP("192.168.1.2")) || ip.IsLinkLocalUnicast() }
	g := NewGater(lan)
	member, stranger := peer.ID("member"), peer.ID("stranger")
	g.Allow([]peer.ID{member})
	inLAN := ma.StringCast("/ip4/192.168.1.2/tcp/47100")
	outside := ma.StringCast("/ip4/8.8.8.8/tcp/47100")
	dns := ma.StringCast("/dns4/example.com/tcp/47100")
	switch {
	case !g.InterceptPeerDial(member), g.InterceptPeerDial(stranger):
		t.Fatal("dials only members")
	case !g.InterceptAddrDial(member, inLAN), g.InterceptAddrDial(member, outside), g.InterceptAddrDial(member, dns), g.InterceptAddrDial(stranger, inLAN):
		t.Fatal("dials only members' LAN addresses")
	case !g.InterceptAccept(conn{inLAN}), g.InterceptAccept(conn{outside}):
		t.Fatal("accepts only from the LAN")
	case !g.InterceptSecured(0, member, conn{inLAN}), g.InterceptSecured(0, stranger, conn{inLAN}), g.InterceptSecured(0, member, conn{outside}):
		t.Fatal("keeps only members in the LAN")
	}
	g.Allow(nil)
	if g.InterceptPeerDial(member) {
		t.Fatal("a member taken off the list is refused")
	}
}

type conn struct{ remote ma.Multiaddr }

func (c conn) LocalMultiaddr() ma.Multiaddr  { return nil }
func (c conn) RemoteMultiaddr() ma.Multiaddr { return c.remote }

// The account is the sha256 of its accountUuid, read in the folder named or in the home folder for the default
// one; never the email, and "" when nothing says it.
func TestAccountHash(t *testing.T) {
	home, named := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	write := func(dir, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := AccountHash(""); got != "" {
		t.Fatalf("no .claude.json: %q", got)
	}
	write(home, `{"oauthAccount": {"accountUuid": "uuid-1", "emailAddress": "someone@example.com"}}`)
	write(named, `{"oauthAccount": {"accountUuid": "uuid-2"}}`)
	sum := func(s string) string { b := sha256.Sum256([]byte(s)); return hex.EncodeToString(b[:]) }
	if got := AccountHash(""); got != sum("uuid-1") {
		t.Fatalf("default account: %q", got)
	}
	if got := AccountHash(named); got != sum("uuid-2") {
		t.Fatalf("named folder: %q", got)
	}
	if got := AccountHash(named); got == sum("someone@example.com") || strings.Contains(got, "example") {
		t.Fatalf("the email in the hash: %q", got)
	}
	write(named, `{"oauthAccount": {}}`)
	if got := AccountHash(named); got != "" {
		t.Fatalf("no accountUuid: %q", got)
	}
	write(named, `not json`)
	if got := AccountHash(named); got != "" {
		t.Fatalf("unreadable: %q", got)
	}
}
