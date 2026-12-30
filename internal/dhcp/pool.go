// Package dhcp implements a small DHCPv4 server that hands out krushnet as the DNS server.
package dhcp

import (
	"errors"
	"net/netip"
	"sync"
	"time"

	"krushnet/internal/store"
)

var ErrPoolExhausted = errors.New("no free addresses in the DHCP range")

const (
	offerHold   = 60 * time.Second
	declineHold = 10 * time.Minute
)

type lease struct {
	mac      string
	ip       netip.Addr
	hostname string
	expires  time.Time
	static   bool
	offered  bool // tentative hold from an OFFER, not yet committed
}

// Pool tracks address assignments. It is safe for concurrent use.
type Pool struct {
	mu       sync.Mutex
	start    netip.Addr
	end      netip.Addr
	excluded map[netip.Addr]bool // server and gateway addresses
	byMAC    map[string]*lease
	byIP     map[netip.Addr]*lease
	declined map[netip.Addr]time.Time
}

func NewPool(start, end netip.Addr, excluded ...netip.Addr) *Pool {
	p := &Pool{start: start, end: end, excluded: map[netip.Addr]bool{},
		byMAC: map[string]*lease{}, byIP: map[netip.Addr]*lease{}, declined: map[netip.Addr]time.Time{}}
	for _, a := range excluded {
		p.excluded[a] = true
	}
	return p
}

// Load adds persisted leases (including static reservations).
func (p *Pool) Load(ls []store.Lease) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range ls {
		ip, err := netip.ParseAddr(l.IP)
		if err != nil {
			continue
		}
		p.setLocked(&lease{mac: l.MAC, ip: ip, hostname: l.Hostname, expires: time.Unix(l.Expires, 0), static: l.Static})
	}
}

func (p *Pool) inRange(ip netip.Addr) bool {
	return ip.Is4() && !ip.Less(p.start) && !p.end.Less(ip)
}

func (p *Pool) setLocked(l *lease) {
	if old, ok := p.byMAC[l.mac]; ok && old.ip != l.ip {
		if p.byIP[old.ip] == old {
			delete(p.byIP, old.ip)
		}
	}
	if other, ok := p.byIP[l.ip]; ok && other.mac != l.mac {
		delete(p.byMAC, other.mac)
	}
	p.byMAC[l.mac] = l
	p.byIP[l.ip] = l
}

// usableLocked reports whether ip may be given to mac right now.
func (p *Pool) usableLocked(ip netip.Addr, mac string, now time.Time) bool {
	if p.excluded[ip] {
		return false
	}
	l, ok := p.byIP[ip]
	if ok && l.mac == mac && l.static {
		// Reservations may sit outside the dynamic range.
		return true
	}
	if !p.inRange(ip) {
		return false
	}
	if until, ok := p.declined[ip]; ok && now.Before(until) {
		return false
	}
	if !ok || l.mac == mac {
		return true
	}
	// Static reservations and unexpired leases belong to their owner.
	return !l.static && !now.Before(l.expires)
}

// Offer picks an address for mac and holds it briefly. requested is the client's
// preferred address (may be invalid).
func (p *Pool) Offer(mac string, requested netip.Addr, now time.Time) (netip.Addr, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if l, ok := p.byMAC[mac]; ok {
		if l.static {
			return l.ip, nil
		}
		if p.usableLocked(l.ip, mac, now) {
			if !now.Before(l.expires) {
				l.expires, l.offered = now.Add(offerHold), true
			}
			return l.ip, nil
		}
	}
	pick := netip.Addr{}
	if requested.IsValid() && p.usableLocked(requested, mac, now) {
		pick = requested
	} else {
		// First address nobody has ever held, else the longest-expired one.
		var oldest *lease
		for ip := p.start; ip.IsValid() && !p.end.Less(ip); ip = ip.Next() {
			if !p.usableLocked(ip, mac, now) {
				continue
			}
			l, held := p.byIP[ip]
			if !held {
				pick = ip
				break
			}
			if oldest == nil || l.expires.Before(oldest.expires) {
				oldest = l
			}
		}
		if !pick.IsValid() && oldest != nil {
			pick = oldest.ip
		}
	}
	if !pick.IsValid() {
		return netip.Addr{}, ErrPoolExhausted
	}
	p.setLocked(&lease{mac: mac, ip: pick, expires: now.Add(offerHold), offered: true})
	return pick, nil
}

// Commit confirms ip for mac (a DHCPREQUEST). It returns false if the address
// cannot be given to this client, in which case the server should NAK.
func (p *Pool) Commit(mac string, ip netip.Addr, hostname string, leaseTime time.Duration, now time.Time) (store.Lease, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l, ok := p.byMAC[mac]; ok && l.static && l.ip != ip {
		return store.Lease{}, false
	}
	if !p.usableLocked(ip, mac, now) {
		return store.Lease{}, false
	}
	l, ok := p.byMAC[mac]
	static := ok && l.static
	if hostname == "" && ok {
		hostname = l.hostname
	}
	nl := &lease{mac: mac, ip: ip, hostname: hostname, expires: now.Add(leaseTime), static: static}
	p.setLocked(nl)
	delete(p.declined, ip)
	return store.Lease{MAC: mac, IP: ip.String(), Hostname: hostname, Expires: nl.expires.Unix(), Static: static}, true
}

// Release ends a lease early but remembers the MAC→IP mapping so the device gets
// the same address next time if it is still free.
func (p *Pool) Release(mac string, now time.Time) (store.Lease, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.byMAC[mac]
	if !ok || l.offered {
		return store.Lease{}, false
	}
	l.expires = now
	return store.Lease{MAC: l.mac, IP: l.ip.String(), Hostname: l.hostname, Expires: now.Unix(), Static: l.static}, true
}

// Decline records that a client found ip already in use on the network.
func (p *Pool) Decline(mac string, ip netip.Addr, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.declined[ip] = now.Add(declineHold)
	if l, ok := p.byIP[ip]; ok && l.mac == mac && !l.static {
		delete(p.byIP, ip)
		delete(p.byMAC, mac)
	}
}

// Reserve sets a static reservation, replacing any lease for that MAC or IP.
func (p *Pool) Reserve(mac string, ip netip.Addr, hostname string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setLocked(&lease{mac: mac, ip: ip, hostname: hostname, static: true})
}

// Forget removes everything known about mac.
func (p *Pool) Forget(mac string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l, ok := p.byMAC[mac]; ok {
		delete(p.byMAC, mac)
		if p.byIP[l.ip] == l {
			delete(p.byIP, l.ip)
		}
	}
}

// Owns reports whether ip is in this pool's range.
func (p *Pool) Owns(ip netip.Addr) bool { return p.inRange(ip) }
