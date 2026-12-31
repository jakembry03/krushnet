package devices

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	mdns "github.com/miekg/dns"
)

// HostnameSource looks up the name a device goes by on the local network.
type HostnameSource interface {
	Lookup(ctx context.Context, ip string) (string, error)
}

// RouterPTR asks a LAN DNS server (normally the ISP router) for the reverse
// name of an address. Routers that run DHCP answer with the hostname each device
// sent when it asked for its address, e.g. 192.168.1.6 → "Batman.lan".
type RouterPTR struct {
	Server  string // host or host:port
	Timeout time.Duration
}

func (p RouterPTR) Lookup(ctx context.Context, ip string) (string, error) {
	arpa, err := mdns.ReverseAddr(ip)
	if err != nil {
		return "", err
	}
	server := p.Server
	if _, _, err := net.SplitHostPort(server); err != nil {
		server = net.JoinHostPort(server, "53")
	}
	timeout := p.Timeout
	if timeout == 0 {
		timeout = time.Second
	}
	c := &mdns.Client{Timeout: timeout}
	m := new(mdns.Msg)
	m.SetQuestion(arpa, mdns.TypePTR)
	resp, _, err := c.ExchangeContext(ctx, m, server)
	if err != nil {
		return "", err
	}
	if resp.Rcode != mdns.RcodeSuccess {
		return "", nil
	}
	for _, rr := range resp.Answer {
		if ptr, ok := rr.(*mdns.PTR); ok {
			return ShortHostname(ptr.Ptr), nil
		}
	}
	return "", nil
}

// ShortHostname turns "Batman.lan." into "Batman", the form DHCP hostnames take.
// Names that are not plain hostnames (empty, or reverse-zone echoes) give "".
func ShortHostname(name string) string {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".")
	lower := strings.ToLower(name)
	if name == "" || strings.HasSuffix(lower, ".in-addr.arpa") || strings.HasSuffix(lower, ".ip6.arpa") {
		return ""
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	if len(name) > 63 {
		return ""
	}
	for _, c := range name {
		if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return ""
		}
	}
	return name
}

const (
	hostnameRetry   = 10 * time.Minute // a device with no name yet
	hostnameRefresh = 6 * time.Hour    // a device that already has one
	hostnamesPerRun = 32
)

// RefreshHostnames looks up names for devices with an IPv4 address: soon for
// devices without a hostname, every few hours for the rest. A name from the
// router replaces the stored hostname; an empty answer never clears one (so DHCP
// hostnames survive once krushnet runs DHCP and the router knows nothing).
// The friendly name set in the dashboard is never touched.
func (r *Registry) RefreshHostnames(ctx context.Context) {
	if r.Hostnames == nil {
		return
	}
	if r.hostTried == nil {
		r.hostTried = map[int64]time.Time{}
	}
	now := r.now()
	type job struct {
		id       int64
		ip, have string
	}
	var jobs []job
	r.mu.RLock()
	for id, e := range r.byID {
		if !isIPv4(e.dev.IP) {
			continue
		}
		wait := hostnameRefresh
		if e.dev.Hostname == "" {
			wait = hostnameRetry
		}
		if last, ok := r.hostTried[id]; ok && now.Sub(last) < wait {
			continue
		}
		jobs = append(jobs, job{id, e.dev.IP, e.dev.Hostname})
		if len(jobs) == hostnamesPerRun {
			break
		}
	}
	r.mu.RUnlock()

	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		r.hostTried[j.id] = now
		name, err := r.Hostnames.Lookup(ctx, j.ip)
		if err != nil {
			slog.Debug("hostname lookup", "ip", j.ip, "err", err)
			continue
		}
		if name == "" || name == j.have {
			continue
		}
		if err := r.setHostname(ctx, j.id, j.ip, name); err != nil {
			slog.Error("save hostname", "id", j.id, "err", err)
		}
	}
}

// setHostname stores name for device id if it still uses ip.
func (r *Registry) setHostname(ctx context.Context, id int64, ip, name string) error {
	r.mu.Lock()
	e, ok := r.byID[id]
	if !ok || e.dev.IP != ip {
		r.mu.Unlock()
		return nil
	}
	e.dev.Hostname = name
	d := e.snapshot()
	r.mu.Unlock()
	if err := r.st.SaveDevice(ctx, d); err != nil {
		return fmt.Errorf("device %d: %w", id, err)
	}
	return nil
}
