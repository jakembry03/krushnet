package dns

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"krushnet/internal/policy"
	"krushnet/internal/store"
)

type fakeUpstream struct {
	name  string
	calls atomic.Int32
	fail  atomic.Bool
}

func (f *fakeUpstream) Name() string { return f.name }

func (f *fakeUpstream) Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	f.calls.Add(1)
	if f.fail.Load() {
		return nil, errors.New("connection refused")
	}
	m := new(mdns.Msg)
	m.SetReply(req)
	q := req.Question[0]
	if q.Qtype == mdns.TypeA {
		m.Answer = append(m.Answer, &mdns.A{
			Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 300},
			A:   net.IPv4(93, 184, 216, 34),
		})
	}
	return m, nil
}

type fakeDevices struct{}

func (fakeDevices) ForIP(_ context.Context, ip string) store.Device {
	return store.Device{ID: 7, IP: ip, GroupID: 1}
}

type memLog struct {
	mu      sync.Mutex
	entries []store.QueryEntry
}

func (l *memLog) Add(e store.QueryEntry) {
	l.mu.Lock()
	l.entries = append(l.entries, e)
	l.mu.Unlock()
}

func (l *memLog) last() store.QueryEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.entries[len(l.entries)-1]
}

func startTestServer(t *testing.T) (addr string, up *fakeUpstream, log *memLog, st *store.Store, eng *policy.Engine) {
	t.Helper()
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	eng = policy.NewEngine(st, time.UTC)
	if _, err := st.CreateRule(context.Background(), store.Rule{Pattern: "blocked.example", Action: "block", Scope: "global", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	up = &fakeUpstream{name: "fake"}
	log = &memLog{}
	h := &Handler{
		Policy: eng, Devices: fakeDevices{}, Cache: NewCache(100),
		Resolver: NewResolver([]Upstream{up}), Log: log, BlockTTL: 10, Timeout: 2 * time.Second, Now: time.Now,
	}
	srv, err := Start("127.0.0.1:0", h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Shutdown(context.Background()) })
	return srv.udp.PacketConn.LocalAddr().String(), up, log, st, eng
}

func query(t *testing.T, addr, name string, qtype uint16) *mdns.Msg {
	t.Helper()
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(name), qtype)
	resp, _, err := (&mdns.Client{Timeout: 2 * time.Second}).Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestHandlerAllowCacheBlock(t *testing.T) {
	addr, up, log, _, _ := startTestServer(t)

	r := query(t, addr, "Example.COM", mdns.TypeA)
	if r.Rcode != mdns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("unexpected reply: %v", r)
	}
	time.Sleep(20 * time.Millisecond) // the log entry is added after the reply is written
	if e := log.last(); e.Decision != "allowed" || e.QName != "example.com" || e.DeviceID != 7 || e.ClientIP != "127.0.0.1" {
		t.Errorf("unexpected log entry %+v", e)
	}

	query(t, addr, "example.com", mdns.TypeA)
	if up.calls.Load() != 1 {
		t.Errorf("second query should be served from cache, upstream calls=%d", up.calls.Load())
	}
	time.Sleep(20 * time.Millisecond)
	if e := log.last(); e.Decision != "cached" {
		t.Errorf("want cached, got %+v", e)
	}

	r = query(t, addr, "www.blocked.example", mdns.TypeA)
	a, ok := r.Answer[0].(*mdns.A)
	if !ok || !a.A.Equal(net.IPv4zero) || a.Hdr.Ttl != 10 {
		t.Errorf("blocked A should be 0.0.0.0 ttl 10: %v", r)
	}
	r = query(t, addr, "blocked.example", mdns.TypeAAAA)
	if aaaa, ok := r.Answer[0].(*mdns.AAAA); !ok || !aaaa.AAAA.Equal(net.IPv6zero) {
		t.Errorf("blocked AAAA should be ::, got %v", r)
	}
	r = query(t, addr, "blocked.example", mdns.TypeHTTPS)
	if r.Rcode != mdns.RcodeSuccess || len(r.Answer) != 0 {
		t.Errorf("blocked HTTPS should be empty NOERROR: %v", r)
	}
	r = query(t, addr, "blocked.example", mdns.TypeMX)
	if r.Rcode != mdns.RcodeNameError {
		t.Errorf("blocked MX should be NXDOMAIN: %v", r)
	}
	r = query(t, addr, "use-application-dns.net", mdns.TypeA)
	if r.Rcode != mdns.RcodeNameError || len(r.Answer) != 0 {
		t.Errorf("guard should answer NXDOMAIN: %v", r)
	}
	time.Sleep(20 * time.Millisecond)
	if e := log.last(); e.Decision != "blocked" || e.Reason != policy.ReasonGuard {
		t.Errorf("want blocked bypass-guard, got %+v", e)
	}
	if up.calls.Load() != 1 {
		t.Errorf("blocked queries must not reach upstream, calls=%d", up.calls.Load())
	}
}

func TestHandlerServfailWhenUpstreamsDown(t *testing.T) {
	addr, up, log, _, _ := startTestServer(t)
	up.fail.Store(true)
	r := query(t, addr, "down.example", mdns.TypeA)
	if r.Rcode != mdns.RcodeServerFailure {
		t.Errorf("want SERVFAIL, got %v", r)
	}
	time.Sleep(20 * time.Millisecond)
	if e := log.last(); e.Decision != "error" {
		t.Errorf("want error decision, got %+v", e)
	}
}

func TestResolverFailover(t *testing.T) {
	a := &fakeUpstream{name: "a"}
	b := &fakeUpstream{name: "b"}
	res := NewResolver([]Upstream{a, b})
	var failedCalls, recoveredCalls atomic.Int32
	res.OnAllFailed = func(error) { failedCalls.Add(1) }
	res.OnRecovered = func() { recoveredCalls.Add(1) }

	req := new(mdns.Msg)
	req.SetQuestion("x.example.", mdns.TypeA)
	a.fail.Store(true)
	for i := 0; i < 3; i++ {
		if _, err := res.Exchange(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	// a fails twice, gets marked down, and is then skipped.
	if a.calls.Load() != 2 || b.calls.Load() != 3 {
		t.Errorf("calls a=%d b=%d, want 2 and 3", a.calls.Load(), b.calls.Load())
	}
	st := res.Status()
	if st[0].Healthy || !st[1].Healthy {
		t.Errorf("status %+v", st)
	}

	b.fail.Store(true)
	if _, err := res.Exchange(context.Background(), req); err == nil {
		t.Fatal("expected error when all upstreams fail")
	}
	if failedCalls.Load() != 1 {
		t.Errorf("OnAllFailed calls = %d", failedCalls.Load())
	}
	res.Exchange(context.Background(), req) // still failing: no duplicate alert
	if failedCalls.Load() != 1 {
		t.Errorf("OnAllFailed should fire once per outage, got %d", failedCalls.Load())
	}
	a.fail.Store(false)
	if _, err := res.Exchange(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if recoveredCalls.Load() != 1 {
		t.Errorf("OnRecovered calls = %d", recoveredCalls.Load())
	}
}

func TestCacheTTL(t *testing.T) {
	c := NewCache(2)
	req := new(mdns.Msg)
	req.SetQuestion("a.example.", mdns.TypeA)
	resp := new(mdns.Msg)
	resp.SetReply(req)
	resp.Answer = []mdns.RR{&mdns.A{Hdr: mdns.RR_Header{Name: "a.example.", Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 100}, A: net.IPv4(1, 2, 3, 4)}}
	t0 := time.Unix(1000, 0)
	c.Set(req, resp, t0)

	got := c.Get(req, t0.Add(40*time.Second))
	if got == nil || got.Answer[0].Header().Ttl != 60 {
		t.Fatalf("want TTL aged to 60, got %v", got)
	}
	if c.Get(req, t0.Add(100*time.Second)) != nil {
		t.Error("entry should expire at its TTL")
	}

	// NXDOMAIN with SOA uses the SOA minimum.
	nx := new(mdns.Msg)
	nx.SetRcode(req, mdns.RcodeNameError)
	nx.Ns = []mdns.RR{&mdns.SOA{Hdr: mdns.RR_Header{Name: "example.", Rrtype: mdns.TypeSOA, Class: mdns.ClassINET, Ttl: 3600}, Minttl: 30}}
	if ttl, ok := cacheTTL(nx); !ok || ttl != 30*time.Second {
		t.Errorf("negative TTL = %v %v", ttl, ok)
	}
	// SERVFAIL is not cached.
	sf := new(mdns.Msg)
	sf.SetRcode(req, mdns.RcodeServerFailure)
	if _, ok := cacheTTL(sf); ok {
		t.Error("SERVFAIL must not be cached")
	}

	// LRU eviction.
	for _, n := range []string{"b.example.", "c.example."} {
		r := new(mdns.Msg)
		r.SetQuestion(n, mdns.TypeA)
		rp := resp.Copy()
		rp.Question = r.Question
		c.Set(r, rp, t0)
	}
	if c.Len() != 2 || c.Get(req, t0) != nil {
		t.Errorf("oldest entry should be evicted, len=%d", c.Len())
	}
}

func TestLocalZonesMatch(t *testing.T) {
	z := NewLocalZones("Home.", "")
	for q, want := range map[string]bool{
		"alfred.lan":               true,
		"alfred":                   true,
		"printer.home":             true,
		"nas.home.arpa":            true,
		"6.1.168.192.in-addr.arpa": true,
		"1.0.20.172.in-addr.arpa":  true,
		"1.0.32.172.in-addr.arpa":  false, // 172.32/16 is public
		"8.8.8.8.in-addr.arpa":     false,
		"3.d.e.f.f.e.c.3.f.f.f.a.4.a.3.e.2.3.3.5.c.3.5.f.e.b.7.6.e.2.0.0.d.f.ip6.arpa": true,
		"example.com":     false,
		"lan.example.com": false,
		"":                false,
	} {
		if got := z.Match(q); got != want {
			t.Errorf("Match(%q) = %v, want %v", q, got, want)
		}
	}
	var nilZones *LocalZones
	if nilZones.Match("alfred.lan") {
		t.Error("nil zones matched")
	}
}

func TestHandlerLocalNamesGoToLANResolver(t *testing.T) {
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng := policy.NewEngine(st, time.UTC)
	if _, err := st.CreateRule(context.Background(), store.Rule{Pattern: "tv.lan", Action: "block", Scope: "global", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	internet, lan := &fakeUpstream{name: "internet"}, &fakeUpstream{name: "lan"}
	h := &Handler{
		Policy: eng, Devices: fakeDevices{}, Cache: NewCache(100),
		Resolver: NewResolver([]Upstream{internet}), Log: &memLog{}, BlockTTL: 10, Timeout: 2 * time.Second, Now: time.Now,
		Local: lan, LocalZones: NewLocalZones(),
	}
	srv, err := Start("127.0.0.1:0", h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())
	addr := srv.udp.PacketConn.LocalAddr().String()

	if r := query(t, addr, "alfred.lan", mdns.TypeA); r.Rcode != mdns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("alfred.lan: %v", r)
	}
	query(t, addr, "6.1.168.192.in-addr.arpa", mdns.TypePTR)
	query(t, addr, "alfred", mdns.TypeA)
	if lan.calls.Load() != 3 || internet.calls.Load() != 0 {
		t.Fatalf("lan calls %d, internet calls %d; want 3 and 0", lan.calls.Load(), internet.calls.Load())
	}
	query(t, addr, "example.com", mdns.TypeA)
	if internet.calls.Load() != 1 || lan.calls.Load() != 3 {
		t.Fatalf("public name went to the LAN resolver")
	}
	// Rules still apply to local names.
	if r := query(t, addr, "tv.lan", mdns.TypeA); len(r.Answer) != 1 || !r.Answer[0].(*mdns.A).A.Equal(net.IPv4zero) {
		t.Fatalf("blocked local name: %v", r)
	}
	// If the router is down, local names fail instead of leaking to the internet.
	lan.fail.Store(true)
	if r := query(t, addr, "nas.lan", mdns.TypeA); r.Rcode != mdns.RcodeServerFailure {
		t.Fatalf("want SERVFAIL when the LAN resolver is down, got %v", r)
	}
	if internet.calls.Load() != 1 {
		t.Fatal("local name leaked to the internet upstream")
	}
}
