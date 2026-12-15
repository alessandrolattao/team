package cluster

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	mocknet "github.com/libp2p/go-libp2p/p2p/net/mock"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/alessandrolattao/team/internal/clock"
)

// The gossip of the presences over go-libp2p's mocknet: what each machine sees of the others, when a link
// drops (a split of the LAN), when a machine goes silent, and what a machine that is not a member, or one that
// signs for another, can make the others believe.

type testCluster struct {
	t     *testing.T
	ctx   context.Context
	mn    mocknet.Mocknet
	nodes []*Node
	names []string
}

// newCluster is three machines named a, b and c, linked and connected; the first `members` of them are on the
// list, the others are not.
func newCluster(t *testing.T, members int) *testCluster {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mn := mocknet.New()
	t.Cleanup(func() { _ = mn.Close() })
	c := &testCluster{t: t, ctx: ctx, mn: mn}
	var ids []peer.ID
	for i := range 3 {
		k, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		h, err := mn.AddPeer(k, ma.StringCast(fmt.Sprintf("/ip4/192.168.1.%d/tcp/47100", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, h.ID())
	}
	list := ids[:members]
	for i, id := range ids {
		node, err := Join(ctx, mn.Host(id), func(p peer.ID) bool { return slices.Contains(list, p) }, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		c.nodes = append(c.nodes, node)
		c.names = append(c.names, string(rune('a'+i)))
	}
	if err := mn.LinkAll(); err != nil {
		t.Fatal(err)
	}
	if err := mn.ConnectAllButSelf(); err != nil {
		t.Fatal(err)
	}
	return c
}

// announce has each of those machines publish its presence, on.
func (c *testCluster) announce(which ...int) {
	c.t.Helper()
	for _, i := range which {
		if err := c.nodes[i].Announce(c.ctx, Presence{Machine: c.names[i], State: On, CPU: float64(i)}); err != nil {
			c.t.Fatal(err)
		}
	}
}

// view is what machine i sees, "<name> <status>" sorted by name.
func (c *testCluster) view(i int) string {
	var out []string
	for _, s := range c.nodes[i].Table.All() {
		out = append(out, s.Machine+" "+s.Status)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// eventually announces those machines every 50 ms until machine i sees want, or fails after 10 seconds.
func (c *testCluster) eventually(i int, want string, announcing ...int) {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		c.announce(announcing...)
		if got := c.view(i); got == want {
			return
		} else if time.Now().After(deadline) {
			c.t.Fatalf("machine %s sees [%s], want [%s]", c.names[i], got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// await runs announce every 50 ms until sub delivers a message match accepts, or fails after 10 seconds.
func (c *testCluster) await(sub *pubsub.Subscription, what string, match func(*pubsub.Message) bool, announce func()) {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		announce()
		ctx, cancel := context.WithTimeout(c.ctx, 50*time.Millisecond)
		for {
			m, err := sub.Next(ctx)
			if err != nil {
				break
			}
			if match(m) {
				cancel()
				return
			}
		}
		cancel()
		if time.Now().After(deadline) {
			c.t.Fatalf("no %s within 10 seconds", what)
		}
	}
}

func (c *testCluster) split(a, b int) {
	c.t.Helper()
	pa, pb := c.nodes[a].Host.ID(), c.nodes[b].Host.ID()
	if err := c.mn.UnlinkPeers(pa, pb); err != nil {
		c.t.Fatal(err)
	}
	if err := c.mn.DisconnectPeers(pa, pb); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testCluster) join(a, b int) {
	c.t.Helper()
	pa, pb := c.nodes[a].Host.ID(), c.nodes[b].Host.ID()
	if _, err := c.mn.LinkPeers(pa, pb); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.mn.ConnectPeers(pa, pb); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testCluster) scheduler(i int) string {
	s, ok := SchedulerOf(c.nodes[i].Table.All())
	if !ok {
		return ""
	}
	return s.Machine
}

// lowest is the index of the machine with the lowest peer ID among those.
func (c *testCluster) lowest(which ...int) int {
	return slices.MinFunc(which, func(a, b int) int { return strings.Compare(c.nodes[a].Me(), c.nodes[b].Me()) })
}

func onFakeClock(t *testing.T) *clock.Fake {
	t.Helper()
	f := clock.NewFake(time.Unix(1_800_000_000, 0))
	t.Cleanup(clock.Use(f))
	return f
}

func TestGossipSplitAndHeal(t *testing.T) {
	onFakeClock(t)
	c := newCluster(t, 3)
	all := "a on, b on, c on"
	for i := range 3 {
		c.eventually(i, all, 0, 1, 2)
	}
	first := c.names[c.lowest(0, 1, 2)]
	for i := range 3 {
		if got := c.scheduler(i); got != first {
			t.Fatalf("machine %s sees the scheduler on %s, want %s", c.names[i], got, first)
		}
	}
	// The LAN splits: a alone, b and c together. Each side sees the other gone at once, and runs its own
	// scheduler: the take on GitHub stays the lock between them.
	c.split(0, 1)
	c.split(0, 2)
	c.eventually(0, "a on, b gone, c gone")
	for _, i := range []int{1, 2} {
		c.eventually(i, "a gone, b on, c on")
		if got, want := c.scheduler(i), c.names[c.lowest(1, 2)]; got != want {
			t.Fatalf("%s sees the scheduler on %s, want %s", c.names[i], got, want)
		}
	}
	if got := c.scheduler(0); got != "a" {
		t.Fatalf("a alone runs its own scheduler, not %s", got)
	}
	// Healed: the next presences bring everyone back, and one scheduler again.
	c.join(0, 1)
	c.join(0, 2)
	for i := range 3 {
		c.eventually(i, all, 0, 1, 2)
		if got := c.scheduler(i); got != first {
			t.Fatalf("after the split, machine %s sees the scheduler on %s, want %s", c.names[i], got, first)
		}
	}
}

// A machine whose connection dropped stays gone, whatever presences of it a third machine relays after the drop:
// b cannot tell one published before the drop from one published since.
func TestGossipRelayedPresenceOfADroppedMachine(t *testing.T) {
	onFakeClock(t)
	c := newCluster(t, 3)
	for i := range 3 {
		c.eventually(i, "a on, b on, c on", 0, 1, 2)
	}
	// What b's pubsub delivers, in the order it delivers it to b's own subscription too.
	probe, err := c.nodes[1].topic.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(probe.Cancel)
	// a and b split, a and c still linked: b sees a gone at once, and c relays a's presences to b.
	c.split(0, 1)
	c.eventually(1, "a gone, b on, c on")
	a, relay := c.nodes[0].Host.ID(), c.nodes[2].Host.ID()
	c.await(probe, "presence of a relayed by c", func(m *pubsub.Message) bool {
		return m.GetFrom() == a && m.ReceivedFrom == relay
	}, func() { c.announce(0) })
	// A presence of c delivered after it, with a CPU of its own: once b records that one, it has read a's.
	marked := func(m *pubsub.Message) bool {
		var p Presence
		return m.GetFrom() == relay && json.Unmarshal(m.Data, &p) == nil && p.CPU == 99
	}
	c.await(probe, "marked presence of c", marked, func() {
		if err := c.nodes[2].Announce(c.ctx, Presence{Machine: "c", State: On, CPU: 99}); err != nil {
			t.Fatal(err)
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for !slices.ContainsFunc(c.nodes[1].Table.All(), func(s Seen) bool { return s.Machine == "c" && s.CPU == 99 }) {
		if time.Now().After(deadline) {
			t.Fatal("b never recorded the marked presence of c")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := c.view(1); got != "a gone, b on, c on" {
		t.Fatalf("b sees [%s], want a still gone", got)
	}
}

func TestGossipSilentMachineGoes(t *testing.T) {
	f := onFakeClock(t)
	c := newCluster(t, 3)
	for i := range 3 {
		c.eventually(i, "a on, b on, c on", 0, 1, 2)
	}
	// c stops announcing, its connections up: gone for the others once Gone has passed since its last presence.
	// Its presences still on their way arrive first.
	time.Sleep(500 * time.Millisecond)
	f.Advance(Gone + time.Second)
	c.eventually(0, "a on, b on, c gone", 0, 1)
	c.eventually(1, "a on, b on, c gone", 0, 1)
	// A paused machine is still there, and the scheduler may run on it.
	if err := c.nodes[2].Announce(c.ctx, Presence{Machine: "c", State: Paused}); err != nil {
		t.Fatal(err)
	}
	c.eventually(0, "a on, b on, c paused", 0, 1)
}

func TestGossipOnlyMembersSigningForThemselves(t *testing.T) {
	onFakeClock(t)
	c := newCluster(t, 2) // c is not on the list
	c.eventually(0, "a on, b on", 0, 1, 2)
	c.eventually(1, "a on, b on", 0, 1, 2)
	// b signs a presence that says it is a: dropped.
	forged, err := json.Marshal(Presence{Machine: "forged", Peer: c.nodes[0].Me(), State: On})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.nodes[1].topic.Publish(c.ctx, forged); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	c.announce(0, 1)
	time.Sleep(300 * time.Millisecond)
	if got := c.view(0); got != "a on, b on" {
		t.Fatalf("a sees [%s]", got)
	}
}

// A machine whose daemon started before it could be on the members list (no gh yet) joins the others once it is
// on, with no restart. mDNS told each machine of the others once, while they were not members of each other's
// lists, and tells them again only once its records expire, near an hour later: the rounds of dials connect
// them meanwhile. Real hosts, each behind its gater with the loopback in its LAN, on ports of their own.
func TestJoinsOnceOnTheList(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	type machine struct {
		node *Node
		gate *Gater
	}
	var ms []machine
	for range 3 {
		k, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		g := NewGater(LocalLAN(true))
		h, err := NewHost(k, 0, g)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		n, err := Join(ctx, h, g.Allowed, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, machine{n, g})
	}
	a, b, c := ms[0], ms[1], ms[2]
	id := func(m machine) peer.ID { return m.node.Host.ID() }
	others := func(m machine) []peer.ID {
		var out []peer.ID
		for _, o := range ms {
			if o != m {
				out = append(out, id(o))
			}
		}
		return out
	}
	connected := func(m, o machine) bool { return m.node.Host.Network().Connectedness(id(o)) == network.Connected }
	// a and b are the cluster, members of each other's lists; c cannot read the list yet: it lets no one in.
	a.gate.Allow([]peer.ID{id(b)})
	b.gate.Allow([]peer.ID{id(a)})
	// mDNS tells each machine of the others, once: a and b connect, c stays alone.
	for _, m := range ms {
		for _, o := range ms {
			if o != m {
				found{m.node, ctx}.HandlePeerFound(peer.AddrInfo{ID: id(o), Addrs: o.node.Host.Addrs()})
			}
		}
	}
	if !connected(a, b) || connected(c, a) || connected(c, b) {
		t.Fatalf("before c is on the list: a-b %v, c-a %v, c-b %v, want a and b connected, c alone", connected(a, b), connected(c, a), connected(c, b))
	}
	// c gets on the list and reads it at once; a and b read it a few rounds later, each at its own minute. Every
	// machine dials the members it reads each round, as the daemon's presence loop does.
	c.gate.Allow(others(c))
	deadline := time.Now().Add(10 * time.Second)
	for round := 0; !connected(c, a) || !connected(c, b); round++ {
		if time.Now().After(deadline) {
			t.Fatalf("10 seconds after c is on the lists, c-a %v, c-b %v, want c connected to both", connected(c, a), connected(c, b))
		}
		if round == 3 {
			a.gate.Allow(others(a))
			b.gate.Allow(others(b))
		}
		for _, m := range ms {
			var members []peer.ID
			for _, p := range others(m) {
				if m.gate.Allowed(p) {
					members = append(members, p)
				}
			}
			m.node.Dial(ctx, members, time.Second)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestStreamsAnswerMembersOnly(t *testing.T) {
	c := newCluster(t, 2)
	c.nodes[1].Handle(c.ctx, ControlProtocol, func(_ context.Context, from peer.ID, req json.RawMessage) any {
		return map[string]string{"from": from.String(), "echo": string(req)}
	})
	var ans map[string]string
	if err := c.nodes[0].Ask(c.ctx, c.nodes[1].Host.ID(), ControlProtocol, map[string]string{"op": "pause"}, &ans); err != nil {
		t.Fatal(err)
	}
	if ans["from"] != c.nodes[0].Me() || ans["echo"] != `{"op":"pause"}` {
		t.Fatalf("answer %v", ans)
	}
	if err := c.nodes[2].Ask(c.ctx, c.nodes[1].Host.ID(), ControlProtocol, map[string]string{"op": "pause"}, &ans); err == nil {
		t.Fatal("a machine not on the list gets no answer")
	}
}
