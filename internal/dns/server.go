package dns

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"time"

	mdns "github.com/miekg/dns"

	"krushnet/internal/policy"
	"krushnet/internal/store"
)

// Devices resolves a client IP to a device.
type Devices interface {
	ForIP(ctx context.Context, ip string) store.Device
}

// QueryLog receives one record per query.
type QueryLog interface {
	Add(store.QueryEntry)
}

type Handler struct {
	Policy   *policy.Engine
	Devices  Devices
	Cache    *Cache
	Resolver *Resolver
	Log      QueryLog
	BlockTTL uint32
	Timeout  time.Duration
	Now      func() time.Time

	// Local, when set, answers names in LocalZones (the home network's own names)
	// instead of Resolver. If it fails the client gets SERVFAIL; local names are
	// never sent to the internet upstreams.
	Local      Upstream
	LocalZones *LocalZones
}

func clientIP(addr net.Addr) string {
	switch a := addr.(type) {
	case *net.UDPAddr:
		return normalizeIP(a.IP)
	case *net.TCPAddr:
		return normalizeIP(a.IP)
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

func normalizeIP(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.String()
}

func (h *Handler) ServeDNS(w mdns.ResponseWriter, r *mdns.Msg) {
	now := h.Now()
	if r.Opcode != mdns.OpcodeQuery || len(r.Question) != 1 {
		m := new(mdns.Msg)
		m.SetRcode(r, mdns.RcodeFormatError)
		if r.Opcode != mdns.OpcodeQuery {
			m.SetRcode(r, mdns.RcodeNotImplemented)
		}
		w.WriteMsg(m)
		return
	}
	q := r.Question[0]
	ip := clientIP(w.RemoteAddr())
	ctx, cancel := context.WithTimeout(context.Background(), h.Timeout)
	defer cancel()

	dev := h.Devices.ForIP(ctx, ip)
	qname := policy.NormalizeQName(q.Name)
	qtype, ok := mdns.TypeToString[q.Qtype]
	if !ok {
		qtype = "TYPE" + itoa(int(q.Qtype))
	}
	entry := store.QueryEntry{TS: now.UnixMilli(), DeviceID: dev.ID, ClientIP: ip, QName: qname, QType: qtype}

	var resp *mdns.Msg
	if d := h.Policy.Evaluate(dev, qname, now); d.Blocked {
		resp = h.blockedReply(r, d)
		entry.Decision, entry.Reason, entry.RuleID = "blocked", d.Reason, d.RuleID
	} else if cached := h.Cache.Get(r, now); cached != nil {
		resp = cached
		entry.Decision, entry.RuleID = "cached", d.RuleID
	} else {
		exchange := h.Resolver.Exchange
		if h.Local != nil && h.LocalZones.Match(qname) {
			exchange = h.Local.Exchange
		}
		up, err := exchange(ctx, r)
		if err != nil {
			resp = new(mdns.Msg)
			resp.SetRcode(r, mdns.RcodeServerFailure)
			entry.Decision = "error"
			entry.Reason = shortErr(err)
		} else {
			resp = up
			h.Cache.Set(r, up, now)
			entry.Decision, entry.RuleID = "allowed", d.RuleID
		}
	}
	resp.Id = r.Id
	resp.RecursionAvailable = true

	if _, isUDP := w.RemoteAddr().(*net.UDPAddr); isUDP {
		size := mdns.MinMsgSize
		if o := r.IsEdns0(); o != nil && int(o.UDPSize()) > size {
			size = int(o.UDPSize())
		}
		resp.Truncate(size)
	}
	if err := w.WriteMsg(resp); err != nil {
		slog.Debug("write dns reply", "client", ip, "err", err)
	}
	entry.LatencyMS = time.Since(now).Milliseconds()
	h.Log.Add(entry)
}

func (h *Handler) blockedReply(r *mdns.Msg, d policy.Decision) *mdns.Msg {
	m := new(mdns.Msg)
	m.SetReply(r)
	if o := r.IsEdns0(); o != nil {
		m.SetEdns0(mdns.DefaultMsgSize, o.Do())
	}
	q := r.Question[0]
	if d.NXDomain {
		m.Rcode = mdns.RcodeNameError
		return m
	}
	hdr := mdns.RR_Header{Name: q.Name, Class: mdns.ClassINET, Ttl: h.BlockTTL}
	switch q.Qtype {
	case mdns.TypeA:
		hdr.Rrtype = mdns.TypeA
		m.Answer = []mdns.RR{&mdns.A{Hdr: hdr, A: net.IPv4zero.To4()}}
	case mdns.TypeAAAA:
		hdr.Rrtype = mdns.TypeAAAA
		m.Answer = []mdns.RR{&mdns.AAAA{Hdr: hdr, AAAA: net.IPv6zero}}
	case mdns.TypeHTTPS, mdns.TypeSVCB:
		// Empty NOERROR: the browser falls back to A/AAAA, which we answer with 0.0.0.0.
	default:
		m.Rcode = mdns.RcodeNameError
	}
	return m
}

func shortErr(err error) string {
	s := err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		s = "timeout"
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	if n == 0 {
		return "0"
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// Server runs the handler on UDP and TCP.
type Server struct {
	udp, tcp *mdns.Server
}

// Start listens on addr (e.g. ":53") over UDP and TCP and returns once both are bound.
func Start(addr string, h mdns.Handler) (*Server, error) {
	s := &Server{
		udp: &mdns.Server{Addr: addr, Net: "udp", Handler: h, UDPSize: 65535},
		tcp: &mdns.Server{Addr: addr, Net: "tcp", Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second},
	}
	errc := make(chan error, 2)
	for _, srv := range []*mdns.Server{s.udp, s.tcp} {
		started := make(chan struct{})
		srv.NotifyStartedFunc = func() { close(started) }
		go func(srv *mdns.Server) {
			if err := srv.ListenAndServe(); err != nil {
				errc <- err
			}
		}(srv)
		select {
		case <-started:
		case err := <-errc:
			s.Shutdown(context.Background())
			return nil, err
		case <-time.After(5 * time.Second):
			s.Shutdown(context.Background())
			return nil, errors.New("dns server did not start in time")
		}
	}
	return s, nil
}

func (s *Server) Shutdown(ctx context.Context) {
	for _, srv := range []*mdns.Server{s.udp, s.tcp} {
		if srv != nil {
			srv.ShutdownContext(ctx)
		}
	}
}
