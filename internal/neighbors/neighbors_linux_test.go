package neighbors

import (
	"encoding/binary"
	"net/netip"
	"syscall"
	"testing"
)

func attr(typ uint16, val []byte) []byte {
	l := 4 + len(val)
	b := make([]byte, (l+3)&^3)
	binary.NativeEndian.PutUint16(b[0:2], uint16(l))
	binary.NativeEndian.PutUint16(b[2:4], typ)
	copy(b[4:], val)
	return b
}

func neighMsg(state uint16, dst string, mac []byte) syscall.NetlinkMessage {
	data := make([]byte, ndmsgLen)
	binary.NativeEndian.PutUint16(data[8:10], state)
	data = append(data, attr(ndaDst, netip.MustParseAddr(dst).AsSlice())...)
	if mac != nil {
		data = append(data, attr(ndaLLAddr, mac)...)
	}
	return syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: syscall.RTM_NEWNEIGH}, Data: data}
}

func TestParseNeigh(t *testing.T) {
	mac := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01}
	got := parseNeigh([]syscall.NetlinkMessage{
		neighMsg(0x02, "192.168.1.6", mac),                            // REACHABLE
		neighMsg(0x04, "fd00::20b7:7509:472e:f7af", mac),              // STALE
		neighMsg(0x01, "192.168.1.50", nil),                           // INCOMPLETE: skipped
		neighMsg(0x20, "192.168.1.51", mac),                           // FAILED: skipped
		neighMsg(0x02, "192.168.1.52", make([]byte, 6)),               // zero MAC: skipped
		neighMsg(0x40, "ff02::16", []byte{0x33, 0x33, 0, 0, 0, 0x16}), // multicast: skipped
		{Header: syscall.NlMsghdr{Type: syscall.NLMSG_DONE}},          // not a neighbor
	})
	want := map[string]string{
		"192.168.1.6":               "aa:bb:cc:dd:ee:01",
		"fd00::20b7:7509:472e:f7af": "aa:bb:cc:dd:ee:01",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("got[%s] = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}

func TestOnLink(t *testing.T) {
	tb := New()
	for _, ip := range []string{"127.0.0.1", "::1", "not-an-ip"} {
		if tb.OnLink(ip) {
			t.Errorf("OnLink(%q) = true", ip)
		}
	}
	if !tb.OnLink("fe80::1") {
		t.Error("link-local should be on-link")
	}
}

func TestParseRoutes(t *testing.T) {
	routes := `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
wlp58s0	00000000	0101A8C0	0003	0	0	600	00000000	0	0	0
wlp58s0	0001A8C0	00000000	0001	0	0	600	00FFFFFF	0	0	0
`
	if got := parseRoutes(routes); got != "192.168.1.1" {
		t.Fatalf("parseRoutes = %q, want 192.168.1.1", got)
	}
	if got := parseRoutes("Iface\tDestination\n"); got != "" {
		t.Fatalf("no default route: got %q", got)
	}
}
