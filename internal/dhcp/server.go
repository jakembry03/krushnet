package dhcp

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/insomniacslk/dhcp/dhcpv4"
	"github.com/insomniacslk/dhcp/dhcpv4/server4"

	"krushnet/internal/config"
	"krushnet/internal/devices"
	"krushnet/internal/store"
)

// LeaseObserver is told about every committed lease (the device registry).
type LeaseObserver interface {
	ObserveLease(ctx context.Context, mac, ip, hostname string) (store.Device, error)
}

type Server struct {
	Pool      *Pool
	st        *store.Store
	obs       LeaseObserver
	iface     string
	serverIP  net.IP
	gateway   net.IP
	netmask   net.IPMask
	dns       []net.IP
	domain    string
	leaseTime time.Duration
	now       func() time.Time
	srv       *server4.Server
}

func parse4(name, s string) (net.IP, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return nil, fmt.Errorf("dhcp.%s: %q is not an IPv4 address", name, s)
	}
	return net.IP(a.AsSlice()), nil
}

// New builds the server and loads persisted leases. Call Start to begin serving.
func New(ctx context.Context, cfg config.DHCP, st *store.Store, obs LeaseObserver) (*Server, error) {
	s := &Server{st: st, obs: obs, iface: cfg.Interface, domain: cfg.Domain, leaseTime: cfg.LeaseTime.Duration, now: time.Now}
	var err error
	if s.serverIP, err = parse4("server_ip", cfg.ServerIP); err != nil {
		return nil, err
	}
	if s.gateway, err = parse4("gateway", cfg.Gateway); err != nil {
		return nil, err
	}
	mask, err := parse4("netmask", cfg.Netmask)
	if err != nil {
		return nil, err
	}
	s.netmask = net.IPMask(mask.To4())
	if ones, bits := s.netmask.Size(); bits == 0 || ones == 0 {
		return nil, fmt.Errorf("dhcp.netmask %q is not a valid mask", cfg.Netmask)
	}
	if len(cfg.DNS) == 0 {
		s.dns = []net.IP{s.serverIP}
	}
	for _, d := range cfg.DNS {
		ip, err := parse4("dns", d)
		if err != nil {
			return nil, err
		}
		s.dns = append(s.dns, ip)
	}
	if s.leaseTime < time.Minute {
		s.leaseTime = 12 * time.Hour
	}
	start, _ := netip.ParseAddr(cfg.RangeStart)
	end, _ := netip.ParseAddr(cfg.RangeEnd)
	if !s.inSubnet(start) || !s.inSubnet(end) {
		return nil, fmt.Errorf("dhcp range %s-%s is not in the server's subnet", start, end)
	}
	srvAddr, _ := netip.AddrFromSlice(s.serverIP.To4())
	gwAddr, _ := netip.AddrFromSlice(s.gateway.To4())
	s.Pool = NewPool(start, end, srvAddr, gwAddr)
	leases, err := st.ListLeases(ctx)
	if err != nil {
		return nil, err
	}
	s.Pool.Load(leases)
	return s, nil
}

func (s *Server) inSubnet(ip netip.Addr) bool {
	if !ip.Is4() {
		return false
	}
	b := ip.As4()
	return net.IP(b[:]).Mask(s.netmask).Equal(s.serverIP.Mask(s.netmask))
}

// InSubnet reports whether ip belongs to the LAN subnet this server hands out.
func (s *Server) InSubnet(ip netip.Addr) bool { return s.inSubnet(ip) }

// Start binds UDP port 67 on the configured interface and serves in the background.
func (s *Server) Start() error {
	srv, err := server4.NewServer(s.iface, &net.UDPAddr{IP: net.IPv4zero, Port: dhcpv4.ServerPort}, s.handle,
		server4.WithLogger(server4.EmptyLogger{}))
	if err != nil {
		return fmt.Errorf("dhcp listen on %s: %w", s.iface, err)
	}
	s.srv = srv
	go func() {
		if err := srv.Serve(); err != nil {
			slog.Info("dhcp server stopped", "err", err)
		}
	}()
	slog.Info("dhcp server started", "interface", s.iface, "server_ip", s.serverIP)
	return nil
}

func (s *Server) Close() error {
	if s.srv == nil {
		return nil
	}
	return s.srv.Close()
}

func (s *Server) handle(conn net.PacketConn, _ net.Addr, req *dhcpv4.DHCPv4) {
	if req.OpCode != dhcpv4.OpcodeBootRequest {
		return
	}
	resp := s.Respond(req)
	if resp == nil {
		return
	}
	if _, err := conn.WriteTo(resp.ToBytes(), replyAddr(req, resp)); err != nil {
		slog.Warn("dhcp write", "mac", req.ClientHWAddr, "err", err)
	}
}

func replyAddr(req, resp *dhcpv4.DHCPv4) net.Addr {
	switch {
	case !req.GatewayIPAddr.IsUnspecified():
		return &net.UDPAddr{IP: req.GatewayIPAddr, Port: dhcpv4.ServerPort}
	case resp.MessageType() == dhcpv4.MessageTypeNak:
		return &net.UDPAddr{IP: net.IPv4bcast, Port: dhcpv4.ClientPort}
	case !req.ClientIPAddr.IsUnspecified():
		return &net.UDPAddr{IP: req.ClientIPAddr, Port: dhcpv4.ClientPort}
	default:
		// Clients without an address can't receive unicast before ARP; broadcast instead.
		return &net.UDPAddr{IP: net.IPv4bcast, Port: dhcpv4.ClientPort}
	}
}

func toAddr(ip net.IP) netip.Addr {
	if ip == nil {
		return netip.Addr{}
	}
	a, ok := netip.AddrFromSlice(ip.To4())
	if !ok || a.IsUnspecified() {
		return netip.Addr{}
	}
	return a
}

// Respond builds the reply to one client message, or returns nil to stay silent.
func (s *Server) Respond(req *dhcpv4.DHCPv4) *dhcpv4.DHCPv4 {
	now := s.now()
	mac := devices.NormalizeMAC(req.ClientHWAddr.String())
	switch req.MessageType() {
	case dhcpv4.MessageTypeDiscover:
		ip, err := s.Pool.Offer(mac, toAddr(req.RequestedIPAddress()), now)
		if err != nil {
			slog.Warn("dhcp offer", "mac", mac, "err", err)
			return nil
		}
		return s.reply(req, dhcpv4.MessageTypeOffer, ip)

	case dhcpv4.MessageTypeRequest:
		var ip netip.Addr
		if sid := req.ServerIdentifier(); sid != nil && !sid.IsUnspecified() {
			if !sid.Equal(s.serverIP) {
				return nil // the client accepted another server's offer
			}
			ip = toAddr(req.RequestedIPAddress())
		} else if !req.ClientIPAddr.IsUnspecified() {
			ip = toAddr(req.ClientIPAddr) // renewing or rebinding
		} else {
			ip = toAddr(req.RequestedIPAddress()) // init-reboot
		}
		if !ip.IsValid() || !s.inSubnet(ip) {
			return s.nak(req)
		}
		l, ok := s.Pool.Commit(mac, ip, req.HostName(), s.leaseTime, now)
		if !ok {
			return s.nak(req)
		}
		s.persist(l, true)
		return s.reply(req, dhcpv4.MessageTypeAck, ip)

	case dhcpv4.MessageTypeRelease:
		if l, ok := s.Pool.Release(mac, now); ok {
			s.persist(l, false)
		}
	case dhcpv4.MessageTypeDecline:
		if ip := toAddr(req.RequestedIPAddress()); ip.IsValid() {
			slog.Warn("dhcp decline: address in use on the network", "ip", ip, "mac", mac)
			s.Pool.Decline(mac, ip, now)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := s.st.DeleteLease(ctx, mac); err != nil && err != store.ErrNotFound {
				slog.Error("dhcp delete lease", "err", err)
			}
		}
	case dhcpv4.MessageTypeInform:
		resp, err := dhcpv4.NewReplyFromRequest(req,
			dhcpv4.WithMessageType(dhcpv4.MessageTypeAck),
			dhcpv4.WithNetmask(s.netmask),
			dhcpv4.WithRouter(s.gateway),
			dhcpv4.WithDNS(s.dns...),
			dhcpv4.WithOption(dhcpv4.OptServerIdentifier(s.serverIP)),
		)
		if err != nil {
			return nil
		}
		if s.domain != "" {
			resp.UpdateOption(dhcpv4.OptDomainName(s.domain))
		}
		return resp
	}
	return nil
}

func (s *Server) persist(l store.Lease, observe bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.st.UpsertLease(ctx, l); err != nil {
		slog.Error("dhcp save lease", "mac", l.MAC, "err", err)
	}
	if observe && s.obs != nil {
		if _, err := s.obs.ObserveLease(ctx, l.MAC, l.IP, l.Hostname); err != nil {
			slog.Error("dhcp observe lease", "mac", l.MAC, "err", err)
		}
	}
}

func (s *Server) reply(req *dhcpv4.DHCPv4, mt dhcpv4.MessageType, ip netip.Addr) *dhcpv4.DHCPv4 {
	resp, err := dhcpv4.NewReplyFromRequest(req,
		dhcpv4.WithMessageType(mt),
		dhcpv4.WithYourIP(net.IP(ip.AsSlice())),
		dhcpv4.WithNetmask(s.netmask),
		dhcpv4.WithRouter(s.gateway),
		dhcpv4.WithDNS(s.dns...),
		dhcpv4.WithLeaseTime(uint32(s.leaseTime/time.Second)),
		dhcpv4.WithOption(dhcpv4.OptServerIdentifier(s.serverIP)),
		dhcpv4.WithOption(dhcpv4.OptRenewTimeValue(s.leaseTime/2)),
		dhcpv4.WithOption(dhcpv4.OptRebindingTimeValue(s.leaseTime*7/8)),
	)
	if err != nil {
		slog.Error("dhcp build reply", "err", err)
		return nil
	}
	if s.domain != "" {
		resp.UpdateOption(dhcpv4.OptDomainName(s.domain))
	}
	return resp
}

func (s *Server) nak(req *dhcpv4.DHCPv4) *dhcpv4.DHCPv4 {
	resp, err := dhcpv4.NewReplyFromRequest(req,
		dhcpv4.WithMessageType(dhcpv4.MessageTypeNak),
		dhcpv4.WithOption(dhcpv4.OptServerIdentifier(s.serverIP)),
	)
	if err != nil {
		return nil
	}
	return resp
}

// Reserve creates or replaces a static reservation and persists it.
func (s *Server) Reserve(ctx context.Context, mac string, ip netip.Addr, hostname string) error {
	mac = devices.NormalizeMAC(mac)
	if !s.inSubnet(ip) {
		return fmt.Errorf("%s is not in the LAN subnet", ip)
	}
	srvAddr := toAddr(s.serverIP)
	gwAddr := toAddr(s.gateway)
	if ip == srvAddr || ip == gwAddr {
		return fmt.Errorf("%s is the server or gateway address", ip)
	}
	s.Pool.Reserve(mac, ip, hostname)
	return s.st.UpsertLease(ctx, store.Lease{MAC: mac, IP: ip.String(), Hostname: hostname, Static: true})
}

// Unreserve deletes a reservation or lease.
func (s *Server) Unreserve(ctx context.Context, mac string) error {
	mac = devices.NormalizeMAC(mac)
	s.Pool.Forget(mac)
	return s.st.DeleteLease(ctx, mac)
}
