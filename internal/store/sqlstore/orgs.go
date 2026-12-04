package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Org is a tenant. Every other record belongs to exactly one org.
type Org struct {
	ID        int64
	Name      string
	Slug      string
	CreatedAt time.Time
}

// User can log in to the dashboard of one org.
type User struct {
	ID        int64
	OrgID     int64
	Email     string
	Role      string
	CreatedAt time.Time
}

// ErrBadCredentials is returned by Authenticate for an unknown email or a
// wrong password (deliberately the same error for both).
var ErrBadCredentials = errors.New("invalid email or password")

// CreateOrg inserts a new org.
func (s *Store) CreateOrg(ctx context.Context, name, slug string) (Org, error) {
	o := Org{Name: name, Slug: slug, CreatedAt: time.Now().Truncate(time.Second)}
	res, err := s.db.ExecContext(ctx, `INSERT INTO orgs (name, slug, created_at) VALUES (?, ?, ?)`,
		o.Name, o.Slug, o.CreatedAt.Unix())
	if err != nil {
		return o, fmt.Errorf("create org: %w", err)
	}
	o.ID, err = res.LastInsertId()
	return o, err
}

// GetOrg returns one org.
func (s *Store) GetOrg(ctx context.Context, id int64) (Org, error) {
	var o Org
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, slug, created_at FROM orgs WHERE id = ?`, id).
		Scan(&o.ID, &o.Name, &o.Slug, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	o.CreatedAt = time.Unix(created, 0)
	return o, err
}

// CountOrgs returns how many orgs exist (used to detect a fresh install).
func (s *Store) CountOrgs(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orgs`).Scan(&n)
	return n, err
}

// CreateUser adds a user to an org. The password is stored as a bcrypt hash.
func (s *Store) CreateUser(ctx context.Context, orgID int64, email, password, role string) (User, error) {
	email = strings.TrimSpace(email)
	if email == "" || !strings.Contains(email, "@") {
		return User{}, fmt.Errorf("invalid email %q", email)
	}
	if len(password) < 8 {
		return User{}, errors.New("password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	u := User{OrgID: orgID, Email: email, Role: role, CreatedAt: time.Now().Truncate(time.Second)}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (org_id, email, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
		orgID, email, string(hash), role, u.CreatedAt.Unix())
	if err != nil {
		return u, fmt.Errorf("create user: %w", err)
	}
	u.ID, err = res.LastInsertId()
	return u, err
}

// Authenticate checks an email + password and returns the user.
func (s *Store) Authenticate(ctx context.Context, email, password string) (User, error) {
	var u User
	var hash string
	var created int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, org_id, email, role, created_at, password_hash FROM users WHERE email = ?`,
		strings.TrimSpace(email)).Scan(&u.ID, &u.OrgID, &u.Email, &u.Role, &created, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		// Compare against a dummy hash anyway so an unknown email takes as
		// long as a wrong password (no timing hint about which emails exist).
		bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return User{}, ErrBadCredentials
	}
	if err != nil {
		return User{}, err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return User{}, ErrBadCredentials
	}
	u.CreatedAt = time.Unix(created, 0)
	return u, nil
}

// GetUser returns one user of an org.
func (s *Store) GetUser(ctx context.Context, orgID, userID int64) (User, error) {
	var u User
	var created int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, org_id, email, role, created_at FROM users WHERE id = ? AND org_id = ?`,
		userID, orgID).Scan(&u.ID, &u.OrgID, &u.Email, &u.Role, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	u.CreatedAt = time.Unix(created, 0)
	return u, err
}

// dummyHash is a bcrypt hash of a random string, used for timing safety.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("ulmetry-dummy-password"), bcrypt.DefaultCost)
