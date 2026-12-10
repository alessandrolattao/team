package memsync

import (
	"slices"
	"testing"
	"time"
)

func v(data string, mtime int64, machine string) Version {
	if data == "-" {
		return Version{MTime: mtime, Machine: machine} // removed
	}
	return Version{Hash: HashOf([]byte(data)), MTime: mtime, Data: []byte(data), Machine: machine}
}

func TestResolve(t *testing.T) {
	base := HashOf([]byte("base"))
	for _, c := range []struct {
		name, ours, theirs string
		oursAt, theirsAt   int64
		base               string
		kind               int
		file, loser        string // "" for no loser
		loserFrom          string
	}{
		{name: "alike", ours: "x", theirs: "x", base: base, kind: Same, file: "x"},
		{name: "ours as agreed: theirs is taken", ours: "base", theirs: "new", base: base, kind: Take, file: "new"},
		{name: "a new file, never agreed", ours: "-", theirs: "new", kind: Take, file: "new"},
		{name: "a removal of a file as agreed", ours: "base", theirs: "-", base: base, kind: Take, file: "-"},
		{name: "theirs as agreed: ours is kept", ours: "mine", theirs: "base", base: base, kind: Keep, file: "mine"},
		{name: "both changed: the newer wins, the older is kept beside it", ours: "mine", oursAt: 2, theirs: "yours", theirsAt: 1, base: base,
			kind: Conflict, file: "mine", loser: "yours", loserFrom: "box-b"},
		{name: "both changed, theirs newer", ours: "mine", oursAt: 1, theirs: "yours", theirsAt: 2, base: base,
			kind: Conflict, file: "yours", loser: "mine", loserFrom: "box-a"},
		{name: "a removal newer than a change: the change is kept beside it", ours: "mine", oursAt: 1, theirs: "-", theirsAt: 2, base: base,
			kind: Conflict, file: "-", loser: "mine", loserFrom: "box-a"},
		{name: "a change newer than a removal: no conflict file", ours: "-", oursAt: 1, theirs: "yours", theirsAt: 2, base: base,
			kind: Conflict, file: "yours"},
	} {
		got := Resolve(c.name+".md", v(c.ours, c.oursAt, "box-a"), v(c.theirs, c.theirsAt, "box-b"), c.base)
		want := v(c.file, 0, "")
		if got.Kind != c.kind || got.File.Hash != want.Hash {
			t.Errorf("%s: kind %d file %q, want kind %d file %q", c.name, got.Kind, got.File.Data, c.kind, c.file)
			continue
		}
		switch {
		case c.loser == "" && got.Loser != nil:
			t.Errorf("%s: a loser %q", c.name, got.Loser.Data)
		case c.loser != "" && (got.Loser == nil || string(got.Loser.Data) != c.loser || got.Loser.Machine != c.loserFrom):
			t.Errorf("%s: loser %+v, want %q from %s", c.name, got.Loser, c.loser, c.loserFrom)
		}
	}
	// The same modification time on both sides: both machines choose the same winner, by the hash.
	a, b := v("one", 5, "box-a"), v("two", 5, "box-b")
	ab, ba := Resolve("f.md", a, b, base), Resolve("f.md", b, a, base)
	if ab.File.Hash != ba.File.Hash || ab.Loser.Hash != ba.Loser.Hash || ab.Loser.Machine != ba.Loser.Machine {
		t.Fatalf("not alike on both sides: %+v / %+v", ab, ba)
	}
}

// MEMORY.md is never in conflict: the newer's lines in their order, then the other's lines it lacks; both sides
// get the same file.
func TestResolveMergesMemoryIndex(t *testing.T) {
	base := HashOf([]byte("- [A](a.md)\n"))
	ours := v("- [A](a.md)\n- [B](b.md)\n", 2, "box-a")
	theirs := v("- [C](c.md)\n- [A](a.md)\n", 1, "box-b")
	want := "- [A](a.md)\n- [B](b.md)\n- [C](c.md)\n"
	for _, got := range []Outcome{Resolve(Index, ours, theirs, base), Resolve(Index, theirs, ours, base)} {
		if got.Kind != Conflict || string(got.File.Data) != want || got.Loser != nil || got.File.Hash != HashOf([]byte(want)) {
			t.Fatalf("merged %q (kind %d, loser %v), want %q", got.File.Data, got.Kind, got.Loser, want)
		}
	}
	// Nothing lacking: the newer as it is, without a newline added.
	got := Resolve(Index, v("- [A](a.md)\n- [B](b.md)", 2, "box-a"), v("- [B](b.md)\n", 1, "box-b"), base)
	if string(got.File.Data) != "- [A](a.md)\n- [B](b.md)" {
		t.Fatalf("nothing lacking: %q", got.File.Data)
	}
	// Removed on one side: the other's lines.
	got = Resolve(Index, v("-", 3, "box-a"), v("- [B](b.md)\n", 1, "box-b"), base)
	if string(got.File.Data) != "- [B](b.md)\n" {
		t.Fatalf("one side removed: %q", got.File.Data)
	}
}

func TestMergeLines(t *testing.T) {
	for _, c := range []struct{ newer, older, want string }{
		{"a\nb\n", "b\nc\nc\n", "a\nb\nc\n"},
		{"a", "b", "a\nb\n"},
		{"", "x\n", "x\n"},
		{"a\n", "", "a\n"},
	} {
		if got := string(MergeLines([]byte(c.newer), []byte(c.older))); got != c.want {
			t.Errorf("MergeLines(%q, %q) = %q, want %q", c.newer, c.older, got, c.want)
		}
	}
}

func TestConflictName(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		want string
	}{
		{"feedback_x.md", 1, "feedback_x.conflict-box-b.md"},
		{"notes", 1, "notes.conflict-box-b.md"},
		{"feedback_x.md", 2, "feedback_x.conflict-box-b.2.md"},
		{"feedback_x.md", 3, "feedback_x.conflict-box-b.3.md"},
	} {
		if got := ConflictName(c.name, "box-b", c.n); got != c.want {
			t.Errorf("ConflictName(%s, %d) = %s, want %s", c.name, c.n, got, c.want)
		}
	}
}

// The index exchange: what both have alike is agreed; what changed here since the last hash agreed with that
// machine, and differs from what it has, is sent.
func TestExchange(t *testing.T) {
	h := func(s string) string { return HashOf([]byte(s)) }
	mine := &Account{Files: map[string]*Entry{
		"p/alike.md":     {Hash: h("x"), Agreed: map[string]string{"PB": h("old")}},
		"p/changed.md":   {Hash: h("new"), Agreed: map[string]string{"PB": h("old")}},
		"p/unchanged.md": {Hash: h("old"), Agreed: map[string]string{"PB": h("old")}},
		"p/new.md":       {Hash: h("fresh")},
		"p/removed.md":   {Removed: true, Agreed: map[string]string{"PB": h("gone")}},
		"p/both-gone.md": {Removed: true, Agreed: map[string]string{"PB": h("gone")}},
	}}
	theirs := map[string]Remote{
		"p/alike.md":     {Hash: h("x")},
		"p/changed.md":   {Hash: h("old")},
		"p/unchanged.md": {Hash: h("theirs")},
		"p/removed.md":   {Hash: h("gone")},
		"p/only-them.md": {Hash: h("t")},
	}
	agree, send := Exchange(mine, theirs, "PB")
	if want := []string{"p/changed.md", "p/new.md", "p/removed.md"}; !slices.Equal(send, want) {
		t.Errorf("send %v, want %v", send, want)
	}
	if len(agree) != 2 || agree["p/alike.md"] != h("x") || agree["p/both-gone.md"] != "" {
		t.Errorf("agree %v", agree)
	}
	if _, ok := agree["p/both-gone.md"]; !ok {
		t.Error("removed on both sides counts as alike")
	}
}

// A removal stays in the index for KeepRemoved, then goes.
func TestExpire(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := NewStore()
	a := s.Account("~/.claude")
	a.Files["p/old.md"] = &Entry{Removed: true, MTime: now.Add(-KeepRemoved - time.Second).UnixNano()}
	a.Files["p/recent.md"] = &Entry{Removed: true, MTime: now.Add(-KeepRemoved + time.Second).UnixNano()}
	a.Files["p/kept.md"] = &Entry{Hash: "h", MTime: 1}
	s.Expire(now)
	if _, ok := a.Files["p/old.md"]; ok || a.Files["p/recent.md"] == nil || a.Files["p/kept.md"] == nil {
		t.Fatalf("after expiry: %v", a.Files)
	}
}
