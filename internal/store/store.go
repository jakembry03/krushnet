// Package store persists krushnet state in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	DB *sql.DB
}

var migrations = []string{
	// v1
	`
CREATE TABLE groups (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	alert_on_block INTEGER NOT NULL DEFAULT 0
);
INSERT INTO groups (id, name) VALUES (1, 'Default');

CREATE TABLE devices (
	id INTEGER PRIMARY KEY,
	mac TEXT UNIQUE,
	ip TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '',
	group_id INTEGER NOT NULL DEFAULT 1 REFERENCES groups(id) ON DELETE SET DEFAULT,
	first_seen INTEGER NOT NULL,
	last_seen INTEGER NOT NULL,
	paused_until INTEGER NOT NULL DEFAULT 0,
	alert_on_block INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX devices_ip ON devices(ip);

CREATE TABLE leases (
	mac TEXT PRIMARY KEY,
	ip TEXT NOT NULL UNIQUE,
	hostname TEXT NOT NULL DEFAULT '',
	expires INTEGER NOT NULL,
	static INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE schedules (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	days INTEGER NOT NULL,        -- bitmask, bit 0 = Sunday
	start_min INTEGER NOT NULL,   -- minutes after midnight
	end_min INTEGER NOT NULL      -- end < start means the window runs overnight
);

CREATE TABLE rules (
	id INTEGER PRIMARY KEY,
	pattern TEXT NOT NULL,
	action TEXT NOT NULL CHECK (action IN ('block','allow')),
	scope TEXT NOT NULL CHECK (scope IN ('global','group','device')),
	scope_id INTEGER NOT NULL DEFAULT 0,
	schedule_id INTEGER REFERENCES schedules(id) ON DELETE CASCADE,
	enabled INTEGER NOT NULL DEFAULT 1,
	note TEXT NOT NULL DEFAULT '',
	created INTEGER NOT NULL
);

CREATE TABLE query_log (
	id INTEGER PRIMARY KEY,
	ts INTEGER NOT NULL,          -- unix milliseconds
	device_id INTEGER NOT NULL,
	client_ip TEXT NOT NULL,
	qname TEXT NOT NULL,
	qtype TEXT NOT NULL,
	decision TEXT NOT NULL,       -- allowed | blocked | cached | error
	reason TEXT NOT NULL DEFAULT '',
	rule_id INTEGER NOT NULL DEFAULT 0,
	latency_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX query_log_ts ON query_log(ts);
CREATE INDEX query_log_device_ts ON query_log(device_id, ts);

CREATE TABLE daily_rollup (
	day TEXT NOT NULL,            -- YYYY-MM-DD in the configured timezone
	device_id INTEGER NOT NULL,
	qname TEXT NOT NULL,
	total INTEGER NOT NULL DEFAULT 0,
	blocked INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (day, device_id, qname)
);

CREATE TABLE alerts (
	id INTEGER PRIMARY KEY,
	ts INTEGER NOT NULL,
	type TEXT NOT NULL,
	device_id INTEGER NOT NULL DEFAULT 0,
	message TEXT NOT NULL,
	read INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX alerts_ts ON alerts(ts);

CREATE TABLE settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE admin_users (
	id INTEGER PRIMARY KEY,
	username TEXT NOT NULL UNIQUE,
	pw_hash TEXT NOT NULL
);

CREATE TABLE sessions (
	token_hash TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES admin_users(id) ON DELETE CASCADE,
	csrf TEXT NOT NULL,
	expires INTEGER NOT NULL
);
`,
}

// Open opens (creating if needed) the database in dataDir and runs migrations.
func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	return OpenPath(filepath.Join(dataDir, "krushnet.db"))
}

// OpenPath opens a database at an explicit path (":memory:" works for tests).
func OpenPath(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		// Every connection to :memory: is a separate database.
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(4)
	}
	s := &Store{DB: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.DB.Close() }

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.DB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func nowUnix() int64 { return time.Now().Unix() }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
