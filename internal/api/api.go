// Package api serves the dashboard's JSON API under /api/v1. Every
// endpoint except login, health and the public status page requires a
// session; the org comes from that session and is never read from the
// request. Changing settings additionally requires the owner or admin role.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/praveshphp/ulmetry/internal/agentconf"
	"github.com/praveshphp/ulmetry/internal/alert"
	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/query"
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

// Deps are the API's dependencies.
type Deps struct {
	Store     *sqlstore.Store
	Sessions  *auth.SessionCache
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
	DataDir   string
	Started   time.Time
	EmailOn   bool // SMTP is configured
	Log       *slog.Logger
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
}

// New creates the API.
func New(d Deps) *API {
	return &API{Deps: d, store: d.Store, sessions: d.Sessions, hosts: d.Hosts, query: d.Query, logs: d.Logs, log: d.Log, now: time.Now}
}

// Register adds the API routes to mux. Patterns use Go's method + path
// syntax ("GET /api/v1/hosts/{id}"); {id} is read with r.PathValue("id").
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/health", a.health)
	mux.HandleFunc("POST /api/v1/auth/login", a.login)
	mux.HandleFunc("POST /api/v1/auth/logout", a.logout)
	mux.Handle("GET /api/v1/auth/me", a.requireSession(a.me))
	mux.Handle("GET /api/v1/hosts", a.requireSession(a.listHosts))
	mux.Handle("GET /api/v1/hosts/{id}", a.requireSession(a.getHost))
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

// sessionFrom returns the session stored by requireSession.
func sessionFrom(ctx context.Context) sqlstore.Session {
	s, _ := ctx.Value(ctxKey{}).(sqlstore.Session)
	return s
}

// requireSession wraps a handler: it rejects requests without a valid
// session cookie and passes the session down through the request context.
func (a *API) requireSession(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(SessionCookie)
		if err != nil || c.Value == "" {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		sess, err := a.sessions.Lookup(r.Context(), c.Value)
		if errors.Is(err, sqlstore.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "session expired")
			return
		}
		if err != nil {
			a.serverError(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	// Requiring a JSON body blocks cross-site HTML form posts (a browser
	// can't send application/json cross-origin without a CORS preflight).
	if r.Header.Get("Content-Type") != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send JSON")
		return
	}
	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	u, err := a.store.Authenticate(r.Context(), req.Email, req.Password)
	if errors.Is(err, sqlstore.ErrBadCredentials) {
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	token, sess, err := a.store.CreateSession(r.Context(), u, sessionTTL)
	if err != nil {
		a.serverError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		HttpOnly: true, // not readable from JavaScript
		Secure:   a.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
	a.writeMe(w, r.Context(), sess)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil {
		a.sessions.Forget(c.Value)
		if err := a.store.DeleteSession(r.Context(), c.Value); err != nil {
			a.log.Warn("delete session", "err", err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.SecureCookies})
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	a.writeMe(w, r.Context(), sessionFrom(r.Context()))
}

type meResponse struct {
	User struct {
		ID    int64  `json:"id"`
		Email string `json:"email"`
		Role  string `json:"role"`
		// Admin: may manage the whole server (backups, profiling).
		Admin bool `json:"admin"`
	} `json:"user"`
	Org struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"org"`
}

func (a *API) writeMe(w http.ResponseWriter, ctx context.Context, sess sqlstore.Session) {
	u, err := a.store.GetUser(ctx, sess.OrgID, sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	o, err := a.store.GetOrg(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	var resp meResponse
	resp.User.ID, resp.User.Email, resp.User.Role = u.ID, u.Email, u.Role
	resp.User.Admin = isServerAdmin(u)
	resp.Org.ID, resp.Org.Name = o.ID, o.Name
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

// requireWrite is requireSession plus a role check: only owners and admins
// may change settings; viewers get 403.
func (a *API) requireWrite(next http.HandlerFunc) http.Handler {
	return a.requireSession(func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r.Context())
		u, err := a.store.GetUser(r.Context(), sess.OrgID, sess.UserID)
		if err != nil {
			a.serverError(w, err)
			return
		}
		if u.Role != "owner" && u.Role != "admin" {
			writeError(w, http.StatusForbidden, "your role can view but not change settings")
			return
		}
		next(w, r)
	})
}

// decodeJSON reads a JSON request body (max 64 KB). Requiring the JSON
// content type also blocks cross-site form posts (CSRF).
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send JSON")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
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
