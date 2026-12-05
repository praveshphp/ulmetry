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

// Roles a user can have in an org (per membership).
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

// ValidRole reports whether role is one of the three roles.
func ValidRole(role string) bool {
	return role == RoleOwner || role == RoleAdmin || role == RoleViewer
}

// Org is a tenant. Every other record belongs to exactly one org.
type Org struct {
	ID          int64
	Name        string
	Slug        string
	CreatedAt   time.Time
	PlanID      int64     // 0 = the default plan
	TrialEndsAt time.Time // zero = no trial
	SuspendedAt time.Time // zero = active
	Suspended   string    // reason shown to the org's users
	Require2FA  bool      // members must use two-factor login
	Scrub       int       // what is scrubbed from logs and spans at ingest (internal/scrub flags)
}

// User is a login. Since milestone 7 a user can belong to several orgs,
// with a role in each (see Membership).
type User struct {
	ID            int64
	Email         string
	SuperAdmin    bool // manages the whole server (plans, orgs, backups)
	EmailVerified bool
	TwoFactor     bool  // TOTP is switched on
	LastOrgID     int64 // org opened at the last login or switch
	CreatedAt     time.Time
}

// ErrBadCredentials is returned by Authenticate for an unknown email or a
// wrong password (deliberately the same error for both).
var ErrBadCredentials = errors.New("invalid email or password")

// ErrExists is returned when creating something whose unique name (email,
// slug) is taken.
var ErrExists = errors.New("already exists")

const orgColumns = `id, name, slug, created_at, plan_id, trial_ends_at, suspended_at, suspended_reason, require_2fa, scrub`

// scanOrg reads one row selected with orgColumns.
func scanOrg(sc interface{ Scan(...any) error }) (Org, error) {
	var o Org
	var created, trial, susp int64
	err := sc.Scan(&o.ID, &o.Name, &o.Slug, &created, &o.PlanID, &trial, &susp, &o.Suspended, &o.Require2FA, &o.Scrub)
	o.CreatedAt = time.Unix(created, 0)
	o.TrialEndsAt = timeOrZero(trial)
	o.SuspendedAt = timeOrZero(susp)
	return o, err
}

// CreateOrg inserts a new org.
func (s *Store) CreateOrg(ctx context.Context, name, slug string) (Org, error) {
	return createOrg(ctx, s.db, name, slug)
}

// execer is what *sql.DB and *sql.Tx have in common, so helpers can run
// inside or outside a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func createOrg(ctx context.Context, db execer, name, slug string) (Org, error) {
	o := Org{Name: strings.TrimSpace(name), Slug: slug, CreatedAt: time.Now().Truncate(time.Second)}
	if o.Name == "" || len(o.Name) > 100 {
		return o, errors.New("organisation name must be 1–100 characters")
	}
	res, err := db.ExecContext(ctx, `INSERT INTO orgs (name, slug, created_at) VALUES (?, ?, ?)`,
		o.Name, o.Slug, o.CreatedAt.Unix())
	if isUnique(err) {
		return o, fmt.Errorf("organisation slug %q: %w", slug, ErrExists)
	}
	if err != nil {
		return o, fmt.Errorf("create org: %w", err)
	}
	o.ID, err = res.LastInsertId()
	return o, err
}

// isUnique reports whether err is a UNIQUE constraint violation.
func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// GetOrg returns one org.
func (s *Store) GetOrg(ctx context.Context, id int64) (Org, error) {
	o, err := scanOrg(s.db.QueryRowContext(ctx, `SELECT `+orgColumns+` FROM orgs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

// SlugTaken reports whether an org already uses slug.
func (s *Store) SlugTaken(ctx context.Context, slug string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orgs WHERE slug = ?`, slug).Scan(&n)
	return n > 0, err
}

// CountOrgs returns how many orgs exist (used to detect a fresh install).
func (s *Store) CountOrgs(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orgs`).Scan(&n)
	return n, err
}

// RenameOrg changes an org's display name.
func (s *Store) RenameOrg(ctx context.Context, orgID int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return errors.New("organisation name must be 1–100 characters")
	}
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET name = ? WHERE id = ?`, name, orgID))
}

// SetRequire2FA switches the "members must use two-factor login" rule.
func (s *Store) SetRequire2FA(ctx context.Context, orgID int64, on bool) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE orgs SET require_2fa = ? WHERE id = ?`, on, orgID))
}

// validatePassword applies the password rules.
func validatePassword(pw string) error {
	if len(pw) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	if len(pw) > 72 { // bcrypt ignores everything after 72 bytes
		return errors.New("password must be at most 72 characters")
	}
	return nil
}

// normEmail trims an email and checks its basic shape.
func normEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	at := strings.LastIndexByte(email, '@')
	if at < 1 || at == len(email)-1 || len(email) > 254 || strings.ContainsAny(email, " \t\r\n<>,;\"") {
		return "", fmt.Errorf("invalid email %q", email)
	}
	return email, nil
}

// NewUser describes a user to create.
type NewUser struct {
	Email      string
	Password   string
	Verified   bool // email address already confirmed
	SuperAdmin bool
}

// CreateUser adds a user who is already a member of org with role (the
// CLI and tests use it). The password is stored as a bcrypt hash.
func (s *Store) CreateUser(ctx context.Context, orgID int64, email, password, role string) (User, error) {
	var u User
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if u, err = insertUser(ctx, tx, NewUser{Email: email, Password: password, Verified: true}); err != nil {
			return err
		}
		if err := addMember(ctx, tx, orgID, u.ID, role); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET last_org_id = ? WHERE id = ?`, orgID, u.ID)
		return err
	})
	if err == nil {
		u.LastOrgID = orgID
	}
	return u, err
}

// CreateLogin adds a user without any membership.
func (s *Store) CreateLogin(ctx context.Context, nu NewUser) (User, error) {
	return insertUser(ctx, s.db, nu)
}

func insertUser(ctx context.Context, db execer, nu NewUser) (User, error) {
	email, err := normEmail(nu.Email)
	if err != nil {
		return User{}, err
	}
	if err := validatePassword(nu.Password); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(nu.Password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	u := User{Email: email, SuperAdmin: nu.SuperAdmin, EmailVerified: nu.Verified, CreatedAt: time.Now().Truncate(time.Second)}
	res, err := db.ExecContext(ctx,
		`INSERT INTO users (email, password_hash, super_admin, email_verified, created_at) VALUES (?, ?, ?, ?, ?)`,
		email, string(hash), nu.SuperAdmin, nu.Verified, u.CreatedAt.Unix())
	if isUnique(err) {
		return u, fmt.Errorf("an account with this email: %w", ErrExists)
	}
	if err != nil {
		return u, fmt.Errorf("create user: %w", err)
	}
	u.ID, err = res.LastInsertId()
	return u, err
}

const userColumns = `id, email, super_admin, email_verified, totp_secret IS NOT NULL, last_org_id, created_at`

func scanUser(sc interface{ Scan(...any) error }, extra ...any) (User, error) {
	var u User
	var created int64
	dest := append([]any{&u.ID, &u.Email, &u.SuperAdmin, &u.EmailVerified, &u.TwoFactor, &u.LastOrgID, &created}, extra...)
	err := sc.Scan(dest...)
	u.CreatedAt = time.Unix(created, 0)
	return u, err
}

// Authenticate checks an email + password and returns the user.
func (s *Store) Authenticate(ctx context.Context, email, password string) (User, error) {
	var hash string
	u, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+`, password_hash FROM users WHERE email = ?`, strings.TrimSpace(email)), &hash)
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
	return u, nil
}

// GetUser returns one user (any org).
func (s *Store) GetUser(ctx context.Context, userID int64) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// UserByEmail returns the user with email, or ErrNotFound.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ?`, strings.TrimSpace(email)))
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// SetPassword replaces a user's password and ends all their sessions.
func (s *Store) SetPassword(ctx context.Context, userID int64, password string) error {
	if err := validatePassword(password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := affectedOne(tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, string(hash), userID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
		return err
	})
}

// CheckPassword verifies the password of a known user (for changing the
// password or 2FA settings).
func (s *Store) CheckPassword(ctx context.Context, userID int64, password string) error {
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return ErrBadCredentials
	}
	return nil
}

// MarkEmailVerified records that the user confirmed their address.
func (s *Store) MarkEmailVerified(ctx context.Context, userID int64) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE users SET email_verified = 1 WHERE id = ?`, userID))
}

// SetSuperAdmin grants or removes server-wide admin rights.
func (s *Store) SetSuperAdmin(ctx context.Context, userID int64, on bool) error {
	return affectedOne(s.db.ExecContext(ctx, `UPDATE users SET super_admin = ? WHERE id = ?`, on, userID))
}

// CountSuperAdmins returns how many super-admins exist.
func (s *Store) CountSuperAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE super_admin = 1`).Scan(&n)
	return n, err
}

// dummyHash is a bcrypt hash of a random string, used for timing safety.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("ulmetry-dummy-password"), bcrypt.DefaultCost)
