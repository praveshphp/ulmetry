// Package api serves the dashboard's JSON API under /api/v1. Every
// endpoint except the login/signup flow, health and the public status page
// requires a session (or a read API key); the org comes from that session
// and is never read from the request. Changing settings additionally
// requires the owner or admin role in that org.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/praveshphp/ulmetry/internal/agentconf"
	"github.com/praveshphp/ulmetry/internal/alert"
	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/billing"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/query"
	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/ratelimit"
	"github.com/praveshphp/ulmetry/internal/secrets"
	"github.com/praveshphp/ulmetry/internal/selfstats"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

// SessionCookie is the name of the login cookie.
const SessionCookie = "ulm_session"

const sessionTTL = 7 * 24 * time.Hour

// Sign-up modes (the -signup flag).
const (
	SignupOff    = "off"    // accounts are made by admins (CLI) and invites only
	SignupInvite = "invite" // same, and the login page says so
	SignupOpen   = "open"   // anyone can create an account and an org
)

// Deps are the API's dependencies.
type Deps struct {
	Store     *sqlstore.Store
	Sessions  *auth.SessionCache
	Keys      *auth.KeyCache // read API keys; API key management
	Hosts     *hosts.Registry
	Query     *query.Engine
	Logs      *logstore.Manager
	Uptime    *uptime.Service
	Prober    *uptime.Prober
	Alerts    *alert.Engine
	Notify    *alert.Dispatcher
	Secrets   *secrets.Box
	Traces    *tracestore.Manager
	Metrics   *metricstore.Manager // for the Server page
	Backups   *backup.Service
	AgentConf *agentconf.Service // remote agent config
	Stats     *selfstats.Sampler // ingest rates for the Server page
	Quota     *quota.Service     // plan limits and usage (nil = none)
	DataDir   string
	Started   time.Time
	EmailOn   bool // SMTP is configured
	// Mail sends an account email (verification, reset, invite); nil when
	// SMTP isn't configured, and links are then shown to admins instead.
	Mail       func(to, subject, body string) error
	Signup     string // SignupOff, SignupInvite or SignupOpen
	PublicURL  string // dashboard URL for links in emails ("" = from the request)
	IngestURL  string // where agents and apps send data ("" = the dashboard's own address)
	TrustProxy bool   // take the client IP from X-Forwarded-For (behind a reverse proxy)
	// MinCheckSeconds is the shortest uptime check interval for everyone
	// (30 in SaaS mode); plans may raise it.
	MinCheckSeconds int
	// BlockPrivate: uptime checks may not target private addresses (sent to
	// remote probes too).
	BlockPrivate bool
	Billing      *billing.Service // Stripe billing (nil or no client = off)
	// Self-hosted licences: Guard on a self-hosted server (Admin → Licence),
	// Issuer on app.aivapour.com (keys, check-ins, sales). Either may be nil.
	Guard  *license.Guard
	Issuer *license.Issuer
	// Status pages on their own names: StatusShared serves /<slug>,
	// StatusTarget is what customer domains must CNAME to (usually the
	// same), ServerNames are this server's own names (never a customer's).
	StatusShared         string
	StatusTarget         string
	ServerNames          []string
	StatusDomainsChanged func() // a custom domain was set or verified
	// DNS lookups (nil = the system resolver; tests replace them).
	LookupCNAME func(ctx context.Context, host string) (string, error)
	LookupTXT   func(ctx context.Context, name string) ([]string, error)
	// DeleteOrgData removes an org's data folder after its rows are gone.
	DeleteOrgData func(orgID int64) error
	Log           *slog.Logger
	// SecureCookies sets the Secure flag (cookie only sent over HTTPS).
	// Off in local dev over plain http.
	SecureCookies bool
}

// API holds the handlers' dependencies.
type API struct {
	Deps
	store    *sqlstore.Store
	sessions *auth.SessionCache
	hosts    *hosts.Registry
	query    *query.Engine
	logs     *logstore.Manager
	log      *slog.Logger
	now      func() time.Time
	usage    usageCache

	// Abuse protection for the unauthenticated endpoints.
	loginIP    *ratelimit.Limiter // password attempts per client IP
	loginEmail *ratelimit.Limiter // password attempts per account
	signupIP   *ratelimit.Limiter // sign-ups per IP
	mailIP     *ratelimit.Limiter // "send me an email" requests per IP
	demoIP     *ratelimit.Limiter // demo visits per IP
	tickets    ticketStore        // pending second login steps (2FA)

	totpMu   sync.Mutex
	totpUsed map[int64]uint64 // last TOTP step used per user (no code reuse)

	// demoUser caches the demo login's user ID (see isDemo).
	demoUser atomic.Int64
}

// New creates the API.
func New(d Deps) *API {
	if d.Signup == "" {
		d.Signup = SignupOff
	}
	return &API{
		Deps: d, store: d.Store, sessions: d.Sessions, hosts: d.Hosts, query: d.Query, logs: d.Logs, log: d.Log, now: time.Now,
		loginIP:    ratelimit.New(30, 10*time.Second),
		loginEmail: ratelimit.New(10, time.Minute),
		signupIP:   ratelimit.New(5, 10*time.Minute),
		mailIP:     ratelimit.New(5, 5*time.Minute),
		demoIP:     ratelimit.New(20, 10*time.Minute),
		tickets:    ticketStore{m: map[string]*ticket{}},
		totpUsed:   map[int64]uint64{},
	}
}

// Register adds the API routes to mux. Patterns use Go's method + path
// syntax ("GET /api/v1/hosts/{id}"); {id} is read with r.PathValue("id").
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/health", a.health)
	a.registerAuth(mux)
	a.registerAccount(mux)
	a.registerMembers(mux)
	a.registerKeys(mux)
	a.registerSuper(mux)
	a.registerBilling(mux)
	a.registerLaunch(mux)
	a.registerLicenses(mux)
	a.registerWebsite(mux)
	mux.Handle("GET /api/v1/hosts", a.requireSession(a.listHosts))
	mux.Handle("GET /api/v1/hosts/{id}", a.requireSession(a.getHost))
	mux.Handle("DELETE /api/v1/hosts/{id}", a.requireWrite(a.deleteHost))
	mux.Handle("GET /api/v1/metrics/query_range", a.requireSession(a.queryRange))
	mux.Handle("GET /api/v1/logs/search", a.requireSession(a.logsSearch))
	mux.Handle("GET /api/v1/logs/histogram", a.requireSession(a.logsHistogram))
	mux.Handle("GET /api/v1/logs/labels", a.requireSession(a.logsLabels))
	mux.Handle("GET /api/v1/logs/tail", a.requireSession(a.logsTail))
	a.registerChecks(mux)
	a.registerAlerts(mux)
	a.registerStatus(mux)
	a.registerAPM(mux)
	a.registerTraces(mux)
	a.registerAdmin(mux)
	a.registerAgentConfig(mux)
	a.registerDashboards(mux)
	// Unknown /api paths get a JSON 404 rather than the dashboard's HTML.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such endpoint")
	})
}

// ctxKey is an unexported type for context keys, so no other package can
// collide with ours.
type ctxKey struct{}

// sessionFrom returns the session stored by the require* wrappers.
func sessionFrom(ctx context.Context) sqlstore.Session {
	s, _ := ctx.Value(ctxKey{}).(sqlstore.Session)
	return s
}

// sessionToken returns the request's session cookie value ("" if none).
func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(SessionCookie); err == nil {
		return c.Value
	}
	return ""
}

// authenticate resolves the request to a session: the login cookie, or a
// read API key in "Authorization: Bearer". It writes the error itself.
func (a *API) authenticate(w http.ResponseWriter, r *http.Request) (sqlstore.Session, bool) {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && a.Keys != nil {
		k, found := a.Keys.Lookup(strings.TrimSpace(token))
		if !found || k.Kind != sqlstore.KindRead {
			writeError(w, http.StatusUnauthorized, "invalid API key (the API takes read keys; ingest keys only send data)")
			return sqlstore.Session{}, false
		}
		return sqlstore.Session{OrgID: k.OrgID, Role: sqlstore.RoleViewer, ReadKey: true, Verified: true}, true
	}
	token := sessionToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "not logged in")
		return sqlstore.Session{}, false
	}
	sess, err := a.sessions.Lookup(r.Context(), token)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "session expired")
		return sess, false
	}
	if err != nil {
		a.serverError(w, err)
		return sess, false
	}
	// Demo visitors share one viewer login and may only read.
	if a.isDemo(r.Context(), sess) && !demoAllowed(r) {
		writeErrorCode(w, http.StatusForbidden, "demo", "this is a read-only demo: create an account to try it with your own servers")
		return sess, false
	}
	return sess, true
}

// requireLogin accepts any logged-in user, even one with no org open or
// who still has to set up 2FA (account pages, org switching, logout).
func (a *API) requireLogin(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := a.authenticate(w, r)
		if !ok {
			return
		}
		if sess.ReadKey {
			writeError(w, http.StatusForbidden, "API keys can't use account endpoints")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

// requireSession wraps a handler: it needs a valid session (or read key)
// for an org the user still belongs to, with 2FA set up if the org demands
// it, and passes the session down through the request context.
func (a *API) requireSession(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := a.authenticate(w, r)
		if !ok {
			return
		}
		if sess.Role == "" {
			writeErrorCode(w, http.StatusForbidden, "no_org", "you are not a member of this organisation (any more)")
			return
		}
		if sess.OrgRequire2FA && !sess.TwoFactor && !sess.ReadKey {
			writeErrorCode(w, http.StatusForbidden, "2fa_required", "this organisation requires two-factor login: set it up under Account")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

// requireWrite is requireSession plus a role check: only owners and admins
// may change settings; viewers and read keys get 403. A suspended org is
// read-only.
func (a *API) requireWrite(next http.HandlerFunc) http.Handler {
	return a.requireSession(func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r.Context())
		if !sess.CanWrite() {
			writeError(w, http.StatusForbidden, "your role can view but not change settings")
			return
		}
		if sess.OrgSuspended {
			writeErrorCode(w, http.StatusForbidden, "suspended", "this organisation is suspended: settings are read-only")
			return
		}
		next(w, r)
	})
}

// requireOwner is requireWrite for owners only (org settings).
func (a *API) requireOwner(next http.HandlerFunc) http.Handler {
	return a.requireWrite(func(w http.ResponseWriter, r *http.Request) {
		if sessionFrom(r.Context()).Role != sqlstore.RoleOwner {
			writeError(w, http.StatusForbidden, "only owners can do this")
			return
		}
		next(w, r)
	})
}

// requireSuper is for the server-wide super-admin backend.
func (a *API) requireSuper(next http.HandlerFunc) http.Handler {
	return a.requireLogin(func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r.Context())
		if !sess.SuperAdmin {
			writeError(w, http.StatusForbidden, "only a super-admin can do this")
			return
		}
		next(w, r)
	})
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type meResponse struct {
	User struct {
		ID         int64  `json:"id"`
		Email      string `json:"email"`
		Role       string `json:"role"` // in the open org ("" = none)
		Admin      bool   `json:"admin"`
		SuperAdmin bool   `json:"super_admin"`
		TwoFactor  bool   `json:"two_factor"`
		Verified   bool   `json:"verified"`
	} `json:"user"`
	Org *struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Slug        string `json:"slug"`
		Require2FA  bool   `json:"require_2fa"`
		Suspended   string `json:"suspended,omitempty"` // reason
		TrialEndsAt int64  `json:"trial_ends_at,omitempty"`
		Billing     string `json:"billing_status,omitempty"` // "past_due" after a failed payment
	} `json:"org"`
	Orgs      []orgJSON     `json:"orgs"`
	Quota     *quota.Status `json:"quota,omitempty"`
	Signup    string        `json:"signup"`
	CanOrgs   bool          `json:"can_create_orgs"`
	EmailOn   bool          `json:"email_on"`
	Needs2FA  bool          `json:"needs_2fa"` // the org requires 2FA and the user has none
	IngestURL string        `json:"ingest_url,omitempty"`
	// TrialOffer is the upgrade offer shown while the org is on a trial.
	TrialOffer string `json:"trial_offer,omitempty"`
	// Licensing: "guard" on a self-hosted server (Admin → Licence), "issuer"
	// on app.aivapour.com (Settings → Self-hosted), "" otherwise.
	Licensing string `json:"licensing,omitempty"`
	// LicenseNotice warns super-admins of a self-hosted server about its licence.
	LicenseNotice string `json:"license_notice,omitempty"`
	// Demo: a visitor of the read-only demo (shared viewer login).
	Demo bool `json:"demo,omitempty"`
}

type orgJSON struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	a.writeMe(w, r.Context(), sessionFrom(r.Context()))
}

func (a *API) writeMe(w http.ResponseWriter, ctx context.Context, sess sqlstore.Session) {
	u, err := a.store.GetUser(ctx, sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	ms, err := a.store.Memberships(ctx, u.ID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	var resp meResponse
	resp.User.ID, resp.User.Email, resp.User.Role = u.ID, u.Email, sess.Role
	resp.User.Admin, resp.User.SuperAdmin = u.SuperAdmin, u.SuperAdmin
	resp.User.TwoFactor, resp.User.Verified = u.TwoFactor, u.EmailVerified
	resp.Demo = a.isDemo(ctx, sess)
	resp.Orgs = []orgJSON{}
	for _, m := range ms {
		resp.Orgs = append(resp.Orgs, orgJSON{m.Org.ID, m.Org.Name, m.Role})
		if m.Org.ID != sess.OrgID {
			continue
		}
		o := m.Org
		resp.Org = &struct {
			ID          int64  `json:"id"`
			Name        string `json:"name"`
			Slug        string `json:"slug"`
			Require2FA  bool   `json:"require_2fa"`
			Suspended   string `json:"suspended,omitempty"`
			TrialEndsAt int64  `json:"trial_ends_at,omitempty"`
			Billing     string `json:"billing_status,omitempty"`
		}{ID: o.ID, Name: o.Name, Slug: o.Slug, Require2FA: o.Require2FA, Suspended: o.Suspended}
		if !o.TrialEndsAt.IsZero() {
			resp.Org.TrialEndsAt = o.TrialEndsAt.Unix()
			resp.TrialOffer, _ = a.store.Setting(ctx, SettingTrialOffer)
		}
		resp.Needs2FA = o.Require2FA && !u.TwoFactor
		if b, err := a.store.GetBilling(ctx, o.ID); err == nil {
			resp.Org.Billing = b.Status
		}
		if a.Quota != nil {
			st := a.Quota.Status(o.ID)
			resp.Quota = &st
		}
	}
	resp.Signup, resp.EmailOn = a.Signup, a.Mail != nil
	resp.IngestURL = a.IngestURL
	resp.CanOrgs = a.Signup == SignupOpen || u.SuperAdmin
	switch {
	case a.Guard != nil:
		resp.Licensing = "guard"
		if u.SuperAdmin {
			resp.LicenseNotice = a.Guard.Status(ctx).Notice
		}
	case a.Issuer.Enabled():
		resp.Licensing = "issuer"
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) serverError(w http.ResponseWriter, err error) {
	a.log.Error("api error", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeErrorCode adds a machine-readable code the dashboard reacts to
// (e.g. "2fa_required" opens the 2FA setup).
func writeErrorCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// decodeJSON reads a JSON request body (max 64 KB). Requiring the JSON
// content type also blocks cross-site form posts (CSRF): a browser can't
// send application/json cross-origin without a CORS preflight.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONMax(w, r, v, 64<<10)
}

// decodeJSONMax is decodeJSON with a different size limit.
func decodeJSONMax(w http.ResponseWriter, r *http.Request, v any, maxBytes int64) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send JSON")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

// pathID reads the {id} path value.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

// notFoundOr writes 404 for ErrNotFound and 500 for anything else.
func (a *API) notFoundOr(w http.ResponseWriter, err error, what string) {
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, what+" not found")
		return
	}
	a.serverError(w, err)
}

// clientIP is the address used for rate limits. Behind a reverse proxy
// (TrustProxy) it is the last address the proxy added to X-Forwarded-For;
// otherwise the connection's address, which a client can't fake.
func (a *API) clientIP(r *http.Request) string {
	if a.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// baseURL is the dashboard address used in emailed links.
func (a *API) baseURL(r *http.Request) string {
	if a.PublicURL != "" {
		return strings.TrimRight(a.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || a.SecureCookies {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
