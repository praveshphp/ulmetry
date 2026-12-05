package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Plan is a set of limits an org runs under. 0 means unlimited. The super-
// admin edits plans in the dashboard; prices arrive with billing (M8).
type Plan struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	MaxHosts        int    `json:"max_hosts"`
	SamplesPerSec   int    `json:"samples_per_sec"`   // metric samples per second (averaged over a minute)
	LogBytesPerDay  int64  `json:"log_bytes_per_day"` // log message bytes per UTC day
	SpansPerDay     int64  `json:"spans_per_day"`     // trace spans received per UTC day
	MaxChecks       int    `json:"max_checks"`        // uptime checks
	MinCheckSeconds int    `json:"min_check_seconds"` // shortest uptime check interval
	TrialDays       int    `json:"trial_days"`        // new orgs on this plan get a trial this long
	Default         bool   `json:"default"`           // plan of orgs with no plan set
	Orgs            int    `json:"orgs"`              // orgs using it (read only)
}

// Validate checks a plan's fields.
func (p *Plan) Validate() error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || len(p.Name) > 60 {
		return errors.New("plan name must be 1–60 characters")
	}
	if p.MaxHosts < 0 || p.SamplesPerSec < 0 || p.LogBytesPerDay < 0 || p.SpansPerDay < 0 ||
		p.MaxChecks < 0 || p.MinCheckSeconds < 0 || p.TrialDays < 0 {
		return errors.New("limits can't be negative (0 means unlimited)")
	}
	if p.TrialDays > 365 {
		return errors.New("trial can be at most 365 days")
	}
	return nil
}

const planColumns = `p.id, p.name, p.max_hosts, p.samples_per_sec, p.log_bytes_per_day, p.spans_per_day,
	p.max_checks, p.min_check_seconds, p.trial_days, p.is_default`

func scanPlan(sc interface{ Scan(...any) error }, extra ...any) (Plan, error) {
	var p Plan
	dest := append([]any{&p.ID, &p.Name, &p.MaxHosts, &p.SamplesPerSec, &p.LogBytesPerDay, &p.SpansPerDay,
		&p.MaxChecks, &p.MinCheckSeconds, &p.TrialDays, &p.Default}, extra...)
	return p, sc.Scan(dest...)
}

// ListPlans returns every plan with how many orgs use it.
func (s *Store) ListPlans(ctx context.Context) ([]Plan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planColumns+`,
		(SELECT COUNT(*) FROM orgs o WHERE o.plan_id = p.id OR (o.plan_id = 0 AND p.is_default = 1))
		FROM plans p ORDER BY p.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Plan
	for rows.Next() {
		var n int
		p, err := scanPlan(rows, &n)
		if err != nil {
			return nil, err
		}
		p.Orgs = n
		out = append(out, p)
	}
	return out, rows.Err()
}

// SavePlan creates (ID 0) or updates a plan. Making it the default clears
// the flag on the others.
func (s *Store) SavePlan(ctx context.Context, p Plan) (Plan, error) {
	if err := p.Validate(); err != nil {
		return p, err
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if p.Default {
			if _, err := tx.ExecContext(ctx, `UPDATE plans SET is_default = 0`); err != nil {
				return err
			}
		}
		args := []any{p.Name, p.MaxHosts, p.SamplesPerSec, p.LogBytesPerDay, p.SpansPerDay, p.MaxChecks, p.MinCheckSeconds, p.TrialDays, p.Default}
		if p.ID == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO plans (name, max_hosts, samples_per_sec, log_bytes_per_day, spans_per_day,
				max_checks, min_check_seconds, trial_days, is_default, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				append(args, time.Now().Unix())...)
			if err != nil {
				return err
			}
			p.ID, err = res.LastInsertId()
			return err
		}
		return affectedOne(tx.ExecContext(ctx, `UPDATE plans SET name = ?, max_hosts = ?, samples_per_sec = ?, log_bytes_per_day = ?,
			spans_per_day = ?, max_checks = ?, min_check_seconds = ?, trial_days = ?, is_default = ? WHERE id = ?`, append(args, p.ID)...))
	})
	if isUnique(err) {
		return p, fmt.Errorf("plan %q: %w", p.Name, ErrExists)
	}
	return p, err
}

// ErrPlanInUse: a plan can't be deleted while orgs use it.
var ErrPlanInUse = errors.New("plan is in use: move its organisations to another plan first")

// DeletePlan removes a plan nobody uses.
func (s *Store) DeletePlan(ctx context.Context, id int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orgs WHERE plan_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrPlanInUse
		}
		return affectedOne(tx.ExecContext(ctx, `DELETE FROM plans WHERE id = ?`, id))
	})
}

// OrgLimit is an org's effective plan and status, for the quota checks.
type OrgLimit struct {
	OrgID       int64
	Plan        Plan // zero Plan (no limits) when the org has none and there is no default
	TrialEndsAt time.Time
	Suspended   bool
}

// OrgLimits returns every org's effective plan (its own, else the default).
func (s *Store) OrgLimits(ctx context.Context) ([]OrgLimit, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.trial_ends_at, o.suspended_at > 0,
		       COALESCE(p.id, 0), COALESCE(p.name, ''), COALESCE(p.max_hosts, 0), COALESCE(p.samples_per_sec, 0),
		       COALESCE(p.log_bytes_per_day, 0), COALESCE(p.spans_per_day, 0), COALESCE(p.max_checks, 0),
		       COALESCE(p.min_check_seconds, 0), COALESCE(p.trial_days, 0), COALESCE(p.is_default, 0)
		FROM orgs o
		LEFT JOIN plans p ON p.id = CASE WHEN o.plan_id != 0 THEN o.plan_id ELSE (SELECT id FROM plans WHERE is_default = 1) END`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrgLimit
	for rows.Next() {
		var l OrgLimit
		var trial int64
		p := &l.Plan
		if err := rows.Scan(&l.OrgID, &trial, &l.Suspended, &p.ID, &p.Name, &p.MaxHosts, &p.SamplesPerSec,
			&p.LogBytesPerDay, &p.SpansPerDay, &p.MaxChecks, &p.MinCheckSeconds, &p.TrialDays, &p.Default); err != nil {
			return nil, err
		}
		l.TrialEndsAt = timeOrZero(trial)
		out = append(out, l)
	}
	return out, rows.Err()
}

// OrgLimitFor returns one org's effective plan and status.
func (s *Store) OrgLimitFor(ctx context.Context, orgID int64) (OrgLimit, error) {
	all, err := s.OrgLimits(ctx) // few orgs per server; simple beats clever here
	if err != nil {
		return OrgLimit{}, err
	}
	for _, l := range all {
		if l.OrgID == orgID {
			return l, nil
		}
	}
	return OrgLimit{}, ErrNotFound
}

// ---- Super-admin: orgs and users ----

// OrgSummary is one row of the super-admin org list.
type OrgSummary struct {
	Org
	PlanName string
	Members  int
	Hosts    int
	Owner    string // an owner's email
}

// ListOrgsAdmin lists every org (newest first), optionally filtered by a
// name/slug/email search, up to limit.
func (s *Store) ListOrgsAdmin(ctx context.Context, search string, limit int) ([]OrgSummary, error) {
	like := "%" + strings.TrimSpace(search) + "%"
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.name, o.slug, o.created_at, o.plan_id, o.trial_ends_at, o.suspended_at, o.suspended_reason, o.require_2fa,
		       COALESCE((SELECT name FROM plans WHERE id = CASE WHEN o.plan_id != 0 THEN o.plan_id ELSE (SELECT id FROM plans WHERE is_default = 1) END), ''),
		       (SELECT COUNT(*) FROM memberships WHERE org_id = o.id),
		       (SELECT COUNT(*) FROM hosts WHERE org_id = o.id),
		       COALESCE((SELECT u.email FROM memberships m JOIN users u ON u.id = m.user_id
		                 WHERE m.org_id = o.id AND m.role = 'owner' ORDER BY m.created_at LIMIT 1), '')
		FROM orgs o
		WHERE ? = '%%' OR o.name LIKE ? OR o.slug LIKE ? OR EXISTS (
			SELECT 1 FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.org_id = o.id AND u.email LIKE ?)
		ORDER BY o.id DESC LIMIT ?`, like, like, like, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrgSummary
	for rows.Next() {
		var os OrgSummary
		var created, trial, susp int64
		o := &os.Org
		if err := rows.Scan(&o.ID, &o.Name, &o.Slug, &created, &o.PlanID, &trial, &susp, &o.Suspended, &o.Require2FA,
			&os.PlanName, &os.Members, &os.Hosts, &os.Owner); err != nil {
			return nil, err
		}
		o.CreatedAt, o.TrialEndsAt, o.SuspendedAt = time.Unix(created, 0), timeOrZero(trial), timeOrZero(susp)
		out = append(out, os)
	}
	return out, rows.Err()
}

// SetOrgPlan moves an org to a plan (0 = the default plan).
func (s *Store) SetOrgPlan(ctx context.Context, orgID, planID int64) error {
	if planID != 0 {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plans WHERE id = ?`, planID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("plan %d: %w", planID, ErrNotFound)
		}
	}
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET plan_id = ? WHERE id = ?`, planID, orgID))
}

// SetOrgTrial sets when an org's trial ends (zero = no trial).
func (s *Store) SetOrgTrial(ctx context.Context, orgID int64, ends time.Time) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET trial_ends_at = ? WHERE id = ?`, unixOrZero(ends), orgID))
}

// SuspendOrg blocks an org's ingest and settings changes (reason is shown
// to its users); an empty reason with on=false resumes it.
func (s *Store) SuspendOrg(ctx context.Context, orgID int64, on bool, reason string) error {
	at := int64(0)
	if on {
		at = time.Now().Unix()
		if strings.TrimSpace(reason) == "" {
			reason = "suspended by the administrator"
		}
	} else {
		reason = ""
	}
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET suspended_at = ?, suspended_reason = ? WHERE id = ?`, at, reason, orgID))
}

// DeleteOrg deletes an org's config rows (hosts, checks, keys, members…
// through ON DELETE CASCADE). Its data folder is removed by the caller.
func (s *Store) DeleteOrg(ctx context.Context, orgID int64) error {
	return affectedOne(s.db.ExecContext(ctx, `DELETE FROM orgs WHERE id = ?`, orgID))
}

// UserSummary is one row of the super-admin user list.
type UserSummary struct {
	User
	Orgs int
}

// ListUsersAdmin lists users (newest first), optionally filtered by email.
func (s *Store) ListUsersAdmin(ctx context.Context, search string, limit int) ([]UserSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+`, (SELECT COUNT(*) FROM memberships WHERE user_id = users.id)
		FROM users WHERE email LIKE ? ORDER BY id DESC LIMIT ?`, "%"+strings.TrimSpace(search)+"%", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserSummary
	for rows.Next() {
		var us UserSummary
		u, err := scanUser(rows, &us.Orgs)
		if err != nil {
			return nil, err
		}
		us.User = u
		out = append(out, us)
	}
	return out, rows.Err()
}

// DeleteUser removes a login (and its memberships and sessions). It
// refuses when the user is the last owner of an org that has other members.
func (s *Store) DeleteUser(ctx context.Context, userID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT org_id FROM memberships WHERE user_id = ? AND role = 'owner'`, userID)
		if err != nil {
			return err
		}
		var orgs []int64
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			orgs = append(orgs, id)
		}
		rows.Close()
		for _, org := range orgs {
			if err := keepAnOwner(ctx, tx, org, userID); err != nil {
				var members int
				tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships WHERE org_id = ?`, org).Scan(&members)
				if members > 1 {
					return err
				}
			}
		}
		return affectedOne(tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID))
	})
}
