package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Check is an uptime check run by the server.
type Check struct {
	ID              int64
	OrgID           int64
	Name            string
	Kind            string // http, tcp, ping
	Target          string // URL, host:port, or host
	IntervalSeconds int
	TimeoutSeconds  int
	HTTPMethod      string
	ExpectedStatus  string // e.g. "200-399" or "200,301"
	Keyword         string // HTTP: body must contain this (empty = no check)
	FollowRedirects bool
	FailuresToAlert int // consecutive failures before it counts as down
	Public          bool
	Enabled         bool
	CreatedAt       time.Time
}

// Incident is one stretch of downtime. EndedAt is zero while it is open.
type Incident struct {
	ID        int64
	OrgID     int64
	CheckID   int64
	StartedAt time.Time
	EndedAt   time.Time
	Error     string
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

const checkColumns = `id, org_id, name, kind, target, interval_seconds, timeout_seconds, http_method,
	expected_status, keyword, follow_redirects, failures_to_alert, public, enabled, created_at`

func scanCheck(r scanner) (Check, error) {
	var c Check
	var follow, public, enabled int
	var created int64
	err := r.Scan(&c.ID, &c.OrgID, &c.Name, &c.Kind, &c.Target, &c.IntervalSeconds, &c.TimeoutSeconds,
		&c.HTTPMethod, &c.ExpectedStatus, &c.Keyword, &follow, &c.FailuresToAlert, &public, &enabled, &created)
	c.FollowRedirects, c.Public, c.Enabled = follow == 1, public == 1, enabled == 1
	c.CreatedAt = time.Unix(created, 0)
	return c, err
}

// CreateCheck inserts c (its OrgID must be set) and returns it with its ID.
func (s *Store) CreateCheck(ctx context.Context, c Check) (Check, error) {
	c.CreatedAt = time.Now().Truncate(time.Second)
	res, err := s.db.ExecContext(ctx, `INSERT INTO checks (org_id, name, kind, target, interval_seconds,
		timeout_seconds, http_method, expected_status, keyword, follow_redirects, failures_to_alert, public, enabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.OrgID, c.Name, c.Kind, c.Target, c.IntervalSeconds, c.TimeoutSeconds, c.HTTPMethod, c.ExpectedStatus,
		c.Keyword, b2i(c.FollowRedirects), c.FailuresToAlert, b2i(c.Public), b2i(c.Enabled), c.CreatedAt.Unix())
	if err != nil {
		return c, err
	}
	c.ID, err = res.LastInsertId()
	return c, err
}

// UpdateCheck saves c. Only a check of c.OrgID can be changed.
func (s *Store) UpdateCheck(ctx context.Context, c Check) error {
	res, err := s.db.ExecContext(ctx, `UPDATE checks SET name = ?, kind = ?, target = ?, interval_seconds = ?,
		timeout_seconds = ?, http_method = ?, expected_status = ?, keyword = ?, follow_redirects = ?,
		failures_to_alert = ?, public = ?, enabled = ? WHERE id = ? AND org_id = ?`,
		c.Name, c.Kind, c.Target, c.IntervalSeconds, c.TimeoutSeconds, c.HTTPMethod, c.ExpectedStatus, c.Keyword,
		b2i(c.FollowRedirects), c.FailuresToAlert, b2i(c.Public), b2i(c.Enabled), c.ID, c.OrgID)
	return affectedOne(res, err)
}

// DeleteCheck removes a check (and its incidents) of org.
func (s *Store) DeleteCheck(ctx context.Context, orgID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM checks WHERE id = ? AND org_id = ?`, id, orgID)
	return affectedOne(res, err)
}

// GetCheck returns one check of org.
func (s *Store) GetCheck(ctx context.Context, orgID, id int64) (Check, error) {
	c, err := scanCheck(s.db.QueryRowContext(ctx, `SELECT `+checkColumns+` FROM checks WHERE id = ? AND org_id = ?`, id, orgID))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ListChecks returns org's checks by name.
func (s *Store) ListChecks(ctx context.Context, orgID int64) ([]Check, error) {
	return s.queryChecks(ctx, `SELECT `+checkColumns+` FROM checks WHERE org_id = ? ORDER BY name COLLATE NOCASE, id LIMIT 5000`, orgID)
}

// EnabledChecks returns every enabled check of every org (for the scheduler).
func (s *Store) EnabledChecks(ctx context.Context) ([]Check, error) {
	// Suspended orgs are skipped: their checks stop running.
	return s.queryChecks(ctx, `SELECT `+checkColumns+` FROM checks WHERE enabled = 1 AND org_id IN (SELECT id FROM orgs WHERE suspended_at = 0)`)
}

func (s *Store) queryChecks(ctx context.Context, q string, args ...any) ([]Check, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Check
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// OpenIncident records the start of a check's downtime.
func (s *Store) OpenIncident(ctx context.Context, orgID, checkID int64, start time.Time, msg string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO incidents (org_id, check_id, started_at, error) VALUES (?, ?, ?, ?)`,
		orgID, checkID, start.Unix(), msg)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// CloseIncident records the end of a downtime.
func (s *Store) CloseIncident(ctx context.Context, id int64, end time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE incidents SET ended_at = ? WHERE id = ? AND ended_at IS NULL`, end.Unix(), id)
	return err
}

// OpenIncidents returns every incident that has not ended (all orgs).
func (s *Store) OpenIncidents(ctx context.Context) ([]Incident, error) {
	return s.queryIncidents(ctx, `SELECT id, org_id, check_id, started_at, ended_at, error FROM incidents WHERE ended_at IS NULL`)
}

// ListIncidents returns org's incidents, newest first (checkID 0 = all checks).
func (s *Store) ListIncidents(ctx context.Context, orgID, checkID int64, limit int) ([]Incident, error) {
	if checkID > 0 {
		return s.queryIncidents(ctx, `SELECT id, org_id, check_id, started_at, ended_at, error FROM incidents
			WHERE org_id = ? AND check_id = ? ORDER BY started_at DESC LIMIT ?`, orgID, checkID, limit)
	}
	return s.queryIncidents(ctx, `SELECT id, org_id, check_id, started_at, ended_at, error FROM incidents
		WHERE org_id = ? ORDER BY started_at DESC LIMIT ?`, orgID, limit)
}

// IncidentsSince returns org's incidents overlapping [since, now] for one
// check, used for uptime percentages.
func (s *Store) IncidentsSince(ctx context.Context, orgID, checkID int64, since time.Time) ([]Incident, error) {
	return s.queryIncidents(ctx, `SELECT id, org_id, check_id, started_at, ended_at, error FROM incidents
		WHERE org_id = ? AND check_id = ? AND (ended_at IS NULL OR ended_at >= ?) ORDER BY started_at LIMIT 10000`,
		orgID, checkID, since.Unix())
}

func (s *Store) queryIncidents(ctx context.Context, q string, args ...any) ([]Incident, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		var in Incident
		var start int64
		var end sql.NullInt64
		if err := rows.Scan(&in.ID, &in.OrgID, &in.CheckID, &start, &end, &in.Error); err != nil {
			return nil, err
		}
		in.StartedAt, in.EndedAt = time.Unix(start, 0), nullTime(end)
		out = append(out, in)
	}
	return out, rows.Err()
}

// affectedOne turns "no row changed" into ErrNotFound (e.g. another org's id).
func affectedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
