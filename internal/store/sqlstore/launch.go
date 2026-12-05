package sqlstore

// Milestone 9 (public launch): log scrubbing settings, the Free → trial
// switch and its reminders, terms acceptance, uptime probes in other
// regions and the legal documents.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ---- Log scrubbing ----

// SettingDefaultScrub is the settings key holding the scrub flags new orgs
// start with (SaaS servers set it; see internal/server).
const SettingDefaultScrub = "default_scrub"

// SetOrgScrub sets what is scrubbed from an org's logs and spans.
func (s *Store) SetOrgScrub(ctx context.Context, orgID int64, flags int) error {
	if flags < 0 || flags > 0xff {
		return errors.New("invalid scrub flags")
	}
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET scrub = ? WHERE id = ?`, flags, orgID))
}

// defaultScrub returns the scrub flags for a new org (0 when not set).
func defaultScrub(ctx context.Context, db execer) (int, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, SettingDefaultScrub).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, _ := strconv.Atoi(v)
	return n, nil
}

// ---- Free plan → trial ----

// StartTrials gives every org that uses plan planID (directly, or as the
// default plan) and has neither a trial nor a subscription a trial ending
// at ends. It returns how many orgs got one. Used when the Free plan
// becomes a trial at public launch: existing users get a notice period.
func (s *Store) StartTrials(ctx context.Context, planID int64, ends time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE orgs SET trial_ends_at = ?, trial_reminded_for = 0, trial_reminded_days = 0
		WHERE trial_ends_at = 0 AND stripe_subscription = '' AND (
			plan_id = ? OR (plan_id = 0 AND EXISTS (SELECT 1 FROM plans WHERE id = ? AND is_default = 1)))`,
		ends.Unix(), planID, planID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// TrialOrg is an org whose trial ends soon, for the reminder emails.
type TrialOrg struct {
	OrgID        int64
	Name         string
	CreatedAt    time.Time
	TrialEndsAt  time.Time
	RemindedFor  time.Time // trial end the last reminder was for
	RemindedDays int       // smallest "days before" already sent for it
}

// TrialsEndingBefore lists orgs whose trial counts (their plan has trial
// days), has not ended at now, ends before t and that have no
// subscription.
func (s *Store) TrialsEndingBefore(ctx context.Context, now, t time.Time) ([]TrialOrg, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.name, o.created_at, o.trial_ends_at, o.trial_reminded_for, o.trial_reminded_days
		FROM orgs o
		JOIN plans p ON p.id = CASE WHEN o.plan_id != 0 THEN o.plan_id ELSE (SELECT id FROM plans WHERE is_default = 1) END
		WHERE p.trial_days > 0 AND o.trial_ends_at > ? AND o.trial_ends_at <= ?
		  AND o.stripe_subscription = '' AND o.suspended_at = 0`, now.Unix(), t.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrialOrg
	for rows.Next() {
		var o TrialOrg
		var created, ends, rem int64
		if err := rows.Scan(&o.OrgID, &o.Name, &created, &ends, &rem, &o.RemindedDays); err != nil {
			return nil, err
		}
		o.CreatedAt, o.TrialEndsAt, o.RemindedFor = time.Unix(created, 0), time.Unix(ends, 0), timeOrZero(rem)
		out = append(out, o)
	}
	return out, rows.Err()
}

// MarkTrialReminded records that the "days before" reminder was sent for
// the trial ending at ends.
func (s *Store) MarkTrialReminded(ctx context.Context, orgID int64, ends time.Time, days int) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET trial_reminded_for = ?, trial_reminded_days = ? WHERE id = ?`,
		ends.Unix(), days, orgID))
}

// OwnerEmails returns the email addresses of an org's owners.
func (s *Store) OwnerEmails(ctx context.Context, orgID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.email FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = ? AND m.role = 'owner' ORDER BY u.email`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- Terms ----

// AcceptTerms records that a user accepted a version of the terms.
func (s *Store) AcceptTerms(ctx context.Context, userID int64, version int) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE users SET terms_version = ?, terms_accepted_at = ? WHERE id = ?`,
		version, time.Now().Unix(), userID))
}

// TermsAccepted returns the terms version a user accepted and when (0 and
// the zero time if never).
func (s *Store) TermsAccepted(ctx context.Context, userID int64) (int, time.Time, error) {
	var v int
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT terms_version, terms_accepted_at FROM users WHERE id = ?`, userID).Scan(&v, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, ErrNotFound
	}
	return v, timeOrZero(at), err
}

// SoleMemberOrgs returns the orgs whose only member is userID (deleted
// with the user's account).
func (s *Store) SoleMemberOrgs(ctx context.Context, userID int64) ([]int64, error) {
	return s.ids(ctx, `SELECT m.org_id FROM memberships m WHERE m.user_id = ?
		AND (SELECT COUNT(*) FROM memberships x WHERE x.org_id = m.org_id) = 1`, userID)
}

// ---- Probes ----

// Probe is an uptime probe running in another region.
type Probe struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"` // the region, e.g. "eu-west"
	CreatedAt time.Time `json:"-"`
	LastSeen  time.Time `json:"-"`
	Version   string    `json:"version"`
}

// ProbeTokenPrefix starts every probe token, so a leaked one is
// recognisable (and never mistaken for an ingest key).
const ProbeTokenPrefix = "ulmp_"

// ValidProbeName reports whether name is usable as a region name.
func ValidProbeName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// CreateProbe adds a probe and returns it with its token (shown once).
func (s *Store) CreateProbe(ctx context.Context, name string) (Probe, string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !ValidProbeName(name) {
		return Probe{}, "", errors.New("region name must be 1–32 lower-case letters, digits or dashes")
	}
	token, _, err := newToken()
	if err != nil {
		return Probe{}, "", err
	}
	token = ProbeTokenPrefix + token
	hash := hashToken(token)
	now := time.Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO probes (name, token_hash, created_at) VALUES (?, ?, ?)`, name, hash[:], now.Unix())
	if isUnique(err) {
		return Probe{}, "", fmt.Errorf("region %q: %w", name, ErrExists)
	}
	if err != nil {
		return Probe{}, "", err
	}
	id, err := res.LastInsertId()
	return Probe{ID: id, Name: name, CreatedAt: now}, token, err
}

// ListProbes returns every probe by name.
func (s *Store) ListProbes(ctx context.Context) ([]Probe, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, last_seen, version FROM probes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Probe
	for rows.Next() {
		var p Probe
		var created, seen int64
		if err := rows.Scan(&p.ID, &p.Name, &created, &seen, &p.Version); err != nil {
			return nil, err
		}
		p.CreatedAt, p.LastSeen = time.Unix(created, 0), timeOrZero(seen)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProbeByToken returns the probe a token belongs to, or ErrNotFound.
func (s *Store) ProbeByToken(ctx context.Context, token string) (Probe, error) {
	if !strings.HasPrefix(token, ProbeTokenPrefix) {
		return Probe{}, ErrNotFound
	}
	hash := hashToken(token)
	var p Probe
	var created, seen int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, created_at, last_seen, version FROM probes WHERE token_hash = ?`, hash[:]).
		Scan(&p.ID, &p.Name, &created, &seen, &p.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return Probe{}, ErrNotFound
	}
	p.CreatedAt, p.LastSeen = time.Unix(created, 0), timeOrZero(seen)
	return p, err
}

// TouchProbe records that a probe called in, and its version.
func (s *Store) TouchProbe(ctx context.Context, id int64, at time.Time, version string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE probes SET last_seen = ?, version = ? WHERE id = ?`, at.Unix(), version, id)
	return err
}

// DeleteProbe removes a probe (its token stops working).
func (s *Store) DeleteProbe(ctx context.Context, id int64) error {
	return affectedOne(s.db.ExecContext(ctx, `DELETE FROM probes WHERE id = ?`, id))
}

// ---- Legal documents ----

// Legal document kinds.
var LegalKinds = []string{"privacy", "terms", "dpa"}

// ValidLegalKind reports whether kind is a legal document kind.
func ValidLegalKind(kind string) bool {
	for _, k := range LegalKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// LegalDoc is one published version of a legal document (Markdown).
type LegalDoc struct {
	Kind        string    `json:"kind"`
	Version     int       `json:"version"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"-"`
}

// maxLegalBytes bounds a legal document.
const maxLegalBytes = 200 << 10

// PublishLegal stores a new version of a legal document and returns it.
func (s *Store) PublishLegal(ctx context.Context, kind, body string) (LegalDoc, error) {
	if !ValidLegalKind(kind) {
		return LegalDoc{}, ErrNotFound
	}
	body = strings.TrimSpace(body)
	if body == "" || len(body) > maxLegalBytes {
		return LegalDoc{}, errors.New("the document must be 1 byte to 200 KB")
	}
	d := LegalDoc{Kind: kind, Body: body, PublishedAt: time.Now()}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM legal_docs WHERE kind = ?`, kind).Scan(&d.Version); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO legal_docs (kind, version, body, published_at) VALUES (?, ?, ?, ?)`,
			kind, d.Version, body, d.PublishedAt.Unix())
		return err
	})
	return d, err
}

// LatestLegal returns the newest version of a legal document, or
// ErrNotFound when none was published.
func (s *Store) LatestLegal(ctx context.Context, kind string) (LegalDoc, error) {
	d := LegalDoc{Kind: kind}
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT version, body, published_at FROM legal_docs WHERE kind = ? ORDER BY version DESC LIMIT 1`, kind).
		Scan(&d.Version, &d.Body, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	d.PublishedAt = time.Unix(at, 0)
	return d, err
}

// LegalVersions returns the latest version number of each published
// document kind.
func (s *Store) LegalVersions(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, MAX(version) FROM legal_docs GROUP BY kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var v int
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
