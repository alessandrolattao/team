package cluster

import (
	"net"
	"sync"

	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

// LAN tells whether an IP address is inside the machine's own LAN.
type LAN func(net.IP) bool

// LocalLAN is the machine's own LAN, read from its interfaces at each call (they change: another Wi-Fi, a new
// DHCP lease): an address inside one of their private IPv4 networks or IPv6 ULA networks, or an IPv6
// link-local address. With loopback, 127.0.0.0/8 and ::1 too (TEAM_LOOPBACK=on, for the tests: several daemons
// on one host).
func LocalLAN(loopback bool) LAN {
	return func(ip net.IP) bool {
		if loopback && ip.IsLoopback() {
			return true
		}
		if ip.IsLinkLocalUnicast() && ip.To4() == nil {
			return true
		}
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return false
		}
		return InNets(ip, addrs)
	}
}

// InNets tells whether the IP address is inside one of those interface networks that is private: an IPv4
// network of RFC 1918 or an IPv6 ULA network (fc00::/7). A public network of an interface does not count, nor
// a loopback one.
func InNets(ip net.IP, addrs []net.Addr) bool {
	if !ip.IsPrivate() {
		return false
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || !n.IP.IsPrivate() {
			continue
		}
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Gater is the connection gater of the cluster's host: in both directions it lets through only the peers on the
// members list and only remote addresses inside the LAN.
type Gater struct {
	lan LAN

	mu      sync.RWMutex
	allowed map[peer.ID]bool
}

// NewGater is a gater for that LAN, with no peer allowed yet.
func NewGater(lan LAN) *Gater { return &Gater{lan: lan, allowed: map[peer.ID]bool{}} }

// Allow makes those peers the only ones allowed, in place of the ones before.
func (g *Gater) Allow(ids []peer.ID) {
	m := make(map[peer.ID]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.allowed = m
}

// Allowed tells whether the peer is on the members list.
func (g *Gater) Allowed(id peer.ID) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.allowed[id]
}

// InLAN tells whether the multiaddress names an IP address inside the LAN; one with no IP address (a DNS name, a
// relay) is not.
func (g *Gater) InLAN(addr ma.Multiaddr) bool {
	if addr == nil {
		return false
	}
	ip, err := manet.ToIP(addr)
	if err != nil {
		return false
	}
	return g.lan(ip)
}

// InterceptPeerDial allows a dial only to a member.
func (g *Gater) InterceptPeerDial(p peer.ID) bool { return g.Allowed(p) }

// InterceptAddrDial allows a dial only to a member, and only to an address inside the LAN.
func (g *Gater) InterceptAddrDial(p peer.ID, addr ma.Multiaddr) bool {
	return g.Allowed(p) && g.InLAN(addr)
}

// InterceptAccept allows an inbound connection only from an address inside the LAN.
func (g *Gater) InterceptAccept(c network.ConnMultiaddrs) bool { return g.InLAN(c.RemoteMultiaddr()) }

// InterceptSecured allows a connection, once the peer proved its key, only with a member and only from or to an
// address inside the LAN.
func (g *Gater) InterceptSecured(_ network.Direction, p peer.ID, c network.ConnMultiaddrs) bool {
	return g.Allowed(p) && g.InLAN(c.RemoteMultiaddr())
}

// InterceptUpgraded lets through what passed the checks before.
func (g *Gater) InterceptUpgraded(network.Conn) (bool, control.DisconnectReason) { return true, 0 }
