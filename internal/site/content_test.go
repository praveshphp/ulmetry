package site

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func withContent(c Content) func(context.Context) (Content, error) {
	return func(context.Context) (Content, error) { return c, nil }
}

// By default the website is what it was before Admin → Website existed:
// optional pages are off and missing from the sitemap.
func TestOptionalPagesOffByDefault(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true})
	for _, p := range []string{"/for-agencies", "/compare/datadog", "/compare/new-relic", "/compare/uptimerobot"} {
		if code, _ := get(t, h, p, false); code != 404 {
			t.Errorf("%s: %d, want 404 while off", p, code)
		}
	}
	_, body := get(t, h, "/sitemap.xml", false)
	if strings.Contains(body, "/compare/") || strings.Contains(body, "/for-agencies") {
		t.Errorf("sitemap lists pages that are off:\n%s", body)
	}
	_, home := get(t, h, "/", false)
	if strings.Contains(home, "/demo") || strings.Contains(home, "/for-agencies") {
		t.Error("home links a page or demo that is off")
	}
}

func TestAgencyFocus(t *testing.T) {
	c := DefaultContent()
	c.Focus, c.Agencies, c.DemoOrg = FocusAgencies, true, 7
	c.Products = []string{"uptime", "apm"} // reordered, three left out
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true, Content: withContent(c)})
	_, home := get(t, h, "/", false)
	for _, want := range []string{"Every client site and server on one screen.", `href="/for-agencies"`, `href="/demo"`, "Try the demo"} {
		if !strings.Contains(home, want) {
			t.Errorf("home: missing %q", want)
		}
	}
	// Menu and tour follow the chosen order; "five jobs" only with all five.
	menu := home[strings.Index(home, `id="products"`):strings.Index(home, "</nav>")]
	if strings.Index(menu, "/product/uptime") > strings.Index(menu, "/product/apm") || strings.Contains(menu, "/product/logs") {
		t.Errorf("menu order or contents wrong:\n%s", menu)
	}
	main := home[strings.Index(home, `<main`):strings.Index(home, "</main>")]
	if strings.Contains(main, "Log management") || strings.Index(main, "<h3>Uptime and status pages</h3>") > strings.Index(main, "<h3>APM and traces</h3>") {
		t.Error("home tour doesn't follow the chosen products")
	}
	if strings.Contains(home, "five jobs") {
		t.Error(`"five jobs" with two products`)
	}
	// Pages left out stay online and in the footer.
	if code, _ := get(t, h, "/product/logs", false); code != 200 {
		t.Error("a product page left out of the menu must stay online")
	}
	if foot := home[strings.Index(home, `class="foot"`):]; !strings.Contains(foot, "/product/logs") {
		t.Error("footer must list every product page")
	}
	if code, body := get(t, h, "/for-agencies", false); code != 200 || !strings.Contains(body, "One organisation per client") {
		t.Errorf("/for-agencies: %d", code)
	}
}

func TestCustomHeadline(t *testing.T) {
	c := DefaultContent()
	c.Headline, c.Subhead = "Monitoring for <b>shops</b>", "Short text."
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true, Content: withContent(c)})
	_, home := get(t, h, "/", false)
	if !strings.Contains(home, "Monitoring for &lt;b&gt;shops&lt;/b&gt;") || !strings.Contains(home, "Short text.") {
		t.Error("custom headline missing or not escaped")
	}
}

func TestComparePages(t *testing.T) {
	c := DefaultContent()
	c.Compare = []string{"uptimerobot"}
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true, Content: withContent(c)})
	code, body := get(t, h, "/compare/uptimerobot", false)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{"Ulmetry vs UptimeRobot", "UptimeRobot is the better choice when", "isn’t affiliated", compareChecked, `data-label="UptimeRobot"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if code, _ := get(t, h, "/compare/datadog", false); code != 404 {
		t.Error("a comparison that is off must 404")
	}
	if !strings.Contains(body, `href="/compare/uptimerobot"`) || strings.Contains(body, `href="/compare/datadog"`) {
		t.Error("footer should list only the comparisons that are on")
	}
}

func TestSourceCookie(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true})
	for q, want := range map[string]string{"?ref=LowEndTalk": "lowendtalk", "?utm_source=reddit&ref=": "reddit", "?ref=%3Cscript%3E": "", "": ""} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/pricing"+q, nil))
		var got string
		for _, ck := range w.Result().Cookies() {
			if ck.Name == SourceCookie {
				got = ck.Value
				if !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode {
					t.Error("cookie flags")
				}
			}
		}
		if got != want {
			t.Errorf("%q: cookie %q, want %q", q, got, want)
		}
	}
}

func TestContentValidate(t *testing.T) {
	for _, c := range []Content{
		{Focus: "everyone"},
		{Focus: FocusGeneral, Headline: strings.Repeat("x", 121)},
		{Focus: FocusGeneral, Products: []string{"billing"}},
		{Focus: FocusGeneral, Compare: []string{"splunk"}},
		{Focus: FocusGeneral, DemoOrg: -1},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v: expected an error", c)
		}
	}
	c := Content{Focus: FocusAgencies, Headline: "  Hi  ", Products: []string{"logs", "logs", "apm"}}
	if err := c.Validate(); err != nil || c.Headline != "Hi" || len(c.Products) != 2 || c.Compare == nil {
		t.Errorf("cleaned: %+v %v", c, err)
	}
	if got := ParseContent("{broken"); got.Focus != FocusGeneral || len(got.Products) != 5 {
		t.Errorf("broken JSON should give the defaults: %+v", got)
	}
	if got := ParseContent(""); len(got.Products) != 5 {
		t.Error("empty setting should give every product")
	}
}
