// Package sqlstore is the SQLite config database: orgs, users, API keys,
// sessions and hosts. It uses plain SQL (no ORM) through database/sql and
// the pure-Go modernc.org/sqlite driver, so the server builds without CGO.
//
// Every org-owned query takes an orgID argument; callers get that from the
// API key or the session, never from the request body.
package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	// Imported for its side effect: it registers the "sqlite" driver with
	// database/sql in its init() function.
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a looked-up row does not exist (or belongs
// to another org, which callers must treat the same way).
var ErrNotFound = errors.New("not found")

// Store wraps the SQLite connection pool.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the database file at path and applies any
// pending migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	// WAL lets readers run while one writer writes; busy_timeout makes a
	// second writer wait instead of failing immediately.
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer at a time anyway; a small pool is enough.
	db.SetMaxOpenConns(4)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error { return s.migrateTo(ctx, len(migrations)) }

// migrateTo applies migrations up to version last (tests use it to build
// an old schema and then upgrade it).
func (s *Store) migrateTo(ctx context.Context, last int) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	var current int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return err
	}
	for i := current; i < last; i++ {
		version := i + 1
		if fn, ok := goMigrations[version]; ok {
			if err := s.runGoMigration(ctx, version, fn); err != nil {
				return fmt.Errorf("migration %d: %w", version, err)
			}
			continue
		}
		err := s.inTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, time.Now().Unix())
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", version, err)
		}
	}
	return nil
}

// inTx runs fn in a transaction, committing if fn returns nil and rolling
// back otherwise.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Rollback after a successful Commit is a harmless no-op, so deferring
	// it covers every early return and panic.
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// nullTime converts a nullable Unix-seconds column to time.Time (zero if NULL).
func nullTime(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.Unix(v.Int64, 0)
}

// goMigrations are migrations that can't run as plain SQL in a transaction
// (their slot in `migrations` holds a placeholder comment).
var goMigrations = map[int]func(ctx context.Context, tx *sql.Tx) error{
	3: rebuildAlertRules,
	6: migrateAccounts,
}

// runGoMigration runs fn with foreign-key enforcement switched off, as
// SQLite's documented table-rebuild procedure requires. PRAGMA
// foreign_keys can't change inside a transaction and applies per
// connection, so this uses one dedicated connection.
func (s *Store) runGoMigration(ctx context.Context, version int, fn func(context.Context, *sql.Tx) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	// Re-enable on the way out: the connection goes back to the pool.
	defer conn.ExecContext(context.Background(), `PRAGMA foreign_keys = ON`)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(ctx, tx); err != nil {
		return err
	}
	// The rebuild must leave every reference valid.
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	bad := rows.Next()
	rows.Close()
	if bad {
		return fmt.Errorf("foreign key check failed after rebuild")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// rebuildAlertRules (migration 3) recreates alert_rules without the CHECK
// constraint on kind: rule kinds are validated in Go, so new kinds (apm,
// container, …) need no table rebuild again.
func rebuildAlertRules(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE alert_rules_new (
			id             INTEGER PRIMARY KEY,
			org_id         INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
			name           TEXT    NOT NULL,
			kind           TEXT    NOT NULL,
			config         TEXT    NOT NULL DEFAULT '{}',
			for_seconds    INTEGER NOT NULL DEFAULT 0,
			repeat_seconds INTEGER NOT NULL DEFAULT 0,
			severity       TEXT    NOT NULL DEFAULT 'critical' CHECK (severity IN ('warning', 'critical')),
			enabled        INTEGER NOT NULL DEFAULT 1,
			created_at     INTEGER NOT NULL
		)`,
		`INSERT INTO alert_rules_new (id, org_id, name, kind, config, for_seconds, repeat_seconds, severity, enabled, created_at)
			SELECT id, org_id, name, kind, config, for_seconds, repeat_seconds, severity, enabled, created_at FROM alert_rules`,
		`DROP TABLE alert_rules`,
		`ALTER TABLE alert_rules_new RENAME TO alert_rules`,
		`CREATE INDEX alert_rules_org ON alert_rules(org_id)`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
