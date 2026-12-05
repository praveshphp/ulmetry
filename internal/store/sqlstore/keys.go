package sqlstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"time"
)

// Key kinds.
const (
	KindIngest = "ingest" // write-only: agents and OTLP
	KindRead   = "read"   // read-only API access (Authorization: Bearer)
)

// keyPrefix starts every API key, so leaked keys are easy to grep for.
const keyPrefix = "ulm_"

// APIKey is a key's metadata. The plaintext key is never stored.
type APIKey struct {
	ID         int64
	OrgID      int64
	Name       string
	Kind       string
	Hash       [32]byte
	Prefix     string
	CreatedAt  time.Time
	LastUsedAt time.Time
}

// HashKey returns the SHA-256 of a plaintext key. A key is 256 random bits,
// so a fast hash is safe here (no dictionary to brute-force), and lookups
// stay a cheap map access on the ingest hot path.
func HashKey(plaintext string) [32]byte {
	return sha256.Sum256([]byte(plaintext))
}

// CreateAPIKey makes a new random key for org and returns the plaintext,
// which the caller must show once: it cannot be recovered later.
func (s *Store) CreateAPIKey(ctx context.Context, orgID int64, name, kind string) (string, APIKey, error) {
	if kind != KindIngest && kind != KindRead {
		return "", APIKey{}, fmt.Errorf("unknown key kind %q", kind)
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", APIKey{}, err
	}
	plaintext := keyPrefix + base64.RawURLEncoding.EncodeToString(secret[:])
	k := APIKey{
		OrgID:     orgID,
		Name:      name,
		Kind:      kind,
		Hash:      HashKey(plaintext),
		Prefix:    plaintext[:len(keyPrefix)+6],
		CreatedAt: time.Now().Truncate(time.Second),
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO api_keys (org_id, name, kind, key_hash, prefix, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		k.OrgID, k.Name, k.Kind, k.Hash[:], k.Prefix, k.CreatedAt.Unix())
	if err != nil {
		return "", k, fmt.Errorf("create api key: %w", err)
	}
	k.ID, err = res.LastInsertId()
	return plaintext, k, err
}

// ActiveKeys returns every non-revoked key of every org. The ingest server
// loads them into an in-memory map at start and refreshes it periodically.
func (s *Store) ActiveKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, org_id, name, kind, key_hash, prefix, created_at, last_used_at
		 FROM api_keys WHERE revoked_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		var hash []byte
		var created int64
		var lastUsed sql.NullInt64
		if err := rows.Scan(&k.ID, &k.OrgID, &k.Name, &k.Kind, &hash, &k.Prefix, &created, &lastUsed); err != nil {
			return nil, err
		}
		copy(k.Hash[:], hash)
		k.CreatedAt = time.Unix(created, 0)
		k.LastUsedAt = nullTime(lastUsed)
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAPIKey disables a key of org. Returns ErrNotFound if org has no
// such active key.
func (s *Store) RevokeAPIKey(ctx context.Context, orgID, keyID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE api_keys SET revoked_at = ? WHERE id = ? AND org_id = ? AND revoked_at IS NULL`,
		time.Now().Unix(), keyID, orgID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchKeys records last-used times for many keys in one transaction. The
// ingest path collects them in memory and calls this about once a minute.
func (s *Store) TouchKeys(ctx context.Context, lastUsed map[int64]time.Time) error {
	if len(lastUsed) == 0 {
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for id, t := range lastUsed {
			if _, err := stmt.ExecContext(ctx, t.Unix(), id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListAPIKeys returns an org's active keys, newest first.
func (s *Store) ListAPIKeys(ctx context.Context, orgID int64) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, org_id, name, kind, prefix, created_at, last_used_at
		 FROM api_keys WHERE org_id = ? AND revoked_at IS NULL ORDER BY id DESC`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		var created int64
		var lastUsed sql.NullInt64
		if err := rows.Scan(&k.ID, &k.OrgID, &k.Name, &k.Kind, &k.Prefix, &created, &lastUsed); err != nil {
			return nil, err
		}
		k.CreatedAt = time.Unix(created, 0)
		k.LastUsedAt = nullTime(lastUsed)
		out = append(out, k)
	}
	return out, rows.Err()
}
