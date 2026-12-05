package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ---- Settings ----

// Setting returns a server-wide setting ("" if unset).
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting stores a server-wide setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ---- Billing state of an org ----

// Billing statuses (from Stripe subscription states).
const (
	BillingNone     = ""         // no subscription
	BillingActive   = "active"   // paid up
	BillingPastDue  = "past_due" // a payment failed; grace period running
	BillingCanceled = "canceled" // subscription ended
)

// Billing is an org's link to Stripe.
type Billing struct {
	OrgID        int64
	Customer     string // Stripe customer ID
	Subscription string // Stripe subscription ID
	Status       string
	PastDueSince time.Time
}

// GetBilling returns an org's billing state.
func (s *Store) GetBilling(ctx context.Context, orgID int64) (Billing, error) {
	b := Billing{OrgID: orgID}
	var since int64
	err := s.db.QueryRowContext(ctx, `SELECT stripe_customer, stripe_subscription, billing_status, past_due_since FROM orgs WHERE id = ?`, orgID).
		Scan(&b.Customer, &b.Subscription, &b.Status, &since)
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	b.PastDueSince = timeOrZero(since)
	return b, err
}

// SetStripeCustomer remembers an org's Stripe customer.
func (s *Store) SetStripeCustomer(ctx context.Context, orgID int64, customer string) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET stripe_customer = ? WHERE id = ?`, customer, orgID))
}

// OrgByStripeCustomer finds the org of a Stripe customer.
func (s *Store) OrgByStripeCustomer(ctx context.Context, customer string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM orgs WHERE stripe_customer = ? AND stripe_customer != ''`, customer).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// SetSubscription records a subscription and its status; planID (if not
// 0) becomes the org's plan.
func (s *Store) SetSubscription(ctx context.Context, orgID int64, subscription, status string, planID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := affectedOne(tx.ExecContext(ctx, `UPDATE orgs SET stripe_subscription = ?, billing_status = ? WHERE id = ?`,
			subscription, status, orgID)); err != nil {
			return err
		}
		if status != BillingPastDue {
			if _, err := tx.ExecContext(ctx, `UPDATE orgs SET past_due_since = 0 WHERE id = ?`, orgID); err != nil {
				return err
			}
		}
		if planID != 0 {
			// A paid plan replaces any trial.
			_, err := tx.ExecContext(ctx, `UPDATE orgs SET plan_id = ?, trial_ends_at = 0 WHERE id = ?`, planID, orgID)
			return err
		}
		return nil
	})
}

// MarkPastDue starts the grace period (if not already running).
func (s *Store) MarkPastDue(ctx context.Context, orgID int64, at time.Time) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET billing_status = 'past_due',
		past_due_since = CASE WHEN past_due_since = 0 THEN ? ELSE past_due_since END WHERE id = ?`, at.Unix(), orgID))
}

// EndSubscription drops the subscription and moves the org to planID (the
// default plan when 0).
func (s *Store) EndSubscription(ctx context.Context, orgID, planID int64) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET stripe_subscription = '', billing_status = 'canceled',
		past_due_since = 0, plan_id = ? WHERE id = ?`, planID, orgID))
}

// PastDueBefore lists orgs whose grace period started before t.
func (s *Store) PastDueBefore(ctx context.Context, t time.Time) ([]int64, error) {
	return s.ids(ctx, `SELECT id FROM orgs WHERE billing_status = 'past_due' AND past_due_since > 0 AND past_due_since < ? AND suspended_at = 0`, t.Unix())
}

// SubscribedOrgs lists orgs with an active or past-due subscription.
func (s *Store) SubscribedOrgs(ctx context.Context) ([]int64, error) {
	return s.ids(ctx, `SELECT id FROM orgs WHERE stripe_subscription != '' AND billing_status IN ('active', 'past_due')`)
}

func (s *Store) ids(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// BillingReported reports whether an org's usage for day was sent.
func (s *Store) BillingReported(ctx context.Context, orgID int64, day int) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reports WHERE org_id = ? AND day = ?`, orgID, day).Scan(&n)
	return n > 0, err
}

// MarkBillingReported records that an org's usage for day was sent.
func (s *Store) MarkBillingReported(ctx context.Context, orgID int64, day int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO billing_reports (org_id, day) VALUES (?, ?) ON CONFLICT DO NOTHING`, orgID, day)
	return err
}

// FirstBillingEvent records a webhook event ID; it reports false when the
// event was seen before (Stripe retries deliveries).
func (s *Store) FirstBillingEvent(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO billing_events (id, received_at) VALUES (?, ?) ON CONFLICT DO NOTHING`, id, time.Now().Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// HostsSeenSince counts an org's hosts that reported after t (billing
// counts hosts active in the last day, not every host ever seen).
func (s *Store) HostsSeenSince(ctx context.Context, orgID int64, t time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE org_id = ? AND last_seen_at >= ?`, orgID, t.Unix()).Scan(&n)
	return n, err
}

// ---- Status pages on customers' own domains ----

// StatusDomain is an org's custom status page name.
type StatusDomain struct {
	OrgID    int64
	Slug     string
	Domain   string
	Verified time.Time // zero until the DNS record was found
	Enabled  bool      // the status page is public
}

// NormalizeDomain lower-cases a host name and checks its shape.
func NormalizeDomain(d string) (string, error) {
	d = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
	if len(d) < 4 || len(d) > 253 || !strings.Contains(d, ".") {
		return "", errors.New("enter a host name such as status.example.com")
	}
	for _, label := range strings.Split(d, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("enter a host name such as status.example.com")
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", errors.New("enter a host name such as status.example.com")
			}
		}
	}
	return d, nil
}

// SetStatusDomain sets (or with "" removes) an org's custom status domain;
// it starts unverified.
func (s *Store) SetStatusDomain(ctx context.Context, orgID int64, domain string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE orgs SET status_domain = ?, status_domain_verified = 0 WHERE id = ?`, domain, orgID)
	if isUnique(err) {
		return errors.New("this domain is already used by another organisation")
	}
	return err
}

// MarkStatusDomainVerified records a successful DNS check.
func (s *Store) MarkStatusDomainVerified(ctx context.Context, orgID int64, at time.Time) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET status_domain_verified = ? WHERE id = ? AND status_domain != ''`, at.Unix(), orgID))
}

const statusDomainSelect = `SELECT id, slug, status_domain, status_domain_verified, status_page FROM orgs `

func scanStatusDomain(sc interface{ Scan(...any) error }) (StatusDomain, error) {
	var d StatusDomain
	var verified int64
	var enabled int
	err := sc.Scan(&d.OrgID, &d.Slug, &d.Domain, &verified, &enabled)
	d.Verified, d.Enabled = timeOrZero(verified), enabled == 1
	return d, err
}

// GetStatusDomain returns an org's custom domain settings.
func (s *Store) GetStatusDomain(ctx context.Context, orgID int64) (StatusDomain, error) {
	d, err := scanStatusDomain(s.db.QueryRowContext(ctx, statusDomainSelect+`WHERE id = ?`, orgID))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// VerifiedStatusDomains lists every verified custom domain (for TLS and
// routing, cached by the caller).
func (s *Store) VerifiedStatusDomains(ctx context.Context) ([]StatusDomain, error) {
	rows, err := s.db.QueryContext(ctx, statusDomainSelect+`WHERE status_domain != '' AND status_domain_verified > 0 AND suspended_at = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StatusDomain
	for rows.Next() {
		d, err := scanStatusDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
