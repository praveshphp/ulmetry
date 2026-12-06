package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// License is a self-hosted licence (kept on app.aivapour.com).
type License struct {
	ID                 int64     `json:"id"`
	OrgID              int64     `json:"org_id"` // 0 = issued by hand without an organisation
	Customer           string    `json:"customer"`
	Email              string    `json:"email"`
	Kind               string    `json:"kind"`       // free, monthly, yearly, manual (see internal/license)
	Hosts              int       `json:"hosts"`      // hosts one server may monitor
	FreeHosts          int       `json:"free_hosts"` // of which free
	ExpiresAt          time.Time `json:"expires_at"`
	Status             string    `json:"status"` // LicenseActive, LicenseCanceled, LicenseRevoked
	StripeSubscription string    `json:"-"`
	Note               string    `json:"note"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"` // also the key's "issued at"

	// Read only, filled by ListLicenses.
	Installs int       `json:"installs"`  // servers that checked in with it in the last 7 days
	LastSeen time.Time `json:"last_seen"` // last check-in with it
}

// Licence statuses.
const (
	LicenseActive   = "active"
	LicenseCanceled = "canceled" // paid subscription ended; valid until it expires
	LicenseRevoked  = "revoked"  // withdrawn by the super-admin; check-ins say so at once
)

const licenseCols = `id, org_id, customer, email, kind, hosts, free_hosts, expires_at, status, stripe_subscription, note, created_at, updated_at`

func scanLicense(row interface{ Scan(...any) error }, l *License) error {
	var exp, created, updated int64
	if err := row.Scan(&l.ID, &l.OrgID, &l.Customer, &l.Email, &l.Kind, &l.Hosts, &l.FreeHosts, &exp, &l.Status,
		&l.StripeSubscription, &l.Note, &created, &updated); err != nil {
		return err
	}
	l.ExpiresAt, l.CreatedAt, l.UpdatedAt = time.Unix(exp, 0), time.Unix(created, 0), time.Unix(updated, 0)
	return nil
}

// CreateLicense stores a new licence and returns it with its ID.
func (s *Store) CreateLicense(ctx context.Context, l License) (License, error) {
	now := time.Now()
	if l.Status == "" {
		l.Status = LicenseActive
	}
	l.Customer, l.Email = strings.TrimSpace(l.Customer), strings.TrimSpace(l.Email)
	res, err := s.db.ExecContext(ctx, `INSERT INTO licenses (org_id, customer, email, kind, hosts, free_hosts, expires_at, status, stripe_subscription, note, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.OrgID, l.Customer, l.Email, l.Kind, l.Hosts, l.FreeHosts, l.ExpiresAt.Unix(), l.Status, l.StripeSubscription, l.Note, now.Unix(), now.Unix())
	if err != nil {
		return l, err
	}
	l.ID, err = res.LastInsertId()
	l.CreatedAt, l.UpdatedAt = time.Unix(now.Unix(), 0), time.Unix(now.Unix(), 0)
	return l, err
}

// GetLicense returns one licence, or ErrNotFound.
func (s *Store) GetLicense(ctx context.Context, id int64) (License, error) {
	var l License
	err := scanLicense(s.db.QueryRowContext(ctx, `SELECT `+licenseCols+` FROM licenses WHERE id = ?`, id), &l)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// OrgLicense returns the organisation's own licence (free or paid; not
// keys issued by hand), or ErrNotFound. An org has at most one.
func (s *Store) OrgLicense(ctx context.Context, orgID int64) (License, error) {
	var l License
	err := scanLicense(s.db.QueryRowContext(ctx, `SELECT `+licenseCols+` FROM licenses
		WHERE org_id = ? AND kind != 'manual' ORDER BY id DESC LIMIT 1`, orgID), &l)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// LicenseBySubscription finds the licence paid by a Stripe subscription.
func (s *Store) LicenseBySubscription(ctx context.Context, sub string) (License, error) {
	var l License
	if sub == "" {
		return l, ErrNotFound
	}
	err := scanLicense(s.db.QueryRowContext(ctx, `SELECT `+licenseCols+` FROM licenses WHERE stripe_subscription = ?`, sub), &l)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// UpdateLicense saves every editable field and moves updated_at (the key's
// issue time) forward, so the next key made from the row differs.
func (s *Store) UpdateLicense(ctx context.Context, l License) (License, error) {
	now := time.Now().Unix()
	if now <= l.UpdatedAt.Unix() { // two changes in one second still give a new key
		now = l.UpdatedAt.Unix() + 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE licenses SET customer = ?, email = ?, kind = ?, hosts = ?, free_hosts = ?, expires_at = ?,
		status = ?, stripe_subscription = ?, note = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(l.Customer), strings.TrimSpace(l.Email), l.Kind, l.Hosts, l.FreeHosts, l.ExpiresAt.Unix(),
		l.Status, l.StripeSubscription, l.Note, now, l.ID)
	if err != nil {
		return l, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return l, ErrNotFound
	}
	l.UpdatedAt = time.Unix(now, 0)
	return l, nil
}

// ListLicenses returns licences (all, or one org's when orgID > 0), newest
// first, with how many servers used each in the last 7 days.
func (s *Store) ListLicenses(ctx context.Context, orgID int64) ([]License, error) {
	q := `SELECT ` + prefixCols("l.", licenseCols) + `,
		(SELECT COUNT(*) FROM license_installs i WHERE i.license_id = l.id AND i.last_seen >= ?),
		(SELECT COALESCE(MAX(i.last_seen), 0) FROM license_installs i WHERE i.license_id = l.id)
		FROM licenses l`
	args := []any{time.Now().Add(-7 * 24 * time.Hour).Unix()}
	if orgID > 0 {
		q += ` WHERE l.org_id = ?`
		args = append(args, orgID)
	}
	q += ` ORDER BY l.id DESC LIMIT 1000`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []License{}
	for rows.Next() {
		var l License
		var exp, created, updated, seen int64
		if err := rows.Scan(&l.ID, &l.OrgID, &l.Customer, &l.Email, &l.Kind, &l.Hosts, &l.FreeHosts, &exp, &l.Status,
			&l.StripeSubscription, &l.Note, &created, &updated, &l.Installs, &seen); err != nil {
			return nil, err
		}
		l.ExpiresAt, l.CreatedAt, l.UpdatedAt, l.LastSeen = time.Unix(exp, 0), time.Unix(created, 0), time.Unix(updated, 0), timeOrZero(seen)
		out = append(out, l)
	}
	return out, rows.Err()
}

// prefixCols turns "a, b" into "l.a, l.b".
func prefixCols(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = p + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

// Install is a self-hosted server seen by the check-in.
type Install struct {
	InstallID string    `json:"install_id"`
	LicenseID int64     `json:"license_id"`
	Version   string    `json:"version"`
	OS        string    `json:"os"`
	Hosts     int       `json:"hosts"`
	Orgs      int       `json:"orgs"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`

	Customer string `json:"customer"` // read only: the licence's customer
}

// RecordInstall saves a check-in (first_seen is kept from the first one).
func (s *Store) RecordInstall(ctx context.Context, in Install) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO license_installs (install_id, license_id, version, os, hosts, orgs, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (install_id) DO UPDATE SET license_id = excluded.license_id, version = excluded.version, os = excluded.os,
			hosts = excluded.hosts, orgs = excluded.orgs, last_seen = excluded.last_seen`,
		in.InstallID, in.LicenseID, in.Version, in.OS, in.Hosts, in.Orgs, in.LastSeen.Unix(), in.LastSeen.Unix())
	return err
}

// ListInstalls returns the self-hosted servers, most recently seen first.
func (s *Store) ListInstalls(ctx context.Context) ([]Install, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.install_id, i.license_id, i.version, i.os, i.hosts, i.orgs, i.first_seen, i.last_seen,
		COALESCE(l.customer, '') FROM license_installs i LEFT JOIN licenses l ON l.id = i.license_id
		ORDER BY i.last_seen DESC LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Install{}
	for rows.Next() {
		var in Install
		var first, last int64
		if err := rows.Scan(&in.InstallID, &in.LicenseID, &in.Version, &in.OS, &in.Hosts, &in.Orgs, &first, &last, &in.Customer); err != nil {
			return nil, err
		}
		in.FirstSeen, in.LastSeen = time.Unix(first, 0), time.Unix(last, 0)
		out = append(out, in)
	}
	return out, rows.Err()
}

// CountAllHosts counts the hosts of every org (a self-hosted licence
// covers the whole server).
func (s *Store) CountAllHosts(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts`).Scan(&n)
	return n, err
}

// NthHostID returns the ID of the n-th oldest host on the server (n ≥ 1),
// and false when there are fewer than n hosts. Hosts with IDs up to it are
// the ones a licence for n hosts accepts.
func (s *Store) NthHostID(ctx context.Context, n int) (int64, bool, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM hosts ORDER BY id LIMIT 1 OFFSET ?`, n-1).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}
