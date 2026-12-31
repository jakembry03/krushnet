// Package devices keeps an in-memory index of known devices by IP, MAC and id.
package devices

import (
	"context"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"krushnet/internal/store"
)

type entry struct {
	dev       store.Device
	lastSeen  atomic.Int64
	persisted int64 // last_seen value last written to the DB; guarded by flushMu
}

// Registry is safe for concurrent use. The DNS hot path (ForIP on a known IP) only takes a read lock.
type Registry struct {
	st  *store.Store
	now func() time.Time

	mu    sync.RWMutex
	byID  map[int64]*entry
	byIP  map[string]*entry
	byMAC map[string]*entry

	flushMu sync.Mutex

	// OnNew is called (outside the lock) when a device is seen for the first time.
	OnNew func(store.Device)

	// Neighbors, when set, maps addresses to MACs from the host's ARP/NDP table,
	// so one device's IPv4 and IPv6 addresses resolve to the same device.
	Neighbors Neighbors
	// OnMerged is called after SyncNeighbors merged duplicate devices, so device
	// rules that moved take effect (the caller reloads the policy).
	OnMerged func()
	// Hostnames, when set, names devices from the LAN (the router's DHCP names).
	Hostnames HostnameSource
	hostTried map[int64]time.Time // last lookup per device; used only by RefreshHostnames

	// ProbeWait is how long ForIP waits for a neighbor entry to appear after
	// probing an on-link address it has never seen.
	ProbeWait time.Duration
}

// Neighbors is the host neighbor table (see package neighbors).
type Neighbors interface {
	// Entries returns address → MAC for every resolved neighbor.
	Entries() (map[string]string, error)
	// OnLink reports whether ip is on a directly attached network.
	OnLink(ip string) bool
	// Probe makes the kernel resolve ip's MAC.
	Probe(ip string)
}

func New(st *store.Store) *Registry {
	return &Registry{
		st: st, now: time.Now, ProbeWait: 250 * time.Millisecond,
		byID: map[int64]*entry{}, byIP: map[string]*entry{}, byMAC: map[string]*entry{},
	}
}

// Load replaces the in-memory index with the devices in the database.
func (r *Registry) Load(ctx context.Context) error {
	list, err := r.st.ListDevices(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byID = map[int64]*entry{}
	r.byIP = map[string]*entry{}
	r.byMAC = map[string]*entry{}
	// ListDevices is ordered by last_seen DESC, so when two devices claim one IP the
	// most recently seen one is indexed.
	for _, d := range list {
		e := &entry{dev: d, persisted: d.LastSeen}
		e.lastSeen.Store(d.LastSeen)
		r.byID[d.ID] = e
		if d.MAC != "" {
			r.byMAC[d.MAC] = e
		}
		if d.IP != "" {
			if _, taken := r.byIP[d.IP]; !taken {
				r.byIP[d.IP] = e
			}
		}
	}
	return nil
}

func (e *entry) snapshot() store.Device {
	d := e.dev
	d.LastSeen = e.lastSeen.Load()
	return d
}

// ForIP returns the device using ip, creating an IP-only device the first time an
// unknown address queries. It also records that the device was seen now.
func (r *Registry) ForIP(ctx context.Context, ip string) store.Device {
	now := r.now().Unix()
	r.mu.RLock()
	e, ok := r.byIP[ip]
	r.mu.RUnlock()
	if ok {
		e.lastSeen.Store(now)
		return e.snapshot()
	}

	// Unknown address. Look up its MAC outside the lock (this may wait briefly
	// for the kernel to resolve it); an address whose MAC belongs to a known
	// device becomes another address of that device.
	table, mac := r.lookupMAC(ip)

	r.mu.Lock()
	if e, ok := r.byIP[ip]; ok { // created while we waited for the lock
		r.mu.Unlock()
		e.lastSeen.Store(now)
		return e.snapshot()
	}
	if mac != "" {
		if e, save := r.attach(table, ip, mac); e != nil {
			e.lastSeen.Store(now)
			d := e.snapshot()
			r.mu.Unlock()
			r.persist(ctx, save)
			return d
		}
	}
	dev := store.Device{MAC: mac, IP: ip, GroupID: 1, FirstSeen: now, LastSeen: now}
	if mac != "" {
		dev.IP = preferredIP(table, mac, ip)
	}
	d, err := r.st.CreateDevice(ctx, dev)
	if err != nil {
		r.mu.Unlock()
		slog.Error("create device", "ip", ip, "err", err)
		// Fall back to an unsaved device in the Default group so DNS keeps working.
		return store.Device{IP: ip, GroupID: 1, FirstSeen: now, LastSeen: now}
	}
	e = &entry{dev: d, persisted: now}
	e.lastSeen.Store(now)
	r.byID[d.ID] = e
	r.byIP[ip] = e
	if d.IP != ip {
		if _, taken := r.byIP[d.IP]; !taken {
			r.byIP[d.IP] = e
		}
	}
	if mac != "" {
		r.byMAC[mac] = e
	}
	r.mu.Unlock()
	if r.OnNew != nil {
		r.OnNew(d)
	}
	return d
}

// lookupMAC finds ip's MAC in the neighbor table, probing an on-link address
// that has no entry yet. It returns the table it read and "" when there is no MAC.
func (r *Registry) lookupMAC(ip string) (map[string]string, string) {
	if r.Neighbors == nil || !r.Neighbors.OnLink(ip) {
		return nil, ""
	}
	key := neighborKey(ip)
	table, err := r.Neighbors.Entries()
	if err != nil {
		slog.Warn("read neighbor table", "err", err)
		return nil, ""
	}
	if mac := table[key]; mac != "" {
		return table, mac
	}
	r.Neighbors.Probe(ip)
	deadline := time.Now().Add(r.ProbeWait)
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		if table, err = r.Neighbors.Entries(); err != nil {
			return nil, ""
		}
		if mac := table[key]; mac != "" {
			return table, mac
		}
	}
	return table, ""
}

// attach links ip to the device that owns mac, without creating a device. The
// owner is the device with that MAC, or else an IP-only device using another
// address with the same MAC (it adopts the MAC; IPv4 addresses are tried first).
// It returns nil when no device owns mac, and a device to save when one changed.
// The caller holds r.mu.
func (r *Registry) attach(table map[string]string, ip, mac string) (*entry, *store.Device) {
	e := r.byMAC[mac]
	changed := false
	if e == nil {
		for _, sib := range siblings(table, mac) {
			if c, ok := r.byIP[sib]; ok && c.dev.MAC == "" {
				e = c
				e.dev.MAC = mac
				r.byMAC[mac] = e
				changed = true
				break
			}
		}
	}
	if e == nil {
		return nil, nil
	}
	r.byIP[ip] = e
	// Show the device's IPv4 address in the dashboard when it has one.
	if !isIPv4(e.dev.IP) && isIPv4(ip) {
		e.dev.IP = ip
		changed = true
	}
	if !changed {
		return e, nil
	}
	d := e.snapshot()
	return e, &d
}

func (r *Registry) persist(ctx context.Context, d *store.Device) {
	if d == nil {
		return
	}
	if err := r.st.SaveDevice(ctx, *d); err != nil {
		slog.Error("save device", "id", d.ID, "err", err)
	}
}

// SyncNeighbors reads the neighbor table and links every address in it to the
// device that owns its MAC. It gives IP-only devices their MAC, follows devices
// to new addresses, and never creates devices (the router and other neighbors
// that never use krushnet stay out of the device list).
//
// An IP-only device that was never named and whose address turns out to belong
// to another device (a duplicate made before its MAC was known, such as one
// entry per IPv6 address) is merged into that device, history and rules included.
func (r *Registry) SyncNeighbors(ctx context.Context) error {
	if r.Neighbors == nil {
		return nil
	}
	table, err := r.Neighbors.Entries()
	if err != nil {
		return err
	}
	merges := r.syncOnce(ctx, table)
	if len(merges) == 0 {
		return nil
	}
	if err := r.FlushSeen(ctx); err != nil {
		return err
	}
	merged := 0
	for src, dst := range merges {
		if err := r.st.MergeDevices(ctx, dst, src); err != nil {
			slog.Warn("merge duplicate device", "from", src, "into", dst, "err", err)
			continue
		}
		slog.Info("merged duplicate device", "from", src, "into", dst)
		merged++
	}
	if err := r.Load(ctx); err != nil {
		return err
	}
	// Re-link addresses and restore the IPv4 display address the merge may have replaced.
	r.syncOnce(ctx, table)
	if merged > 0 && r.OnMerged != nil {
		r.OnMerged()
	}
	return nil
}

// syncOnce applies table to the in-memory index, saves changed devices and
// returns the duplicates to merge, as source id → destination id.
func (r *Registry) syncOnce(ctx context.Context, table map[string]string) map[int64]int64 {
	ips := make([]string, 0, len(table))
	for ip := range table {
		ips = append(ips, ip)
	}
	sortIPv4First(ips)

	r.mu.Lock()
	saves := map[int64]store.Device{}
	merges := map[int64]int64{}
	for _, ip := range ips {
		mac := table[ip]
		cur, known := r.byIP[ip]
		if known && cur.dev.MAC != "" && cur.dev.MAC != mac && r.byMAC[mac] == nil {
			// The address moved to a device krushnet has not seen yet (for example
			// the router's DHCP gave it out again). Forget the old link.
			delete(r.byIP, ip)
			continue
		}
		if !known && r.byMAC[mac] == nil {
			continue // a neighbor that has never queried krushnet
		}
		e, save := r.attach(table, ip, mac)
		if save != nil {
			saves[save.ID] = *save
		}
		if known && e != nil && cur != e && cur.dev.MAC == "" && cur.dev.Name == "" && cur.dev.ID != 0 && e.dev.ID != 0 {
			merges[cur.dev.ID] = e.dev.ID
		}
	}
	r.mu.Unlock()
	for _, d := range saves {
		r.persist(ctx, &d)
	}
	return merges
}

func neighborKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	return a.Unmap().WithZone("").String()
}

func isIPv4(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && a.Unmap().Is4()
}

// siblings returns the addresses in table that share mac, IPv4 first.
func siblings(table map[string]string, mac string) []string {
	var out []string
	for ip, m := range table {
		if m == mac {
			out = append(out, ip)
		}
	}
	sortIPv4First(out)
	return out
}

func sortIPv4First(ips []string) {
	sort.Slice(ips, func(i, j int) bool {
		a, b := isIPv4(ips[i]), isIPv4(ips[j])
		if a != b {
			return a
		}
		return ips[i] < ips[j]
	})
}

// preferredIP is the address to show for a new device: an IPv4 address with the
// same MAC if the neighbor table has one, otherwise ip.
func preferredIP(table map[string]string, mac, ip string) string {
	if isIPv4(ip) {
		return ip
	}
	for _, sib := range siblings(table, mac) {
		if isIPv4(sib) {
			return sib
		}
	}
	return ip
}

// NormalizeMAC lowercases a MAC address and uses ':' separators.
func NormalizeMAC(mac string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(mac)), "-", ":")
}

// ObserveLease records that DHCP handed ip to mac. It finds the device by MAC, or
// adopts an IP-only device that was using that address, or creates a new one.
func (r *Registry) ObserveLease(ctx context.Context, mac, ip, hostname string) (store.Device, error) {
	mac = NormalizeMAC(mac)
	now := r.now().Unix()
	r.mu.Lock()
	e, ok := r.byMAC[mac]
	created := false
	if !ok {
		if ipEnt, ok2 := r.byIP[ip]; ok2 && ipEnt.dev.MAC == "" {
			e = ipEnt
			e.dev.MAC = mac
		}
	}
	if e == nil {
		d, err := r.st.CreateDevice(ctx, store.Device{MAC: mac, IP: ip, Hostname: hostname, GroupID: 1, FirstSeen: now, LastSeen: now})
		if err != nil {
			r.mu.Unlock()
			return store.Device{}, err
		}
		e = &entry{dev: d, persisted: now}
		e.lastSeen.Store(now)
		r.byID[d.ID] = e
		created = true
	}
	r.byMAC[mac] = e
	if old, ok := r.byIP[e.dev.IP]; ok && old == e && e.dev.IP != ip {
		delete(r.byIP, e.dev.IP)
	}
	e.dev.IP = ip
	r.byIP[ip] = e
	if hostname != "" {
		e.dev.Hostname = hostname
	}
	e.lastSeen.Store(now)
	d := e.snapshot()
	r.mu.Unlock()

	if !created {
		if err := r.st.SaveDevice(ctx, d); err != nil {
			return d, err
		}
	}
	if created && r.OnNew != nil {
		r.OnNew(d)
	}
	return d, nil
}

// Get returns the current state of a device.
func (r *Registry) Get(id int64) (store.Device, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.byID[id]
	if !ok {
		return store.Device{}, false
	}
	return e.snapshot(), true
}

// List returns all devices, most recently seen first is not guaranteed.
func (r *Registry) List() []store.Device {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.Device, 0, len(r.byID))
	for _, e := range r.byID {
		out = append(out, e.snapshot())
	}
	return out
}

// Update saves the user-editable fields (name, group, pause, alerting) of a device.
func (r *Registry) Update(ctx context.Context, d store.Device) (store.Device, error) {
	r.mu.Lock()
	e, ok := r.byID[d.ID]
	if !ok {
		r.mu.Unlock()
		return d, store.ErrNotFound
	}
	next := e.snapshot()
	next.Name = d.Name
	next.GroupID = d.GroupID
	next.PausedUntil = d.PausedUntil
	next.AlertOnBlock = d.AlertOnBlock
	r.mu.Unlock()

	if err := r.st.SaveDevice(ctx, next); err != nil {
		return next, err
	}
	r.mu.Lock()
	if e, ok := r.byID[d.ID]; ok {
		e.dev.Name, e.dev.GroupID, e.dev.PausedUntil, e.dev.AlertOnBlock = next.Name, next.GroupID, next.PausedUntil, next.AlertOnBlock
	}
	r.mu.Unlock()
	return next, nil
}

// FlushSeen writes changed last_seen times to the database.
func (r *Registry) FlushSeen(ctx context.Context) error {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	r.mu.RLock()
	changed := map[int64]int64{}
	entries := map[int64]*entry{}
	for id, e := range r.byID {
		if ls := e.lastSeen.Load(); ls > e.persisted {
			changed[id] = ls
			entries[id] = e
		}
	}
	r.mu.RUnlock()
	if err := r.st.TouchDevices(ctx, changed); err != nil {
		return err
	}
	for id, ls := range changed {
		entries[id].persisted = ls
	}
	return nil
}

// Run flushes last-seen times every interval until ctx is done.
func (r *Registry) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := r.FlushSeen(context.Background()); err != nil {
				slog.Error("flush last seen", "err", err)
			}
			return
		case <-t.C:
			if err := r.SyncNeighbors(ctx); err != nil {
				slog.Warn("sync neighbor table", "err", err)
			}
			r.RefreshHostnames(ctx)
			if err := r.FlushSeen(ctx); err != nil {
				slog.Error("flush last seen", "err", err)
			}
		}
	}
}
