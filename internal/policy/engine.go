// Package policy decides whether a device may resolve a domain.
package policy

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"krushnet/internal/store"
)

// Reasons recorded in the query log.
const (
	ReasonRule   = "rule"
	ReasonPaused = "paused"
	ReasonGuard  = "bypass-guard"
)

// SettingBypassGuard is the settings key that turns the bypass guard on ("1") or off ("0").
const SettingBypassGuard = "bypass_guard"

type Decision struct {
	Blocked bool
	Reason  string
	RuleID  int64
	// NXDomain asks the DNS layer to answer NXDOMAIN instead of a null address.
	NXDomain bool
}

type ruleEntry struct {
	id       int64
	allow    bool
	schedule *store.Schedule // nil = always active
}

// domainSet maps a normalized domain to the rules written for it.
type domainSet map[string][]ruleEntry

type snapshot struct {
	global  domainSet
	groups  map[int64]domainSet
	devices map[int64]domainSet
	guard   map[string]bool
}

// Engine evaluates queries against an immutable snapshot of the rules, swapped
// atomically on Reload so the DNS hot path never takes a lock.
type Engine struct {
	store *store.Store
	loc   *time.Location
	snap  atomic.Pointer[snapshot]
}

func NewEngine(st *store.Store, loc *time.Location) *Engine {
	e := &Engine{store: st, loc: loc}
	e.snap.Store(&snapshot{global: domainSet{}, groups: map[int64]domainSet{}, devices: map[int64]domainSet{}, guard: guardSet(true)})
	return e
}

func guardSet(enabled bool) map[string]bool {
	m := map[string]bool{}
	if enabled {
		for _, d := range BypassGuard {
			m[d] = true
		}
	}
	return m
}

// Reload rebuilds the snapshot from the database. Call it after any rule, schedule or setting change.
func (e *Engine) Reload(ctx context.Context) error {
	rules, err := e.store.ListRules(ctx)
	if err != nil {
		return err
	}
	scheds, err := e.store.ListSchedules(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]*store.Schedule{}
	for i := range scheds {
		byID[scheds[i].ID] = &scheds[i]
	}
	guardOn := true
	if v, err := e.store.GetSetting(ctx, SettingBypassGuard); err == nil && v == "0" {
		guardOn = false
	}
	s := &snapshot{global: domainSet{}, groups: map[int64]domainSet{}, devices: map[int64]domainSet{}, guard: guardSet(guardOn)}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		pat, err := NormalizePattern(r.Pattern)
		if err != nil {
			slog.Warn("skipping invalid rule", "id", r.ID, "pattern", r.Pattern, "err", err)
			continue
		}
		ent := ruleEntry{id: r.ID, allow: r.Action == "allow"}
		if r.ScheduleID != nil {
			sc, ok := byID[*r.ScheduleID]
			if !ok {
				continue
			}
			ent.schedule = sc
		}
		var set domainSet
		switch r.Scope {
		case "global":
			set = s.global
		case "group":
			if s.groups[r.ScopeID] == nil {
				s.groups[r.ScopeID] = domainSet{}
			}
			set = s.groups[r.ScopeID]
		case "device":
			if s.devices[r.ScopeID] == nil {
				s.devices[r.ScopeID] = domainSet{}
			}
			set = s.devices[r.ScopeID]
		default:
			continue
		}
		set[pat] = append(set[pat], ent)
	}
	e.snap.Store(s)
	return nil
}

// match finds the active rules in set that cover qname. Any matching allow wins over
// blocks in the same scope; otherwise the most specific matching block is reported.
func (e *Engine) match(set domainSet, qname string, local time.Time) (matched, allow bool, id int64) {
	if len(set) == 0 {
		return false, false, 0
	}
	var blockID int64
	suffixes(qname, func(d string) bool {
		for _, r := range set[d] {
			if r.schedule != nil && !ScheduleActive(*r.schedule, local) {
				continue
			}
			if r.allow {
				matched, allow, id = true, true, r.id
				return false
			}
			if blockID == 0 {
				blockID = r.id
			}
		}
		return true
	})
	if allow {
		return
	}
	if blockID != 0 {
		return true, false, blockID
	}
	return false, false, 0
}

// Evaluate decides for one query. qname must already be normalized (see NormalizeQName).
// Precedence: pause, then device rules, group rules, global rules, then the bypass guard.
func (e *Engine) Evaluate(dev store.Device, qname string, now time.Time) Decision {
	if dev.PausedUntil > now.Unix() {
		return Decision{Blocked: true, Reason: ReasonPaused}
	}
	s := e.snap.Load()
	local := now.In(e.loc)
	for _, set := range []domainSet{s.devices[dev.ID], s.groups[dev.GroupID], s.global} {
		if matched, allow, id := e.match(set, qname, local); matched {
			if allow {
				return Decision{RuleID: id}
			}
			return Decision{Blocked: true, Reason: ReasonRule, RuleID: id}
		}
	}
	if len(s.guard) > 0 {
		hit := false
		suffixes(qname, func(d string) bool {
			hit = s.guard[d]
			return !hit
		})
		if hit {
			return Decision{Blocked: true, Reason: ReasonGuard, NXDomain: true}
		}
	}
	return Decision{}
}
