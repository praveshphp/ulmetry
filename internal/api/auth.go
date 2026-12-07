package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Link lifetimes.
const (
	verifyTTL = 48 * time.Hour
	resetTTL  = time.Hour
	inviteTTL = 7 * 24 * time.Hour
)

func (a *API) registerAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/config", a.authConfig)
	mux.HandleFunc("POST /api/v1/auth/login", a.login)
	mux.HandleFunc("POST /api/v1/auth/2fa", a.loginSecondStep)
	mux.HandleFunc("POST /api/v1/auth/logout", a.logout)
	mux.Handle("GET /api/v1/auth/me", a.requireLogin(a.me))
	mux.Handle("POST /api/v1/auth/switch", a.requireLogin(a.switchOrg))
	mux.HandleFunc("POST /api/v1/auth/signup", a.signup)
	mux.HandleFunc("POST /api/v1/auth/verify", a.verifyEmail)
	mux.HandleFunc("POST /api/v1/auth/resend-verification", a.resendVerification)
	mux.HandleFunc("POST /api/v1/auth/forgot", a.forgotPassword)
	mux.HandleFunc("POST /api/v1/auth/reset", a.resetPassword)
}

// authConfig tells the login page what to offer (no auth needed).
func (a *API) authConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"signup": a.Signup, "email": a.Mail != nil})
}

// requireVerified: email verification only applies when the server can
// send email; without SMTP nobody could ever confirm an address.
func (a *API) requireVerified() bool { return a.Mail != nil }

// startSession creates a session and sets the cookie.
func (a *API) startSession(w http.ResponseWriter, r *http.Request, userID, orgID int64) (sqlstore.Session, bool) {
	token, err := a.store.CreateSession(r.Context(), userID, orgID, sessionTTL)
	if err != nil {
		a.serverError(w, err)
		return sqlstore.Session{}, false
	}
	sess, err := a.store.LookupSession(r.Context(), token)
	if err != nil {
		a.serverError(w, err)
		return sess, false
	}
	a.setCookie(w, token, sess.ExpiresAt)
	return sess, true
}

func (a *API) setCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true, // not readable from JavaScript
		Secure:   a.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

// pickOrg chooses the org to open at login: the last one used, else the
// first membership, else none (0).
func (a *API) pickOrg(ctx context.Context, u sqlstore.User) (int64, error) {
	ms, err := a.store.Memberships(ctx, u.ID)
	if err != nil || len(ms) == 0 {
		return 0, err
	}
	for _, m := range ms {
		if m.Org.ID == u.LastOrgID {
			return m.Org.ID, nil
		}
	}
	return ms[0].Org.ID, nil
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	ip := a.clientIP(r)
	// Two buckets: one per IP (many accounts from one place) and one per
	// account (one account from many places).
	if !a.loginIP.Allow(ip) || !a.loginEmail.Allow(email) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "too many login attempts: wait a minute and try again")
		return
	}
	u, err := a.store.Authenticate(r.Context(), email, req.Password)
	if errors.Is(err, sqlstore.ErrBadCredentials) {
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.loginEmail.Reset(email)
	if !u.EmailVerified && a.requireVerified() {
		writeErrorCode(w, http.StatusForbidden, "unverified", "confirm your email address first: we sent you a link")
		return
	}
	if u.TwoFactor {
		// The password was right; the session waits for the code.
		writeJSON(w, http.StatusOK, map[string]any{"two_factor": true, "ticket": a.tickets.issue(u.ID)})
		return
	}
	a.finishLogin(w, r, u)
}

func (a *API) finishLogin(w http.ResponseWriter, r *http.Request, u sqlstore.User) {
	orgID, err := a.pickOrg(r.Context(), u)
	if err != nil {
		a.serverError(w, err)
		return
	}
	sess, ok := a.startSession(w, r, u.ID, orgID)
	if !ok {
		return
	}
	a.writeMe(w, r.Context(), sess)
}

type secondStepRequest struct {
	Ticket string `json:"ticket"`
	Code   string `json:"code"` // 6-digit code, or a recovery code
}

// loginSecondStep finishes a login with a 2FA code.
func (a *API) loginSecondStep(w http.ResponseWriter, r *http.Request) {
	var req secondStepRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	userID, ok := a.tickets.attempt(req.Ticket)
	if !ok {
		writeError(w, http.StatusUnauthorized, "the login step expired or had too many wrong codes: log in again")
		return
	}
	valid, err := a.checkSecondFactor(r.Context(), userID, req.Code)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if !valid {
		writeError(w, http.StatusUnauthorized, "wrong code")
		return
	}
	a.tickets.done(req.Ticket)
	u, err := a.store.GetUser(r.Context(), userID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.finishLogin(w, r, u)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if token := sessionToken(r); token != "" {
		a.sessions.Forget(token)
		if err := a.store.DeleteSession(r.Context(), token); err != nil {
			a.log.Warn("delete session", "err", err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.SecureCookies})
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) switchOrg(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrgID int64 `json:"org_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	token := sessionToken(r)
	if err := a.store.SwitchSessionOrg(r.Context(), token, sess.UserID, req.OrgID); err != nil {
		a.notFoundOr(w, err, "organisation")
		return
	}
	a.sessions.Forget(token)
	sess, err := a.store.LookupSession(r.Context(), token)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.writeMe(w, r.Context(), sess)
}

// ---- Sign up and email verification ----

type signupRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	OrgName  string `json:"org_name"`
	Terms    bool   `json:"accept_terms"` // required once terms are published
	// Source is the sign-up link's ?ref= or ?utm_source= (Admin → Growth).
	Source string `json:"source"`
}

func (a *API) signup(w http.ResponseWriter, r *http.Request) {
	if a.Signup != SignupOpen {
		writeError(w, http.StatusForbidden, "sign-up is closed on this server: ask an administrator for an invite")
		return
	}
	var req signupRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !a.signupIP.Allow(a.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many sign-ups from your address: try again later")
		return
	}
	if reservedEmail(req.Email) {
		writeError(w, http.StatusBadRequest, "this email address can't be used")
		return
	}
	terms, ok := a.requireTerms(w, r, req.Terms)
	if !ok {
		return
	}
	if strings.TrimSpace(req.OrgName) == "" {
		req.OrgName = strings.SplitN(strings.TrimSpace(req.Email), "@", 2)[0] + "'s organisation"
	}
	verified := !a.requireVerified()
	u, org, err := a.store.Signup(r.Context(), sqlstore.NewUser{Email: req.Email, Password: req.Password, Verified: verified}, req.OrgName)
	if errors.Is(err, sqlstore.ErrExists) {
		// Saying so reveals that the address has an account; sign-up forms
		// generally accept that (login has no such hint).
		writeError(w, http.StatusConflict, "an account with this email already exists: log in or reset your password")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.recordTerms(r, u.ID, terms)
	if err := a.store.SetSignupSource(r.Context(), org.ID, signupSource(r, req.Source)); err != nil {
		a.log.Warn("record signup source", "org_id", org.ID, "err", err)
	}
	if a.Quota != nil {
		a.Quota.Reload(r.Context()) // the new org gets its plan's limits now
	}
	if !verified {
		if err := a.sendVerification(r, u); err != nil {
			a.log.Warn("send verification email", "err", err)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"verify": true, "email": u.Email})
		return
	}
	a.finishLogin(w, r, u)
}

func (a *API) sendVerification(r *http.Request, u sqlstore.User) error {
	token, err := a.store.CreateUserToken(r.Context(), u.ID, sqlstore.TokenVerify, verifyTTL)
	if err != nil {
		return err
	}
	link := a.baseURL(r) + "/verify#" + token
	return a.Mail(u.Email, "Confirm your Ulmetry account",
		"Welcome to Ulmetry.\n\nConfirm your email address to start using your account:\n\n"+link+
			"\n\nThe link works once, within 48 hours. If you didn't sign up, ignore this email.\n")
}

type tokenRequest struct {
	Token    string `json:"token"`
	Password string `json:"password,omitempty"`
}

func (a *API) verifyEmail(w http.ResponseWriter, r *http.Request) {
	var req tokenRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	userID, err := a.store.ConsumeUserToken(r.Context(), req.Token, sqlstore.TokenVerify)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "this link is invalid, used or expired: log in to get a new one")
		return
	}
	if err == nil {
		err = a.store.MarkEmailVerified(r.Context(), userID)
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.sessions.Clear()
	writeJSON(w, http.StatusOK, map[string]bool{"verified": true})
}

type emailRequest struct {
	Email string `json:"email"`
}

// resendVerification and forgotPassword answer 204 whether or not the
// account exists, so they can't be used to find out who has an account.
func (a *API) resendVerification(w http.ResponseWriter, r *http.Request) {
	var req emailRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if a.Mail == nil || !a.mailIP.Allow(a.clientIP(r)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if u, err := a.store.UserByEmail(r.Context(), req.Email); err == nil && !u.EmailVerified {
		if err := a.sendVerification(r, u); err != nil {
			a.log.Warn("send verification email", "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) forgotPassword(w http.ResponseWriter, r *http.Request) {
	var req emailRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if a.Mail == nil {
		writeError(w, http.StatusConflict, "this server can't send email: ask an administrator for a reset link")
		return
	}
	if !a.mailIP.Allow(a.clientIP(r)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if u, err := a.store.UserByEmail(r.Context(), req.Email); err == nil {
		link, err := a.resetLink(r, u.ID)
		if err == nil {
			err = a.Mail(u.Email, "Reset your Ulmetry password",
				"Someone (hopefully you) asked to reset your Ulmetry password. Choose a new one here:\n\n"+link+
					"\n\nThe link works once, within an hour. If you didn't ask, ignore this email: your password stays the same.\n")
		}
		if err != nil {
			a.log.Warn("send reset email", "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// resetLink makes a one-time password reset link (emailed, or handed to a
// super-admin when the server has no SMTP).
func (a *API) resetLink(r *http.Request, userID int64) (string, error) {
	token, err := a.store.CreateUserToken(r.Context(), userID, sqlstore.TokenReset, resetTTL)
	if err != nil {
		return "", err
	}
	return a.baseURL(r) + "/reset#" + token, nil
}

func (a *API) resetPassword(w http.ResponseWriter, r *http.Request) {
	var req tokenRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	userID, err := a.store.ConsumeUserToken(r.Context(), req.Token, sqlstore.TokenReset)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "this link is invalid, used or expired: ask for a new one")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	// SetPassword also ends every session of the user.
	if err := a.store.SetPassword(r.Context(), userID, req.Password); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Following the emailed link proves the address.
	a.store.MarkEmailVerified(r.Context(), userID)
	a.sessions.Clear()
	writeJSON(w, http.StatusOK, map[string]bool{"reset": true})
}

// ---- Pending 2FA logins ----

// ticket is a login that passed the password check and waits for its
// second factor. Tickets live in memory for 5 minutes and allow 5 tries.
type ticket struct {
	userID   int64
	expires  time.Time
	attempts int
}

type ticketStore struct {
	mu sync.Mutex
	m  map[string]*ticket
}

func (t *ticketStore) issue(userID int64) string {
	var raw [24]byte
	rand.Read(raw[:])
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, v := range t.m { // drop expired ones as we go
		if now.After(v.expires) {
			delete(t.m, k)
		}
	}
	t.m[id] = &ticket{userID: userID, expires: now.Add(5 * time.Minute)}
	return id
}

// attempt counts one try and returns the ticket's user.
func (t *ticketStore) attempt(id string) (int64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, ok := t.m[id]
	if !ok || time.Now().After(tk.expires) || tk.attempts >= 5 {
		delete(t.m, id)
		return 0, false
	}
	tk.attempts++
	return tk.userID, true
}

func (t *ticketStore) done(id string) {
	t.mu.Lock()
	delete(t.m, id)
	t.mu.Unlock()
}

// errNo2FA: the user has no 2FA switched on.
var errNo2FA = fmt.Errorf("two-factor login is not on")
