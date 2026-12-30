package dns

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	mdns "github.com/miekg/dns"

	"krushnet/internal/config"
)

// Upstream sends one query to one resolver.
type Upstream interface {
	Name() string
	Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error)
}

// NewUpstream builds an upstream from configuration.
func NewUpstream(u config.Upstream, timeout time.Duration) (Upstream, error) {
	name := u.Name
	if name == "" {
		name = u.Address
	}
	switch u.Type {
	case "doh":
		return newDoH(name, u, timeout)
	case "dot":
		host := u.ServerName
		if host == "" {
			h, _, err := net.SplitHostPort(u.Address)
			if err != nil {
				return nil, fmt.Errorf("dot %s: %w", u.Address, err)
			}
			host = h
		}
		return &dotUpstream{name: name, addr: u.Address, client: &mdns.Client{
			Net: "tcp-tls", Timeout: timeout,
			TLSConfig: &tls.Config{ServerName: host, MinVersion: minTLS(u)},
		}, pool: make(chan *mdns.Conn, 4)}, nil
	case "udp":
		return &udpUpstream{name: name, addr: u.Address,
			udp: &mdns.Client{Net: "udp", Timeout: timeout},
			tcp: &mdns.Client{Net: "tcp", Timeout: timeout}}, nil
	}
	return nil, fmt.Errorf("unknown upstream type %q", u.Type)
}

func minTLS(u config.Upstream) uint16 {
	if u.AllowTLS12 {
		return tls.VersionTLS12
	}
	return tls.VersionTLS13
}

// ---- DNS over HTTPS (RFC 8484) ----

type dohUpstream struct {
	name   string
	url    string
	client *http.Client
}

func newDoH(name string, u config.Upstream, timeout time.Duration) (*dohUpstream, error) {
	parsed, err := url.Parse(u.Address)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return nil, fmt.Errorf("doh address %q must be an https:// URL", u.Address)
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: timeout,
		TLSClientConfig:     &tls.Config{MinVersion: minTLS(u), ServerName: u.ServerName},
		Proxy:               nil,
	}
	if u.BootstrapIP != "" {
		ip := net.ParseIP(u.BootstrapIP)
		if ip == nil {
			return nil, fmt.Errorf("bootstrap_ip %q is not an IP", u.BootstrapIP)
		}
		// Dial the bootstrap IP instead of resolving the URL's host through ourselves.
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
	} else {
		tr.DialContext = dialer.DialContext
	}
	return &dohUpstream{name: name, url: u.Address, client: &http.Client{Transport: tr, Timeout: timeout}}, nil
}

func (d *dohUpstream) Name() string { return d.name }

func (d *dohUpstream) Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	m := req.Copy()
	m.Id = 0 // RFC 8484 §4.1: use ID 0 for cache friendliness
	wire, err := m.Pack()
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/dns-message")
	hreq.Header.Set("Accept", "application/dns-message")
	resp, err := d.client.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("doh %s: HTTP %d", d.name, resp.StatusCode)
	}
	out := new(mdns.Msg)
	if err := out.Unpack(body); err != nil {
		return nil, fmt.Errorf("doh %s: %w", d.name, err)
	}
	out.Id = req.Id
	return out, nil
}

// ---- DNS over TLS (RFC 7858) with connection reuse ----

type dotUpstream struct {
	name   string
	addr   string
	client *mdns.Client
	pool   chan *mdns.Conn
}

func (d *dotUpstream) Name() string { return d.name }

func (d *dotUpstream) conn(ctx context.Context) (*mdns.Conn, bool, error) {
	select {
	case c := <-d.pool:
		return c, true, nil
	default:
	}
	c, err := d.client.DialContext(ctx, d.addr)
	return c, false, err
}

func (d *dotUpstream) put(c *mdns.Conn) {
	select {
	case d.pool <- c:
	default:
		c.Close()
	}
}

func (d *dotUpstream) Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	for attempt := 0; attempt < 2; attempt++ {
		c, reused, err := d.conn(ctx)
		if err != nil {
			return nil, err
		}
		resp, _, err := d.client.ExchangeWithConnContext(ctx, req, c)
		if err != nil {
			c.Close()
			// A pooled connection may have been closed by the server while idle; retry once fresh.
			if reused && ctx.Err() == nil {
				continue
			}
			return nil, err
		}
		d.put(c)
		return resp, nil
	}
	return nil, errors.New("dot: exchange failed")
}

// ---- plain DNS ----

type udpUpstream struct {
	name     string
	addr     string
	udp, tcp *mdns.Client
}

func (u *udpUpstream) Name() string { return u.name }

func (u *udpUpstream) Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	resp, _, err := u.udp.ExchangeContext(ctx, req, u.addr)
	if err == nil && resp.Truncated {
		resp, _, err = u.tcp.ExchangeContext(ctx, req, u.addr)
	}
	return resp, err
}

// ---- failover ----

const (
	failuresBeforeDown = 2
	downFor            = 30 * time.Second
)

type upstreamState struct {
	Upstream
	failures  atomic.Int32
	downUntil atomic.Int64 // unix nanos
	mu        sync.Mutex
	lastErr   string
	lastOK    time.Time
}

type UpstreamStatus struct {
	Name    string    `json:"name"`
	Healthy bool      `json:"healthy"`
	LastErr string    `json:"last_error"`
	LastOK  time.Time `json:"last_ok"`
}

// Resolver tries upstreams in order, skipping ones that recently failed.
type Resolver struct {
	ups []*upstreamState
	now func() time.Time

	// OnAllFailed is called when every upstream failed a query; OnRecovered when one
	// succeeds again afterwards. Both are called synchronously; keep them fast.
	OnAllFailed func(err error)
	OnRecovered func()
	failing     atomic.Bool
}

func NewResolver(ups []Upstream) *Resolver {
	r := &Resolver{now: time.Now}
	for _, u := range ups {
		r.ups = append(r.ups, &upstreamState{Upstream: u})
	}
	return r
}

func (r *Resolver) Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	now := r.now().UnixNano()
	order := make([]*upstreamState, 0, len(r.ups))
	var down []*upstreamState
	for _, u := range r.ups {
		if u.downUntil.Load() > now {
			down = append(down, u)
		} else {
			order = append(order, u)
		}
	}
	// Down upstreams are tried last rather than never.
	order = append(order, down...)

	var errs []error
	for _, u := range order {
		if ctx.Err() != nil {
			break
		}
		resp, err := u.Exchange(ctx, req)
		if err == nil && resp != nil && resp.Rcode != mdns.RcodeServerFailure {
			u.failures.Store(0)
			u.downUntil.Store(0)
			u.mu.Lock()
			u.lastErr, u.lastOK = "", r.now()
			u.mu.Unlock()
			if r.failing.CompareAndSwap(true, false) && r.OnRecovered != nil {
				r.OnRecovered()
			}
			return resp, nil
		}
		if err == nil {
			err = fmt.Errorf("SERVFAIL")
		}
		if ctx.Err() != nil {
			// Our caller gave up; don't blame the upstream.
			errs = append(errs, err)
			break
		}
		errs = append(errs, fmt.Errorf("%s: %w", u.Name(), err))
		u.mu.Lock()
		u.lastErr = err.Error()
		u.mu.Unlock()
		if u.failures.Add(1) >= failuresBeforeDown {
			u.downUntil.Store(r.now().Add(downFor).UnixNano())
		}
	}
	err := errors.Join(errs...)
	if err == nil {
		err = ctx.Err()
	}
	if ctx.Err() == nil && r.failing.CompareAndSwap(false, true) && r.OnAllFailed != nil {
		r.OnAllFailed(err)
	}
	return nil, err
}

func (r *Resolver) Status() []UpstreamStatus {
	now := r.now().UnixNano()
	out := make([]UpstreamStatus, 0, len(r.ups))
	for _, u := range r.ups {
		u.mu.Lock()
		out = append(out, UpstreamStatus{Name: u.Name(), Healthy: u.downUntil.Load() <= now, LastErr: u.lastErr, LastOK: u.lastOK})
		u.mu.Unlock()
	}
	return out
}
