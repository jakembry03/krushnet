package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type Group struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	AlertOnBlock bool   `json:"alert_on_block"`
}

type Device struct {
	ID           int64  `json:"id"`
	MAC          string `json:"mac"`
	IP           string `json:"ip"`
	Hostname     string `json:"hostname"`
	Name         string `json:"name"`
	GroupID      int64  `json:"group_id"`
	FirstSeen    int64  `json:"first_seen"`
	LastSeen     int64  `json:"last_seen"`
	PausedUntil  int64  `json:"paused_until"`
	AlertOnBlock bool   `json:"alert_on_block"`
}

// DisplayName is the friendly name, falling back to hostname, MAC, then IP.
func (d Device) DisplayName() string {
	for _, s := range []string{d.Name, d.Hostname, d.MAC, d.IP} {
		if s != "" {
			return s
		}
	}
	return "unknown"
}

type Schedule struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Days     int    `json:"days"`
	StartMin int    `json:"start_min"`
	EndMin   int    `json:"end_min"`
}

type Rule struct {
	ID         int64  `json:"id"`
	Pattern    string `json:"pattern"`
	Action     string `json:"action"`
	Scope      string `json:"scope"`
	ScopeID    int64  `json:"scope_id"`
	ScheduleID *int64 `json:"schedule_id"`
	Enabled    bool   `json:"enabled"`
	Note       string `json:"note"`
	Created    int64  `json:"created"`
}

type Lease struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	Hostname string `json:"hostname"`
	Expires  int64  `json:"expires"`
	Static   bool   `json:"static"`
}

type Alert struct {
	ID       int64  `json:"id"`
	TS       int64  `json:"ts"`
	Type     string `json:"type"`
	DeviceID int64  `json:"device_id"`
	Message  string `json:"message"`
	Read     bool   `json:"read"`
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func checkAffected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- groups ----

func (s *Store) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id, name, alert_on_block FROM groups ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.AlertOnBlock); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) CreateGroup(ctx context.Context, g Group) (Group, error) {
	res, err := s.DB.ExecContext(ctx, "INSERT INTO groups (name, alert_on_block) VALUES (?, ?)",
		strings.TrimSpace(g.Name), b2i(g.AlertOnBlock))
	if err != nil {
		return g, err
	}
	g.ID, err = res.LastInsertId()
	return g, err
}

func (s *Store) UpdateGroup(ctx context.Context, g Group) error {
	return checkAffected(s.DB.ExecContext(ctx, "UPDATE groups SET name = ?, alert_on_block = ? WHERE id = ?",
		strings.TrimSpace(g.Name), b2i(g.AlertOnBlock), g.ID))
}

// DeleteGroup removes a group; its devices move to the Default group and its rules are deleted.
func (s *Store) DeleteGroup(ctx context.Context, id int64) error {
	if id == 1 {
		return errors.New("the Default group cannot be deleted")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM rules WHERE scope = 'group' AND scope_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE devices SET group_id = 1 WHERE group_id = ?", id); err != nil {
		return err
	}
	if err := checkAffected(tx.ExecContext(ctx, "DELETE FROM groups WHERE id = ?", id)); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- devices ----

const deviceCols = "id, COALESCE(mac, ''), ip, hostname, name, group_id, first_seen, last_seen, paused_until, alert_on_block"

func scanDevice(sc interface{ Scan(...any) error }) (Device, error) {
	var d Device
	err := sc.Scan(&d.ID, &d.MAC, &d.IP, &d.Hostname, &d.Name, &d.GroupID, &d.FirstSeen, &d.LastSeen, &d.PausedUntil, &d.AlertOnBlock)
	return d, err
}

func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+deviceCols+" FROM devices ORDER BY last_seen DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) GetDevice(ctx context.Context, id int64) (Device, error) {
	d, err := scanDevice(s.DB.QueryRowContext(ctx, "SELECT "+deviceCols+" FROM devices WHERE id = ?", id))
	return d, notFound(err)
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Store) CreateDevice(ctx context.Context, d Device) (Device, error) {
	if d.GroupID == 0 {
		d.GroupID = 1
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO devices
		(mac, ip, hostname, name, group_id, first_seen, last_seen, paused_until, alert_on_block)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullIfEmpty(d.MAC), d.IP, d.Hostname, d.Name, d.GroupID, d.FirstSeen, d.LastSeen, d.PausedUntil, b2i(d.AlertOnBlock))
	if err != nil {
		return d, err
	}
	d.ID, err = res.LastInsertId()
	return d, err
}

// SaveDevice writes every column of d.
func (s *Store) SaveDevice(ctx context.Context, d Device) error {
	return checkAffected(s.DB.ExecContext(ctx, `UPDATE devices SET mac = ?, ip = ?, hostname = ?, name = ?,
		group_id = ?, last_seen = ?, paused_until = ?, alert_on_block = ? WHERE id = ?`,
		nullIfEmpty(d.MAC), d.IP, d.Hostname, d.Name, d.GroupID, d.LastSeen, d.PausedUntil, b2i(d.AlertOnBlock), d.ID))
}

// TouchDevices updates last_seen for a batch of device ids.
func (s *Store) TouchDevices(ctx context.Context, seen map[int64]int64) error {
	if len(seen) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, "UPDATE devices SET last_seen = MAX(last_seen, ?) WHERE id = ?")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for id, ts := range seen {
		if _, err := stmt.ExecContext(ctx, ts, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MergeDevices folds src into dst: query history and device rules move to dst, then src is deleted.
// src's MAC is kept only if dst has none.
func (s *Store) MergeDevices(ctx context.Context, dst, src int64) error {
	if dst == src {
		return errors.New("cannot merge a device into itself")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var srcMAC, srcIP string
	var srcLast int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(mac,''), ip, last_seen FROM devices WHERE id = ?", src).
		Scan(&srcMAC, &srcIP, &srcLast); err != nil {
		return notFound(err)
	}
	stmts := []struct {
		q    string
		args []any
	}{
		{"UPDATE query_log SET device_id = ? WHERE device_id = ?", []any{dst, src}},
		{`INSERT INTO daily_rollup (day, device_id, qname, total, blocked)
			SELECT day, ?, qname, total, blocked FROM daily_rollup WHERE device_id = ?
			ON CONFLICT (day, device_id, qname) DO UPDATE SET
				total = total + excluded.total, blocked = blocked + excluded.blocked`, []any{dst, src}},
		{"DELETE FROM daily_rollup WHERE device_id = ?", []any{src}},
		{"UPDATE rules SET scope_id = ? WHERE scope = 'device' AND scope_id = ?", []any{dst, src}},
		{"UPDATE alerts SET device_id = ? WHERE device_id = ?", []any{dst, src}},
		{"DELETE FROM devices WHERE id = ?", []any{src}},
	}
	for _, st := range stmts {
		if _, err := tx.ExecContext(ctx, st.q, st.args...); err != nil {
			return err
		}
	}
	if err := checkAffected(tx.ExecContext(ctx, `UPDATE devices SET
		mac = COALESCE(mac, ?),
		ip = CASE WHEN ? >= last_seen THEN ? ELSE ip END,
		last_seen = MAX(last_seen, ?) WHERE id = ?`,
		nullIfEmpty(srcMAC), srcLast, srcIP, srcLast, dst)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteDevice(ctx context.Context, id int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM rules WHERE scope = 'device' AND scope_id = ?", id); err != nil {
		return err
	}
	if err := checkAffected(tx.ExecContext(ctx, "DELETE FROM devices WHERE id = ?", id)); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- schedules ----

func (s *Store) ListSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id, name, days, start_min, end_min FROM schedules ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		var sc Schedule
		if err := rows.Scan(&sc.ID, &sc.Name, &sc.Days, &sc.StartMin, &sc.EndMin); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) CreateSchedule(ctx context.Context, sc Schedule) (Schedule, error) {
	res, err := s.DB.ExecContext(ctx, "INSERT INTO schedules (name, days, start_min, end_min) VALUES (?, ?, ?, ?)",
		sc.Name, sc.Days, sc.StartMin, sc.EndMin)
	if err != nil {
		return sc, err
	}
	sc.ID, err = res.LastInsertId()
	return sc, err
}

func (s *Store) UpdateSchedule(ctx context.Context, sc Schedule) error {
	return checkAffected(s.DB.ExecContext(ctx, "UPDATE schedules SET name = ?, days = ?, start_min = ?, end_min = ? WHERE id = ?",
		sc.Name, sc.Days, sc.StartMin, sc.EndMin, sc.ID))
}

// DeleteSchedule deletes a schedule and (via ON DELETE CASCADE) the rules that use it.
func (s *Store) DeleteSchedule(ctx context.Context, id int64) error {
	return checkAffected(s.DB.ExecContext(ctx, "DELETE FROM schedules WHERE id = ?", id))
}

// ---- rules ----

func (s *Store) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, pattern, action, scope, scope_id, schedule_id, enabled, note, created
		FROM rules ORDER BY scope, scope_id, pattern`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		var r Rule
		var sched sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Pattern, &r.Action, &r.Scope, &r.ScopeID, &sched, &r.Enabled, &r.Note, &r.Created); err != nil {
			return nil, err
		}
		if sched.Valid {
			v := sched.Int64
			r.ScheduleID = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) CreateRule(ctx context.Context, r Rule) (Rule, error) {
	r.Created = nowUnix()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO rules (pattern, action, scope, scope_id, schedule_id, enabled, note, created)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.Pattern, r.Action, r.Scope, r.ScopeID, r.ScheduleID, b2i(r.Enabled), r.Note, r.Created)
	if err != nil {
		return r, err
	}
	r.ID, err = res.LastInsertId()
	return r, err
}

func (s *Store) UpdateRule(ctx context.Context, r Rule) error {
	return checkAffected(s.DB.ExecContext(ctx, `UPDATE rules SET pattern = ?, action = ?, scope = ?, scope_id = ?,
		schedule_id = ?, enabled = ?, note = ? WHERE id = ?`,
		r.Pattern, r.Action, r.Scope, r.ScopeID, r.ScheduleID, b2i(r.Enabled), r.Note, r.ID))
}

func (s *Store) DeleteRule(ctx context.Context, id int64) error {
	return checkAffected(s.DB.ExecContext(ctx, "DELETE FROM rules WHERE id = ?", id))
}

// ---- leases ----

func (s *Store) ListLeases(ctx context.Context) ([]Lease, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT mac, ip, hostname, expires, static FROM leases ORDER BY ip")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Lease{}
	for rows.Next() {
		var l Lease
		if err := rows.Scan(&l.MAC, &l.IP, &l.Hostname, &l.Expires, &l.Static); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// UpsertLease stores a lease. Any other lease holding the same IP is removed first.
func (s *Store) UpsertLease(ctx context.Context, l Lease) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM leases WHERE ip = ? AND mac <> ?", l.IP, l.MAC); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO leases (mac, ip, hostname, expires, static) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (mac) DO UPDATE SET ip = excluded.ip, hostname = excluded.hostname,
			expires = excluded.expires, static = excluded.static`,
		l.MAC, l.IP, l.Hostname, l.Expires, b2i(l.Static)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteLease(ctx context.Context, mac string) error {
	return checkAffected(s.DB.ExecContext(ctx, "DELETE FROM leases WHERE mac = ?", mac))
}

// ---- alerts ----

func (s *Store) InsertAlert(ctx context.Context, a Alert) (Alert, error) {
	res, err := s.DB.ExecContext(ctx, "INSERT INTO alerts (ts, type, device_id, message) VALUES (?, ?, ?, ?)",
		a.TS, a.Type, a.DeviceID, a.Message)
	if err != nil {
		return a, err
	}
	a.ID, err = res.LastInsertId()
	return a, err
}

func (s *Store) ListAlerts(ctx context.Context, limit int) ([]Alert, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id, ts, type, device_id, message, read FROM alerts ORDER BY ts DESC, id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.TS, &a.Type, &a.DeviceID, &a.Message, &a.Read); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) UnreadAlerts(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM alerts WHERE read = 0").Scan(&n)
	return n, err
}

func (s *Store) MarkAlertsRead(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE alerts SET read = 1 WHERE read = 0")
	return err
}

// ---- settings ----

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	return v, notFound(err)
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
