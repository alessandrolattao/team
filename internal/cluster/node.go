package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/libp2p/go-libp2p"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/discovery/mdns"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"
)

// The protocols of the streams between two machines, one JSON request and one JSON answer each: the scheduler
// assigning an issue to a machine, a command to a machine (pause, resume, a start the user asked for, to the
// scheduler's machine), the nudge of a comment just written, to the machines of its recipient, which read that
// repository's comments at once, and the memory sync (a file of an account's memory, or the index of the accounts
// two machines share).
const (
	AssignProtocol  protocol.ID = "/team/assign/1"
	ControlProtocol protocol.ID = "/team/control/1"
	NudgeProtocol   protocol.ID = "/team/nudge/1"
	MemoryProtocol  protocol.ID = "/team/memory/1"
)

// MaxMessage is the largest request or answer of a stream; MaxMemoryMessage of the memory sync's, which carry a
// file of up to 1 MiB, or an index.
const (
	MaxMessage       = 1 << 20
	MaxMemoryMessage = 8 << 20
)

// Port is the port the cluster listens on, TCP and QUIC (TEAM_PORT overrides it); MDNSService is the mDNS
// service its machines find each other with.
const (
	Port        = 47100
	MDNSService = "_team._udp"
)

// NewHost is the machine's libp2p host: its key, TCP and QUIC on that port on every interface, the gater in front
// of every connection; no relay, no DHT, no AutoRelay, no hole punching, no UPnP, its reachability private.
func NewHost(key crypto.PrivKey, port int, g *Gater) (host.Host, error) {
	p := strconv.Itoa(port)
	return libp2p.New(
		libp2p.Identity(key),
		libp2p.ListenAddrStrings(
			"/ip4/0.0.0.0/tcp/"+p, "/ip4/0.0.0.0/udp/"+p+"/quic-v1",
			"/ip6/::/tcp/"+p, "/ip6/::/udp/"+p+"/quic-v1",
		),
		libp2p.Transport(tcp.NewTCPTransport),
		libp2p.Transport(quic.NewTransport),
		libp2p.ConnectionGater(g),
		libp2p.DisableRelay(),
		libp2p.ForceReachabilityPrivate(),
	)
}

// Node is this machine in the cluster: its host, the presences it hears, the members it may talk to.
type Node struct {
	Host  host.Host
	Table *Table

	allowed func(peer.ID) bool
	log     func(string)
	topic   *pubsub.Topic
	sub     *pubsub.Subscription

	mu     sync.Mutex
	static map[peer.ID]bool // TEAM_PEERS: dialled whatever the peerstore forgets
}

// Join puts the node on the cluster through that host: it joins the presences' topic, records each presence a
// member signs for itself, and marks a member gone as soon as its last connection drops. allowed says who is a
// member (the gater's list); log writes one line of the daemon's log.
func Join(ctx context.Context, h host.Host, allowed func(peer.ID) bool, log func(string)) (*Node, error) {
	ps, err := pubsub.NewGossipSub(ctx, h)
	if err != nil {
		return nil, err
	}
	topic, err := ps.Join(PresenceTopic)
	if err != nil {
		return nil, err
	}
	sub, err := topic.Subscribe()
	if err != nil {
		return nil, err
	}
	n := &Node{Host: h, Table: NewTable(), allowed: allowed, log: log, topic: topic, sub: sub, static: map[peer.ID]bool{}}
	h.Network().Notify(&network.NotifyBundle{DisconnectedF: func(nw network.Network, c network.Conn) {
		if nw.Connectedness(c.RemotePeer()) != network.Connected {
			n.Table.Dropped(c.RemotePeer().String())
		}
	}})
	go n.receive(ctx)
	return n, nil
}

// Me is this machine's peer ID.
func (n *Node) Me() string { return n.Host.ID().String() }

// receive records the presences heard: only a member's, only one signed by the machine it describes, and only
// while that machine is connected to this one.
func (n *Node) receive(ctx context.Context) {
	me := n.Host.ID()
	connected := func(p peer.ID) bool {
		return p == me || n.Host.Network().Connectedness(p) == network.Connected
	}
	for {
		msg, err := n.sub.Next(ctx)
		if err != nil {
			return
		}
		from := msg.GetFrom()
		if from != me && !n.allowed(from) {
			continue
		}
		var p Presence
		if err := json.Unmarshal(msg.Data, &p); err != nil || p.Peer != from.String() {
			continue
		}
		// One read off a connection that dropped meanwhile, or one of a machine not connected to this one,
		// whoever relayed it, may be from before its drop: the machine stays gone until it is connected again and
		// a presence of it comes. Checked and recorded in one step, so a drop in between is not lost.
		n.Table.HeardIf(p, func() bool { return connected(msg.ReceivedFrom) && connected(from) })
	}
}

// Announce publishes the machine's presence, and records it as the others will.
func (n *Node) Announce(ctx context.Context, p Presence) error {
	p.Peer = n.Me()
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	n.Table.Heard(p)
	return n.topic.Publish(ctx, b)
}

// Handler answers one request of a protocol, from that member: its answer is sent back as JSON.
type Handler func(ctx context.Context, from peer.ID, req json.RawMessage) any

// Handle answers the streams of a protocol, from members only, their requests up to MaxMessage.
func (n *Node) Handle(ctx context.Context, proto protocol.ID, h Handler) {
	n.HandleUpTo(ctx, proto, MaxMessage, h)
}

// HandleUpTo answers the streams of a protocol, from members only, their requests up to limit bytes.
func (n *Node) HandleUpTo(ctx context.Context, proto protocol.ID, limit int64, h Handler) {
	n.Host.SetStreamHandler(proto, func(s network.Stream) {
		defer func() { _ = s.Close() }() // the answer is written, or the stream is broken either way
		from := s.Conn().RemotePeer()
		if !n.allowed(from) {
			_ = s.Reset() // not a member: nothing to say
			return
		}
		var req json.RawMessage
		if err := json.NewDecoder(io.LimitReader(s, limit)).Decode(&req); err != nil {
			_ = s.Reset() // nothing readable came: nothing to answer
			return
		}
		if err := json.NewEncoder(s).Encode(h(ctx, from, req)); err != nil {
			n.log("answer to " + from.String() + " on " + string(proto) + " lost: " + err.Error())
		}
	})
}

// Ask sends one request to that machine on a protocol and reads its answer into ans, up to MaxMessage.
func (n *Node) Ask(ctx context.Context, to peer.ID, proto protocol.ID, req, ans any) error {
	return n.AskUpTo(ctx, to, proto, MaxMessage, req, ans)
}

// AskUpTo sends one request to that machine on a protocol and reads its answer into ans, up to limit bytes.
func (n *Node) AskUpTo(ctx context.Context, to peer.ID, proto protocol.ID, limit int64, req, ans any) error {
	s, err := n.Host.NewStream(ctx, to, proto)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }() // the answer is read, or the stream is broken either way
	if deadline, ok := ctx.Deadline(); ok {
		_ = s.SetDeadline(deadline) // a transport without deadlines still ends with the context
	}
	if err := json.NewEncoder(s).Encode(req); err != nil {
		return err
	}
	if err := s.CloseWrite(); err != nil {
		return err
	}
	if err := json.NewDecoder(io.LimitReader(s, limit)).Decode(ans); err != nil {
		return fmt.Errorf("no answer from %s: %w", to, err)
	}
	return nil
}

// AddStatic adds peers to dial whatever happens, with their addresses: TEAM_PEERS.
func (n *Node) AddStatic(peers []peer.AddrInfo) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range peers {
		n.static[p.ID] = true
		n.Host.Peerstore().AddAddrs(p.ID, p.Addrs, peerstore.PermanentAddrTTL)
	}
}

// AddKnown adds addresses known of members, from an earlier run (the last known addresses).
func (n *Node) AddKnown(known map[string][]string) {
	for id, addrs := range known {
		p, err := peer.Decode(id)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if m, err := ma.NewMultiaddr(a); err == nil {
				n.Host.Peerstore().AddAddr(p, m, peerstore.RecentlyConnectedAddrTTL)
			}
		}
	}
}

// Known are the addresses of the members connected now, to dial them again at the next start.
func (n *Node) Known() map[string][]string {
	out := map[string][]string{}
	for _, p := range n.Host.Network().Peers() {
		if !n.allowed(p) {
			continue
		}
		for _, a := range n.Host.Peerstore().Addrs(p) {
			out[p.String()] = append(out[p.String()], a.String())
		}
		slices.Sort(out[p.String()])
	}
	return out
}

// Dial connects to the members not connected, at the addresses known of them; each dial ends within the
// timeout. The gater keeps the addresses outside the LAN out.
func (n *Node) Dial(ctx context.Context, members []peer.ID, timeout time.Duration) {
	n.mu.Lock()
	want := slices.Clone(members)
	for p := range n.static {
		want = append(want, p)
	}
	n.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range want {
		if p == n.Host.ID() || n.Host.Network().Connectedness(p) == network.Connected || !n.allowed(p) {
			continue
		}
		addrs := n.Host.Peerstore().Addrs(p)
		if len(addrs) == 0 {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			_ = n.Host.Connect(c, peer.AddrInfo{ID: p, Addrs: addrs}) // tried again at the next round
		})
	}
	wg.Wait()
}

// FindByMDNS finds the machines on the LAN with mDNS, keeps their addresses and connects to the members.
func (n *Node) FindByMDNS(ctx context.Context) (io.Closer, error) {
	s := mdns.NewMdnsService(n.Host, MDNSService, found{n, ctx})
	if err := s.Start(); err != nil {
		return nil, err
	}
	return s, nil
}

// found is what mDNS calls with a peer it found.
type found struct {
	n   *Node
	ctx context.Context
}

// HandlePeerFound keeps the addresses of the peer mDNS found, a member or not, and connects to a member. mDNS
// tells of each peer once, and again only once its records expire (3200 seconds): the addresses are kept for an
// hour, past that, so a peer found before it, or this machine, was on the members list is connected by the
// rounds of dials once both are on it, with no restart. The gater still lets in only the members.
func (f found) HandlePeerFound(p peer.AddrInfo) {
	if p.ID == f.n.Host.ID() {
		return
	}
	f.n.Host.Peerstore().AddAddrs(p.ID, p.Addrs, peerstore.AddressTTL)
	if !f.n.allowed(p.ID) {
		return
	}
	c, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	_ = f.n.Host.Connect(c, p) // the next round of dials tries again
}

// Disconnect closes the connections to the peers that are no longer members.
func (n *Node) Disconnect() {
	for _, p := range n.Host.Network().Peers() {
		if !n.allowed(p) {
			_ = n.Host.Network().ClosePeer(p) // gone already is fine
		}
	}
}

// ParsePeers reads TEAM_PEERS: multiaddresses with their /p2p/<peer id>, separated by commas or spaces.
func ParsePeers(s string) ([]peer.AddrInfo, error) {
	var out []peer.AddrInfo
	for _, f := range splitList(s) {
		p, err := peer.AddrInfoFromString(f)
		if err != nil {
			return nil, fmt.Errorf("TEAM_PEERS: %s: %w", f, err)
		}
		out = append(out, *p)
	}
	return out, nil
}

func splitList(s string) []string {
	return strings.FieldsFunc(s, func(c rune) bool { return c == ',' || unicode.IsSpace(c) })
}

// ReadKnown reads the last known addresses of the members, none when the file is missing or unreadable.
func ReadKnown(path string) map[string][]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var known map[string][]string
	if json.Unmarshal(b, &known) != nil {
		return nil
	}
	return known
}

// WriteJSON writes a value as indented JSON in one step: written whole under another name, then renamed.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + "." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}
