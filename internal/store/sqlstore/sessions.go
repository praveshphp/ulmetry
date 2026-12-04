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

// Session is a logged-in dashboard user. The cookie holds a random token;
// only its SHA-256 is stored, so a leaked database can't be replayed.
type Session struct {
	UserID    int64
	OrgID     int64
	ExpiresAt time.Time
}

// CreateSession starts a session for user and returns the cookie token.
func (s *Store) CreateSession(ctx context.Context, u User, ttl time.Duration) (string, Session, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	now := time.Now()
	sess := Session{UserID: u.ID, OrgID: u.OrgID, ExpiresAt: now.Add(ttl).Truncate(time.Second)}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, org_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		hash[:], sess.UserID, sess.OrgID, now.Unix(), sess.ExpiresAt.Unix())
	return token, sess, err
}

// LookupSession returns the live session for token, or ErrNotFound.
func (s *Store) LookupSession(ctx context.Context, token string) (Session, error) {
	hash := sha256.Sum256([]byte(token))
	var sess Session
	var exp int64
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, org_id, expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		hash[:], time.Now().Unix()).Scan(&sess.UserID, &sess.OrgID, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return sess, ErrNotFound
	}
	sess.ExpiresAt = time.Unix(exp, 0)
	return sess, err
}

// DeleteSession ends a session (logout).
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash[:])
	return err
}

// DeleteExpiredSessions removes old sessions; run it periodically.
func (s *Store) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix())
	return err
}
