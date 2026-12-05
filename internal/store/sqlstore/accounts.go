package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// migrateAccounts (migration 6, milestone 7) moves users to memberships
// (one login, many orgs, a role in each) and adds plans, invites, one-time
// tokens, 2FA columns and daily usage. It rebuilds the users table, so it
// runs as Go code with foreign keys off (see runGoMigration).
//
// The owner(s) of the first org become super-admins: until now they were
// the "server admin".
func migrateAccounts(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE users_new (
			id             INTEGER PRIMARY KEY,
			email          TEXT    NOT NULL UNIQUE COLLATE NOCASE,
			password_hash  TEXT    NOT NULL,
			super_admin    INTEGER NOT NULL DEFAULT 0,
			email_verified INTEGER NOT NULL DEFAULT 0,
			totp_secret    BLOB,                       -- encrypted; NULL = 2FA off
			totp_pending   BLOB,                       -- secret being set up
			recovery_codes TEXT    NOT NULL DEFAULT '[]', -- JSON list of SHA-256 hex
			last_org_id    INTEGER NOT NULL DEFAULT 0,
			created_at     INTEGER NOT NULL
		)`,
		`INSERT INTO users_new (id, email, password_hash, email_verified, last_org_id, created_at)
			SELECT id, email, password_hash, 1, org_id, created_at FROM users`,
		`CREATE TABLE memberships (
			user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
			role       TEXT    NOT NULL CHECK (role IN ('owner', 'admin', 'viewer')),
			created_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, org_id)
		) WITHOUT ROWID`,
		`CREATE INDEX memberships_org ON memberships(org_id)`,
		`INSERT INTO memberships (user_id, org_id, role, created_at) SELECT id, org_id, role, created_at FROM users`,
		`DROP TABLE users`,
		`ALTER TABLE users_new RENAME TO users`,
		`UPDATE users SET super_admin = 1 WHERE id IN (
			SELECT user_id FROM memberships WHERE role = 'owner' AND org_id = (SELECT MIN(id) FROM orgs))`,

		// Plans hold limits; 0 means unlimited. Prices arrive with billing (M8).
		`CREATE TABLE plans (
			id                INTEGER PRIMARY KEY,
			name              TEXT    NOT NULL UNIQUE COLLATE NOCASE,
			max_hosts         INTEGER NOT NULL DEFAULT 0,
			samples_per_sec   INTEGER NOT NULL DEFAULT 0,
			log_bytes_per_day INTEGER NOT NULL DEFAULT 0,
			spans_per_day     INTEGER NOT NULL DEFAULT 0,
			max_checks        INTEGER NOT NULL DEFAULT 0,
			min_check_seconds INTEGER NOT NULL DEFAULT 0,
			trial_days        INTEGER NOT NULL DEFAULT 0,
			is_default        INTEGER NOT NULL DEFAULT 0,
			created_at        INTEGER NOT NULL
		)`,
		// plan_id 0 = the default plan (or no limits when there is none).
		`ALTER TABLE orgs ADD COLUMN plan_id INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE orgs ADD COLUMN trial_ends_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE orgs ADD COLUMN suspended_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE orgs ADD COLUMN suspended_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE orgs ADD COLUMN require_2fa INTEGER NOT NULL DEFAULT 0`,

		`CREATE TABLE invites (
			id         INTEGER PRIMARY KEY,
			org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
			email      TEXT    NOT NULL COLLATE NOCASE,
			role       TEXT    NOT NULL CHECK (role IN ('owner', 'admin', 'viewer')),
			token_hash BLOB    NOT NULL UNIQUE,
			invited_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL
		)`,
		`CREATE INDEX invites_org ON invites(org_id)`,

		// Email verification and password reset links (only hashes stored).
		`CREATE TABLE user_tokens (
			token_hash BLOB    PRIMARY KEY,
			user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			kind       TEXT    NOT NULL CHECK (kind IN ('verify', 'reset')),
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL
		) WITHOUT ROWID`,
		`CREATE INDEX user_tokens_user ON user_tokens(user_id, kind)`,

		// Accepted and dropped amounts per org per UTC day (day = YYYYMMDD).
		`CREATE TABLE org_usage (
			org_id            INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
			day               INTEGER NOT NULL,
			samples           INTEGER NOT NULL DEFAULT 0,
			log_bytes         INTEGER NOT NULL DEFAULT 0,
			spans             INTEGER NOT NULL DEFAULT 0,
			dropped_samples   INTEGER NOT NULL DEFAULT 0,
			dropped_log_bytes INTEGER NOT NULL DEFAULT 0,
			dropped_spans     INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (org_id, day)
		) WITHOUT ROWID`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%w (in %.60q)", err, q)
		}
	}
	return nil
}

// ---- Slugs and signup ----

// Slugify turns a name into a URL-safe slug ("Acme Inc." -> "acme-inc").
func Slugify(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 40 {
		out = strings.Trim(out[:40], "-")
	}
	if out == "" {
		out = "org"
	}
	return out
}

// uniqueSlug returns Slugify(name), with -2, -3, … added if taken.
func uniqueSlug(ctx context.Context, db execer, name string) (string, error) {
	base := Slugify(name)
	for i := 1; i < 1000; i++ {
		slug := base
		if i > 1 {
			slug = fmt.Sprintf("%s-%d", base, i)
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orgs WHERE slug = ?`, slug).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return slug, nil
		}
	}
	return "", errors.New("no free slug")
}

// NewOrgFor creates an org named name with userID as its owner, on the
// default plan, starting the plan's trial if it has one.
func (s *Store) NewOrgFor(ctx context.Context, userID int64, name string) (Org, error) {
	var o Org
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if o, err = newOrgTx(ctx, tx, name); err != nil {
			return err
		}
		return addMember(ctx, tx, o.ID, userID, RoleOwner)
	})
	return o, err
}

// Signup creates a login and its first org (the user is its owner) in one
// transaction.
func (s *Store) Signup(ctx context.Context, nu NewUser, orgName string) (User, Org, error) {
	var u User
	var o Org
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if u, err = insertUser(ctx, tx, nu); err != nil {
			return err
		}
		if o, err = newOrgTx(ctx, tx, orgName); err != nil {
			return err
		}
		if err := addMember(ctx, tx, o.ID, u.ID, RoleOwner); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET last_org_id = ? WHERE id = ?`, o.ID, u.ID)
		return err
	})
	u.LastOrgID = o.ID
	return u, o, err
}

func newOrgTx(ctx context.Context, tx *sql.Tx, name string) (Org, error) {
	slug, err := uniqueSlug(ctx, tx, name)
	if err != nil {
		return Org{}, err
	}
	o, err := createOrg(ctx, tx, name, slug)
	if err != nil {
		return o, err
	}
	scrub, err := defaultScrub(ctx, tx)
	if err != nil {
		return o, err
	}
	if scrub != 0 {
		o.Scrub = scrub
		if _, err := tx.ExecContext(ctx, `UPDATE orgs SET scrub = ? WHERE id = ?`, scrub, o.ID); err != nil {
			return o, err
		}
	}
	var trialDays int
	err = tx.QueryRowContext(ctx, `SELECT trial_days FROM plans WHERE is_default = 1`).Scan(&trialDays)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return o, err
	}
	if trialDays > 0 {
		o.TrialEndsAt = o.CreatedAt.Add(time.Duration(trialDays) * 24 * time.Hour)
		_, err = tx.ExecContext(ctx, `UPDATE orgs SET trial_ends_at = ? WHERE id = ?`, o.TrialEndsAt.Unix(), o.ID)
		return o, err
	}
	return o, nil
}

// ---- Memberships ----

// Membership is one org a user belongs to.
type Membership struct {
	Org  Org
	Role string
}

// Member is one user of an org.
type Member struct {
	UserID    int64
	Email     string
	Role      string
	TwoFactor bool
	Since     time.Time
}

func addMember(ctx context.Context, db execer, orgID, userID int64, role string) error {
	if !ValidRole(role) {
		return fmt.Errorf("unknown role %q", role)
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO memberships (user_id, org_id, role, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (user_id, org_id) DO NOTHING`,
		userID, orgID, role, time.Now().Unix())
	return err
}

// AddMember adds a user to an org (no-op if already a member).
func (s *Store) AddMember(ctx context.Context, orgID, userID int64, role string) error {
	return addMember(ctx, s.db, orgID, userID, role)
}

// Memberships lists the orgs a user belongs to, by name.
func (s *Store) Memberships(ctx context.Context, userID int64) ([]Membership, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.name, o.slug, o.created_at, o.plan_id, o.trial_ends_at, o.suspended_at, o.suspended_reason, o.require_2fa, m.role
		FROM memberships m JOIN orgs o ON o.id = m.org_id
		WHERE m.user_id = ? ORDER BY o.name COLLATE NOCASE`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Membership
	for rows.Next() {
		var m Membership
		var role string
		o, err := scanOrgRole(rows, &role)
		if err != nil {
			return nil, err
		}
		m.Org, m.Role = o, role
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanOrgRole(rows *sql.Rows, role *string) (Org, error) {
	var o Org
	var created, trial, susp int64
	err := rows.Scan(&o.ID, &o.Name, &o.Slug, &created, &o.PlanID, &trial, &susp, &o.Suspended, &o.Require2FA, role)
	o.CreatedAt, o.TrialEndsAt, o.SuspendedAt = time.Unix(created, 0), timeOrZero(trial), timeOrZero(susp)
	return o, err
}

// ListMembers lists an org's members.
func (s *Store) ListMembers(ctx context.Context, orgID int64) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.email, m.role, u.totp_secret IS NOT NULL, m.created_at
		FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = ? ORDER BY u.email`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		var since int64
		if err := rows.Scan(&m.UserID, &m.Email, &m.Role, &m.TwoFactor, &since); err != nil {
			return nil, err
		}
		m.Since = time.Unix(since, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// MemberRole returns a user's role in an org, or ErrNotFound.
func (s *Store) MemberRole(ctx context.Context, orgID, userID int64) (string, error) {
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role FROM memberships WHERE org_id = ? AND user_id = ?`, orgID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return role, err
}

// ErrLastOwner protects an org from losing its last owner.
var ErrLastOwner = errors.New("an organisation needs at least one owner")

// SetMemberRole changes a member's role, refusing to demote the last owner.
func (s *Store) SetMemberRole(ctx context.Context, orgID, userID int64, role string) error {
	if !ValidRole(role) {
		return fmt.Errorf("unknown role %q", role)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if role != RoleOwner {
			if err := keepAnOwner(ctx, tx, orgID, userID); err != nil {
				return err
			}
		}
		return affectedOne(tx.ExecContext(ctx, `UPDATE memberships SET role = ? WHERE org_id = ? AND user_id = ?`, role, orgID, userID))
	})
}

// RemoveMember takes a user out of an org. Their sessions open on that org
// move to another org they belong to (or to none), so leaving doesn't sign
// them out; they lose access to this org either way.
func (s *Store) RemoveMember(ctx context.Context, orgID, userID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := keepAnOwner(ctx, tx, orgID, userID); err != nil {
			return err
		}
		if err := affectedOne(tx.ExecContext(ctx, `DELETE FROM memberships WHERE org_id = ? AND user_id = ?`, orgID, userID)); err != nil {
			return err
		}
		return moveSessions(ctx, tx, orgID, userID)
	})
}

// moveSessions points sessions open on orgID at another org of the same
// user (their oldest membership), or at no org (0). With userID 0 it does
// this for every user (the org is being deleted). Run it after the
// membership is gone.
func moveSessions(ctx context.Context, tx *sql.Tx, orgID, userID int64) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE sessions SET org_id = COALESCE((
			SELECT m.org_id FROM memberships m
			WHERE m.user_id = sessions.user_id AND m.org_id != ?
			ORDER BY m.created_at, m.org_id LIMIT 1), 0)
		WHERE org_id = ? AND (? = 0 OR user_id = ?)`, orgID, orgID, userID, userID)
	return err
}

// keepAnOwner fails if userID is the only owner of orgID.
func keepAnOwner(ctx context.Context, tx *sql.Tx, orgID, userID int64) error {
	var others, isOwner int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE user_id != ?), COUNT(*) FILTER (WHERE user_id = ?)
		FROM memberships WHERE org_id = ? AND role = 'owner'`, userID, userID, orgID).Scan(&others, &isOwner)
	if err != nil {
		return err
	}
	if isOwner > 0 && others == 0 {
		return ErrLastOwner
	}
	return nil
}

// ---- Invites ----

// Invite is a pending invitation to join an org.
type Invite struct {
	ID        int64
	OrgID     int64
	OrgName   string
	Email     string
	Role      string
	InvitedBy string // inviter's email ("" if deleted)
	CreatedAt time.Time
	ExpiresAt time.Time
}

// CreateInvite records an invitation and returns the token for its link.
// Inviting the same email again replaces the earlier invite.
func (s *Store) CreateInvite(ctx context.Context, orgID int64, email, role string, by int64, ttl time.Duration) (string, Invite, error) {
	email, err := normEmail(email)
	if err != nil {
		return "", Invite{}, err
	}
	if !ValidRole(role) {
		return "", Invite{}, fmt.Errorf("unknown role %q", role)
	}
	token, hash, err := newToken()
	if err != nil {
		return "", Invite{}, err
	}
	now := time.Now().Truncate(time.Second)
	inv := Invite{OrgID: orgID, Email: email, Role: role, CreatedAt: now, ExpiresAt: now.Add(ttl)}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships m JOIN users u ON u.id = m.user_id
			WHERE m.org_id = ? AND u.email = ?`, orgID, email).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%s is already a member: %w", email, ErrExists)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE org_id = ? AND email = ?`, orgID, email); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO invites (org_id, email, role, token_hash, invited_by, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, orgID, email, role, hash[:], nullID(by), now.Unix(), inv.ExpiresAt.Unix())
		if err != nil {
			return err
		}
		inv.ID, err = res.LastInsertId()
		return err
	})
	return token, inv, err
}

// nullID stores 0 as NULL (for optional references).
func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

const inviteSelect = `SELECT i.id, i.org_id, o.name, i.email, i.role, COALESCE(u.email, ''), i.created_at, i.expires_at
	FROM invites i JOIN orgs o ON o.id = i.org_id LEFT JOIN users u ON u.id = i.invited_by `

func scanInvite(sc interface{ Scan(...any) error }) (Invite, error) {
	var inv Invite
	var created, exp int64
	err := sc.Scan(&inv.ID, &inv.OrgID, &inv.OrgName, &inv.Email, &inv.Role, &inv.InvitedBy, &created, &exp)
	inv.CreatedAt, inv.ExpiresAt = time.Unix(created, 0), time.Unix(exp, 0)
	return inv, err
}

// ListInvites lists an org's pending (unexpired) invites.
func (s *Store) ListInvites(ctx context.Context, orgID int64) ([]Invite, error) {
	rows, err := s.db.QueryContext(ctx, inviteSelect+`WHERE i.org_id = ? AND i.expires_at > ? ORDER BY i.id`, orgID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invite
	for rows.Next() {
		inv, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// DeleteInvite withdraws an invite of org.
func (s *Store) DeleteInvite(ctx context.Context, orgID, id int64) error {
	return affectedOne(s.db.ExecContext(ctx, `DELETE FROM invites WHERE id = ? AND org_id = ?`, id, orgID))
}

// InviteByToken returns the live invite for a link token, or ErrNotFound.
func (s *Store) InviteByToken(ctx context.Context, token string) (Invite, error) {
	hash := hashToken(token)
	inv, err := scanInvite(s.db.QueryRowContext(ctx, inviteSelect+`WHERE i.token_hash = ? AND i.expires_at > ?`, hash[:], time.Now().Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return inv, ErrNotFound
	}
	return inv, err
}

// AcceptInvite adds userID to the invite's org with its role and deletes
// the invite. The caller has checked that the user's email matches.
func (s *Store) AcceptInvite(ctx context.Context, inviteID, userID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var orgID int64
		var role string
		err := tx.QueryRowContext(ctx, `SELECT org_id, role FROM invites WHERE id = ? AND expires_at > ?`, inviteID, time.Now().Unix()).Scan(&orgID, &role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := addMember(ctx, tx, orgID, userID, role); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM invites WHERE id = ?`, inviteID)
		return err
	})
}

// ---- One-time user tokens (email verification, password reset) ----

// Token kinds.
const (
	TokenVerify = "verify"
	TokenReset  = "reset"
)

// CreateUserToken makes a one-time link token for a user, replacing any
// earlier token of the same kind.
func (s *Store) CreateUserToken(ctx context.Context, userID int64, kind string, ttl time.Duration) (string, error) {
	token, hash, err := newToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_tokens WHERE user_id = ? AND kind = ?`, userID, kind); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO user_tokens (token_hash, user_id, kind, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			hash[:], userID, kind, now.Unix(), now.Add(ttl).Unix())
		return err
	})
	return token, err
}

// ConsumeUserToken checks a link token and deletes it (it works once).
// It returns the user it belongs to, or ErrNotFound.
func (s *Store) ConsumeUserToken(ctx context.Context, token, kind string) (int64, error) {
	hash := hashToken(token)
	var userID int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM user_tokens WHERE token_hash = ? AND kind = ? AND expires_at > ?`,
			hash[:], kind, time.Now().Unix()).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM user_tokens WHERE token_hash = ?`, hash[:])
		return err
	})
	return userID, err
}

// DeleteExpiredTokens removes old invites and link tokens.
func (s *Store) DeleteExpiredTokens(ctx context.Context) error {
	now := time.Now().Unix()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_tokens WHERE expires_at <= ?`, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE expires_at <= ?`, now-7*86400) // kept a week for "expired" messages
	return err
}

// ---- Two-factor login (TOTP) ----
// Secrets arrive already encrypted (internal/secrets); this layer only
// stores bytes. Recovery codes are stored as SHA-256 hex strings.

// SetPendingTOTP stores a secret being set up (not active yet).
func (s *Store) SetPendingTOTP(ctx context.Context, userID int64, enc []byte) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE users SET totp_pending = ? WHERE id = ?`, enc, userID))
}

// PendingTOTP returns the secret being set up, or ErrNotFound.
func (s *Store) PendingTOTP(ctx context.Context, userID int64) ([]byte, error) {
	var enc []byte
	err := s.db.QueryRowContext(ctx, `SELECT totp_pending FROM users WHERE id = ? AND totp_pending IS NOT NULL`, userID).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return enc, err
}

// EnableTOTP activates a secret with a fresh set of recovery codes.
func (s *Store) EnableTOTP(ctx context.Context, userID int64, enc []byte, recoveryHashes []string) error {
	codes, _ := json.Marshal(recoveryHashes)
	return affectedOne(s.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = ?, totp_pending = NULL, recovery_codes = ? WHERE id = ?`, enc, string(codes), userID))
}

// DisableTOTP switches 2FA off for a user.
func (s *Store) DisableTOTP(ctx context.Context, userID int64) error {
	return affectedOne(s.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = NULL, totp_pending = NULL, recovery_codes = '[]' WHERE id = ?`, userID))
}

// TOTP returns a user's active (encrypted) secret, or ErrNotFound when 2FA
// is off.
func (s *Store) TOTP(ctx context.Context, userID int64) ([]byte, error) {
	var enc []byte
	err := s.db.QueryRowContext(ctx, `SELECT totp_secret FROM users WHERE id = ? AND totp_secret IS NOT NULL`, userID).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return enc, err
}

// UseRecoveryCode removes a matching recovery code. It reports whether
// one matched, and how many remain.
func (s *Store) UseRecoveryCode(ctx context.Context, userID int64, codeHash string) (bool, int, error) {
	var ok bool
	var left int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT recovery_codes FROM users WHERE id = ?`, userID).Scan(&raw); err != nil {
			return err
		}
		var codes []string
		json.Unmarshal([]byte(raw), &codes)
		kept := codes[:0]
		for _, c := range codes {
			if !ok && c == codeHash {
				ok = true
				continue
			}
			kept = append(kept, c)
		}
		left = len(kept)
		if !ok {
			return nil
		}
		out, _ := json.Marshal(kept)
		_, err := tx.ExecContext(ctx, `UPDATE users SET recovery_codes = ? WHERE id = ?`, string(out), userID)
		return err
	})
	return ok, left, err
}

// RecoveryCodesLeft returns how many unused recovery codes a user has.
func (s *Store) RecoveryCodesLeft(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT json_array_length(recovery_codes) FROM users WHERE id = ?`, userID).Scan(&n)
	return n, err
}
