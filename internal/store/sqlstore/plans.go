package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Plan is a set of limits (0 = unlimited) and, since milestone 8, prices.
// The super-admin edits plans in the dashboard. Prices are in the smallest
// currency unit (cents) per month; usage above the included amounts is
// billed through Stripe.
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

	Currency             string `json:"currency"`                // ISO code, lower case ("usd")
	PriceMonthly         int64  `json:"price_monthly"`           // flat fee per month
	PricePerHost         int64  `json:"price_per_host"`          // per host per month, above IncludedHosts
	IncludedHosts        int    `json:"included_hosts"`          //
	PricePerLogGB        int64  `json:"price_per_log_gb"`        // per GB of logs per month, above IncludedLogGB
	IncludedLogGB        int    `json:"included_log_gb"`         //
	PricePerMillionSpans int64  `json:"price_per_million_spans"` // per million spans per month, above IncludedMillionSpans
	IncludedMillionSpans int    `json:"included_million_spans"`  //

	// Retention in days (0 = the server maximum, set by its -retention flags).
	// MetricDays caps raw data and rollups alike.
	MetricDays int `json:"metric_days"`
	LogDays    int `json:"log_days"`
	TraceDays  int `json:"trace_days"`
	// StripePrices records the Stripe prices made for this plan (JSON, see
	// internal/billing); not shown in the API.
	StripePrices string `json:"-"`

	Orgs int `json:"orgs"` // orgs using it (read only)
}

// Paid reports whether the plan costs anything (and so needs a
// subscription).
func (p Plan) Paid() bool {
	return p.PriceMonthly > 0 || p.PricePerHost > 0 || p.PricePerLogGB > 0 || p.PricePerMillionSpans > 0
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
	p.Currency = strings.ToLower(strings.TrimSpace(p.Currency))
	if p.Currency == "" {
		p.Currency = "usd"
	}
	if len(p.Currency) != 3 {
		return errors.New("currency must be a 3-letter code such as usd or eur")
	}
	if p.PriceMonthly < 0 || p.PricePerHost < 0 || p.PricePerLogGB < 0 || p.PricePerMillionSpans < 0 ||
		p.IncludedHosts < 0 || p.IncludedLogGB < 0 || p.IncludedMillionSpans < 0 {
		return errors.New("prices and included amounts can't be negative")
	}
	if p.MetricDays < 0 || p.LogDays < 0 || p.TraceDays < 0 || p.MetricDays > 3650 || p.LogDays > 3650 || p.TraceDays > 3650 {
		return errors.New("retention must be 0–3650 days (0 means the server maximum)")
	}
	if p.StripePrices == "" {
		p.StripePrices = "{}"
	}
	return nil
}

// planCols lists the plan columns in Plan's order, with the value a LEFT
// JOIN without a plan falls back to. One list keeps every statement in
// step as fields are added.
var planCols = []struct{ name, zero string }{
	{"id", "0"}, {"name", "''"}, {"max_hosts", "0"}, {"samples_per_sec", "0"}, {"log_bytes_per_day", "0"},
	{"spans_per_day", "0"}, {"max_checks", "0"}, {"min_check_seconds", "0"}, {"trial_days", "0"}, {"is_default", "0"},
	{"currency", "'usd'"}, {"price_monthly", "0"}, {"price_per_host", "0"}, {"included_hosts", "0"},
	{"price_per_log_gb", "0"}, {"included_log_gb", "0"}, {"price_per_million_spans", "0"},
	{"included_million_spans", "0"}, {"metric_days", "0"}, {"log_days", "0"}, {"trace_days", "0"},
	{"stripe_prices", "'{}'"},
}

// planSelect returns the columns as "p.x, p.y, …" (coalesce: with fallbacks).
func planSelect(coalesce bool) string {
	parts := make([]string, len(planCols))
	for i, c := range planCols {
		if coalesce {
			parts[i] = "COALESCE(p." + c.name + ", " + c.zero + ")"
		} else {
			parts[i] = "p." + c.name
		}
	}
	return strings.Join(parts, ", ")
}

// planDest returns pointers to p's fields in planCols order.
func planDest(p *Plan) []any {
	return []any{&p.ID, &p.Name, &p.MaxHosts, &p.SamplesPerSec, &p.LogBytesPerDay, &p.SpansPerDay, &p.MaxChecks,
		&p.MinCheckSeconds, &p.TrialDays, &p.Default, &p.Currency, &p.PriceMonthly, &p.PricePerHost, &p.IncludedHosts,
		&p.PricePerLogGB, &p.IncludedLogGB, &p.PricePerMillionSpans, &p.IncludedMillionSpans, &p.MetricDays, &p.LogDays, &p.TraceDays, &p.StripePrices}
}

func scanPlan(sc interface{ Scan(...any) error }, extra ...any) (Plan, error) {
	var p Plan
	return p, sc.Scan(append(planDest(&p), extra...)...)
}

// ListPlans returns every plan with how many orgs use it.
func (s *Store) ListPlans(ctx context.Context) ([]Plan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planSelect(false)+`,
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

// GetPlan returns one plan.
func (s *Store) GetPlan(ctx context.Context, id int64) (Plan, error) {
	p, err := scanPlan(s.db.QueryRowContext(ctx, `SELECT `+planSelect(false)+` FROM plans p WHERE p.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// SavePlan creates (ID 0) or updates a plan. Making it the default clears
// the flag on the others. StripePrices is never changed here.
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
		// Every column except id and stripe_prices (the first and last; Stripe
		// prices are only changed by SetPlanStripePrices), in planCols order.
		cols := planCols[1 : len(planCols)-1]
		names := make([]string, 0, len(cols))
		for _, c := range cols {
			names = append(names, c.name)
		}
		dest := planDest(&p)
		args := dest[1 : len(dest)-1]
		vals := make([]any, len(args))
		for i, a := range args {
			vals[i] = derefAny(a)
		}
		if p.ID == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO plans (`+strings.Join(names, ", ")+`, created_at)
				VALUES (`+strings.Repeat("?, ", len(names))+`?)`, append(vals, time.Now().Unix())...)
			if err != nil {
				return err
			}
			p.ID, err = res.LastInsertId()
			return err
		}
		return affectedOne(tx.ExecContext(ctx, `UPDATE plans SET `+strings.Join(names, " = ?, ")+` = ? WHERE id = ?`, append(vals, p.ID)...))
	})
	if isUnique(err) {
		return p, fmt.Errorf("plan %q: %w", p.Name, ErrExists)
	}
	return p, err
}

// SetPlanStripePrices records the Stripe prices made for a plan.
func (s *Store) SetPlanStripePrices(ctx context.Context, id int64, prices string) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE plans SET stripe_prices = ? WHERE id = ?`, prices, id))
}

// derefAny turns a pointer from planDest into its value for an INSERT.
func derefAny(p any) any {
	switch v := p.(type) {
	case *int64:
		return *v
	case *int:
		return *v
	case *string:
		return *v
	case *bool:
		return *v
	}
	panic(fmt.Sprintf("plan field of type %T", p))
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
	Scrub       int // what to scrub from logs and spans at ingest (internal/scrub flags)
}

// OrgLimits returns every org's effective plan (its own, else the default).
func (s *Store) OrgLimits(ctx context.Context) ([]OrgLimit, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.trial_ends_at, o.suspended_at > 0, o.scrub, `+planSelect(true)+`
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
		if err := rows.Scan(append([]any{&l.OrgID, &trial, &l.Suspended, &l.Scrub}, planDest(&l.Plan)...)...); err != nil {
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
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := affectedOne(tx.ExecContext(ctx, `DELETE FROM orgs WHERE id = ?`, orgID)); err != nil {
			return err
		}
		// Members stay signed in, on another of their orgs (or none).
		return moveSessions(ctx, tx, orgID, 0)
	})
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
