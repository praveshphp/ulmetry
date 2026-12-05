package sqlstore

import (
	"context"
	"database/sql"
	"time"
)

// Usage is what an org sent (and what was dropped over its limits) on one
// UTC day.
type Usage struct {
	OrgID           int64 `json:"-"`
	Day             int   `json:"day"` // YYYYMMDD
	Samples         int64 `json:"samples"`
	LogBytes        int64 `json:"log_bytes"`
	Spans           int64 `json:"spans"`
	DroppedSamples  int64 `json:"dropped_samples"`
	DroppedLogBytes int64 `json:"dropped_log_bytes"`
	DroppedSpans    int64 `json:"dropped_spans"`
}

// DayNumber turns a time into the YYYYMMDD number of its UTC day.
func DayNumber(t time.Time) int {
	t = t.UTC()
	return t.Year()*10000 + int(t.Month())*100 + t.Day()
}

// AddUsage adds amounts to each org's row for its day (the quota service
// flushes its in-memory counters this way about once a minute).
func (s *Store) AddUsage(ctx context.Context, rows []Usage) error {
	if len(rows) == 0 {
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO org_usage (org_id, day, samples, log_bytes, spans, dropped_samples, dropped_log_bytes, dropped_spans)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org_id, day) DO UPDATE SET
				samples = samples + excluded.samples,
				log_bytes = log_bytes + excluded.log_bytes,
				spans = spans + excluded.spans,
				dropped_samples = dropped_samples + excluded.dropped_samples,
				dropped_log_bytes = dropped_log_bytes + excluded.dropped_log_bytes,
				dropped_spans = dropped_spans + excluded.dropped_spans`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, u := range rows {
			if _, err := stmt.ExecContext(ctx, u.OrgID, u.Day, u.Samples, u.LogBytes, u.Spans,
				u.DroppedSamples, u.DroppedLogBytes, u.DroppedSpans); err != nil {
				return err
			}
		}
		return nil
	})
}

// UsageOn returns every org's usage on one day.
func (s *Store) UsageOn(ctx context.Context, day int) ([]Usage, error) {
	return s.queryUsage(ctx, `WHERE day = ?`, day)
}

// OrgUsage returns one org's usage for the days in [fromDay, toDay].
func (s *Store) OrgUsage(ctx context.Context, orgID int64, fromDay, toDay int) ([]Usage, error) {
	return s.queryUsage(ctx, `WHERE org_id = ? AND day BETWEEN ? AND ? ORDER BY day`, orgID, fromDay, toDay)
}

func (s *Store) queryUsage(ctx context.Context, where string, args ...any) ([]Usage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT org_id, day, samples, log_bytes, spans, dropped_samples, dropped_log_bytes, dropped_spans
		FROM org_usage `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if err := rows.Scan(&u.OrgID, &u.Day, &u.Samples, &u.LogBytes, &u.Spans, &u.DroppedSamples, &u.DroppedLogBytes, &u.DroppedSpans); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountHosts returns how many hosts an org has registered.
func (s *Store) CountHosts(ctx context.Context, orgID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE org_id = ?`, orgID).Scan(&n)
	return n, err
}

// HostExists reports whether an org already has a host with machineID.
func (s *Store) HostExists(ctx context.Context, orgID int64, machineID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE org_id = ? AND machine_id = ?`, orgID, machineID).Scan(&n)
	return n > 0, err
}
