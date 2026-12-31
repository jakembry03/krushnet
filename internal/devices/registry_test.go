package devices

import (
	"context"
	"sync"
	"testing"
	"time"

	"krushnet/internal/store"
)

type fakeNeighbors struct {
	mu      sync.Mutex
	table   map[string]string
	offLink map[string]bool
	probed  []string
	// onProbe adds entries when an address is probed, like the kernel resolving it.
	onProbe map[string]string
}

func (f *fakeNeighbors) Entries() (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.table {
		out[k] = v
	}
	return out, nil
}
func (f *fakeNeighbors) OnLink(ip string) bool { return !f.offLink[ip] }
func (f *fakeNeighbors) Probe(ip string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probed = append(f.probed, ip)
	if mac, ok := f.onProbe[ip]; ok {
		f.table[ip] = mac
	}
}

const (
	deskMAC = "aa:bb:cc:dd:ee:01"
	deskV4  = "192.168.1.6"
	deskULA = "fd00::20b7:7509:472e:f7af"
	deskTmp = "2603:900e::4a04:9159:f971:aa94"
)

func newTestRegistry(t *testing.T, nb *fakeNeighbors) (*Registry, *store.Store, *int) {
	t.Helper()
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := New(st)
	if nb != nil {
		r.Neighbors = nb
	}
	r.ProbeWait = 60 * time.Millisecond
	news := 0
	r.OnNew = func(store.Device) { news++ }
	return r, st, &news
}

func TestIPv6AddressesJoinIPv4Device(t *testing.T) {
	nb := &fakeNeighbors{table: map[string]string{deskV4: deskMAC, deskULA: deskMAC, deskTmp: deskMAC}}
	r, st, news := newTestRegistry(t, nb)
	ctx := context.Background()

	a := r.ForIP(ctx, deskV4)
	b := r.ForIP(ctx, deskULA)
	c := r.ForIP(ctx, deskTmp)
	if a.ID == 0 || a.ID != b.ID || a.ID != c.ID {
		t.Fatalf("want one device, got ids %d %d %d", a.ID, b.ID, c.ID)
	}
	if a.MAC != deskMAC || c.IP != deskV4 {
		t.Fatalf("device = %+v, want MAC %s and IPv4 shown", c, deskMAC)
	}
	if *news != 1 {
		t.Fatalf("new-device alerts = %d, want 1", *news)
	}
	list, _ := st.ListDevices(ctx)
	if len(list) != 1 {
		t.Fatalf("devices in DB = %d, want 1", len(list))
	}
}

func TestIPv6FirstThenIPv4ShowsIPv4(t *testing.T) {
	nb := &fakeNeighbors{table: map[string]string{deskULA: deskMAC, deskV4: deskMAC}}
	r, _, _ := newTestRegistry(t, nb)
	ctx := context.Background()
	d := r.ForIP(ctx, deskULA)
	if d.IP != deskV4 {
		t.Fatalf("new device from an IPv6 query shows %q, want its IPv4 %s", d.IP, deskV4)
	}
	if r.ForIP(ctx, deskV4).ID != d.ID {
		t.Fatal("IPv4 query made a second device")
	}
}

func TestExistingIPOnlyDeviceAdoptsMAC(t *testing.T) {
	ctx := context.Background()
	r, st, news := newTestRegistry(t, nil)
	// Created before neighbor matching existed: IP only.
	old := r.ForIP(ctx, deskV4)
	if old.MAC != "" {
		t.Fatal("setup: expected an IP-only device")
	}

	nb := &fakeNeighbors{table: map[string]string{deskV4: deskMAC, deskULA: deskMAC}}
	r2 := New(st)
	r2.Neighbors = nb
	r2.OnNew = func(store.Device) { *news++ }
	if err := r2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	d := r2.ForIP(ctx, deskULA)
	if d.ID != old.ID || d.MAC != deskMAC {
		t.Fatalf("got %+v, want device %d to adopt MAC %s", d, old.ID, deskMAC)
	}
	saved, _ := st.GetDevice(ctx, old.ID)
	if saved.MAC != deskMAC {
		t.Fatalf("MAC not saved: %+v", saved)
	}
	if *news != 1 {
		t.Fatalf("new-device alerts = %d, want only the original 1", *news)
	}
}

func TestProbeResolvesUnknownOnLinkAddress(t *testing.T) {
	nb := &fakeNeighbors{
		table:   map[string]string{deskV4: deskMAC},
		onProbe: map[string]string{deskTmp: deskMAC},
	}
	r, _, _ := newTestRegistry(t, nb)
	ctx := context.Background()
	a := r.ForIP(ctx, deskV4)
	b := r.ForIP(ctx, deskTmp)
	if a.ID != b.ID {
		t.Fatalf("probed address made a new device (%d vs %d)", a.ID, b.ID)
	}
	if len(nb.probed) != 1 || nb.probed[0] != deskTmp {
		t.Fatalf("probed = %v", nb.probed)
	}
}

func TestOffLinkAndUnresolvedStayIPOnly(t *testing.T) {
	nb := &fakeNeighbors{table: map[string]string{}, offLink: map[string]bool{"10.8.0.2": true}}
	r, _, _ := newTestRegistry(t, nb)
	ctx := context.Background()

	vpn := r.ForIP(ctx, "10.8.0.2")
	if vpn.ID == 0 || vpn.MAC != "" {
		t.Fatalf("off-link client = %+v", vpn)
	}
	if len(nb.probed) != 0 {
		t.Fatalf("off-link address was probed: %v", nb.probed)
	}
	silent := r.ForIP(ctx, "192.168.1.77") // probe gets no answer
	if silent.ID == 0 || silent.MAC != "" || silent.ID == vpn.ID {
		t.Fatalf("unresolved client = %+v", silent)
	}
}

func TestNoNeighborsKeepsOldBehavior(t *testing.T) {
	r, _, _ := newTestRegistry(t, nil)
	ctx := context.Background()
	a := r.ForIP(ctx, deskV4)
	b := r.ForIP(ctx, deskULA)
	if a.ID == b.ID {
		t.Fatal("without a neighbor table, addresses must not be joined")
	}
}

func TestSyncNeighbors(t *testing.T) {
	ctx := context.Background()
	nb := &fakeNeighbors{table: map[string]string{}}
	r, st, news := newTestRegistry(t, nb)

	// Seen before the neighbor table knew it, so IP only.
	d := r.ForIP(ctx, deskV4)
	nb.table[deskV4] = deskMAC
	nb.table[deskULA] = deskMAC
	nb.table["192.168.1.1"] = "aa:bb:cc:00:00:01" // the router never queries krushnet

	if err := r.SyncNeighbors(ctx); err != nil {
		t.Fatal(err)
	}
	saved, _ := st.GetDevice(ctx, d.ID)
	if saved.MAC != deskMAC {
		t.Fatalf("sync did not give the device its MAC: %+v", saved)
	}
	if got := r.ForIP(ctx, deskULA); got.ID != d.ID {
		t.Fatal("IPv6 address not linked by sync")
	}
	if list, _ := st.ListDevices(ctx); len(list) != 1 {
		t.Fatalf("sync created devices: %d in DB", len(list))
	}

	// The router's DHCP hands deskV4 to a different, never-seen device.
	nb.table[deskV4] = "aa:bb:cc:dd:ee:99"
	if err := r.SyncNeighbors(ctx); err != nil {
		t.Fatal(err)
	}
	other := r.ForIP(ctx, deskV4)
	if other.ID == d.ID {
		t.Fatal("address that moved to another device still maps to the old one")
	}
	if *news != 2 {
		t.Fatalf("new-device alerts = %d, want 2", *news)
	}
}
