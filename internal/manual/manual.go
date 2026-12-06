// Package manual serves the illustrated user manual at /docs: Markdown
// pages and screenshots embedded in the binary (internal/manual/pages and
// internal/manual/img), rendered once at start-up.
//
// Access: while the manual isn't public (Admin → Launch → "Public
// manual"), only signed-in super-admins can open it.
package manual

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// The go:embed directive copies the pages, screenshots and stylesheet into
// the binary.
//
//go:embed pages/*.md img/* manual.css manual.js
var files embed.FS

// Section groups pages in the sidebar.
type Section struct {
	Title string
	Pages []string // slugs, in order
}

// toc is the sidebar: the reading order of the manual.
var toc = []Section{
	{"Start here", []string{"index", "concepts"}},
	{"Install the server", []string{"install-linux", "install-windows", "install-docker", "production"}},
	{"Super-admin", []string{"super-admin", "saas", "billing-setup", "licences-admin"}},
	{"Customers", []string{"hosted", "self-hosted", "team"}},
	{"Monitoring", []string{"agents", "apps", "dashboard", "uptime-alerts"}},
	{"Reference", []string{"commands", "troubleshooting"}},
}

// Page is one rendered page.
type Page struct {
	Slug, Title string
	Body        template.HTML
	Heads       []Heading
	Prev, Next  *Page
	Section     string
}

// Options configure access.
type Options struct {
	// Public reports whether everyone may read the manual.
	Public func(ctx context.Context) bool
	// SuperAdmin reports whether the request comes from a signed-in
	// super-admin.
	SuperAdmin func(r *http.Request) bool
}

// Manual serves the pages.
type Manual struct {
	opt    Options
	pages  map[string]*Page
	order  []*Page
	layout *template.Template
	imgs   fs.FS
}

// New renders every page; it fails on a missing page or broken layout,
// which the tests catch.
func New(opt Options) (*Manual, error) {
	m := &Manual{opt: opt, pages: map[string]*Page{}}
	for _, sec := range toc {
		for _, s := range sec.Pages {
			src, err := files.ReadFile("pages/" + s + ".md")
			if err != nil {
				return nil, fmt.Errorf("manual: page %s: %w", s, err)
			}
			body, title, heads := render(string(src))
			p := &Page{Slug: s, Title: title, Body: template.HTML(body), Heads: heads, Section: sec.Title}
			m.pages[s] = p
			m.order = append(m.order, p)
		}
	}
	for i, p := range m.order {
		if i > 0 {
			p.Prev = m.order[i-1]
		}
		if i+1 < len(m.order) {
			p.Next = m.order[i+1]
		}
	}
	t, err := template.New("layout").Parse(layoutHTML)
	if err != nil {
		return nil, err
	}
	m.layout = t
	m.imgs, _ = fs.Sub(files, "img")
	return m, nil
}

// Register adds /docs routes to mux.
func (m *Manual) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs/", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /docs/{page...}", m.serve)
}

func (m *Manual) allowed(r *http.Request) bool {
	if m.opt.Public != nil && m.opt.Public(r.Context()) {
		return true
	}
	return m.opt.SuperAdmin != nil && m.opt.SuperAdmin(r)
}

func (m *Manual) serve(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("page")
	// The stylesheet and script are not secret.
	if name == "manual.css" || name == "manual.js" {
		b, _ := files.ReadFile(name)
		ct := "text/css; charset=utf-8"
		if strings.HasSuffix(name, ".js") {
			ct = "text/javascript; charset=utf-8"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(b)
		return
	}
	if !m.allowed(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, lockedHTML)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Vary", "Cookie")
	if img, ok := strings.CutPrefix(name, "img/"); ok {
		if strings.Contains(img, "/") || strings.HasPrefix(img, ".") {
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, m.imgs, path.Clean(img))
		return
	}
	slugName := strings.TrimSuffix(name, "/")
	if slugName == "" {
		slugName = "index"
	}
	p, ok := m.pages[slugName]
	if !ok {
		http.NotFound(w, r)
		return
	}
	var buf bytes.Buffer
	if err := m.layout.Execute(&buf, map[string]any{"Page": p, "TOC": m.tocView(p)}); err != nil {
		http.Error(w, "this page could not be shown", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}

type tocLink struct {
	Slug, Title string
	Current     bool
}

type tocSection struct {
	Title string
	Links []tocLink
}

func (m *Manual) tocView(cur *Page) []tocSection {
	var out []tocSection
	for _, sec := range toc {
		ts := tocSection{Title: sec.Title}
		for _, s := range sec.Pages {
			p := m.pages[s]
			ts.Links = append(ts.Links, tocLink{Slug: s, Title: p.Title, Current: p == cur})
		}
		out = append(out, ts)
	}
	return out
}

// Pages lists the page slugs in reading order (for tests).
func (m *Manual) Pages() []string {
	var out []string
	for _, p := range m.order {
		out = append(out, p.Slug)
	}
	return out
}

var lockedHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Manual | Ulmetry</title><link rel="stylesheet" href="/docs/manual.css"></head>
<body><main class="locked"><h1>The manual isn't public yet</h1>
<p>Only administrators of this server can read it for now. ` + html.EscapeString("Sign in as a super-admin, then open /docs again.") + `</p>
<p><a class="btn" href="/login">Sign in</a></p></main></body></html>`

const layoutHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="robots" content="noindex">
<title>{{if eq .Page.Slug "index"}}Ulmetry manual{{else}}{{.Page.Title}} | Ulmetry manual{{end}}</title>
<link rel="stylesheet" href="/docs/manual.css">
<script>try{var t=localStorage.getItem('ulm.theme');if(t==='light'||t==='dark')document.documentElement.dataset.theme=t}catch(e){}</script>
<script src="/docs/manual.js" defer></script>
</head>
<body>
<header class="bar">
  <a class="brand" href="/docs/"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="M1 9h3l2-6 4 10 2-4h3"/></svg>Ulmetry manual</a>
  <button class="menu" type="button" aria-expanded="false" aria-controls="side">Contents</button>
  <a class="to-app" href="/">Open the dashboard</a>
</header>
<div class="shell">
  <nav id="side" class="side" aria-label="Manual">
    {{range .TOC}}<h2>{{.Title}}</h2><ul>{{range .Links}}<li><a href="/docs/{{if ne .Slug "index"}}{{.Slug}}{{end}}"{{if .Current}} aria-current="page"{{end}}>{{.Title}}</a></li>{{end}}</ul>{{end}}
  </nav>
  <main class="doc">
    <p class="crumb">{{.Page.Section}}</p>
    <article>{{.Page.Body}}</article>
    <nav class="pager" aria-label="Previous and next page">
      {{with .Page.Prev}}<a class="prev" href="/docs/{{if ne .Slug "index"}}{{.Slug}}{{end}}"><span>Previous</span>{{.Title}}</a>{{end}}
      {{with .Page.Next}}<a class="next" href="/docs/{{.Slug}}"><span>Next</span>{{.Title}}</a>{{end}}
    </nav>
  </main>
  {{if .Page.Heads}}<aside class="toc" aria-label="On this page"><h2>On this page</h2><ul>{{range .Page.Heads}}<li class="l{{.Level}}"><a href="#{{.ID}}">{{.Text}}</a></li>{{end}}</ul></aside>{{end}}
</div>
</body>
</html>`
