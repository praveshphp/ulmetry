package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/ratelimit"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Self-hosted licences, two sides:
//   - on a self-hosted server (Deps.Guard): Admin → Licence, where the
//     super-admin pastes a key and sees what it allows;
//   - on app.aivapour.com (Deps.Issuer): owners get a free key or buy hosts
//     under Settings → Self-hosted, self-hosted servers check in, and the
//     super-admin manages the offer, licences and installs.

// checkinIP limits check-ins per client IP (servers check in daily and
// retry hourly; this leaves room for many servers behind one address).
var checkinIP = ratelimit.New(60, time.Minute)

func (a *API) registerLicenses(mux *http.ServeMux) {
	// Self-hosted server side (404 on app.aivapour.com).
	mux.Handle("GET /api/v1/super/license", a.requireSuper(a.guardOnly(a.licenseStatus)))
	mux.Handle("PUT /api/v1/super/license", a.requireSuper(a.guardOnly(a.licenseSetKey)))
	mux.Handle("POST /api/v1/super/license/checkin", a.requireSuper(a.guardOnly(a.licenseCheckinNow)))
	// app.aivapour.com side (404 where no signing key is set).
	mux.HandleFunc("POST /api/v1/license/checkin", a.issuerOnly(a.licenseCheckin))
	mux.Handle("GET /api/v1/selfhost", a.requireOwner(a.issuerOnly(a.selfHost)))
	mux.Handle("POST /api/v1/selfhost/free", a.requireOwner(a.issuerOnly(a.selfHostFree)))
	mux.Handle("POST /api/v1/selfhost/checkout", a.requireOwner(a.issuerOnly(a.selfHostCheckout)))
	mux.Handle("GET /api/v1/super/selfhost", a.requireSuper(a.issuerOnly(a.superSelfHost)))
	mux.Handle("PUT /api/v1/super/selfhost/offer", a.requireSuper(a.issuerOnly(a.superSelfHostOffer)))
	mux.Handle("POST /api/v1/super/selfhost/licenses", a.requireSuper(a.issuerOnly(a.superCreateLicense)))
	mux.Handle("PATCH /api/v1/super/selfhost/licenses/{id}", a.requireSuper(a.issuerOnly(a.superEditLicense)))
	mux.Handle("GET /api/v1/super/selfhost/licenses/{id}/key", a.requireSuper(a.issuerOnly(a.superLicenseKey)))
}

// guardOnly and issuerOnly answer 404 on servers without that side.
func (a *API) guardOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.Guard == nil {
			writeError(w, http.StatusNotFound, "licences are not used on this server")
			return
		}
		next(w, r)
	}
}

func (a *API) issuerOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.Issuer.Enabled() {
			writeError(w, http.StatusNotFound, "this server does not issue licence keys")
			return
		}
		next(w, r)
	}
}

// ---- Self-hosted server ----

func (a *API) licenseStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.Guard.Status(r.Context()))
}

func (a *API) licenseSetKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key string `json:"key"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := a.Guard.SetKey(r.Context(), req.Key); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.log.Info("licence key changed", "by", sessionFrom(r.Context()).UserID, "removed", strings.TrimSpace(req.Key) == "")
	writeJSON(w, http.StatusOK, a.Guard.Status(r.Context()))
}

func (a *API) licenseCheckinNow(w http.ResponseWriter, r *http.Request) {
	if err := a.Guard.Checkin(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, "could not reach the licence server: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.Guard.Status(r.Context()))
}

// ---- app.aivapour.com: check-ins ----

func (a *API) licenseCheckin(w http.ResponseWriter, r *http.Request) {
	if !checkinIP.Allow(a.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many check-ins from this address")
		return
	}
	var req license.CheckinRequest
	if !decodeJSONMax(w, r, &req, 8<<10) {
		return
	}
	resp, err := a.Issuer.Checkin(r.Context(), req)
	if err != nil {
		if err.Error() == "bad install_id" {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---- app.aivapour.com: owners ----

// licenseJSON is a licence with its key (for its owner or the super-admin).
type licenseJSON struct {
	sqlstore.License
	Key string `json:"key"`
}

func (a *API) withKey(l sqlstore.License) (licenseJSON, error) {
	key, err := a.Issuer.Key(l)
	return licenseJSON{License: l, Key: key}, err
}

// selfHost: the offer and the org's licences (its own one and any issued
// to it by hand), with keys.
func (a *API) selfHost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := sessionFrom(ctx)
	offer, err := a.Issuer.Offer(ctx)
	if err != nil {
		a.serverError(w, err)
		return
	}
	list, err := a.store.ListLicenses(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := []licenseJSON{}
	for _, l := range list {
		lj, err := a.withKey(l)
		if err != nil {
			a.serverError(w, err)
			return
		}
		out = append(out, lj)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"offer": offer, "licenses": out, "billing_enabled": a.Billing.Enabled(),
		"server": a.baseURL(r),
	})
}

// selfHostFree gets the org's free key (or returns its existing licence).
func (a *API) selfHostFree(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := sessionFrom(ctx)
	org, err := a.store.GetOrg(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	u, err := a.store.GetUser(ctx, sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	_, existed := a.store.OrgLicense(ctx, org.ID)
	l, err := a.Issuer.FreeLicense(ctx, org, u.Email)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	lj, err := a.withKey(l)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if errors.Is(existed, sqlstore.ErrNotFound) {
		a.log.Info("free self-hosted licence issued", "license_id", l.ID, "org_id", org.ID)
		a.mailKey(u.Email, lj)
	}
	writeJSON(w, http.StatusOK, lj)
}

// mailKey emails a new key to its owner (when email is set up).
func (a *API) mailKey(to string, l licenseJSON) {
	if a.Mail == nil {
		return
	}
	body := fmt.Sprintf("Here is your Ulmetry self-hosted licence key (%d host(s), %s):\n\n%s\n\n"+
		"Paste it into Admin → Licence on your Ulmetry server. The server checks in once a day and picks up renewals by itself.\n",
		l.Hosts, l.Kind, l.Key)
	if err := a.Mail(to, "Your Ulmetry licence key", body); err != nil {
		a.log.Warn("send licence email", "err", err)
	}
}

func (a *API) selfHostCheckout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hosts    int    `json:"hosts"`
		Interval string `json:"interval"` // month or year
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	sess := sessionFrom(ctx)
	org, err := a.store.GetOrg(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	u, err := a.store.GetUser(ctx, sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	base := a.baseURL(r)
	url, err := a.Billing.LicenseCheckout(ctx, org, u.Email, req.Hosts, req.Interval, base+"/settings/selfhost?checkout=done", base+"/settings/selfhost")
	if err != nil {
		a.billingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}

// ---- app.aivapour.com: super-admin ----

func (a *API) superSelfHost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	offer, err := a.Issuer.Offer(ctx)
	if err != nil {
		a.serverError(w, err)
		return
	}
	licenses, err := a.store.ListLicenses(ctx, 0)
	if err != nil {
		a.serverError(w, err)
		return
	}
	installs, err := a.store.ListInstalls(ctx)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"offer": offer, "licenses": licenses, "installs": installs,
		"billing_enabled": a.Billing.Enabled()})
}

func (a *API) superSelfHostOffer(w http.ResponseWriter, r *http.Request) {
	var o license.Offer
	if !decodeJSON(w, r, &o) {
		return
	}
	if err := a.Issuer.SaveOffer(r.Context(), o); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.log.Info("self-hosted offer changed", "by", sessionFrom(r.Context()).UserID, "free", o.FreeEnabled, "free_hosts", o.FreeHosts)
	writeJSON(w, http.StatusOK, o)
}

// licenseEdit is the super-admin's form for a licence.
type licenseEdit struct {
	OrgID    int64  `json:"org_id"`
	Customer string `json:"customer"`
	Email    string `json:"email"`
	Hosts    *int   `json:"hosts"`
	Expires  string `json:"expires"` // YYYY-MM-DD (valid to the end of that day, UTC)
	Note     string `json:"note"`
	Revoke   *bool  `json:"revoke"` // true = revoke, false = restore
}

func parseExpiry(s string) (time.Time, error) {
	d, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, errors.New("expiry must be a date like 2027-12-31")
	}
	return d.Add(24*time.Hour - time.Second), nil
}

// superCreateLicense issues a key by hand (any host count and expiry,
// e.g. for a customer paying by bank transfer, or free for a partner).
func (a *API) superCreateLicense(w http.ResponseWriter, r *http.Request) {
	var req licenseEdit
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	exp, err := parseExpiry(req.Expires)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	hosts := 0
	if req.Hosts != nil {
		hosts = *req.Hosts
	}
	switch {
	case hosts < 1 || hosts > 100000:
		writeError(w, http.StatusBadRequest, "hosts must be 1–100,000")
		return
	case !exp.After(a.now()):
		writeError(w, http.StatusBadRequest, "the expiry must be in the future")
		return
	case strings.TrimSpace(req.Customer) == "":
		writeError(w, http.StatusBadRequest, "customer name is required")
		return
	}
	if req.OrgID > 0 {
		if _, err := a.store.GetOrg(ctx, req.OrgID); err != nil {
			a.notFoundOr(w, err, "organisation")
			return
		}
	}
	l, err := a.store.CreateLicense(ctx, sqlstore.License{OrgID: req.OrgID, Customer: req.Customer, Email: req.Email,
		Kind: license.KindManual, Hosts: hosts, ExpiresAt: exp, Note: strings.TrimSpace(req.Note)})
	if err != nil {
		a.serverError(w, err)
		return
	}
	lj, err := a.withKey(l)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.log.Info("licence issued by hand", "license_id", l.ID, "hosts", hosts, "by", sessionFrom(ctx).UserID)
	writeJSON(w, http.StatusCreated, lj)
}

// superEditLicense changes hosts, expiry or note, or revokes/restores.
func (a *API) superEditLicense(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var req licenseEdit
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	l, err := a.store.GetLicense(ctx, id)
	if err != nil {
		a.notFoundOr(w, err, "licence")
		return
	}
	if req.Hosts != nil {
		if *req.Hosts < 0 || *req.Hosts > 100000 {
			writeError(w, http.StatusBadRequest, "hosts must be 0–100,000")
			return
		}
		l.Hosts = *req.Hosts
	}
	if req.Expires != "" {
		if l.ExpiresAt, err = parseExpiry(req.Expires); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.Customer != "" {
		l.Customer = req.Customer
	}
	if req.Email != "" {
		l.Email = req.Email
	}
	l.Note = strings.TrimSpace(req.Note)
	if req.Revoke != nil {
		if *req.Revoke {
			l.Status = sqlstore.LicenseRevoked
		} else if l.Status == sqlstore.LicenseRevoked {
			l.Status = sqlstore.LicenseActive
		}
	}
	if l, err = a.store.UpdateLicense(ctx, l); err != nil {
		a.serverError(w, err)
		return
	}
	a.log.Info("licence changed", "license_id", l.ID, "status", l.Status, "hosts", l.Hosts, "by", sessionFrom(ctx).UserID)
	lj, err := a.withKey(l)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, lj)
}

func (a *API) superLicenseKey(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	l, err := a.store.GetLicense(r.Context(), id)
	if err != nil {
		a.notFoundOr(w, err, "licence")
		return
	}
	lj, err := a.withKey(l)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, lj)
}

// paidLicense reports whether an org still pays for a licence through
// Stripe (it can't be deleted then).
func (a *API) paidLicense(ctx context.Context, orgID int64) bool {
	l, err := a.store.OrgLicense(ctx, orgID)
	return err == nil && l.StripeSubscription != "" && l.Status != sqlstore.LicenseRevoked
}
