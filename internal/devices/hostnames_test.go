package devices

import (
	"context"
	"net"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"krushnet/internal/store"
)

type fakeHosts map[string]string

func (f fakeHosts) Lookup(_ context.Context, ip string) (string, error) { return f[ip], nil }

func TestShortHostname(t *testing.T) {
	cases := map[string]string{
		"Batman.lan.":               "Batman",
		"alfred":                    "alfred",
		"sams-ipad.home.arpa.":      "sams-ipad",
		"6.1.168.192.in-addr.arpa.": "",
		"":                          "",
		"bad name.lan":              "",
		"Living_Room_TV.lan":        "Living_Room_TV",
	}
	for in, want := range cases {
		if got := ShortHostname(in); got != want {
			t.Errorf("ShortHostname(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRefreshHostnames(t *testing.T) {
	ctx := context.Background()
	r, st, _ := newTestRegistry(t, nil)
	clock := time.Unix(1_800_000_000, 0)
	r.now = func() time.Time { return clock }
	hosts := fakeHosts{}
	r.Hostnames = hosts

	desk := r.ForIP(ctx, deskV4)
	v6only := r.ForIP(ctx, deskULA)
	named, _ := r.Update(ctx, store.Device{ID: desk.ID, Name: "Jake's PC", GroupID: 1})

	// The router does not know it yet.
	r.RefreshHostnames(ctx)
	if d, _ := r.Get(desk.ID); d.Hostname != "" {
		t.Fatalf("hostname = %q", d.Hostname)
	}
	// Retried after the retry delay, not before.
	hosts[deskV4] = "Batman"
	clock = clock.Add(time.Minute)
	r.RefreshHostnames(ctx)
	if d, _ := r.Get(desk.ID); d.Hostname != "" {
		t.Fatal("retried too soon")
	}
	clock = clock.Add(hostnameRetry)
	r.RefreshHostnames(ctx)
	d, _ := r.Get(desk.ID)
	if d.Hostname != "Batman" || d.Name != named.Name {
		t.Fatalf("got %+v, want hostname Batman and the friendly name kept", d)
	}
	saved, _ := st.GetDevice(ctx, desk.ID)
	if saved.Hostname != "Batman" || saved.Name != "Jake's PC" {
		t.Fatalf("saved %+v", saved)
	}
	// An empty answer later never clears it.
	delete(hosts, deskV4)
	clock = clock.Add(hostnameRefresh)
	r.RefreshHostnames(ctx)
	if d, _ := r.Get(desk.ID); d.Hostname != "Batman" {
		t.Fatal("empty answer cleared the hostname")
	}
	// IPv6-only devices are not looked up (routers name IPv4 leases).
	if d, _ := r.Get(v6only.ID); d.Hostname != "" {
		t.Fatal("IPv6-only device got a hostname")
	}
}

func TestDuplicatesMergedBySync(t *testing.T) {
	ctx := context.Background()
	// Before the neighbor table was used: one entry per address.
	r, st, _ := newTestRegistry(t, nil)
	v4 := r.ForIP(ctx, deskV4)
	ula := r.ForIP(ctx, deskULA)
	tmp := r.ForIP(ctx, deskTmp)
	kept := r.ForIP(ctx, "fd00::99") // will be named by the owner: never auto-merged
	r.Update(ctx, store.Device{ID: kept.ID, Name: "Keep me", GroupID: 1})
	// A device rule on a duplicate must follow it.
	rule, err := st.CreateRule(ctx, store.Rule{Pattern: "reddit.com", Action: "block", Scope: "device", ScopeID: tmp.ID, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	nb := &fakeNeighbors{table: map[string]string{deskV4: deskMAC, deskULA: deskMAC, deskTmp: deskMAC, "fd00::99": deskMAC}}
	r.Neighbors = nb
	reloads := 0
	r.OnMerged = func() { reloads++ }
	if err := r.SyncNeighbors(ctx); err != nil {
		t.Fatal(err)
	}

	list, _ := st.ListDevices(ctx)
	ids := map[int64]bool{}
	for _, d := range list {
		ids[d.ID] = true
	}
	if !ids[v4.ID] || ids[ula.ID] || ids[tmp.ID] || !ids[kept.ID] || len(list) != 2 {
		t.Fatalf("devices after sync: %+v", list)
	}
	d, _ := r.Get(v4.ID)
	if d.MAC != deskMAC || d.IP != deskV4 {
		t.Fatalf("surviving device = %+v, want MAC and IPv4 address", d)
	}
	for _, ip := range []string{deskULA, deskTmp} {
		if got := r.ForIP(ctx, ip); got.ID != v4.ID {
			t.Fatalf("%s now maps to %d, want %d", ip, got.ID, v4.ID)
		}
	}
	rules, _ := st.ListRules(ctx)
	if len(rules) != 1 || rules[0].ID != rule.ID || rules[0].ScopeID != v4.ID {
		t.Fatalf("rule did not move to the surviving device: %+v", rules)
	}
	if reloads != 1 {
		t.Fatalf("policy reloads = %d, want 1", reloads)
	}
	// Nothing left to merge on the next pass.
	if err := r.SyncNeighbors(ctx); err != nil || reloads != 1 {
		t.Fatalf("second sync: err %v, reloads %d", err, reloads)
	}
}

func TestRouterPTR(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &mdns.Server{PacketConn: pc, Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, q *mdns.Msg) {
		m := new(mdns.Msg)
		m.SetReply(q)
		if q.Question[0].Name == "6.1.168.192.in-addr.arpa." {
			m.Answer = append(m.Answer, &mdns.PTR{Hdr: mdns.RR_Header{Name: q.Question[0].Name, Rrtype: mdns.TypePTR, Class: mdns.ClassINET, Ttl: 60}, Ptr: "Batman.lan."})
		} else {
			m.Rcode = mdns.RcodeNameError
		}
		w.WriteMsg(m)
	})}
	go srv.ActivateAndServe()
	defer srv.Shutdown()

	p := RouterPTR{Server: pc.LocalAddr().String()}
	if got, err := p.Lookup(context.Background(), deskV4); err != nil || got != "Batman" {
		t.Fatalf("Lookup = %q, %v", got, err)
	}
	if got, err := p.Lookup(context.Background(), "192.168.1.200"); err != nil || got != "" {
		t.Fatalf("unknown address: %q, %v", got, err)
	}
}
