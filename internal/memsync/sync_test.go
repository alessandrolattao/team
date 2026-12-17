package memsync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
)

// pair is two machines' memory syncs talking to each other in this process, through JSON as on the network, the
// default account's folder of each in its own folder; online says whether they see each other.
type pair struct {
	t      *testing.T
	ctx    context.Context
	mu     sync.Mutex
	online bool
	by     map[string]*Syncer
	folder map[string]string
	logs   []string
}

const project = "-src-repo"

func newPair(t *testing.T) *pair {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	p := &pair{t: t, ctx: ctx, online: true, by: map[string]*Syncer{}, folder: map[string]string{}}
	// Cleanups run last first: the pair's sync work ends (its context cancelled, then each sync closed, which waits
	// for its work) before dir is removed.
	t.Cleanup(func() {
		cancel()
		for _, s := range p.by {
			_ = s.Close() // the test is over: nothing to tell of the watches
		}
	})
	for _, m := range []struct{ id, machine, other, otherMachine string }{{"PA", "box-a", "PB", "box-b"}, {"PB", "box-b", "PA", "box-a"}} {
		folder := filepath.Join(dir, m.machine, ".claude")
		if err := os.MkdirAll(filepath.Join(folder, "projects", project, "memory"), 0o755); err != nil {
			t.Fatal(err)
		}
		p.folder[m.id] = folder
		self, other, otherMachine := m.id, m.other, m.otherMachine
		s, err := New(Config{
			Machine: m.machine,
			Path:    filepath.Join(dir, m.machine, "memory.json"),
			Log: func(l string) {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.logs = append(p.logs, l)
			},
			Ask: func(ctx context.Context, to string, req Request) (Answer, error) {
				return p.ask(ctx, self, to, req)
			},
			Peers: func() []Peer {
				if !p.isOnline() {
					return nil
				}
				return []Peer{{ID: other, Machine: otherMachine, Accounts: []string{"~/.claude"}}}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		p.by[m.id] = s
	}
	p.scan("PA")
	p.scan("PB")
	return p
}

func (p *pair) isOnline() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.online
}

// setOnline makes the machines see each other or not. Going offline, it first waits for their work under way: what
// a test does while they are apart meets no send of before.
func (p *pair) setOnline(on bool) {
	if !on {
		p.idle()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.online = on
}

func (p *pair) ask(ctx context.Context, from, to string, req Request) (Answer, error) {
	if !p.isOnline() {
		return Answer{}, errors.New("not connected")
	}
	b, err := json.Marshal(req)
	if err != nil {
		return Answer{}, err
	}
	var got Request
	if err := json.Unmarshal(b, &got); err != nil {
		return Answer{}, err
	}
	ans := p.by[to].Handle(ctx, from, got)
	b, err = json.Marshal(ans)
	if err != nil {
		return Answer{}, err
	}
	var out Answer
	err = json.Unmarshal(b, &out)
	return out, err
}

// scan has that machine look at its memory folders, as the daemon's cycle does.
func (p *pair) scan(id string) {
	p.by[id].SetAccounts(p.ctx, map[string]string{"~/.claude": p.folder[id]})
}

func (p *pair) path(id, name string) string {
	return filepath.Join(p.folder[id], "projects", project, "memory", name)
}

// write writes a memory file on that machine, its modification time at seconds past a fixed time.
func (p *pair) write(id, name, data string, at int) {
	p.t.Helper()
	path := p.path(id, name)
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		p.t.Fatal(err)
	}
	when := time.Unix(1_800_000_000+int64(at), 0)
	if err := os.Chtimes(path, when, when); err != nil {
		p.t.Fatal(err)
	}
}

// read is a memory file on that machine, "-" when it is not there.
func (p *pair) read(id, name string) string {
	b, err := os.ReadFile(p.path(id, name))
	if err != nil {
		return "-"
	}
	return string(b)
}

// idle waits until neither machine's sync has work of its own running: none running on either, and none started on
// either while that was read, so that work one hands the other meanwhile is not missed.
func (p *pair) idle() {
	p.t.Helper()
	p.eventually("no sync work running", func() bool {
		_, a0 := p.by["PA"].inFlight()
		_, b0 := p.by["PB"].inFlight()
		ra, _ := p.by["PA"].inFlight()
		rb, _ := p.by["PB"].inFlight()
		_, a1 := p.by["PA"].inFlight()
		_, b1 := p.by["PB"].inFlight()
		return ra == 0 && rb == 0 && a0 == a1 && b0 == b1
	})
}

// eventually waits until cond holds, at most 5 seconds.
func (p *pair) eventually(what string, cond func() bool) {
	p.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	p.t.Fatalf("%s: not within 5 seconds", what)
}

func TestSyncAWriteReachesTheOtherMachine(t *testing.T) {
	p := newPair(t)
	p.write("PA", "feedback.md", "keep it short\n", 10)
	p.scan("PA")
	p.eventually("the file on box-b", func() bool { return p.read("PB", "feedback.md") == "keep it short\n" })
	sa, _ := os.Stat(p.path("PA", "feedback.md"))
	sb, _ := os.Stat(p.path("PB", "feedback.md"))
	if !sa.ModTime().Equal(sb.ModTime()) {
		t.Fatalf("modification times differ: %v / %v", sa.ModTime(), sb.ModTime())
	}
	// Both agree on it; box-b's own look at it sends nothing back.
	p.scan("PB")
	p.eventually("agreed on both sides", func() bool {
		ea := p.by["PA"].entry("feedback.md")
		eb := p.by["PB"].entry("feedback.md")
		return ea.Agreed["PB"] == ea.Hash && eb.Agreed["PA"] == eb.Hash && ea.Hash != ""
	})
	// Neither the index nor a file over 1 MiB, nor a folder, is a memory the sync carries.
	if err := os.WriteFile(p.path("PA", "big.md"), make([]byte, MaxSize+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.path("PA", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.scan("PA")
	time.Sleep(100 * time.Millisecond)
	if p.read("PB", "big.md") != "-" || p.read("PB", "sub") != "-" {
		t.Fatal("a file over 1 MiB or a folder was sent")
	}
}

// A removal reaches the machine that was away when it comes back, and does not come back from it.
func TestSyncARemovalDoesNotComeBack(t *testing.T) {
	p := newPair(t)
	p.write("PA", "old.md", "outdated\n", 10)
	p.scan("PA")
	p.eventually("the file on box-b", func() bool { return p.read("PB", "old.md") == "outdated\n" })
	p.setOnline(false)
	if err := os.Remove(p.path("PA", "old.md")); err != nil {
		t.Fatal(err)
	}
	p.scan("PA")
	p.scan("PB")
	p.setOnline(true)
	p.by["PB"].ExchangeWith(p.ctx, Peer{ID: "PA", Machine: "box-a", Accounts: []string{"~/.claude"}})
	p.eventually("removed on box-b", func() bool { return p.read("PB", "old.md") == "-" })
	p.scan("PB")
	p.by["PA"].ExchangeWith(p.ctx, Peer{ID: "PB", Machine: "box-b", Accounts: []string{"~/.claude"}})
	time.Sleep(100 * time.Millisecond)
	if p.read("PA", "old.md") != "-" || p.read("PB", "old.md") != "-" {
		t.Fatal("the removed file came back")
	}
	if e := p.by["PA"].entry("old.md"); !e.Removed {
		t.Fatalf("box-a keeps it as a removal: %+v", e)
	}
}

// Changed on both sides while apart: the newer wins on both, the older is beside it as a conflict file named
// after the machine it was on; MEMORY.md merges.
func TestSyncAConflictWhileApart(t *testing.T) {
	p := newPair(t)
	p.write("PA", "user.md", "first\n", 10)
	p.write("PA", Index, "- [User](user.md)\n", 10)
	p.scan("PA")
	p.eventually("both files on box-b", func() bool {
		return p.read("PB", Index) == "- [User](user.md)\n" && p.read("PB", "user.md") == "first\n"
	})
	p.setOnline(false)
	p.write("PA", "user.md", "from a\n", 20)
	p.write("PA", Index, "- [User](user.md)\n- [A](a.md)\n", 20)
	p.write("PB", "user.md", "from b\n", 30)
	p.write("PB", Index, "- [B](b.md)\n- [User](user.md)\n", 30)
	p.scan("PA")
	p.scan("PB")
	p.setOnline(true)
	p.by["PA"].ExchangeWith(p.ctx, Peer{ID: "PB", Machine: "box-b", Accounts: []string{"~/.claude"}})
	merged := "- [B](b.md)\n- [User](user.md)\n- [A](a.md)\n"
	for _, id := range []string{"PA", "PB"} {
		p.eventually(id+" resolved", func() bool {
			return p.read(id, "user.md") == "from b\n" && p.read(id, "user.conflict-box-a.md") == "from a\n" && p.read(id, Index) == merged
		})
	}
	// Agreed on both sides afterwards: another exchange sends nothing.
	p.eventually("agreed", func() bool {
		ea := p.by["PA"].entry(Index)
		eb := p.by["PB"].entry(Index)
		return ea.Agreed["PB"] == ea.Hash && eb.Agreed["PA"] == eb.Hash
	})
	// In conflict again, box-a's version losing again, before the first conflict file was merged: the new one
	// goes beside it, numbered, on both machines; the first is kept.
	p.eventually("user.md agreed", func() bool {
		ea, eb := p.by["PA"].entry("user.md"), p.by["PB"].entry("user.md")
		return ea.Agreed["PB"] == ea.Hash && eb.Agreed["PA"] == eb.Hash && ea.Hash != ""
	})
	p.setOnline(false)
	p.write("PA", "user.md", "again a\n", 40)
	p.write("PB", "user.md", "again b\n", 50)
	p.scan("PA")
	p.scan("PB")
	p.setOnline(true)
	p.by["PB"].ExchangeWith(p.ctx, Peer{ID: "PA", Machine: "box-a", Accounts: []string{"~/.claude"}})
	for _, id := range []string{"PA", "PB"} {
		p.eventually(id+" resolved again", func() bool {
			return p.read(id, "user.md") == "again b\n" && p.read(id, "user.conflict-box-a.md") == "from a\n" &&
				p.read(id, "user.conflict-box-a.2.md") == "again a\n"
		})
	}
	if p.read("PA", "user.conflict-box-a.3.md") != "-" || p.read("PB", "user.conflict-box-a.3.md") != "-" {
		t.Fatal("a third conflict file for one conflict")
	}
}

// An answer that arrives after a write here the index has not seen yet writes nothing over it: the write is kept,
// and goes like any other change once looked at.
func TestSyncAnAnswerKeepsAWriteNotScannedYet(t *testing.T) {
	p := newPair(t)
	p.write("PA", "user.md", "first\n", 10)
	p.scan("PA")
	p.eventually("agreed on both sides", func() bool {
		ea, eb := p.by["PA"].entry("user.md"), p.by["PB"].entry("user.md")
		return ea.Agreed["PB"] == ea.Hash && eb.Agreed["PA"] == eb.Hash && ea.Hash != ""
	})
	first := p.by["PA"].entry("user.md")
	p.setOnline(false)
	p.write("PB", "user.md", "from b\n", 30)
	p.scan("PB")
	p.write("PA", "user.md", "here a\n", 20) // not looked at yet
	p.setOnline(true)
	// box-a's index still has the file agreed on: box-b keeps its own, and box-a resolves it as box-b's to take.
	p.by["PA"].send(p.ctx, Peer{ID: "PB", Machine: "box-b", Accounts: []string{"~/.claude"}},
		File{Account: "~/.claude", Project: project, Name: "user.md", Hash: first.Hash, MTime: first.MTime, Agreed: first.Hash, Data: []byte("first\n")})
	if got := p.read("PA", "user.md"); got != "here a\n" {
		t.Fatalf("box-a's write was replaced: %q", got)
	}
	p.scan("PA")
	for _, id := range []string{"PA", "PB"} {
		p.eventually(id+" resolved", func() bool {
			return p.read(id, "user.md") == "from b\n" && p.read(id, "user.conflict-box-a.md") == "here a\n"
		})
	}
}

// A file being written (changed less than Quiet ago) is left alone by an exchange, neither read nor written over:
// once written, it goes whole, as any change.
func TestSyncAnExchangeLeavesAFileBeingWritten(t *testing.T) {
	p := newPair(t)
	p.write("PA", "user.md", "first\n", 10)
	p.scan("PA")
	p.eventually("agreed on both sides", func() bool {
		ea, eb := p.by["PA"].entry("user.md"), p.by["PB"].entry("user.md")
		return ea.Agreed["PB"] == ea.Hash && eb.Agreed["PA"] == eb.Hash && ea.Hash != ""
	})
	p.setOnline(false)
	p.write("PB", "user.md", "from b\n", 30)
	p.scan("PB")
	// box-a's write is under way: its first part is there, modified now.
	if err := os.WriteFile(p.path("PA", "user.md"), []byte("here"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.setOnline(true)
	p.by["PB"].ExchangeWith(p.ctx, Peer{ID: "PA", Machine: "box-a", Accounts: []string{"~/.claude"}})
	p.idle()
	if a, b := p.read("PA", "user.md"), p.read("PB", "user.md"); a != "here" || b != "from b\n" {
		t.Fatalf("the exchange touched the file being written: box-a %q, box-b %q", a, b)
	}
	p.write("PA", "user.md", "here a\n", 20) // the write ends
	p.scan("PA")
	for _, id := range []string{"PA", "PB"} {
		p.eventually(id+" resolved", func() bool {
			return p.read(id, "user.md") == "from b\n" && p.read(id, "user.conflict-box-a.md") == "here a\n"
		})
	}
	p.idle()
	for _, id := range []string{"PA", "PB"} {
		if c := p.read(id, "user.conflict-box-a.2.md"); c != "-" {
			t.Fatalf("a part of the write went as a version of its own on %s: %q", id, c)
		}
	}
}

// The name of a conflict's losing version: the first name free, or the one that holds that version already; a
// conflict file with other content is never written over.
func TestConflictNameIsFree(t *testing.T) {
	mem := t.TempDir()
	loser := v("lost\n", 1, "box-b")
	if c, there, err := conflictName(mem, "user.md", loser); c != "user.conflict-box-b.md" || there || err != nil {
		t.Fatalf("none there: %s %v %v", c, there, err)
	}
	if err := os.WriteFile(filepath.Join(mem, "user.conflict-box-b.md"), []byte("an older one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, there, err := conflictName(mem, "user.md", loser); c != "user.conflict-box-b.2.md" || there || err != nil {
		t.Fatalf("one not merged yet: %s %v %v", c, there, err)
	}
	if err := os.WriteFile(filepath.Join(mem, "user.conflict-box-b.2.md"), loser.Data, 0o644); err != nil {
		t.Fatal(err)
	}
	if c, there, err := conflictName(mem, "user.md", loser); c != "user.conflict-box-b.2.md" || !there || err != nil {
		t.Fatalf("the same conflict, resolved before: %s %v %v", c, there, err)
	}
	if c, _, err := conflictName(mem, "user.md", v("other\n", 1, "box-b")); c != "user.conflict-box-b.3.md" || err != nil {
		t.Fatalf("a third: %s %v", c, err)
	}
	// A name that cannot be looked at (too long for the file system), or one that is not a name, is an error, not
	// a search without end.
	long := v("x\n", 1, strings.Repeat("m", 300))
	if c, _, err := conflictName(mem, "user.md", long); err == nil {
		t.Fatalf("a name too long: %s", c)
	}
	if c, _, err := conflictName(mem, "user.md", v("x\n", 1, "../up")); err == nil {
		t.Fatalf("a machine name with a slash: %s", c)
	}
	// All its names taken by other versions: an error.
	for n := 1; n <= MaxConflicts; n++ {
		if err := os.WriteFile(filepath.Join(mem, ConflictName("full.md", "box-b", n)), []byte(strconv.Itoa(n)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if c, _, err := conflictName(mem, "full.md", loser); err == nil {
		t.Fatalf("all names taken: %s", c)
	}
}

// A change goes once its file has been quiet for Quiet: a change meanwhile waits again.
func TestWhenQuiet(t *testing.T) {
	f := clock.NewFake(time.Unix(1_800_000_000, 0))
	defer clock.Use(f)()
	s := &Syncer{last: map[string]time.Time{}, waiting: map[string]bool{}}
	done := make(chan time.Time, 2)
	f.OnSleep = func(_ time.Duration, n int) {
		if n == 1 {
			f.Advance(Quiet / 2)
			s.whenQuiet(context.Background(), "/m/x.md", func() { done <- f.Now() })
		}
	}
	start := f.Now()
	s.whenQuiet(context.Background(), "/m/x.md", func() { done <- f.Now() })
	select {
	case at := <-done:
		// Changed again half way through its first wait: sent Quiet after that second change.
		if want := start.Add(Quiet / 2).Add(Quiet); !at.Equal(want) {
			t.Fatalf("sent at %v, want %v (slept %v)", at, want, f.Slept())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never sent")
	}
	select {
	case <-done:
		t.Fatal("sent twice")
	case <-time.After(50 * time.Millisecond):
	}
}

// entry is a copy of the entry of a file of the test's project, in the default account, in the machine's index, an empty one when it has none.
func (s *Syncer) entry(name string) Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.store.Account("~/.claude").Files[Key(project, name)]
	if e == nil {
		return Entry{}
	}
	c := *e
	c.Agreed = map[string]string{}
	for k, h := range e.Agreed {
		c.Agreed[k] = h
	}
	return c
}

// A request whose machine name is not one, which would put a conflict file outside the memory folder, is refused;
// so is a file whose name is not one directly in a memory folder.
func TestSyncRefusesNamesOutsideTheMemoryFolder(t *testing.T) {
	p := newPair(t)
	f := File{Account: "~/.claude", Project: project, Name: "x.md", Hash: HashOf([]byte("x")), MTime: 1, Data: []byte("x")}
	for _, machine := range []string{"", "..", "../../escape", "a/b"} {
		if ans := p.by["PB"].Handle(p.ctx, "PA", Request{Kind: KindFile, Machine: machine, File: &f}); ans.OK {
			t.Errorf("machine %q: %+v", machine, ans)
		}
	}
	for _, bad := range []File{{Account: "~/.claude", Project: "..", Name: "x.md"}, {Account: "~/.claude", Project: project, Name: "../x.md"}} {
		if ans := p.by["PB"].Handle(p.ctx, "PA", Request{Kind: KindFile, Machine: "box-a", File: &bad}); ans.OK {
			t.Errorf("file %s/%s: %+v", bad.Project, bad.Name, ans)
		}
	}
	if p.read("PB", "x.md") != "-" {
		t.Fatal("written all the same")
	}
}

// A conflict whose losing version, this machine's own, cannot be kept (every conflict name of it taken) writes
// nothing: this machine's version stays in place, and the log says why.
func TestSyncKeepsItsVersionWhenTheLoserCannotBeKept(t *testing.T) {
	p := newPair(t)
	p.write("PB", "user.md", "base\n", 10)
	p.scan("PB")
	p.eventually("the file on box-a", func() bool { return p.read("PA", "user.md") == "base\n" })
	p.eventually("agreed", func() bool {
		ea, eb := p.by["PA"].entry("user.md"), p.by["PB"].entry("user.md")
		return ea.Agreed["PB"] == ea.Hash && eb.Agreed["PA"] == eb.Hash && ea.Hash != ""
	})
	p.setOnline(false)
	for n := 1; n <= MaxConflicts; n++ {
		p.write("PB", ConflictName("user.md", "box-b", n), "an older conflict "+strconv.Itoa(n)+"\n", 5)
	}
	p.write("PB", "user.md", "from b\n", 20)
	p.scan("PB")
	theirs := v("from a\n", time.Unix(1_800_000_030, 0).UnixNano(), "box-a")
	f := File{Account: "~/.claude", Project: project, Name: "user.md", Hash: theirs.Hash, MTime: theirs.MTime,
		Agreed: HashOf([]byte("base\n")), Data: theirs.Data}
	if ans := p.by["PB"].Handle(p.ctx, "PA", Request{Kind: KindFile, Machine: "box-a", File: &f}); ans.OK {
		t.Fatalf("resolved all the same: %+v", ans)
	}
	if got := p.read("PB", "user.md"); got != "from b\n" {
		t.Fatalf("box-b's version written over: %q", got)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	logged := false
	for _, l := range p.logs {
		logged = logged || strings.HasPrefix(l, "memory: ~/.claude/"+project+"/user.md not written: ")
	}
	if !logged {
		t.Fatalf("the log does not say why: %q", p.logs)
	}
}
