// Package site serves the public marketing pages (home, pricing, product
// pages, self-hosted, integrations) from the server binary.
//
// The pages are Go html/template files embedded with go:embed. They are
// rendered per request, which takes a few microseconds, because two things
// change between requests: whether the visitor is signed in (the header then
// links to the dashboard) and the plans, which the super-admin edits in
// Admin → Plans. Plans are cached for a short while so a busy landing page
// doesn't query SQLite on every hit.
package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// The go:embed directive copies these folders into the binary at build
// time, so the pages need no files on disk.
//
//go:embed templates/*.html static/*
var files embed.FS

// Options configure the site.
type Options struct {
	// Plans lists the plans (Admin → Plans), for the pricing page and the
	// trial length on buttons.
	Plans func(ctx context.Context) ([]sqlstore.Plan, error)
	// SelfHost returns the self-hosted licence offer (Admin → Self-hosted),
	// for the self-hosted and pricing pages. Nil: no prices are shown.
	SelfHost func(ctx context.Context) (license.Offer, error)
	// SignupOpen: anyone may create an account, so buttons go to /signup.
	// Otherwise they go to the sign-in page.
	SignupOpen bool
	// PublicURL is the dashboard address (https://app.example.com), used
	// for canonical links and the sitemap. Optional.
	PublicURL string
	// IngestURL is where agents and apps send data, shown in the install
	// commands. Empty means "the address the visitor used".
	IngestURL string
	// SessionCookie is the dashboard's session cookie name.
	SessionCookie string
	// ValidSession reports whether a session cookie's token belongs to a
	// live session. A stale cookie (session deleted on the server) then
	// still gets the home page rather than the sign-in form. Nil means any
	// non-empty cookie counts as signed in.
	ValidSession func(ctx context.Context, token string) bool
	// Retention is the server's maximum retention in days (metrics, logs,
	// traces), shown for plans that don't set their own.
	MetricDays, LogDays, TraceDays int

	Log *slog.Logger
}

// Site renders and serves the pages.
type Site struct {
	opt   Options
	pages map[string]*page // by URL path
	now   func() time.Time

	mu        sync.Mutex // guards the plan cache below
	plans     []sqlstore.Plan
	plansAt   time.Time
	offer     *license.Offer // cached with the plans
	plansErr  error
	plansTTL  time.Duration
	staticDir fs.FS
	assetV    string // short hash of the CSS and JS, appended as ?v= so browsers refetch after a release
}

// page is one template plus the text for its <title> and description.
type page struct {
	path, title, desc string
	tmpl              *template.Template
	nav               string // which header link is current
}

// pageDefs lists every page: URL path, template file, title, description
// and the header section it belongs to.
var pageDefs = []struct{ path, file, title, desc, nav string }{
	{"/", "home.html", "Ulmetry: metrics, logs, traces and uptime for your servers",
		"Monitoring for people who run their own servers: one small agent per host, OpenTelemetry for your apps, uptime checks and alerts. Hosted or on your own server.", ""},
	{"/pricing", "pricing.html", "Pricing | Ulmetry",
		"Start with a free trial, then pay a flat monthly fee plus what you use: hosts, log gigabytes and trace spans.", "pricing"},
	{"/product/infrastructure", "infrastructure.html", "Infrastructure monitoring | Ulmetry",
		"CPU, memory, disk, network and Docker containers for every Linux host, from an agent that uses about 15 MB of memory.", "product"},
	{"/product/logs", "logs.html", "Log management | Ulmetry",
		"Ship log files and container logs, search seven days in milliseconds and follow them live.", "product"},
	{"/product/apm", "apm.html", "APM and distributed tracing | Ulmetry",
		"Request rates, errors and latency per endpoint from your access logs, and full traces from OpenTelemetry.", "product"},
	{"/product/uptime", "uptime.html", "Uptime monitoring and status pages | Ulmetry",
		"HTTP, TCP and ping checks from several regions, certificate expiry warnings and a public status page on your own domain.", "product"},
	{"/product/alerts", "alerts.html", "Alerts | Ulmetry",
		"Alert rules on metrics, logs, endpoints, hosts and uptime, sent to Slack, Telegram, Discord, email or a webhook.", "product"},
	{"/self-hosted", "self-hosted.html", "Self-hosted monitoring | Ulmetry",
		"Run Ulmetry on your own server: one binary, no external database, your data never leaves your machine.", "self-hosted"},
	{"/integrations", "integrations.html", "Integrations | Ulmetry",
		"Linux hosts, Docker, Nginx, OpenLiteSpeed, Apache, PHP, Python, WordPress, OpenTelemetry and alert channels.", "integrations"},
}

// New parses the templates. It fails only if a template is broken, which
// the tests catch before release.
func New(opt Options) (*Site, error) {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	s := &Site{opt: opt, pages: map[string]*page{}, now: time.Now, plansTTL: 30 * time.Second}
	for _, d := range pageDefs {
		// Each page gets its own template set: the shared layout, the shared
		// pieces (files starting with "_") and the page, which fills the
		// layout's "content" block.
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/_*.html", "templates/"+d.file)
		if err != nil {
			return nil, fmt.Errorf("site: %s: %w", d.file, err)
		}
		s.pages[d.path] = &page{path: d.path, title: d.title, desc: d.desc, tmpl: t, nav: d.nav}
	}
	static, err := fs.Sub(files, "static")
	if err != nil {
		return nil, err
	}
	s.staticDir = static
	// The asset version is a hash of the files' contents, so it changes
	// exactly when they do, and they can be cached for a long time.
	h := sha256.New()
	for _, name := range []string{"site.css", "site.js"} {
		b, err := fs.ReadFile(static, name)
		if err != nil {
			return nil, err
		}
		h.Write(b)
	}
	s.assetV = hex.EncodeToString(h.Sum(nil))[:10]
	return s, nil
}

// Register adds the site's routes (all but "/", see Home) to mux.
func (s *Site) Register(mux *http.ServeMux) {
	for path := range s.pages {
		if path != "/" {
			mux.HandleFunc("GET "+path, s.servePage)
		}
	}
	files := http.FileServer(http.FS(s.staticDir))
	mux.Handle("GET /site/", http.StripPrefix("/site/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Pages link the CSS and JS with ?v=<content hash>, so a new release
		// gets new URLs; a week of caching is safe.
		w.Header().Set("Cache-Control", "public, max-age=604800")
		files.ServeHTTP(w, r)
	})))
	mux.HandleFunc("GET /robots.txt", s.robots)
	mux.HandleFunc("GET /sitemap.xml", s.sitemap)
}

// Home wraps the dashboard handler: a signed-out visitor at "/" gets the
// home page, everyone else (and every other path) gets the dashboard.
func (s *Site) Home(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && !s.signedIn(r) {
			s.servePage(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Site) signedIn(r *http.Request) bool {
	c, err := r.Cookie(s.opt.SessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	return s.opt.ValidSession == nil || s.opt.ValidSession(r.Context(), c.Value)
}

// servePage renders the page for r.URL.Path.
func (s *Site) servePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pages[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	data := s.viewData(r, p)
	// Render into a buffer first, so a template error becomes a clean 500
	// instead of half a page.
	var buf bytes.Buffer
	if err := p.tmpl.Execute(&buf, data); err != nil {
		s.opt.Log.Error("site: render", "page", p.path, "err", err)
		http.Error(w, "This page could not be shown.", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	// Short cache: pages show the signed-in state and live prices. "private"
	// keeps shared caches (CDNs) from mixing signed-in and signed-out copies.
	h.Set("Cache-Control", "private, max-age=60")
	h.Set("Vary", "Cookie")
	w.Write(buf.Bytes())
}

// View is what the templates see.
type View struct {
	Title, Description string
	Canonical          string // absolute URL, or "" without a public URL
	Nav                string // current header section
	Path               string
	SignedIn           bool
	SignupOpen         bool
	TrialDays          int    // trial length of the default plan (0 = none)
	FreePlan           bool   // the default plan is free forever (beta)
	IngestURL          string // for install commands
	Year               int
	AssetV             string        // ?v= value for the CSS and JS links
	Pricing            *Pricing      // only on /pricing
	SelfHost           *SelfHostView // self-hosted licence prices (nil = not shown)
}

// Link is a button's text and address.
type Link struct{ Label, Href string }

// CTA is the main button: start the trial, sign up, or sign in when
// sign-up is closed.
func (v View) CTA() Link {
	switch {
	case !v.SignupOpen:
		return Link{"Sign in", "/login"}
	case v.TrialDays > 0:
		return Link{fmt.Sprintf("Start your %d-day free trial", v.TrialDays), "/signup"}
	case v.FreePlan:
		return Link{"Create a free account", "/signup"}
	default:
		return Link{"Create an account", "/signup"}
	}
}

func (s *Site) viewData(r *http.Request, p *page) View {
	plans := s.cachedPlans(r.Context())
	v := View{
		Title: p.title, Description: p.desc, Nav: p.nav, Path: p.path,
		SignedIn: s.signedIn(r), SignupOpen: s.opt.SignupOpen,
		IngestURL: s.ingestURL(r), Year: s.now().Year(), AssetV: s.assetV,
	}
	if s.opt.PublicURL != "" {
		v.Canonical = strings.TrimRight(s.opt.PublicURL, "/") + p.path
	}
	for _, pl := range plans {
		if pl.Default {
			v.TrialDays = pl.TrialDays
			v.FreePlan = pl.TrialDays == 0 && !pl.Paid()
		}
	}
	if p.path == "/pricing" {
		v.Pricing = s.pricing(plans)
	}
	if o := s.cachedOffer(); o != nil {
		v.SelfHost = selfHostView(*o)
	}
	return v
}

// cachedPlans returns the plans, re-read at most every plansTTL. If the
// read fails the pages still render (without prices) and the error is
// logged once per TTL.
func (s *Site) cachedPlans(ctx context.Context) []sqlstore.Plan {
	if s.opt.Plans == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.plansAt.IsZero() && s.now().Sub(s.plansAt) < s.plansTTL {
		return s.plans
	}
	plans, err := s.opt.Plans(ctx)
	s.plansAt = s.now()
	if err != nil {
		if s.plansErr == nil {
			s.opt.Log.Warn("site: list plans", "err", err)
		}
		s.plansErr = err
		return s.plans // keep showing the last good list
	}
	if s.opt.SelfHost != nil {
		if o, err := s.opt.SelfHost(ctx); err == nil {
			s.offer = &o
		}
	}
	s.plans, s.plansErr = plans, nil
	return plans
}

// ingestURL: the configured ingest address, else the address the visitor
// used (scheme from TLS or the proxy's X-Forwarded-Proto).
func (s *Site) ingestURL(r *http.Request) string {
	if s.opt.IngestURL != "" {
		return strings.TrimRight(s.opt.IngestURL, "/")
	}
	return origin(r)
}

func origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// robots.txt: the public pages may be indexed; the app, API and status
// pages may not.
func (s *Site) robots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	base := strings.TrimRight(s.opt.PublicURL, "/")
	if base == "" {
		base = origin(r)
	}
	fmt.Fprintf(w, "User-agent: *\nAllow: /$\nAllow: /pricing\nAllow: /product/\nAllow: /self-hosted\nAllow: /integrations\nAllow: /legal/\nAllow: /site/\nDisallow: /\n\nSitemap: %s/sitemap.xml\n", base)
}

func (s *Site) sitemap(w http.ResponseWriter, r *http.Request) {
	base := strings.TrimRight(s.opt.PublicURL, "/")
	if base == "" {
		base = origin(r)
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	for _, d := range pageDefs { // pageDefs keeps a stable order
		fmt.Fprintf(&b, "  <url><loc>%s%s</loc></url>\n", template.HTMLEscapeString(base), d.path)
	}
	b.WriteString("</urlset>\n")
	w.Write([]byte(b.String()))
}

// funcs are helpers the templates can call.
var funcs = template.FuncMap{
	// navClass marks the current header link.
	"current": func(nav, want string) template.HTMLAttr {
		if nav == want {
			return `aria-current="page"`
		}
		return ""
	},
}
