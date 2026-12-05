package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/web"
)

// statusHosts routes public status pages that live on their own names:
//
//   - the shared status domain (-status-domain, e.g. status.example.com):
//     /<slug> is that org's status page;
//   - a customer's verified domain (status.customer.com, a CNAME to the
//     status domain): / is that org's status page.
//
// On those names nothing else is served (no dashboard, no login), so the
// session cookie never reaches a customer-controlled name.
type statusHosts struct {
	store  *sqlstore.Store
	shared string // the shared status domain ("" = none)
	log    *slog.Logger

	mu     sync.RWMutex
	byHost map[string]string // verified custom domain -> org slug
	loaded time.Time
}

func newStatusHosts(store *sqlstore.Store, shared string, log *slog.Logger) *statusHosts {
	return &statusHosts{store: store, shared: strings.ToLower(shared), log: log, byHost: map[string]string{}}
}

// Reload refreshes the verified domains from SQLite.
func (h *statusHosts) Reload(ctx context.Context) {
	list, err := h.store.VerifiedStatusDomains(ctx)
	if err != nil {
		h.log.Warn("load status domains", "err", err)
		return
	}
	m := make(map[string]string, len(list))
	for _, d := range list {
		m[d.Domain] = d.Slug
	}
	h.mu.Lock()
	h.byHost, h.loaded = m, time.Now()
	h.mu.Unlock()
}

// custom returns the org slug for a verified custom domain.
func (h *statusHosts) custom(host string) (string, bool) {
	h.mu.RLock()
	slug, ok := h.byHost[host]
	stale := time.Since(h.loaded) > time.Minute
	h.mu.RUnlock()
	if stale {
		go h.Reload(context.Background()) // picks up new verifications within a minute
	}
	return slug, ok
}

// Allow is the TLS host policy for status names (certificates are only
// requested for the shared domain and verified custom domains).
func (h *statusHosts) Allow(host string) bool {
	if h.shared != "" && host == h.shared {
		return true
	}
	_, ok := h.custom(host)
	return ok
}

// Wrap routes requests for status names and passes everything else on.
func (h *statusHosts) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		if h.shared != "" && host == h.shared {
			h.serveShared(w, r, next)
			return
		}
		if slug, ok := h.custom(host); ok {
			h.serveStatus(w, r, next, slug, r.URL.Path == "/")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// serveShared: /<slug> shows that status page.
func (h *statusHosts) serveShared(w http.ResponseWriter, r *http.Request, next http.Handler) {
	p := strings.Trim(r.URL.Path, "/")
	switch {
	case p == "":
		http.Error(w, "Status pages live at /<organisation>.", http.StatusNotFound)
	case strings.HasPrefix(r.URL.Path, "/api/v1/public/status/"), strings.HasPrefix(r.URL.Path, "/assets/"),
		strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/"):
		next.ServeHTTP(w, r) // the page's data (public anyway), static files, certificates
	case !strings.Contains(p, "/") && !strings.Contains(p, "."):
		h.serveStatus(w, r, next, p, true)
	default:
		http.NotFound(w, r)
	}
}

// serveStatus serves the status page (the dashboard bundle marked with the
// slug), its static files and its public API, and nothing else.
func (h *statusHosts) serveStatus(w http.ResponseWriter, r *http.Request, next http.Handler, slug string, isPage bool) {
	switch {
	case isPage && r.Method == http.MethodGet:
		page, ok := web.StatusIndex(slug)
		if !ok {
			http.Error(w, "dashboard not built", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(page)
	case strings.HasPrefix(r.URL.Path, "/assets/"), r.URL.Path == "/favicon.svg",
		r.URL.Path == "/api/v1/public/status/"+slug:
		next.ServeHTTP(w, r)
	case strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/"):
		next.ServeHTTP(w, r)
	default:
		http.NotFound(w, r)
	}
}
