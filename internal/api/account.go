package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/totp"
)

// recoveryCodes is how many one-time recovery codes a user gets.
const recoveryCodes = 10

func (a *API) registerAccount(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/account/password", a.requireLogin(a.changePassword))
	mux.Handle("POST /api/v1/account/2fa/setup", a.requireLogin(a.setup2FA))
	mux.Handle("POST /api/v1/account/2fa/enable", a.requireLogin(a.enable2FA))
	mux.Handle("POST /api/v1/account/2fa/disable", a.requireLogin(a.disable2FA))
	mux.Handle("POST /api/v1/account/2fa/recovery-codes", a.requireLogin(a.newRecoveryCodes))
	mux.Handle("GET /api/v1/account/2fa", a.requireLogin(a.status2FA))
}

type passwordChange struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// changePassword sets a new password; every other session of the user
// ends, and this one is replaced by a fresh session.
func (a *API) changePassword(w http.ResponseWriter, r *http.Request) {
	var req passwordChange
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if !a.checkPassword(w, r, sess.UserID, req.Current) {
		return
	}
	if err := a.store.SetPassword(r.Context(), sess.UserID, req.New); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.sessions.Clear()
	if _, ok := a.startSession(w, r, sess.UserID, sess.OrgID); ok {
		w.WriteHeader(http.StatusNoContent)
	}
}

// checkPassword confirms the user's password for a sensitive change,
// rate-limited like logins.
func (a *API) checkPassword(w http.ResponseWriter, r *http.Request, userID int64, password string) bool {
	if !a.loginIP.Allow(a.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts: wait a minute")
		return false
	}
	err := a.store.CheckPassword(r.Context(), userID, password)
	if errors.Is(err, sqlstore.ErrBadCredentials) {
		writeError(w, http.StatusForbidden, "wrong password")
		return false
	}
	if err != nil {
		a.serverError(w, err)
		return false
	}
	return true
}

func (a *API) status2FA(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	left, err := a.store.RecoveryCodesLeft(r.Context(), sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": sess.TwoFactor, "recovery_codes_left": left})
}

type passwordOnly struct {
	Password string `json:"password"`
}

// setup2FA starts setting up 2FA: a new secret (stored encrypted, not yet
// active) and the QR code for the authenticator app.
func (a *API) setup2FA(w http.ResponseWriter, r *http.Request) {
	var req passwordOnly
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if !a.checkPassword(w, r, sess.UserID, req.Password) {
		return
	}
	u, err := a.store.GetUser(r.Context(), sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	secret, err := totp.NewSecret()
	if err != nil {
		a.serverError(w, err)
		return
	}
	if err := a.store.SetPendingTOTP(r.Context(), u.ID, a.Secrets.Seal([]byte(secret))); err != nil {
		a.serverError(w, err)
		return
	}
	link := totp.URL("Ulmetry", u.Email, secret)
	png, err := qrcode.Encode(link, qrcode.Medium, 256)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"secret":      secret, // for typing in when the QR code can't be scanned
		"otpauth_url": link,
		"qr":          "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
	})
}

type codeOnly struct {
	Code string `json:"code"`
}

// enable2FA activates the pending secret once the user proves their app
// produces the right code, and returns the recovery codes (shown once).
func (a *API) enable2FA(w http.ResponseWriter, r *http.Request) {
	var req codeOnly
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	enc, err := a.store.PendingTOTP(r.Context(), sess.UserID)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "start the setup first")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	secret, err := a.Secrets.Open(enc)
	if err != nil {
		a.serverError(w, err)
		return
	}
	step, ok := totp.Verify(string(secret), req.Code, a.now())
	if !ok {
		writeError(w, http.StatusBadRequest, "wrong code: check the time on your phone and try the newest code")
		return
	}
	a.markStepUsed(sess.UserID, step)
	codes, hashes := makeRecoveryCodes()
	if err := a.store.EnableTOTP(r.Context(), sess.UserID, enc, hashes); err != nil {
		a.serverError(w, err)
		return
	}
	a.sessions.Clear()
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "recovery_codes": codes})
}

type disableRequest struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

func (a *API) disable2FA(w http.ResponseWriter, r *http.Request) {
	var req disableRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if !a.checkPassword(w, r, sess.UserID, req.Password) {
		return
	}
	ok, err := a.checkSecondFactor(r.Context(), sess.UserID, req.Code)
	if err != nil && !errors.Is(err, errNo2FA) {
		a.serverError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusForbidden, "wrong code")
		return
	}
	if err := a.store.DisableTOTP(r.Context(), sess.UserID); err != nil {
		a.serverError(w, err)
		return
	}
	a.sessions.Clear()
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
}

func (a *API) newRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	var req passwordOnly
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if !a.checkPassword(w, r, sess.UserID, req.Password) {
		return
	}
	enc, err := a.store.TOTP(r.Context(), sess.UserID)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "two-factor login is not on")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	codes, hashes := makeRecoveryCodes()
	if err := a.store.EnableTOTP(r.Context(), sess.UserID, enc, hashes); err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
}

// checkSecondFactor accepts a current TOTP code (once) or an unused
// recovery code.
func (a *API) checkSecondFactor(ctx context.Context, userID int64, code string) (bool, error) {
	enc, err := a.store.TOTP(ctx, userID)
	if errors.Is(err, sqlstore.ErrNotFound) {
		return false, errNo2FA
	}
	if err != nil {
		return false, err
	}
	code = strings.TrimSpace(code)
	if len(strings.ReplaceAll(code, " ", "")) == 6 {
		secret, err := a.Secrets.Open(enc)
		if err != nil {
			return false, err
		}
		step, ok := totp.Verify(string(secret), code, a.now())
		if !ok || !a.markStepUsed(userID, step) {
			return false, nil
		}
		return true, nil
	}
	ok, left, err := a.store.UseRecoveryCode(ctx, userID, hashRecovery(code))
	if ok {
		a.log.Info("recovery code used", "user_id", userID, "left", left)
	}
	return ok, err
}

// markStepUsed records the TOTP step a user just used; it reports false if
// that step (or a later one) was already used, so a code seen by someone
// looking over a shoulder can't be replayed.
func (a *API) markStepUsed(userID int64, step uint64) bool {
	a.totpMu.Lock()
	defer a.totpMu.Unlock()
	if last, ok := a.totpUsed[userID]; ok && step <= last {
		return false
	}
	a.totpUsed[userID] = step
	return true
}

// makeRecoveryCodes returns codes like "a1b2c-3d4e5" and their hashes.
func makeRecoveryCodes() (codes, hashes []string) {
	for i := 0; i < recoveryCodes; i++ {
		var raw [5]byte
		rand.Read(raw[:])
		h := hex.EncodeToString(raw[:])
		code := h[:5] + "-" + h[5:]
		codes = append(codes, code)
		hashes = append(hashes, hashRecovery(code))
	}
	return codes, hashes
}

// hashRecovery normalises a recovery code (case, dashes, spaces) and
// hashes it. The codes carry 40 random bits and only work after the
// password, so a fast hash is enough.
func hashRecovery(code string) string {
	code = strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}
