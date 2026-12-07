package api

// Milestone 11 (growth): Admin → Website (what the public website puts
// forward), the read-only demo at /demo, and Admin → Growth (the sign-up
// funnel by source).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/site"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// demoTTL is how long a demo visit lasts before the visitor is signed out.
const demoTTL = 2 * time.Hour

func (a *API) registerWebsite(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/super/site", a.requireSuper(a.superSite))
	mux.Handle("PUT /api/v1/super/site", a.requireSuper(a.superSaveSite))
	mux.Handle("GET /api/v1/super/growth", a.requireSuper(a.superGrowth))
	// A plain link (not /api) so it can be shared: app.example.com/demo.
	mux.HandleFunc("GET /demo", a.demo)
}

// SiteContent reads Admin → Website (the defaults if never saved).
func (a *API) SiteContent(ctx context.Context) (site.Content, error) {
	v, err := a.store.Setting(ctx, site.SettingKey)
	if err != nil {
		return site.DefaultContent(), err
	}
	return site.ParseContent(v), nil
}

func (a *API) superSite(w http.ResponseWriter, r *http.Request) {
	c, err := a.SiteContent(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (a *API) superSaveSite(w http.ResponseWriter, r *http.Request) {
	var c site.Content
	if !decodeJSON(w, r, &c) {
		return
	}
	if err := c.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if c.DemoOrg > 0 {
		if _, err := a.store.GetOrg(ctx, c.DemoOrg); err != nil {
			writeError(w, http.StatusBadRequest, "the demo organisation doesn't exist")
			return
		}
	}
	old, err := a.SiteContent(ctx)
	if err != nil {
		a.serverError(w, err)
		return
	}
	b, _ := json.Marshal(c)
	if err := a.store.SetSetting(ctx, site.SettingKey, string(b)); err != nil {
		a.serverError(w, err)
		return
	}
	// Turning the demo off or pointing it at another org signs every demo
	// visitor out, so nobody keeps seeing the old org.
	if old.DemoOrg != c.DemoOrg {
		if err := a.store.EndDemo(ctx); err != nil {
			a.serverError(w, err)
			return
		}
		a.sessions.Clear()
	}
	writeJSON(w, http.StatusOK, c)
}

// ---- The demo ----

// demo signs the visitor in as the shared demo login, a viewer of the
// demo org, and opens the dashboard. Someone already signed in with their
// own account keeps it.
func (a *API) demo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := a.SiteContent(ctx)
	if err != nil || c.DemoOrg == 0 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if tok := sessionToken(r); tok != "" {
		if sess, err := a.sessions.Lookup(ctx, tok); err == nil && !a.isDemo(ctx, sess) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	if !a.demoIP.Allow(a.clientIP(r)) {
		http.Error(w, "Too many demo visits from your address. Try again in a few minutes.", http.StatusTooManyRequests)
		return
	}
	if _, err := a.store.GetOrg(ctx, c.DemoOrg); err != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	u, err := a.store.DemoUser(ctx, c.DemoOrg, randomSecret())
	if err != nil {
		a.log.Error("demo login", "err", err)
		http.Error(w, "The demo isn't available right now.", http.StatusInternalServerError)
		return
	}
	a.demoUser.Store(u.ID)
	token, err := a.store.CreateSession(ctx, u.ID, c.DemoOrg, demoTTL)
	if err != nil {
		a.log.Error("demo session", "err", err)
		http.Error(w, "The demo isn't available right now.", http.StatusInternalServerError)
		return
	}
	a.setCookie(w, token, a.now().Add(demoTTL))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func randomSecret() string {
	b := make([]byte, 24)
	rand.Read(b) // crypto/rand never fails on supported platforms
	return hex.EncodeToString(b)
}

// isDemo reports whether a session belongs to the demo login. The user ID
// is looked up once and kept in an atomic (0 = not looked up, -1 = no
// demo login yet), so this costs nothing per request.
func (a *API) isDemo(ctx context.Context, sess sqlstore.Session) bool {
	id := a.demoUser.Load()
	if id == 0 {
		u, err := a.store.UserByEmail(ctx, sqlstore.DemoEmail)
		switch {
		case errors.Is(err, sqlstore.ErrNotFound):
			id = -1
		case err != nil:
			return false
		default:
			id = u.ID
		}
		a.demoUser.CompareAndSwap(0, id)
	}
	return id > 0 && sess.UserID == id
}

// demoHidden are the read endpoints a demo visitor may not use: they show
// people's email addresses, alert destinations, keys or billing.
var demoHidden = []string{
	"/api/v1/members", "/api/v1/invites", "/api/v1/alerts/channels", "/api/v1/keys",
	"/api/v1/billing", "/api/v1/account", "/api/v1/selfhost", "/api/v1/super", "/api/v1/admin",
}

// demoAllowed: demo visitors may only read, and not everything.
func demoAllowed(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	for _, p := range demoHidden {
		if r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/") {
			return false
		}
	}
	return true
}

// reservedEmail: addresses nobody may sign up or be invited with (the
// demo login uses one).
func reservedEmail(email string) bool {
	e := strings.ToLower(strings.TrimSpace(email))
	return strings.HasSuffix(e, ".invalid")
}

// ---- Growth ----

func (a *API) superGrowth(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 || days > 3650 {
		days = 90
	}
	now := a.now()
	g, err := a.store.GrowthReport(r.Context(), now.AddDate(0, 0, -days), now, 50)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "growth": g})
}

// signupSource is where a sign-up came from: the form's source (from the
// sign-up link's ?ref= or ?utm_source=), else the cookie the website set,
// else "direct".
func signupSource(r *http.Request, fromForm string) string {
	if s := site.CleanSource(fromForm); s != "" {
		return s
	}
	if c, err := r.Cookie(site.SourceCookie); err == nil {
		if s := site.CleanSource(c.Value); s != "" {
			return s
		}
	}
	return sqlstore.SourceDirect
}
