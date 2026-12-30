// Package devices keeps an in-memory index of known devices by IP, MAC and id.
package devices

import (
	"context"
	"log/slog"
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
}

func New(st *store.Store) *Registry {
	return &Registry{
		st: st, now: time.Now,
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

	r.mu.Lock()
	if e, ok := r.byIP[ip]; ok { // created while we waited for the lock
		r.mu.Unlock()
		e.lastSeen.Store(now)
		return e.snapshot()
	}
	d, err := r.st.CreateDevice(ctx, store.Device{IP: ip, GroupID: 1, FirstSeen: now, LastSeen: now})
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
	r.mu.Unlock()
	if r.OnNew != nil {
		r.OnNew(d)
	}
	return d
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
			if err := r.FlushSeen(ctx); err != nil {
				slog.Error("flush last seen", "err", err)
			}
		}
	}
}
