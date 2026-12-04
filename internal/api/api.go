// Package api serves the dashboard's JSON API under /api/v1. Every
// endpoint except login and health requires a session; the org comes from
// that session and is never read from the request.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/query"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// SessionCookie is the name of the login cookie.
const SessionCookie = "ulm_session"

const sessionTTL = 7 * 24 * time.Hour

// API holds the handlers' dependencies.
type API struct {
	store    *sqlstore.Store
	sessions *auth.SessionCache
	hosts    *hosts.Registry
	query    *query.Engine
	logs     *logstore.Manager
	log      *slog.Logger
	// SecureCookies sets the Secure flag (cookie only sent over HTTPS).
	// Off in local dev over plain http.
	secureCookies bool
	now           func() time.Time
}

// New creates the API.
func New(store *sqlstore.Store, sessions *auth.SessionCache, reg *hosts.Registry, q *query.Engine, logs *logstore.Manager, log *slog.Logger, secureCookies bool) *API {
	return &API{store: store, sessions: sessions, hosts: reg, query: q, logs: logs, log: log, secureCookies: secureCookies, now: time.Now}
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
		Secure:   a.secureCookies,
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
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.secureCookies})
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
