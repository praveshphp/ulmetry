package api

// Milestone 9 (public launch): legal documents and terms acceptance,
// account and organisation deletion, the Free → trial switch, log
// scrubbing defaults, and uptime probes in other regions.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/scrub"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
	"github.com/praveshphp/ulmetry/internal/version"
)

// SettingTrialOffer is the settings key of the upgrade offer shown to orgs
// on a trial (banner and reminder emails), e.g. a promo code.
const SettingTrialOffer = "trial_offer"

// SettingDocsPublic ("1") opens the manual at /docs to everyone; otherwise
// only super-admins can read it.
const SettingDocsPublic = "docs_public"

// SettingOnboarding ("1") turns on the "connect your first server" emails
// to new sign-ups that haven't sent any data (internal/server/onboarding.go).
const SettingOnboarding = "onboarding_emails"

func (a *API) registerLaunch(mux *http.ServeMux) {
	// Public: legal documents (login, sign-up and status pages link them).
	mux.HandleFunc("GET /api/v1/legal", a.legalIndex)
	mux.HandleFunc("GET /api/v1/legal/{kind}", a.legalDoc)
	// Deleting your own account, or (owners) the open organisation.
	mux.Handle("DELETE /api/v1/account", a.requireLogin(a.deleteAccount))
	mux.Handle("DELETE /api/v1/org", a.requireOwner(a.deleteOwnOrg))
	// Super-admin.
	mux.Handle("GET /api/v1/super/legal/{kind}", a.requireSuper(a.superLegal))
	mux.Handle("PUT /api/v1/super/legal/{kind}", a.requireSuper(a.superPublishLegal))
	mux.Handle("GET /api/v1/super/settings", a.requireSuper(a.superSettings))
	mux.Handle("PUT /api/v1/super/settings", a.requireSuper(a.superSaveSettings))
	mux.Handle("POST /api/v1/super/plans/{id}/trial", a.requireSuper(a.superTrialSwitch))
	mux.Handle("GET /api/v1/super/probes", a.requireSuper(a.superProbes))
	mux.Handle("POST /api/v1/super/probes", a.requireSuper(a.superCreateProbe))
	mux.Handle("DELETE /api/v1/super/probes/{id}", a.requireSuper(a.superDeleteProbe))
	// Remote probes (probe token).
	mux.Handle("GET /api/v1/probe/checks", a.requireProbe(a.probeChecks))
	mux.Handle("POST /api/v1/probe/results", a.requireProbe(a.probeResults))
}

// ---- Legal documents and terms ----

// legalIndex returns the latest version of each published document, so
// pages know which links to show and whether sign-up needs the terms.
func (a *API) legalIndex(w http.ResponseWriter, r *http.Request) {
	v, err := a.store.LegalVersions(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) legalDoc(w http.ResponseWriter, r *http.Request) {
	d, err := a.store.LatestLegal(r.Context(), r.PathValue("kind"))
	if err != nil {
		a.notFoundOr(w, err, "document")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": d.Kind, "version": d.Version, "body": d.Body, "published_at": d.PublishedAt})
}

// requireTerms checks that a new login accepted the terms, when terms
// are published. It returns the version to record (0 = none published).
func (a *API) requireTerms(w http.ResponseWriter, r *http.Request, accepted bool) (int, bool) {
	v, err := a.store.LegalVersions(r.Context())
	if err != nil {
		a.serverError(w, err)
		return 0, false
	}
	if v["terms"] > 0 && !accepted {
		writeError(w, http.StatusBadRequest, "accept the terms of service to create an account")
		return 0, false
	}
	return v["terms"], true
}

// recordTerms stores which terms version a new login accepted.
func (a *API) recordTerms(r *http.Request, userID int64, version int) {
	if version == 0 {
		return
	}
	if err := a.store.AcceptTerms(r.Context(), userID, version); err != nil {
		a.log.Warn("record terms acceptance", "user_id", userID, "err", err)
	}
}

// superLegal returns the latest published version of a document, or a
// starter template when there is none yet.
func (a *API) superLegal(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !sqlstore.ValidLegalKind(kind) {
		writeError(w, http.StatusNotFound, "no such document")
		return
	}
	d, err := a.store.LatestLegal(r.Context(), kind)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"kind": kind, "version": 0, "body": legalTemplate(kind, a.baseURL(r)), "template": true})
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": d.Kind, "version": d.Version, "body": d.Body, "published_at": d.PublishedAt})
}

func (a *API) superPublishLegal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"`
	}
	if !decodeJSONMax(w, r, &req, 512<<10) {
		return
	}
	if strings.Contains(req.Body, templateMarker) {
		writeError(w, http.StatusBadRequest, "remove the \"Draft template\" note at the top once the text is final (and reviewed)")
		return
	}
	d, err := a.store.PublishLegal(r.Context(), r.PathValue("kind"), req.Body)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such document")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.log.Info("legal document published", "kind", d.Kind, "version", d.Version, "by", sessionFrom(r.Context()).UserID)
	writeJSON(w, http.StatusOK, map[string]any{"kind": d.Kind, "version": d.Version, "body": d.Body, "published_at": d.PublishedAt})
}

// ---- Deleting an account or an organisation ----

// deleteAccount deletes the caller's login, after checking the password.
// Orgs the caller is the only member of are deleted with it (data too);
// it refuses while one of those still has a subscription, or while the
// caller is the last owner of an org that has other members.
func (a *API) deleteAccount(w http.ResponseWriter, r *http.Request) {
	var req passwordOnly
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if !a.loginEmail.Allow(strconv.FormatInt(sess.UserID, 10)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts: wait a minute")
		return
	}
	if err := a.store.CheckPassword(r.Context(), sess.UserID, req.Password); err != nil {
		writeError(w, http.StatusForbidden, "wrong password")
		return
	}
	orgs, err := a.store.SoleMemberOrgs(r.Context(), sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	for _, id := range orgs {
		if !a.noSubscription(w, r.Context(), id) {
			return
		}
	}
	if err := a.store.DeleteUser(r.Context(), sess.UserID); err != nil {
		writeError(w, http.StatusConflict, err.Error()+" (make someone else an owner, or remove the other members first)")
		return
	}
	for _, id := range orgs {
		a.dropOrg(r.Context(), id)
	}
	a.sessions.Clear()
	a.log.Info("account deleted", "user_id", sess.UserID, "orgs_deleted", len(orgs))
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.SecureCookies, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

// deleteOwnOrg lets an owner delete the open org, with its data, after
// typing its slug and their password.
func (a *API) deleteOwnOrg(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirm  string `json:"confirm"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	o, err := a.store.GetOrg(r.Context(), sess.OrgID)
	if err != nil {
		a.notFoundOr(w, err, "organisation")
		return
	}
	if req.Confirm != o.Slug {
		writeError(w, http.StatusBadRequest, "type the organisation's slug ("+o.Slug+") to confirm")
		return
	}
	if !a.loginEmail.Allow(strconv.FormatInt(sess.UserID, 10)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts: wait a minute")
		return
	}
	if err := a.store.CheckPassword(r.Context(), sess.UserID, req.Password); err != nil {
		writeError(w, http.StatusForbidden, "wrong password")
		return
	}
	if !a.noSubscription(w, r.Context(), o.ID) {
		return
	}
	if err := a.store.DeleteOrg(r.Context(), o.ID); err != nil {
		a.serverError(w, err)
		return
	}
	a.dropOrg(r.Context(), o.ID)
	a.log.Info("organisation deleted by its owner", "org_id", o.ID, "slug", o.Slug, "by", sess.UserID)
	w.WriteHeader(http.StatusNoContent)
}

// noSubscription refuses (and answers) while an org still pays through
// Stripe: deleting it would leave a subscription running.
func (a *API) noSubscription(w http.ResponseWriter, ctx context.Context, orgID int64) bool {
	b, err := a.store.GetBilling(ctx, orgID)
	if err != nil && !errors.Is(err, sqlstore.ErrNotFound) {
		a.serverError(w, err)
		return false
	}
	if b.Subscription != "" {
		writeError(w, http.StatusConflict, "cancel the subscription under Settings → Billing first")
		return false
	}
	if a.Issuer.Enabled() && a.paidLicense(ctx, orgID) {
		writeError(w, http.StatusConflict, "cancel the self-hosted licence subscription under Settings → Self-hosted first")
		return false
	}
	return true
}

// dropOrg finishes deleting an org whose rows are gone (DeleteUser removes
// memberships, not orgs, so sole-member orgs are deleted here too).
func (a *API) dropOrg(ctx context.Context, orgID int64) {
	if err := a.store.DeleteOrg(ctx, orgID); err != nil && !errors.Is(err, sqlstore.ErrNotFound) {
		a.log.Warn("delete org", "org_id", orgID, "err", err)
	}
	a.sessions.Clear()
	if a.Keys != nil {
		a.Keys.Reload(ctx) // its keys stop working now
	}
	if a.Quota != nil {
		a.Quota.Reload(ctx)
	}
	if a.Uptime != nil {
		a.Uptime.Reload()
	}
	if a.DeleteOrgData != nil {
		if err := a.DeleteOrgData(orgID); err != nil {
			a.log.Warn("delete org data", "org_id", orgID, "err", err)
		}
	}
}

// ---- Server-wide launch settings ----

type launchSettings struct {
	DefaultScrub int    `json:"default_scrub"`     // scrub flags of new orgs
	TrialOffer   string `json:"trial_offer"`       // shown to orgs on a trial
	DocsPublic   bool   `json:"docs_public"`       // the manual at /docs is open to everyone
	Onboarding   bool   `json:"onboarding_emails"` // "connect your first server" emails
}

func (a *API) loadLaunchSettings(ctx context.Context) (launchSettings, error) {
	var s launchSettings
	v, err := a.store.Setting(ctx, sqlstore.SettingDefaultScrub)
	if err != nil {
		return s, err
	}
	s.DefaultScrub, _ = strconv.Atoi(v)
	s.TrialOffer, err = a.store.Setting(ctx, SettingTrialOffer)
	if err != nil {
		return s, err
	}
	v, err = a.store.Setting(ctx, SettingDocsPublic)
	s.DocsPublic = v == "1"
	if err != nil {
		return s, err
	}
	v, err = a.store.Setting(ctx, SettingOnboarding)
	s.Onboarding = v == "1"
	return s, err
}

func (a *API) superSettings(w http.ResponseWriter, r *http.Request) {
	s, err := a.loadLaunchSettings(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *API) superSaveSettings(w http.ResponseWriter, r *http.Request) {
	var req launchSettings
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.DefaultScrub < 0 || req.DefaultScrub > scrub.All {
		writeError(w, http.StatusBadRequest, "invalid scrub flags")
		return
	}
	req.TrialOffer = strings.TrimSpace(req.TrialOffer)
	if len(req.TrialOffer) > 300 {
		writeError(w, http.StatusBadRequest, "the offer can be at most 300 characters")
		return
	}
	// "0" (not "") records "nothing", so SaaS seeding doesn't turn it back on.
	if err := a.store.SetSetting(r.Context(), sqlstore.SettingDefaultScrub, strconv.Itoa(req.DefaultScrub)); err != nil {
		a.serverError(w, err)
		return
	}
	if err := a.store.SetSetting(r.Context(), SettingTrialOffer, req.TrialOffer); err != nil {
		a.serverError(w, err)
		return
	}
	docs := "0"
	if req.DocsPublic {
		docs = "1"
	}
	if err := a.store.SetSetting(r.Context(), SettingDocsPublic, docs); err != nil {
		a.serverError(w, err)
		return
	}
	onboarding := "0"
	if req.Onboarding {
		onboarding = "1"
	}
	if err := a.store.SetSetting(r.Context(), SettingOnboarding, onboarding); err != nil {
		a.serverError(w, err)
		return
	}
	a.superSettings(w, r)
}

// superTrialSwitch turns a plan (the Free plan, at public launch) into a
// trial: new orgs on it get trialDays, and orgs already on it without a
// trial or subscription get one ending after noticeDays.
func (a *API) superTrialSwitch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		TrialDays  int    `json:"trial_days"`
		NoticeDays int    `json:"notice_days"`
		Offer      string `json:"offer"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.TrialDays < 1 || req.TrialDays > 365 || req.NoticeDays < 1 || req.NoticeDays > 365 {
		writeError(w, http.StatusBadRequest, "trial and notice must be 1–365 days")
		return
	}
	p, err := a.store.GetPlan(r.Context(), id)
	if err != nil {
		a.notFoundOr(w, err, "plan")
		return
	}
	if p.Paid() {
		writeError(w, http.StatusBadRequest, "a paid plan can't become a trial")
		return
	}
	p.TrialDays = req.TrialDays
	if _, err := a.store.SavePlan(r.Context(), p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ends := a.now().Add(time.Duration(req.NoticeDays) * 24 * time.Hour)
	n, err := a.store.StartTrials(r.Context(), p.ID, ends)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if offer := strings.TrimSpace(req.Offer); offer != "" {
		if len(offer) > 300 {
			offer = offer[:300]
		}
		if err := a.store.SetSetting(r.Context(), SettingTrialOffer, offer); err != nil {
			a.serverError(w, err)
			return
		}
	}
	if a.Quota != nil {
		a.Quota.Reload(r.Context())
	}
	a.sessions.Clear()
	a.log.Info("plan switched to a trial", "plan", p.Name, "trial_days", req.TrialDays, "orgs_notified", n, "ends", ends)
	writeJSON(w, http.StatusOK, map[string]any{"orgs": n, "trial_ends_at": ends})
}

// ---- Probes ----

// probeOnline: a probe that called within this long counts as online.
const probeOnline = 2 * time.Minute

type probeJSON struct {
	ID       int64      `json:"id"`
	Name     string     `json:"name"`
	LastSeen *time.Time `json:"last_seen"`
	Online   bool       `json:"online"`
	Version  string     `json:"version"`
}

func (a *API) superProbes(w http.ResponseWriter, r *http.Request) {
	ps, err := a.store.ListProbes(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]probeJSON, 0, len(ps))
	now := a.now()
	for _, p := range ps {
		out = append(out, probeJSON{p.ID, p.Name, timePtr(p.LastSeen), !p.LastSeen.IsZero() && now.Sub(p.LastSeen) < probeOnline, p.Version})
	}
	writeJSON(w, http.StatusOK, map[string]any{"region": a.Uptime.Region(), "probes": out, "server": a.baseURL(r)})
}

func (a *API) superCreateProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.EqualFold(strings.TrimSpace(req.Name), a.Uptime.Region()) {
		writeError(w, http.StatusBadRequest, "that is this server's own region name")
		return
	}
	p, token, err := a.store.CreateProbe(r.Context(), req.Name)
	if errors.Is(err, sqlstore.ErrExists) {
		writeError(w, http.StatusConflict, "a probe with that region name exists")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"probe": probeJSON{ID: p.ID, Name: p.Name}, "token": token})
}

func (a *API) superDeleteProbe(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteProbe(r.Context(), id); err != nil {
		a.notFoundOr(w, err, "probe")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type probeCtxKey struct{}

// requireProbe authenticates a remote probe by its token.
func (a *API) requireProbe(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		p, err := a.store.ProbeByToken(r.Context(), strings.TrimSpace(token))
		if errors.Is(err, sqlstore.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid probe token")
			return
		}
		if err != nil {
			a.serverError(w, err)
			return
		}
		ver, _ := strings.CutPrefix(r.UserAgent(), "ulmetry-probe/")
		if err := a.store.TouchProbe(r.Context(), p.ID, a.now(), truncateStr(ver, 40)); err != nil {
			a.log.Warn("touch probe", "probe", p.Name, "err", err)
		}
		next(w, r.WithContext(context.WithValue(r.Context(), probeCtxKey{}, p)))
	})
}

func (a *API) probeChecks(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(probeCtxKey{}).(sqlstore.Probe)
	writeJSON(w, http.StatusOK, map[string]any{
		"region": p.Name, "block_private": a.BlockPrivate, "checks": a.Uptime.ProbeChecks(), "server_version": version.Version,
	})
}

func (a *API) probeResults(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(probeCtxKey{}).(sqlstore.Probe)
	var results []uptime.ProbeResult
	if !decodeJSONMax(w, r, &results, 4<<20) {
		return
	}
	if len(results) > 5000 {
		writeError(w, http.StatusRequestEntityTooLarge, "at most 5000 results per request")
		return
	}
	n := a.Uptime.RecordRemote(r.Context(), p.Name, results)
	writeJSON(w, http.StatusOK, map[string]int{"accepted": n})
}

func truncateStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
