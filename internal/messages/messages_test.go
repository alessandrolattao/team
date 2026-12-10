package messages

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func ids(ms []Message) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func message(id, issue, from, to string, created int64) Message {
	return Message{ID: id, Repo: "acme/a", Issue: issue, Sender: from, Recipient: to, Body: "\n  \nfirst line of " + id + "\nmore\n", Created: created}
}

// The database is made the first time, readable by the user alone, and a second handle (another process: a team
// command beside the daemon) reads and writes the same messages.
func TestOpenTwice(t *testing.T) {
	path := Path(filepath.Join(t.TempDir(), "team"))
	a := open(t, path)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("messages.db: %v %v", fi, err)
	}
	b := open(t, path)
	if err := a.Add(message("m1", "7", "dev #7", "tech lead", 100)); err != nil {
		t.Fatal(err)
	}
	if m, ok, err := b.Get("m1"); err != nil || !ok || m.Sender != "dev #7" || m.Delivered != 0 {
		t.Fatalf("read through the other handle: %+v %v %v", m, ok, err)
	}
	if _, ok, err := b.Get("none"); err != nil || ok {
		t.Fatalf("a message not there: %v %v", ok, err)
	}
}

// A message written here waits until every machine it was routed to acknowledged it; the recipient's copy is
// kept once, delivered as it arrives.
func TestDelivery(t *testing.T) {
	s := open(t, Path(t.TempDir()))
	m := message("m1", "7", "dev #7", "tech lead", 100)
	if err := s.Add(m); err != nil {
		t.Fatal(err)
	}
	if done, err := s.Reached("m1", "P1", 101); err != nil || done {
		t.Fatalf("acknowledged before it was routed: done %v %v", done, err)
	}
	pending, err := s.Pending()
	if err != nil || !slices.Equal(ids(pending), []string{"m1"}) {
		t.Fatalf("pending %v %v", ids(pending), err)
	}
	if targets, err := s.Targets("m1"); err != nil || len(targets) != 0 {
		t.Fatalf("targets before routing: %v %v", targets, err)
	}
	if err := s.Route("m1", []string{"P1", "P2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Route("m1", []string{"P1"}); err != nil {
		t.Fatal(err)
	}
	if done, err := s.Reached("m1", "P2", 102); err != nil || done {
		t.Fatalf("one of two machines: done %v %v", done, err)
	}
	if targets, _ := s.Targets("m1"); len(targets) != 2 || targets["P1"] != 0 || targets["P2"] != 102 {
		t.Fatalf("targets %v", targets)
	}
	if pending, _ := s.Pending(); len(pending) != 1 {
		t.Fatalf("still pending: %v", ids(pending))
	}
	if done, err := s.Reached("m1", "P1", 103); err != nil || !done {
		t.Fatalf("the last machine: done %v %v", done, err)
	}
	if got, _, _ := s.Get("m1"); got.Delivered != 103 {
		t.Fatalf("delivered %d", got.Delivered)
	}
	if pending, _ := s.Pending(); len(pending) != 0 {
		t.Fatalf("pending after delivery: %v", ids(pending))
	}

	other := open(t, Path(t.TempDir()))
	fresh, err := other.Receive(m, 110)
	if err != nil || !fresh {
		t.Fatalf("first arrival: fresh %v %v", fresh, err)
	}
	if fresh, err := other.Receive(m, 120); err != nil || fresh {
		t.Fatalf("sent again: fresh %v %v", fresh, err)
	}
	if got, _, _ := other.Get("m1"); got.Delivered != 110 || got.Body != m.Body {
		t.Fatalf("the recipient's copy: %+v", got)
	}
	if pending, _ := other.Pending(); len(pending) != 0 {
		t.Fatalf("a copy received is never sent on: %v", ids(pending))
	}
	if fresh, _ := s.Receive(m, 130); fresh {
		t.Fatal("a message written here is not received again")
	}
}

// An issue's conversation in the order written; the messages an address sent or received since a time; a message
// dropped is gone with its deliveries.
func TestReadAndDrop(t *testing.T) {
	s := open(t, Path(t.TempDir()))
	for _, m := range []Message{
		message("b", "7", "tech lead", "dev #7", 200),
		message("a", "7", "dev #7", "tech lead", 100),
		message("c", "8", "review #8", "dev #8", 150),
		message("d", "7", "review #7", "dev #7", 200),
		{ID: "e", Repo: "acme/other", Issue: "7", Sender: "dev #7", Recipient: "tech lead", Body: "x", Created: 120},
	} {
		if err := s.Add(m); err != nil {
			t.Fatal(err)
		}
	}
	if of, err := s.Of("acme/a", "7"); err != nil || !slices.Equal(ids(of), []string{"a", "b", "d"}) {
		t.Fatalf("issue 7: %v %v", ids(of), err)
	}
	if with, err := s.With("acme/a", "tech lead", 0); err != nil || !slices.Equal(ids(with), []string{"a", "b"}) {
		t.Fatalf("with the tech lead: %v %v", ids(with), err)
	}
	if with, _ := s.With("acme/a", "tech lead", 150); !slices.Equal(ids(with), []string{"b"}) {
		t.Fatalf("with the tech lead since 150: %v", ids(with))
	}
	if err := s.Route("a", []string{"P1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Drop("a"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get("a"); ok {
		t.Fatal("a message dropped is still there")
	}
	if targets, _ := s.Targets("a"); len(targets) != 0 {
		t.Fatalf("its deliveries stay: %v", targets)
	}
}

func TestLinkAndFirstLine(t *testing.T) {
	m := message("7f3a9c1b2d4e", "285", "tech lead", "dev #285", 1)
	if got := m.Link(); got != "team messages 285 · 7f3a9c1b2d4e" {
		t.Errorf("link %q", got)
	}
	if got := m.FirstLine(); got != "first line of 7f3a9c1b2d4e" {
		t.Errorf("first line %q", got)
	}
	if got := (Message{Body: "\r\n \n"}).FirstLine(); got != "" {
		t.Errorf("first line of nothing %q", got)
	}
	id, err := NewID()
	if err != nil || len(id) != 12 {
		t.Errorf("id %q %v", id, err)
	}
	if again, _ := NewID(); again == id {
		t.Errorf("two ids alike: %q", id)
	}
}
