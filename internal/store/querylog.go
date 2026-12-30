package store

import (
	"context"
	"strings"
	"time"
)

type QueryEntry struct {
	ID        int64  `json:"id"`
	TS        int64  `json:"ts"` // unix ms
	DeviceID  int64  `json:"device_id"`
	ClientIP  string `json:"client_ip"`
	QName     string `json:"qname"`
	QType     string `json:"qtype"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
	RuleID    int64  `json:"rule_id"`
	LatencyMS int64  `json:"latency_ms"`
}

// InsertQueries writes a batch of log entries and updates the daily rollups in one transaction.
func (s *Store) InsertQueries(ctx context.Context, entries []QueryEntry, loc *time.Location) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins, err := tx.PrepareContext(ctx, `INSERT INTO query_log
		(ts, device_id, client_ip, qname, qtype, decision, reason, rule_id, latency_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer ins.Close()
	roll, err := tx.PrepareContext(ctx, `INSERT INTO daily_rollup (day, device_id, qname, total, blocked)
		VALUES (?, ?, ?, 1, ?)
		ON CONFLICT (day, device_id, qname) DO UPDATE SET total = total + 1, blocked = blocked + excluded.blocked`)
	if err != nil {
		return err
	}
	defer roll.Close()
	for _, e := range entries {
		if _, err := ins.ExecContext(ctx, e.TS, e.DeviceID, e.ClientIP, e.QName, e.QType, e.Decision, e.Reason, e.RuleID, e.LatencyMS); err != nil {
			return err
		}
		day := time.UnixMilli(e.TS).In(loc).Format("2006-01-02")
		blocked := 0
		if e.Decision == "blocked" {
			blocked = 1
		}
		if _, err := roll.ExecContext(ctx, day, e.DeviceID, e.QName, blocked); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type QueryFilter struct {
	DeviceID int64
	Domain   string // substring match
	Decision string // "", allowed, blocked, cached, error
	From, To int64  // unix ms, 0 = unbounded
	BeforeID int64  // keyset pagination: only rows with id < BeforeID
	Limit    int
}

func (s *Store) SearchQueries(ctx context.Context, f QueryFilter) ([]QueryEntry, error) {
	var where []string
	var args []any
	if f.DeviceID != 0 {
		where = append(where, "device_id = ?")
		args = append(args, f.DeviceID)
	}
	if f.Domain != "" {
		where = append(where, "qname LIKE ? ESCAPE '\\'")
		args = append(args, "%"+escapeLike(strings.ToLower(f.Domain))+"%")
	}
	if f.Decision != "" {
		where = append(where, "decision = ?")
		args = append(args, f.Decision)
	}
	if f.From != 0 {
		where = append(where, "ts >= ?")
		args = append(args, f.From)
	}
	if f.To != 0 {
		where = append(where, "ts < ?")
		args = append(args, f.To)
	}
	if f.BeforeID != 0 {
		where = append(where, "id < ?")
		args = append(args, f.BeforeID)
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	q := "SELECT id, ts, device_id, client_ip, qname, qtype, decision, reason, rule_id, latency_ms FROM query_log"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, f.Limit)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueryEntry{}
	for rows.Next() {
		var e QueryEntry
		if err := rows.Scan(&e.ID, &e.TS, &e.DeviceID, &e.ClientIP, &e.QName, &e.QType, &e.Decision, &e.Reason, &e.RuleID, &e.LatencyMS); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

type DomainCount struct {
	QName   string `json:"qname"`
	Total   int64  `json:"total"`
	Blocked int64  `json:"blocked"`
}

type DeviceCount struct {
	DeviceID int64 `json:"device_id"`
	Total    int64 `json:"total"`
	Blocked  int64 `json:"blocked"`
}

type DayCount struct {
	Day     string `json:"day"`
	Total   int64  `json:"total"`
	Blocked int64  `json:"blocked"`
}

type Stats struct {
	Total      int64         `json:"total"`
	Blocked    int64         `json:"blocked"`
	TopDomains []DomainCount `json:"top_domains"`
	TopBlocked []DomainCount `json:"top_blocked"`
	Devices    []DeviceCount `json:"devices"`
	Days       []DayCount    `json:"days"`
}

// Stats summarizes the rollups for days in [fromDay, toDay] (YYYY-MM-DD, inclusive).
// deviceID 0 means all devices.
func (s *Store) Stats(ctx context.Context, fromDay, toDay string, deviceID int64, top int) (Stats, error) {
	st := Stats{TopDomains: []DomainCount{}, TopBlocked: []DomainCount{}, Devices: []DeviceCount{}, Days: []DayCount{}}
	where := "day >= ? AND day <= ?"
	args := []any{fromDay, toDay}
	if deviceID != 0 {
		where += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if err := s.DB.QueryRowContext(ctx, "SELECT COALESCE(SUM(total),0), COALESCE(SUM(blocked),0) FROM daily_rollup WHERE "+where, args...).
		Scan(&st.Total, &st.Blocked); err != nil {
		return st, err
	}
	domains := func(order string, extra string) ([]DomainCount, error) {
		rows, err := s.DB.QueryContext(ctx, "SELECT qname, SUM(total) t, SUM(blocked) b FROM daily_rollup WHERE "+where+
			" GROUP BY qname "+extra+" ORDER BY "+order+" DESC LIMIT ?", append(args, top)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []DomainCount{}
		for rows.Next() {
			var d DomainCount
			if err := rows.Scan(&d.QName, &d.Total, &d.Blocked); err != nil {
				return nil, err
			}
			out = append(out, d)
		}
		return out, rows.Err()
	}
	var err error
	if st.TopDomains, err = domains("t", ""); err != nil {
		return st, err
	}
	if st.TopBlocked, err = domains("b", "HAVING b > 0"); err != nil {
		return st, err
	}
	rows, err := s.DB.QueryContext(ctx, "SELECT device_id, SUM(total) t, SUM(blocked) FROM daily_rollup WHERE "+where+
		" GROUP BY device_id ORDER BY t DESC", args...)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var d DeviceCount
		if err := rows.Scan(&d.DeviceID, &d.Total, &d.Blocked); err != nil {
			rows.Close()
			return st, err
		}
		st.Devices = append(st.Devices, d)
	}
	rows.Close()
	rows, err = s.DB.QueryContext(ctx, "SELECT day, SUM(total), SUM(blocked) FROM daily_rollup WHERE "+where+
		" GROUP BY day ORDER BY day", args...)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DayCount
		if err := rows.Scan(&d.Day, &d.Total, &d.Blocked); err != nil {
			return st, err
		}
		st.Days = append(st.Days, d)
	}
	return st, rows.Err()
}

// Prune deletes log rows, rollups and alerts older than the cutoff.
func (s *Store) Prune(ctx context.Context, cutoff time.Time, loc *time.Location) (int64, error) {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM query_log WHERE ts < ?", cutoff.UnixMilli())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM daily_rollup WHERE day < ?", cutoff.In(loc).Format("2006-01-02")); err != nil {
		return n, err
	}
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM alerts WHERE ts < ?", cutoff.UnixMilli()); err != nil {
		return n, err
	}
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE expires < ?", time.Now().Unix()); err != nil {
		return n, err
	}
	return n, nil
}

func (s *Store) Vacuum(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "VACUUM")
	return err
}
