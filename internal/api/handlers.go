package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"krushnet/internal/alerts"
	"krushnet/internal/devices"
	"krushnet/internal/policy"
	"krushnet/internal/store"
)

// SettingRetentionDays is the settings key for how many days of history to keep.
const SettingRetentionDays = "retention_days"

const DefaultRetentionDays = 30

// PauseForever is the paused_until value meaning "until resumed" (9999-12-31).
const PauseForever = 253402300799

// RetentionDays reads the retention setting.
func RetentionDays(ctx context.Context, st *store.Store) int {
	v, err := st.GetSetting(ctx, SettingRetentionDays)
	if err != nil {
		return DefaultRetentionDays
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return DefaultRetentionDays
	}
	return n
}

func (a *API) reloadPolicy(w http.ResponseWriter, r *http.Request) bool {
	if err := a.Policy.Reload(r.Context()); err != nil {
		writeInternal(w, err)
		return false
	}
	return true
}

// ---- status ----

func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	unread, err := a.st.UnreadAlerts(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":       a.Version,
		"uptime_s":      int64(time.Since(a.started).Seconds()),
		"upstreams":     a.Resolver.Status(),
		"cache_entries": a.Cache.Len(),
		"log_dropped":   a.Log.Dropped.Load(),
		"dhcp_enabled":  a.DHCP != nil,
		"unread_alerts": unread,
		"devices":       len(a.Devices.List()),
	})
}

// ---- devices ----

func (a *API) handleListDevices(w http.ResponseWriter, r *http.Request) {
	list := a.Devices.List()
	sort.Slice(list, func(i, j int) bool { return list[i].LastSeen > list[j].LastSeen })
	writeJSON(w, http.StatusOK, list)
}

func (a *API) groupExists(ctx context.Context, id int64) (bool, error) {
	gs, err := a.st.ListGroups(ctx)
	if err != nil {
		return false, err
	}
	for _, g := range gs {
		if g.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (a *API) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	d, found := a.Devices.Get(id)
	if !found {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		Name         *string `json:"name"`
		GroupID      *int64  `json:"group_id"`
		AlertOnBlock *bool   `json:"alert_on_block"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Name != nil {
		d.Name = strings.TrimSpace(*body.Name)
		if len(d.Name) > 100 {
			writeErr(w, http.StatusBadRequest, "name is too long")
			return
		}
	}
	if body.GroupID != nil {
		ok, err := a.groupExists(r.Context(), *body.GroupID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, http.StatusBadRequest, "no such group")
			return
		}
		d.GroupID = *body.GroupID
	}
	if body.AlertOnBlock != nil {
		d.AlertOnBlock = *body.AlertOnBlock
	}
	out, err := a.Devices.Update(r.Context(), d)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handlePauseDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	d, found := a.Devices.Get(id)
	if !found {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		Minutes int   `json:"minutes"` // pause for this long
		Until   int64 `json:"until"`   // or until this unix time
		Forever bool  `json:"forever"` // or until resumed
		Resume  bool  `json:"resume"`
	}
	if !decode(w, r, &body) {
		return
	}
	now := time.Now()
	switch {
	case body.Resume:
		d.PausedUntil = 0
	case body.Forever:
		d.PausedUntil = PauseForever
	case body.Minutes > 0:
		d.PausedUntil = now.Add(time.Duration(body.Minutes) * time.Minute).Unix()
	case body.Until > now.Unix():
		d.PausedUntil = body.Until
	default:
		writeErr(w, http.StatusBadRequest, "give minutes, a future until, forever or resume")
		return
	}
	out, err := a.Devices.Update(r.Context(), d)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handleMergeDevice(w http.ResponseWriter, r *http.Request) {
	src, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Into int64 `json:"into"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := a.Devices.FlushSeen(r.Context()); err != nil {
		writeInternal(w, err)
		return
	}
	if err := a.st.MergeDevices(r.Context(), body.Into, src); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "device not found")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.Devices.Load(r.Context()); err != nil {
		writeInternal(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	d, _ := a.Devices.Get(body.Into)
	writeJSON(w, http.StatusOK, d)
}

func (a *API) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.Devices.FlushSeen(r.Context()); err != nil {
		writeInternal(w, err)
		return
	}
	if err := a.st.DeleteDevice(r.Context(), id); err != nil {
		writeStoreErr(w, err)
		return
	}
	if err := a.Devices.Load(r.Context()); err != nil {
		writeInternal(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- groups ----

func (a *API) handleListGroups(w http.ResponseWriter, r *http.Request) {
	gs, err := a.st.ListGroups(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, gs)
}

func validGroup(g store.Group) string {
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" || len(g.Name) > 60 {
		return "group name must be 1-60 characters"
	}
	return ""
}

func (a *API) groupsChanged(w http.ResponseWriter, r *http.Request) bool {
	if err := a.Alerts.Load(r.Context()); err != nil {
		writeInternal(w, err)
		return false
	}
	return a.reloadPolicy(w, r)
}

func (a *API) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var g store.Group
	if !decode(w, r, &g) {
		return
	}
	if msg := validGroup(g); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	g, err := a.st.CreateGroup(r.Context(), g)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.groupsChanged(w, r) {
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (a *API) handleUpdateGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var g store.Group
	if !decode(w, r, &g) {
		return
	}
	g.ID = id
	if msg := validGroup(g); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if err := a.st.UpdateGroup(r.Context(), g); err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.groupsChanged(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (a *API) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteGroup(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Devices moved to the Default group.
	if err := a.Devices.Load(r.Context()); err != nil {
		writeInternal(w, err)
		return
	}
	if !a.groupsChanged(w, r) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- schedules ----

func (a *API) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	ss, err := a.st.ListSchedules(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ss)
}

func (a *API) decodeSchedule(w http.ResponseWriter, r *http.Request) (store.Schedule, bool) {
	var sc store.Schedule
	if !decode(w, r, &sc) {
		return sc, false
	}
	sc.Name = strings.TrimSpace(sc.Name)
	if !policy.ValidSchedule(sc) || len(sc.Name) > 60 {
		writeErr(w, http.StatusBadRequest, "a schedule needs a name, at least one day, and times between 00:00 and 23:59")
		return sc, false
	}
	return sc, true
}

func (a *API) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	sc, ok := a.decodeSchedule(w, r)
	if !ok {
		return
	}
	sc, err := a.st.CreateSchedule(r.Context(), sc)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	writeJSON(w, http.StatusCreated, sc)
}

func (a *API) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	sc, ok := a.decodeSchedule(w, r)
	if !ok {
		return
	}
	sc.ID = id
	if err := a.st.UpdateSchedule(r.Context(), sc); err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, sc)
}

func (a *API) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteSchedule(r.Context(), id); err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- rules ----

func (a *API) handleListRules(w http.ResponseWriter, r *http.Request) {
	rs, err := a.st.ListRules(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

func (a *API) decodeRule(w http.ResponseWriter, r *http.Request) (store.Rule, bool) {
	var body struct {
		store.Rule
		Enabled *bool `json:"enabled"` // omitted means enabled
	}
	if !decode(w, r, &body) {
		return body.Rule, false
	}
	rule := body.Rule
	rule.Enabled = body.Enabled == nil || *body.Enabled
	pat, err := policy.NormalizePattern(rule.Pattern)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return rule, false
	}
	rule.Pattern = pat
	rule.Note = strings.TrimSpace(rule.Note)
	if len(rule.Note) > 200 {
		writeErr(w, http.StatusBadRequest, "note is too long")
		return rule, false
	}
	if rule.Action != "block" && rule.Action != "allow" {
		writeErr(w, http.StatusBadRequest, "action must be block or allow")
		return rule, false
	}
	ctx := r.Context()
	switch rule.Scope {
	case "global":
		rule.ScopeID = 0
	case "group":
		ok, err := a.groupExists(ctx, rule.ScopeID)
		if err != nil {
			writeInternal(w, err)
			return rule, false
		}
		if !ok {
			writeErr(w, http.StatusBadRequest, "no such group")
			return rule, false
		}
	case "device":
		if _, ok := a.Devices.Get(rule.ScopeID); !ok {
			writeErr(w, http.StatusBadRequest, "no such device")
			return rule, false
		}
	default:
		writeErr(w, http.StatusBadRequest, "scope must be global, group or device")
		return rule, false
	}
	if rule.ScheduleID != nil {
		ss, err := a.st.ListSchedules(ctx)
		if err != nil {
			writeInternal(w, err)
			return rule, false
		}
		found := false
		for _, s := range ss {
			found = found || s.ID == *rule.ScheduleID
		}
		if !found {
			writeErr(w, http.StatusBadRequest, "no such schedule")
			return rule, false
		}
	}
	return rule, true
}

func (a *API) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	rule, ok := a.decodeRule(w, r)
	if !ok {
		return
	}
	rule, err := a.st.CreateRule(r.Context(), rule)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (a *API) handleUpdateRule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	rule, ok := a.decodeRule(w, r)
	if !ok {
		return
	}
	rule.ID = id
	if err := a.st.UpdateRule(r.Context(), rule); err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (a *API) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteRule(r.Context(), id); err != nil {
		writeStoreErr(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- history ----

func (a *API) handleQueries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.QueryFilter{
		DeviceID: queryInt(r, "device"),
		Domain:   strings.TrimSpace(q.Get("domain")),
		Decision: q.Get("decision"),
		From:     queryInt(r, "from"),
		To:       queryInt(r, "to"),
		BeforeID: queryInt(r, "before"),
		Limit:    int(queryInt(r, "limit")),
	}
	switch f.Decision {
	case "", "allowed", "blocked", "cached", "error":
	default:
		writeErr(w, http.StatusBadRequest, "invalid decision filter")
		return
	}
	entries, err := a.st.SearchQueries(r.Context(), f)
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (a *API) handleStats(w http.ResponseWriter, r *http.Request) {
	days := int(queryInt(r, "days"))
	if days <= 0 || days > 366 {
		days = 7
	}
	now := time.Now().In(a.Location)
	from := now.AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	to := now.Format("2006-01-02")
	st, err := a.st.Stats(r.Context(), from, to, queryInt(r, "device"), 15)
	if err != nil {
		writeInternal(w, err)
		return
	}
	// Fill days without traffic so the range is continuous.
	have := map[string]store.DayCount{}
	for _, d := range st.Days {
		have[d.Day] = d
	}
	st.Days = st.Days[:0]
	for i := days - 1; i >= 0; i-- {
		day := now.AddDate(0, 0, -i).Format("2006-01-02")
		if d, ok := have[day]; ok {
			st.Days = append(st.Days, d)
		} else {
			st.Days = append(st.Days, store.DayCount{Day: day})
		}
	}
	writeJSON(w, http.StatusOK, st)
}

// ---- alerts ----

func (a *API) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	list, err := a.st.ListAlerts(r.Context(), 200)
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *API) handleReadAlerts(w http.ResponseWriter, r *http.Request) {
	if err := a.st.MarkAlertsRead(r.Context()); err != nil {
		writeInternal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- settings ----

type settingsBody struct {
	RetentionDays int  `json:"retention_days"`
	BypassGuard   bool `json:"bypass_guard"`
}

func (a *API) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	guard := true
	if v, err := a.st.GetSetting(r.Context(), policy.SettingBypassGuard); err == nil && v == "0" {
		guard = false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"retention_days": RetentionDays(r.Context(), a.st),
		"bypass_guard":   guard,
		"guard_domains":  policy.BypassGuard,
		"timezone":       a.Location.String(),
		"dhcp_enabled":   a.DHCP != nil,
	})
}

func (a *API) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var b settingsBody
	if !decode(w, r, &b) {
		return
	}
	if b.RetentionDays < 1 || b.RetentionDays > 3650 {
		writeErr(w, http.StatusBadRequest, "retention must be between 1 and 3650 days")
		return
	}
	guard := "1"
	if !b.BypassGuard {
		guard = "0"
	}
	ctx := r.Context()
	if err := a.st.SetSetting(ctx, SettingRetentionDays, strconv.Itoa(b.RetentionDays)); err != nil {
		writeInternal(w, err)
		return
	}
	if err := a.st.SetSetting(ctx, policy.SettingBypassGuard, guard); err != nil {
		writeInternal(w, err)
		return
	}
	if !a.reloadPolicy(w, r) {
		return
	}
	a.handleGetSettings(w, r)
}

func (a *API) handleGetNotifiers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"config":   a.Alerts.Config().Masked(),
		"channels": alerts.Channels,
		"types":    alerts.Types,
	})
}

func (a *API) handlePutNotifiers(w http.ResponseWriter, r *http.Request) {
	var cfg alerts.Config
	if !decode(w, r, &cfg) {
		return
	}
	saved, err := a.Alerts.SaveConfig(r.Context(), cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": saved.Masked(), "channels": alerts.Channels, "types": alerts.Types})
}

func (a *API) handleTestNotifier(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Channel string `json:"channel"`
	}
	if !decode(w, r, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := a.Alerts.Test(ctx, body.Channel); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- DHCP leases ----

func (a *API) handleListLeases(w http.ResponseWriter, r *http.Request) {
	ls, err := a.st.ListLeases(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ls)
}

func (a *API) handleReserve(w http.ResponseWriter, r *http.Request) {
	if a.DHCP == nil {
		writeErr(w, http.StatusConflict, "DHCP is not enabled")
		return
	}
	var body struct {
		MAC      string `json:"mac"`
		IP       string `json:"ip"`
		Hostname string `json:"hostname"`
	}
	if !decode(w, r, &body) {
		return
	}
	mac := devices.NormalizeMAC(body.MAC)
	if len(mac) != 17 || strings.Count(mac, ":") != 5 {
		writeErr(w, http.StatusBadRequest, "MAC must look like aa:bb:cc:dd:ee:ff")
		return
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(body.IP))
	if err != nil || !ip.Is4() {
		writeErr(w, http.StatusBadRequest, "IP must be an IPv4 address")
		return
	}
	if err := a.DHCP.Reserve(r.Context(), mac, ip, strings.TrimSpace(body.Hostname)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleDeleteLease(w http.ResponseWriter, r *http.Request) {
	if a.DHCP == nil {
		writeErr(w, http.StatusConflict, "DHCP is not enabled")
		return
	}
	if err := a.DHCP.Unreserve(r.Context(), chi.URLParam(r, "mac")); err != nil {
		writeStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
