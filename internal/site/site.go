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
	"slices"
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
	// Content returns the super-admin's website settings (Admin → Website).
	// Nil: the defaults.
	Content func(ctx context.Context) (Content, error)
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
	content   Content        // cached with the plans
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
	// Optional pages: online only when turned on in Admin → Website.
	{"/for-agencies", "agencies.html", "Monitoring for agencies and web hosts | Ulmetry",
		"Uptime, certificate expiry, slow pages, PHP errors and server health for every client site you host, with a status page per client.", ""},
	{"/compare/datadog", "compare.html", "Ulmetry vs Datadog | Ulmetry",
		"How Ulmetry and Datadog compare for teams that run their own Linux servers: features, hosting and how you pay.", ""},
	{"/compare/new-relic", "compare.html", "Ulmetry vs New Relic | Ulmetry",
		"How Ulmetry and New Relic compare: APM from access logs or language agents, hosting, and how you pay.", ""},
	{"/compare/uptimerobot", "compare.html", "Ulmetry vs UptimeRobot | Ulmetry",
		"UptimeRobot tells you a site is down; Ulmetry also shows why. How the two compare.", ""},
}

// New parses the templates. It fails only if a template is broken, which
// the tests catch before release.
func New(opt Options) (*Site, error) {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	s := &Site{opt: opt, pages: map[string]*page{}, now: time.Now, plansTTL: 30 * time.Second, content: DefaultContent()}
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
	if !ok || !s.cachedContent(r.Context()).pageOn(p.path) {
		http.NotFound(w, r)
		return
	}
	rememberSource(w, r)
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

	// From Admin → Website.
	Focus             string        // FocusGeneral or FocusAgencies
	Headline, Subhead string        // the home page hero
	Products          []productLink // product pages in the menu and the home tour, in order
	AllProducts       []productLink // every product page (footer)
	Agencies          bool          // /for-agencies is online
	CompareLinks      []Link        // comparison pages that are online (footer)
	Demo              bool          // a demo is set up: show "Try the demo"
	Compare           *comparison   // only on /compare/...
	CompareChecked    string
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
	s.applyContent(&v, s.cachedContent(r.Context()))
	return v
}

// applyContent fills the parts of the view the super-admin controls.
func (s *Site) applyContent(v *View, c Content) {
	v.Focus = c.Focus
	v.Headline, v.Subhead = c.hero()
	for _, k := range c.Products {
		v.Products = append(v.Products, productLinks[k])
	}
	for _, k := range productKeys {
		v.AllProducts = append(v.AllProducts, productLinks[k])
	}
	v.Agencies = c.Agencies
	for _, k := range compareOrder {
		if slices.Contains(c.Compare, k) {
			v.CompareLinks = append(v.CompareLinks, Link{"Ulmetry vs " + comparisons[k].Name, "/compare/" + k})
		}
	}
	v.Demo = c.DemoOrg > 0
	if k, ok := strings.CutPrefix(v.Path, "/compare/"); ok {
		if cmp, found := comparisons[k]; found {
			v.Compare = &cmp
			v.CompareChecked = compareChecked
		}
	}
}

// cachedContent returns the website settings, read with the plans.
func (s *Site) cachedContent(ctx context.Context) Content {
	s.cachedPlans(ctx) // refreshes everything cached together
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.content
}

// cachedPlans returns the plans, re-read at most every plansTTL. If the
// read fails the pages still render (without prices) and the error is
// logged once per TTL.
func (s *Site) cachedPlans(ctx context.Context) []sqlstore.Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.plansAt.IsZero() && s.now().Sub(s.plansAt) < s.plansTTL {
		return s.plans
	}
	s.plansAt = s.now()
	if s.opt.Content != nil {
		if c, err := s.opt.Content(ctx); err == nil {
			s.content = c
		}
	}
	if s.opt.Plans == nil {
		return nil
	}
	plans, err := s.opt.Plans(ctx)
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
	fmt.Fprintf(w, "User-agent: *\nAllow: /$\nAllow: /pricing\nAllow: /product/\nAllow: /self-hosted\nAllow: /integrations\nAllow: /for-agencies\nAllow: /compare/\nAllow: /legal/\nAllow: /site/\nDisallow: /\n\nSitemap: %s/sitemap.xml\n", base)
}

func (s *Site) sitemap(w http.ResponseWriter, r *http.Request) {
	base := strings.TrimRight(s.opt.PublicURL, "/")
	if base == "" {
		base = origin(r)
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	c := s.cachedContent(r.Context())
	for _, d := range pageDefs { // pageDefs keeps a stable order
		if !c.pageOn(d.path) {
			continue // pages turned off in Admin → Website
		}
		fmt.Fprintf(&b, "  <url><loc>%s%s</loc></url>\n", template.HTMLEscapeString(base), d.path)
	}
	b.WriteString("</urlset>\n")
	w.Write([]byte(b.String()))
}

// SourceCookie remembers where a visitor came from (the ref or utm_source
// of the link they followed), so sign-up can record it for Admin → Growth.
// It holds only that short word, is first-party and lasts 30 days.
const SourceCookie = "ulm_src"

// rememberSource sets SourceCookie when the page was opened from a link
// with ?ref= or ?utm_source=. A later link with a new source replaces it.
func rememberSource(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	src := CleanSource(q.Get("ref"))
	if src == "" {
		src = CleanSource(q.Get("utm_source"))
	}
	if src == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: SourceCookie, Value: src, Path: "/", MaxAge: 30 * 24 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
}

// CleanSource keeps a source word safe to store and show: lower case
// letters, digits, ".", "_" and "-", at most 40 characters. Anything else
// gives "".
func CleanSource(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || len(v) > 40 {
		return ""
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return ""
		}
	}
	return v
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
