package manual

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	src := "# Title with `code`\n\nSome **bold**, *italic*, `x<y` and [a link](/docs/agents).\n\n" +
		"## Install\n\n1. First\n2. Second\n   ```bash Linux\n   echo hi\n   ```\n3. Third\n\n- a\n  - nested\n- b\n\n" +
		"```powershell Windows\n.\\ulm-server.exe serve\n```\n\n> **Note:** careful.\n\n| A | B |\n|---|---|\n| 1 | `2` |\n\n" +
		"![The hosts page](img/hosts.png)\n\n<script>alert(1)</script>\n\n[x](javascript:alert(1))\n"
	body, title, heads := render(src)
	for _, want := range []string{
		`<h1 id="title-with-code">Title with <code>code</code>`,
		`<strong>bold</strong>`, `<em>italic</em>`, `<code>x&lt;y</code>`, `<a href="/docs/agents">a link</a>`,
		`<h2 id="install">`, `<ol>`, `<li>First`, `<div class="code-label">Linux</div>`, `echo hi`,
		`<ul>`, `<li>nested`, `<div class="code-label">Windows</div>`, `.\ulm-server.exe serve`,
		`<div class="note"><p><strong>Note:</strong> careful.</p>`,
		`<th>A</th>`, `<td><code>2</code></td>`,
		`<figure><a href="img/hosts.png"`, `<figcaption>The hosts page</figcaption>`,
		`&lt;script&gt;alert(1)&lt;/script&gt;`, `<a href="#">x</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Error("raw HTML passed through")
	}
	if title != "Title with code" || len(heads) != 1 || heads[0].ID != "install" {
		t.Errorf("title %q heads %+v", title, heads)
	}
	// The third item comes after the nested code block, in the same list.
	if strings.Count(body, "<ol>") != 1 || !strings.Contains(body, "<li>Third") {
		t.Errorf("list broken by the code block:\n%s", body)
	}
}

func newManual(t *testing.T, public, super bool) http.Handler {
	t.Helper()
	m, err := New(Options{
		Public:     func(context.Context) bool { return public },
		SuperAdmin: func(*http.Request) bool { return super },
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	m.Register(mux)
	return mux
}

func get(h http.Handler, path string) (int, string) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w.Code, w.Body.String()
}

func TestAccess(t *testing.T) {
	locked := newManual(t, false, false)
	if code, body := get(locked, "/docs/"); code != http.StatusForbidden || !strings.Contains(body, "isn't public yet") {
		t.Fatalf("locked: %d", code)
	}
	if code, _ := get(locked, "/docs/manual.css"); code != 200 {
		t.Error("stylesheet should load on the locked page")
	}
	for _, h := range []http.Handler{newManual(t, false, true), newManual(t, true, false)} {
		if code, body := get(h, "/docs/"); code != 200 || !strings.Contains(body, "Ulmetry manual") {
			t.Fatalf("allowed: %d", code)
		}
	}
	h := newManual(t, true, false)
	if code, _ := get(h, "/docs/nope"); code != 404 {
		t.Error("unknown page")
	}
	if code, _ := get(h, "/docs/img/../manual.go"); code == 200 {
		t.Error("path traversal")
	}
	if code, _ := get(h, "/docs"); code != http.StatusMovedPermanently {
		t.Error("/docs should redirect to /docs/")
	}
	// Screenshots are served as JPEG to readers, and refused to others.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/docs/img/hosts.jpg", nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Body.Len() < 10000 {
		t.Errorf("image: %d %q %d bytes", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	if code, _ := get(locked, "/docs/img/hosts.jpg"); code != http.StatusForbidden {
		t.Errorf("image while locked: %d", code)
	}
}

// TestEveryPage renders every page and checks that each image and
// internal link it uses exists.
func TestEveryPage(t *testing.T) {
	h := newManual(t, true, false)
	m, _ := New(Options{})
	imgs, _ := fs.Sub(files, "img")
	pages := map[string]bool{}
	for _, s := range m.Pages() {
		pages[s] = true
	}
	imgRe := regexp.MustCompile(`src="img/([^"]+)"`)
	linkRe := regexp.MustCompile(`href="/docs/([a-z0-9-]*)(#[^"]*)?"`)
	// Section ids of every page, to check #anchors in links.
	ids := map[string]map[string]bool{}
	idRe := regexp.MustCompile(` id="([a-z0-9-]+)"`)
	for _, s := range m.Pages() {
		ids[s] = map[string]bool{}
		for _, mm := range idRe.FindAllStringSubmatch(string(m.pages[s].Body), -1) {
			ids[s][mm[1]] = true
		}
	}
	for _, s := range m.Pages() {
		path := "/docs/" + s
		if s == "index" {
			path = "/docs/"
		}
		code, body := get(h, path)
		if code != 200 {
			t.Fatalf("%s: %d", s, code)
		}
		for _, mm := range imgRe.FindAllStringSubmatch(body, -1) {
			if _, err := fs.Stat(imgs, mm[1]); err != nil {
				t.Errorf("%s: missing image %s", s, mm[1])
			}
		}
		for _, mm := range linkRe.FindAllStringSubmatch(body, -1) {
			target := mm[1]
			if target == "" {
				target = "index"
			}
			if target != "img" && !pages[target] {
				t.Errorf("%s: link to missing page /docs/%s", s, mm[1])
			} else if anchor := strings.TrimPrefix(mm[2], "#"); anchor != "" && !ids[target][anchor] {
				t.Errorf("%s: link to missing section /docs/%s#%s", s, mm[1], anchor)
			}
		}
	}
}
