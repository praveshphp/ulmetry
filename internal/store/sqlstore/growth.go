package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SourceDirect is the signup source of someone who came without a ref or
// utm_source link.
const SourceDirect = "direct"

// SetSignupSource records where an org's sign-up came from.
func (s *Store) SetSignupSource(ctx context.Context, orgID int64, source string) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET signup_source = ? WHERE id = ?`, source, orgID))
}

// GrowthRow is the sign-up funnel for one source.
type GrowthRow struct {
	Source     string `json:"source"`
	Signups    int    `json:"signups"`
	WithServer int    `json:"with_server"` // connected at least one host
	WithCheck  int    `json:"with_check"`  // added at least one uptime check
	// Active14 counts orgs whose hosts still sent data 14 days or more
	// after sign-up, out of Eligible14 (orgs at least 14 days old).
	Active14   int `json:"active_14d"`
	Eligible14 int `json:"eligible_14d"`
	Paying     int `json:"paying"` // a hosted subscription or a paid self-hosted licence
}

// GrowthSignup is one recent sign-up, for following up by hand.
type GrowthSignup struct {
	OrgID      int64     `json:"org_id"`
	Name       string    `json:"name"`
	Owner      string    `json:"owner"` // first owner's email
	Source     string    `json:"source"`
	CreatedAt  time.Time `json:"created_at"`
	Hosts      int       `json:"hosts"`
	Checks     int       `json:"checks"`
	LastData   time.Time `json:"last_data"` // newest host data (zero = never)
	Paying     bool      `json:"paying"`
	Onboarding int       `json:"onboarding_emails"` // "connect a server" emails sent
}

// Growth is Admin → Growth: the funnel per source for orgs that signed up
// since `since`, the latest sign-ups, and how many orgs were created
// another way (in the dashboard by existing users, or before tracking).
type Growth struct {
	Sources []GrowthRow    `json:"sources"`
	Total   GrowthRow      `json:"total"`
	Recent  []GrowthSignup `json:"recent"`
	Other   int            `json:"other_orgs"`
}

// paidSQL is true for an org that pays (o is the orgs alias).
const paidSQL = `(o.stripe_subscription != '' OR EXISTS (SELECT 1 FROM licenses l
	WHERE l.org_id = o.id AND l.kind IN ('monthly', 'yearly') AND l.status = 'active'))`

// GrowthReport builds Admin → Growth. Every query is bounded by the
// orgs_created index and the time window.
func (s *Store) GrowthReport(ctx context.Context, since, now time.Time, recent int) (Growth, error) {
	var g Growth
	day14 := int64(14 * 24 * 3600)
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.signup_source, COUNT(*),
		  SUM(EXISTS (SELECT 1 FROM hosts h WHERE h.org_id = o.id)),
		  SUM(EXISTS (SELECT 1 FROM checks c WHERE c.org_id = o.id)),
		  SUM(o.created_at <= ? AND EXISTS (SELECT 1 FROM hosts h WHERE h.org_id = o.id AND h.last_seen_at >= o.created_at + ?)),
		  SUM(o.created_at <= ?),
		  SUM(`+paidSQL+`)
		FROM orgs o
		WHERE o.created_at >= ? AND o.signup_source != ''
		GROUP BY o.signup_source
		ORDER BY COUNT(*) DESC, o.signup_source`,
		now.Unix()-day14, day14, now.Unix()-day14, since.Unix())
	if err != nil {
		return g, err
	}
	defer rows.Close()
	g.Sources = []GrowthRow{}
	for rows.Next() {
		var r GrowthRow
		if err := rows.Scan(&r.Source, &r.Signups, &r.WithServer, &r.WithCheck, &r.Active14, &r.Eligible14, &r.Paying); err != nil {
			return g, err
		}
		g.Sources = append(g.Sources, r)
		g.Total.Signups += r.Signups
		g.Total.WithServer += r.WithServer
		g.Total.WithCheck += r.WithCheck
		g.Total.Active14 += r.Active14
		g.Total.Eligible14 += r.Eligible14
		g.Total.Paying += r.Paying
	}
	if err := rows.Err(); err != nil {
		return g, err
	}
	g.Total.Source = "all"
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orgs WHERE created_at >= ? AND signup_source = ''`,
		since.Unix()).Scan(&g.Other); err != nil {
		return g, err
	}
	g.Recent, err = s.recentSignups(ctx, since, recent)
	return g, err
}

func (s *Store) recentSignups(ctx context.Context, since time.Time, limit int) ([]GrowthSignup, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.name, o.signup_source, o.created_at, o.onboard_mailed,
		  COALESCE((SELECT u.email FROM memberships m JOIN users u ON u.id = m.user_id
		            WHERE m.org_id = o.id AND m.role = 'owner' ORDER BY m.created_at LIMIT 1), ''),
		  (SELECT COUNT(*) FROM hosts h WHERE h.org_id = o.id),
		  (SELECT COUNT(*) FROM checks c WHERE c.org_id = o.id),
		  COALESCE((SELECT MAX(h.last_seen_at) FROM hosts h WHERE h.org_id = o.id), 0),
		  `+paidSQL+`
		FROM orgs o
		WHERE o.created_at >= ? AND o.signup_source != ''
		ORDER BY o.created_at DESC, o.id DESC LIMIT ?`, since.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GrowthSignup{}
	for rows.Next() {
		var g GrowthSignup
		var created, last int64
		if err := rows.Scan(&g.OrgID, &g.Name, &g.Source, &created, &g.Onboarding, &g.Owner, &g.Hosts, &g.Checks, &last, &g.Paying); err != nil {
			return nil, err
		}
		g.CreatedAt, g.LastData = time.Unix(created, 0), timeOrZero(last)
		out = append(out, g)
	}
	return out, rows.Err()
}

// OnboardingOrg is a sign-up that hasn't connected anything yet.
type OnboardingOrg struct {
	OrgID     int64
	Name      string
	CreatedAt time.Time
	Mailed    int // "connect a server" emails already sent
}

// OrgsWithoutData lists orgs that signed up between from and to, have no
// host and no uptime check, are not suspended, aren't skipOrg (the demo)
// and have had fewer than maxMails onboarding emails. Orgs an existing
// user created in the dashboard (no signup source) are left out.
func (s *Store) OrgsWithoutData(ctx context.Context, from, to time.Time, maxMails int, skipOrg int64) ([]OnboardingOrg, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.name, o.created_at, o.onboard_mailed FROM orgs o
		WHERE o.created_at >= ? AND o.created_at <= ? AND o.signup_source != ''
		  AND o.suspended_at = 0 AND o.onboard_mailed < ? AND o.id != ?
		  AND NOT EXISTS (SELECT 1 FROM hosts h WHERE h.org_id = o.id)
		  AND NOT EXISTS (SELECT 1 FROM checks c WHERE c.org_id = o.id)
		ORDER BY o.id LIMIT 500`, from.Unix(), to.Unix(), maxMails, skipOrg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OnboardingOrg
	for rows.Next() {
		var o OnboardingOrg
		var created int64
		if err := rows.Scan(&o.OrgID, &o.Name, &created, &o.Mailed); err != nil {
			return nil, err
		}
		o.CreatedAt = time.Unix(created, 0)
		out = append(out, o)
	}
	return out, rows.Err()
}

// MarkOnboardMailed records that onboarding email number n was sent.
func (s *Store) MarkOnboardMailed(ctx context.Context, orgID int64, n int) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET onboard_mailed = ? WHERE id = ?`, n, orgID))
}

// DemoEmail is the login visitors of the public demo share. The .invalid
// domain is reserved, so no real person can own or receive mail for it.
const DemoEmail = "demo@ulmetry.invalid"

// DemoUser returns the demo login, creating it on first use with a random
// password nobody knows (it is only entered through /demo), and makes it
// a viewer of orgID and of no other org.
func (s *Store) DemoUser(ctx context.Context, orgID int64, randomPassword string) (User, error) {
	u, err := s.UserByEmail(ctx, DemoEmail)
	if errors.Is(err, ErrNotFound) {
		u, err = s.CreateLogin(ctx, NewUser{Email: DemoEmail, Password: randomPassword, Verified: true})
	}
	if err != nil {
		return u, err
	}
	if u.SuperAdmin {
		return u, errors.New("the demo login must not be a super-admin")
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memberships WHERE user_id = ? AND org_id != ?`, u.ID, orgID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO memberships (user_id, org_id, role, created_at) VALUES (?, ?, 'viewer', ?)
			 ON CONFLICT (user_id, org_id) DO UPDATE SET role = 'viewer'`, u.ID, orgID, time.Now().Unix())
		return err
	})
	return u, err
}

// EndDemo signs every demo visitor out and removes the demo login's
// memberships (the demo was turned off or moved to another org).
func (s *Store) EndDemo(ctx context.Context) error {
	u, err := s.UserByEmail(ctx, DemoEmail)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, u.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM memberships WHERE user_id = ?`, u.ID)
		return err
	})
}
