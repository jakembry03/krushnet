package dhcp

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/insomniacslk/dhcp/dhcpv4"

	"krushnet/internal/config"
	"krushnet/internal/devices"
	"krushnet/internal/store"
)

func newTestServer(t *testing.T) (*Server, *store.Store, *devices.Registry) {
	t.Helper()
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg := devices.New(st)
	cfg := config.DHCP{
		Enabled: true, Interface: "eth0", ServerIP: "192.168.1.2", Gateway: "192.168.1.1",
		Netmask: "255.255.255.0", RangeStart: "192.168.1.100", RangeEnd: "192.168.1.102",
		LeaseTime: config.Duration{Duration: time.Hour}, Domain: "lan",
	}
	s, err := New(context.Background(), cfg, st, reg)
	if err != nil {
		t.Fatal(err)
	}
	return s, st, reg
}

func mustMAC(t *testing.T, s string) net.HardwareAddr {
	t.Helper()
	m, err := net.ParseMAC(s)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func dora(t *testing.T, s *Server, mac net.HardwareAddr, hostname string) net.IP {
	t.Helper()
	disc, err := dhcpv4.NewDiscovery(mac, dhcpv4.WithOption(dhcpv4.OptHostName(hostname)))
	if err != nil {
		t.Fatal(err)
	}
	offer := s.Respond(disc)
	if offer == nil || offer.MessageType() != dhcpv4.MessageTypeOffer {
		t.Fatalf("want OFFER, got %v", offer)
	}
	req, err := dhcpv4.NewRequestFromOffer(offer, dhcpv4.WithOption(dhcpv4.OptHostName(hostname)))
	if err != nil {
		t.Fatal(err)
	}
	ack := s.Respond(req)
	if ack == nil || ack.MessageType() != dhcpv4.MessageTypeAck {
		t.Fatalf("want ACK, got %v", ack)
	}
	if !ack.YourIPAddr.Equal(offer.YourIPAddr) {
		t.Fatalf("ACK %v differs from OFFER %v", ack.YourIPAddr, offer.YourIPAddr)
	}
	return ack.YourIPAddr
}

func TestDORAAndOptions(t *testing.T) {
	s, st, reg := newTestServer(t)
	mac := mustMAC(t, "AA:BB:CC:00:00:01")
	disc, _ := dhcpv4.NewDiscovery(mac)
	offer := s.Respond(disc)
	if got := offer.Router(); len(got) != 1 || !got[0].Equal(net.ParseIP("192.168.1.1")) {
		t.Errorf("router = %v", got)
	}
	if got := offer.DNS(); len(got) != 1 || !got[0].Equal(net.ParseIP("192.168.1.2")) {
		t.Errorf("dns = %v, want only krushnet", got)
	}
	if got := offer.ServerIdentifier(); !got.Equal(net.ParseIP("192.168.1.2")) {
		t.Errorf("server id = %v", got)
	}
	if got := offer.IPAddressLeaseTime(0); got != time.Hour {
		t.Errorf("lease time = %v", got)
	}

	ip := dora(t, s, mac, "kids-ipad")
	if ip.String() != "192.168.1.100" {
		t.Errorf("first address = %v", ip)
	}
	leases, _ := st.ListLeases(context.Background())
	if len(leases) != 1 || leases[0].MAC != "aa:bb:cc:00:00:01" || leases[0].Hostname != "kids-ipad" {
		t.Errorf("persisted leases = %+v", leases)
	}
	devs := reg.List()
	if len(devs) != 1 || devs[0].IP != "192.168.1.100" || devs[0].Hostname != "kids-ipad" {
		t.Errorf("device registry = %+v", devs)
	}
	// The same device asking again keeps its address.
	if ip2 := dora(t, s, mac, "kids-ipad"); !ip2.Equal(ip) {
		t.Errorf("re-DORA gave %v, want %v", ip2, ip)
	}
}

func TestRenewAndNak(t *testing.T) {
	s, _, _ := newTestServer(t)
	mac := mustMAC(t, "aa:bb:cc:00:00:02")
	ip := dora(t, s, mac, "")

	renew, _ := dhcpv4.New(dhcpv4.WithHwAddr(mac), dhcpv4.WithMessageType(dhcpv4.MessageTypeRequest), dhcpv4.WithClientIP(ip))
	if r := s.Respond(renew); r == nil || r.MessageType() != dhcpv4.MessageTypeAck {
		t.Errorf("renew should ACK, got %v", r)
	}

	// Init-reboot with an address from the old router's range (outside ours): NAK.
	reboot, _ := dhcpv4.New(dhcpv4.WithHwAddr(mac), dhcpv4.WithMessageType(dhcpv4.MessageTypeRequest),
		dhcpv4.WithOption(dhcpv4.OptRequestedIPAddress(net.ParseIP("192.168.1.50"))))
	if r := s.Respond(reboot); r == nil || r.MessageType() != dhcpv4.MessageTypeNak {
		t.Errorf("foreign address should NAK, got %v", r)
	}
	// Wrong subnet entirely: NAK.
	reboot2, _ := dhcpv4.New(dhcpv4.WithHwAddr(mac), dhcpv4.WithMessageType(dhcpv4.MessageTypeRequest),
		dhcpv4.WithOption(dhcpv4.OptRequestedIPAddress(net.ParseIP("10.0.0.5"))))
	if r := s.Respond(reboot2); r == nil || r.MessageType() != dhcpv4.MessageTypeNak {
		t.Errorf("other subnet should NAK, got %v", r)
	}

	// Another client may not take this client's address.
	other := mustMAC(t, "aa:bb:cc:00:00:03")
	steal, _ := dhcpv4.New(dhcpv4.WithHwAddr(other), dhcpv4.WithMessageType(dhcpv4.MessageTypeRequest),
		dhcpv4.WithOption(dhcpv4.OptRequestedIPAddress(ip)))
	if r := s.Respond(steal); r == nil || r.MessageType() != dhcpv4.MessageTypeNak {
		t.Errorf("taken address should NAK, got %v", r)
	}

	// A REQUEST naming another server is ignored.
	elsewhere, _ := dhcpv4.New(dhcpv4.WithHwAddr(other), dhcpv4.WithMessageType(dhcpv4.MessageTypeRequest),
		dhcpv4.WithOption(dhcpv4.OptServerIdentifier(net.ParseIP("192.168.1.1"))),
		dhcpv4.WithOption(dhcpv4.OptRequestedIPAddress(net.ParseIP("192.168.1.101"))))
	if r := s.Respond(elsewhere); r != nil {
		t.Errorf("request for another server should be ignored, got %v", r)
	}
}

func TestExhaustionReservationRelease(t *testing.T) {
	s, _, _ := newTestServer(t)
	ctx := context.Background()
	// Reserve .101 for a specific MAC.
	resMAC := "aa:bb:cc:00:00:99"
	if err := s.Reserve(ctx, resMAC, netip.MustParseAddr("192.168.1.101"), "printer"); err != nil {
		t.Fatal(err)
	}
	a := dora(t, s, mustMAC(t, "aa:bb:cc:00:00:0a"), "")
	b := dora(t, s, mustMAC(t, "aa:bb:cc:00:00:0b"), "")
	if a.String() != "192.168.1.100" || b.String() != "192.168.1.102" {
		t.Errorf("got %v and %v; the reserved .101 must be skipped", a, b)
	}
	disc, _ := dhcpv4.NewDiscovery(mustMAC(t, "aa:bb:cc:00:00:0c"))
	if r := s.Respond(disc); r != nil {
		t.Errorf("pool is full, expected no offer, got %v", r)
	}
	if ip := dora(t, s, mustMAC(t, resMAC), ""); ip.String() != "192.168.1.101" {
		t.Errorf("reserved MAC got %v", ip)
	}

	// A released address can be reused by someone else.
	rel, _ := dhcpv4.New(dhcpv4.WithHwAddr(mustMAC(t, "aa:bb:cc:00:00:0a")), dhcpv4.WithMessageType(dhcpv4.MessageTypeRelease), dhcpv4.WithClientIP(a))
	s.Respond(rel)
	if ip := dora(t, s, mustMAC(t, "aa:bb:cc:00:00:0c"), ""); !ip.Equal(a) {
		t.Errorf("released address not reused: got %v want %v", ip, a)
	}
}

func TestLeasesSurviveRestart(t *testing.T) {
	s, st, _ := newTestServer(t)
	mac := mustMAC(t, "aa:bb:cc:00:00:05")
	ip := dora(t, s, mac, "laptop")

	cfg := config.DHCP{Enabled: true, Interface: "eth0", ServerIP: "192.168.1.2", Gateway: "192.168.1.1",
		Netmask: "255.255.255.0", RangeStart: "192.168.1.100", RangeEnd: "192.168.1.102", LeaseTime: config.Duration{Duration: time.Hour}}
	s2, err := New(context.Background(), cfg, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	other := mustMAC(t, "aa:bb:cc:00:00:06")
	steal, _ := dhcpv4.New(dhcpv4.WithHwAddr(other), dhcpv4.WithMessageType(dhcpv4.MessageTypeRequest),
		dhcpv4.WithOption(dhcpv4.OptRequestedIPAddress(ip)))
	if r := s2.Respond(steal); r == nil || r.MessageType() != dhcpv4.MessageTypeNak {
		t.Errorf("lease should survive restart, got %v", r)
	}
}
