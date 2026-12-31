// Package neighbors reads the host's ARP/NDP neighbor table, which maps the IPv4
// and IPv6 addresses of devices on the local network to their MAC addresses.
// krushnet uses it to recognise one device behind several addresses (its IPv4
// address plus its rotating IPv6 addresses).
package neighbors

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

// Table reads the neighbor table. New returns nil on systems where it is unsupported.
type Table struct {
	mu       sync.Mutex
	prefixes []netip.Prefix
	loadedAt time.Time
}

// Key is the canonical form of an address used as a map key: unmapped, without zone.
func Key(a netip.Addr) string { return a.Unmap().WithZone("").String() }

// OnLink reports whether ip is on a network directly attached to this host, so
// that it can have a neighbor entry. Loopback and routed clients (WireGuard,
// Tailscale, other subnets) are not.
func (t *Table) OnLink(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap().WithZone("")
	if a.IsLoopback() || a.IsUnspecified() {
		return false
	}
	if a.IsLinkLocalUnicast() {
		return true
	}
	for _, p := range t.localPrefixes() {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (t *Table) localPrefixes() []netip.Prefix {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.loadedAt) < time.Minute && t.prefixes != nil {
		return t.prefixes
	}
	var out []netip.Prefix
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ones, bits := n.Mask.Size()
			if ones == bits { // a host address (/32, /128) says nothing about the link
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				continue
			}
			out = append(out, netip.PrefixFrom(ip.Unmap(), ones).Masked())
		}
	}
	t.prefixes, t.loadedAt = out, time.Now()
	return out
}

// Probe sends one empty UDP packet to ip (discard port 9). The kernel must
// resolve the address to send it, which creates the neighbor entry. The packet
// itself is harmless; the device drops it or answers "port unreachable".
func (t *Table) Probe(ip string) {
	c, err := net.DialTimeout("udp", net.JoinHostPort(ip, "9"), time.Second)
	if err != nil {
		return
	}
	c.Write(nil)
	c.Close()
}
