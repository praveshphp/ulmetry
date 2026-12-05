package sqlstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

// Session is a logged-in dashboard user looking at one org. The cookie
// holds a random token; only its SHA-256 is stored, so a leaked database
// can't be replayed.
//
// The other fields are looked up with the session on every (cached)
// request, so a changed role, a removed member or a suspended org takes
// effect without logging out.
type Session struct {
	UserID    int64
	OrgID     int64 // the org currently open
	ExpiresAt time.Time

	Role       string // role in OrgID; "" = no longer a member
	SuperAdmin bool
	TwoFactor  bool // the user has 2FA switched on
	Verified   bool // email confirmed
	// OrgRequire2FA: the org demands 2FA (blocks users without it).
	OrgRequire2FA bool
	OrgSuspended  bool

	// ReadKey: the request is authenticated with a read API key, not a
	// login (UserID is 0 and Role is "viewer").
	ReadKey bool
}

// CanWrite reports whether the session may change settings.
func (s Session) CanWrite() bool {
	return !s.ReadKey && (s.Role == RoleOwner || s.Role == RoleAdmin)
}

// hashToken is how every link and cookie token is stored.
func hashToken(token string) [32]byte { return sha256.Sum256([]byte(token)) }

// newToken returns a random URL-safe token and its SHA-256.
func newToken() (string, [32]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", [32]byte{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	return token, sha256.Sum256([]byte(token)), nil
}

// CreateSession starts a session for a user in org and returns the cookie
// token. It also remembers org as the user's last-opened org.
func (s *Store) CreateSession(ctx context.Context, userID, orgID int64, ttl time.Duration) (string, error) {
	token, hash, err := newToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sessions (token_hash, user_id, org_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			hash[:], userID, orgID, now.Unix(), now.Add(ttl).Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET last_org_id = ? WHERE id = ?`, orgID, userID)
		return err
	})
	return token, err
}

// LookupSession returns the live session for token, or ErrNotFound.
func (s *Store) LookupSession(ctx context.Context, token string) (Session, error) {
	hash := sha256.Sum256([]byte(token))
	var sess Session
	var exp int64
	// LEFT JOINs: a session survives losing its membership (Role is then
	// ""), so the user can still switch to another org or log out.
	err := s.db.QueryRowContext(ctx, `
		SELECT s.user_id, s.org_id, s.expires_at, COALESCE(m.role, ''), u.super_admin,
		       u.totp_secret IS NOT NULL, u.email_verified,
		       COALESCE(o.require_2fa, 0), COALESCE(o.suspended_at, 0) > 0
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN memberships m ON m.user_id = s.user_id AND m.org_id = s.org_id
		LEFT JOIN orgs o ON o.id = s.org_id
		WHERE s.token_hash = ? AND s.expires_at > ?`,
		hash[:], time.Now().Unix()).Scan(&sess.UserID, &sess.OrgID, &exp, &sess.Role, &sess.SuperAdmin,
		&sess.TwoFactor, &sess.Verified, &sess.OrgRequire2FA, &sess.OrgSuspended)
	if errors.Is(err, sql.ErrNoRows) {
		return sess, ErrNotFound
	}
	sess.ExpiresAt = time.Unix(exp, 0)
	return sess, err
}

// SwitchSessionOrg points a session at another org the user belongs to.
func (s *Store) SwitchSessionOrg(ctx context.Context, token string, userID, orgID int64) error {
	hash := sha256.Sum256([]byte(token))
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships WHERE user_id = ? AND org_id = ?`, userID, orgID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if err := affectedOne(tx.ExecContext(ctx, `UPDATE sessions SET org_id = ? WHERE token_hash = ? AND user_id = ?`, orgID, hash[:], userID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET last_org_id = ? WHERE id = ?`, orgID, userID)
		return err
	})
}

// DeleteSession ends a session (logout).
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash[:])
	return err
}

// DeleteUserSessions ends every session of a user except keep (a token,
// or "" to end them all).
func (s *Store) DeleteUserSessions(ctx context.Context, userID int64, keep string) error {
	hash := sha256.Sum256([]byte(keep))
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, hash[:])
	return err
}

// DeleteExpiredSessions removes old sessions; run it periodically.
func (s *Store) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix())
	return err
}
