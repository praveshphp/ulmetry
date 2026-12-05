package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Dashboard is a saved custom dashboard. Spec is its JSON layout.
type Dashboard struct {
	ID        int64
	OrgID     int64
	Name      string
	Spec      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ListDashboards returns an org's dashboards (without specs), by name.
func (s *Store) ListDashboards(ctx context.Context, orgID int64) ([]Dashboard, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, updated_at FROM dashboards WHERE org_id = ? ORDER BY name COLLATE NOCASE LIMIT 500`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Dashboard
	for rows.Next() {
		d := Dashboard{OrgID: orgID}
		var c, u int64
		if err := rows.Scan(&d.ID, &d.Name, &c, &u); err != nil {
			return nil, err
		}
		d.CreatedAt, d.UpdatedAt = time.UnixMilli(c), time.UnixMilli(u)
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDashboard returns one of an org's dashboards (ErrNotFound otherwise).
func (s *Store) GetDashboard(ctx context.Context, orgID, id int64) (Dashboard, error) {
	d := Dashboard{ID: id, OrgID: orgID}
	var c, u int64
	err := s.db.QueryRowContext(ctx, `SELECT name, spec, created_at, updated_at FROM dashboards WHERE id = ? AND org_id = ?`, id, orgID).
		Scan(&d.Name, &d.Spec, &c, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	d.CreatedAt, d.UpdatedAt = time.UnixMilli(c), time.UnixMilli(u)
	return d, err
}

// CreateDashboard saves a new dashboard and returns its ID.
func (s *Store) CreateDashboard(ctx context.Context, orgID int64, name, spec string) (int64, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `INSERT INTO dashboards (org_id, name, spec, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, orgID, name, spec, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateDashboard replaces a dashboard's name and spec.
func (s *Store) UpdateDashboard(ctx context.Context, orgID, id int64, name, spec string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE dashboards SET name = ?, spec = ?, updated_at = ? WHERE id = ? AND org_id = ?`,
		name, spec, time.Now().UnixMilli(), id, orgID)
	return affectedOne(res, err)
}

// DeleteDashboard removes a dashboard.
func (s *Store) DeleteDashboard(ctx context.Context, orgID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM dashboards WHERE id = ? AND org_id = ?`, id, orgID)
	return affectedOne(res, err)
}

// CountDashboards returns how many dashboards an org has.
func (s *Store) CountDashboards(ctx context.Context, orgID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dashboards WHERE org_id = ?`, orgID).Scan(&n)
	return n, err
}
