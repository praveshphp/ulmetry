package site

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// The plans a fresh SaaS server seeds, with the Free plan turned into a
// 30-day trial (the public-launch setup).
func launchPlans() []sqlstore.Plan {
	return []sqlstore.Plan{
		{ID: 1, Name: "Trial", Default: true, TrialDays: 30, MaxHosts: 1, LogBytesPerDay: 100_000_000,
			SpansPerDay: 100_000, MaxChecks: 5, MinCheckSeconds: 60, MetricDays: 7, LogDays: 1, TraceDays: 1},
		{ID: 2, Name: "Paid", Currency: "usd", PriceMonthly: 1900, PricePerHost: 500, IncludedHosts: 3,
			PricePerLogGB: 50, IncludedLogGB: 10, PricePerMillionSpans: 20, IncludedMillionSpans: 5},
		{ID: 3, Name: "Internal", MaxHosts: 99}, // neither default nor paid: not advertised
	}
}

func newTestSite(t *testing.T, plans []sqlstore.Plan, opt Options) (*Site, http.Handler) {
	t.Helper()
	opt.Plans = func(context.Context) ([]sqlstore.Plan, error) { return plans, nil }
	opt.SessionCookie = "ulm_session"
	opt.MetricDays, opt.LogDays, opt.TraceDays = 365, 7, 3
	s, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Register(mux)
	dashboard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("DASHBOARD")) })
	mux.Handle("/", s.Home(dashboard))
	return s, mux
}

func get(t *testing.T, h http.Handler, path string, signedIn bool) (int, string) {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.Host = "app.example.com"
	if signedIn {
		r.AddCookie(&http.Cookie{Name: "ulm_session", Value: "abc"})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestEveryPageRenders(t *testing.T) {
	// Every optional page turned on.
	all := func(context.Context) (Content, error) {
		c := DefaultContent()
		c.Agencies, c.Compare = true, compareOrder
		return c, nil
	}
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true, PublicURL: "https://app.example.com", Content: all})
	for _, d := range pageDefs {
		code, body := get(t, h, d.path, false)
		if code != 200 {
			t.Fatalf("%s: status %d", d.path, code)
		}
		for _, want := range []string{"<title>" + strings.ReplaceAll(d.title, "&", "&amp;") + "</title>",
			`<link rel="canonical" href="https://app.example.com` + d.path + `">`, "/legal/privacy", "Sign in"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %q", d.path, want)
			}
		}
	}
}

func TestHomeOnlyForSignedOutVisitors(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true})
	if _, body := get(t, h, "/", false); !strings.Contains(body, "See why your site is slow") {
		t.Error("signed out: expected the home page at /")
	}
	if _, body := get(t, h, "/", true); body != "DASHBOARD" {
		t.Errorf("signed in: expected the dashboard at /, got %.60q", body)
	}
	// Other paths always go to the dashboard (its own routes, sign-in).
	for _, p := range []string{"/login", "/hosts/3", "/settings/billing"} {
		if _, body := get(t, h, p, false); body != "DASHBOARD" {
			t.Errorf("%s: expected the dashboard", p)
		}
	}
	// Signed in, public pages link to the dashboard instead of sign-in.
	_, body := get(t, h, "/pricing", true)
	if !strings.Contains(body, "Open dashboard") || strings.Contains(body, `href="/login">Sign in`) {
		t.Error("signed in: header should offer the dashboard")
	}
}

func TestStaleCookieGetsHome(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true,
		ValidSession: func(_ context.Context, token string) bool { return token == "live" }})
	if _, body := get(t, h, "/", true); !strings.Contains(body, "See why your site is slow") { // cookie "abc"
		t.Error("stale cookie: expected the home page")
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "ulm_session", Value: "live"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Body.String() != "DASHBOARD" {
		t.Error("live session: expected the dashboard")
	}
}

func TestCallToActionFollowsSignupAndTrial(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true})
	if _, body := get(t, h, "/", false); !strings.Contains(body, `href="/signup">Start your 30-day free trial`) {
		t.Error("expected the trial button")
	}
	free := launchPlans()
	free[0].TrialDays = 0
	_, h = newTestSite(t, free, Options{SignupOpen: true})
	if _, body := get(t, h, "/", false); !strings.Contains(body, "Create a free account") {
		t.Error("expected the free-account button")
	}
	_, h = newTestSite(t, launchPlans(), Options{SignupOpen: false})
	_, body := get(t, h, "/", false)
	if strings.Contains(body, `href="/signup"`) {
		t.Error("sign-up closed: no sign-up links")
	}
}

func TestPricingShowsLivePlans(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true})
	_, body := get(t, h, "/pricing", false)
	for _, want := range []string{
		"for 30 days", "1 host", "100 MB of logs a day", "100,000 trace spans a day", "5 uptime checks",
		"Keeps metrics 7 days, logs 1 day, traces 1 day",
		"$19", "3 hosts included, then $5 per host", "10 GB of logs included, then $0.50 per GB",
		"5 million trace spans included, then $0.20 per million spans",
		"Keeps metrics 1 year, logs 7 days, traces 3 days", // 0 = server maximum
		`data-monthly="1900"`, `id="estimate"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("pricing: missing %q", want)
		}
	}
	if strings.Contains(body, "Internal") {
		t.Error("a plan that is neither default nor paid must not be advertised")
	}
	// The trial card comes before the paid one.
	if strings.Index(body, "for 30 days") > strings.Index(body, "$19") {
		t.Error("default plan should be listed first")
	}
}

func TestPricingEscapesPlanNames(t *testing.T) {
	plans := launchPlans()
	plans[1].Name = `<script>alert(1)</script>`
	_, h := newTestSite(t, plans, Options{SignupOpen: true})
	_, body := get(t, h, "/pricing", false)
	if strings.Contains(body, "<script>alert(1)") {
		t.Fatal("plan name not escaped")
	}
}

func TestPricingWithoutPlans(t *testing.T) {
	_, h := newTestSite(t, nil, Options{})
	code, body := get(t, h, "/pricing", false)
	if code != 200 || !strings.Contains(body, "Plans are being prepared") || strings.Contains(body, `id="estimate"`) {
		t.Errorf("no plans: status %d", code)
	}
}

func TestPlansCachedAndErrorsTolerated(t *testing.T) {
	calls := 0
	fail := false
	s, err := New(Options{SessionCookie: "ulm_session", Plans: func(context.Context) ([]sqlstore.Plan, error) {
		calls++
		if fail {
			return nil, errors.New("db locked")
		}
		return launchPlans(), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	s.cachedPlans(ctx)
	s.cachedPlans(ctx)
	if calls != 1 {
		t.Fatalf("plans read %d times within the TTL, want 1", calls)
	}
	now = now.Add(time.Minute)
	fail = true
	if got := s.cachedPlans(ctx); len(got) != 3 || calls != 2 {
		t.Fatalf("on error: want the last good list (3 plans), got %d after %d calls", len(got), calls)
	}
}

func TestStaticRobotsSitemap(t *testing.T) {
	s, h := newTestSite(t, nil, Options{PublicURL: "https://app.example.com"})
	for path, want := range map[string]string{
		"/site/site.css":    "--blue",
		"/site/site.js":     "estimator",
		"/robots.txt":       "Sitemap: https://app.example.com/sitemap.xml",
		"/sitemap.xml":      "<loc>https://app.example.com/pricing</loc>",
		"/site/favicon.svg": "<svg",
	} {
		code, body := get(t, h, path, false)
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: status %d, want %q in body", path, code, want)
		}
	}
	// Pages link the assets with a content version.
	if _, body := get(t, h, "/pricing", false); !strings.Contains(body, `/site/site.css?v=`+s.assetV+`"`) || len(s.assetV) != 10 {
		t.Errorf("asset links should carry ?v=%s", s.assetV)
	}
	if code, _ := get(t, h, "/site/nope.css", false); code != 404 {
		t.Errorf("missing static file: status %d", code)
	}
}

func TestInstallCommandUsesIngestAddress(t *testing.T) {
	_, h := newTestSite(t, nil, Options{IngestURL: "https://ingest.example.com/"})
	if _, body := get(t, h, "/", false); !strings.Contains(body, "curl -sSL https://ingest.example.com/install.sh") {
		t.Error("install command should use the ingest address")
	}
	_, h = newTestSite(t, nil, Options{})
	if _, body := get(t, h, "/", false); !strings.Contains(body, "curl -sSL http://app.example.com/install.sh") {
		t.Error("without an ingest address, use the visitor's address")
	}
}

func TestMoneyAndCounts(t *testing.T) {
	for _, c := range []struct {
		got, want string
	}{
		{money("$", 1900), "$19"}, {money("$", 50), "$0.50"}, {money("€", 1234), "€12.34"},
		{symbol("chf") + "5", "CHF 5"}, {count(100000), "100,000"}, {count(999), "999"},
		{bytesPerDay(100_000_000), "100 MB"}, {bytesPerDay(5_000_000_000), "5 GB"}, {bytesPerDay(1_500_000_000), "1.5 GB"},
		{seconds(60), "minute"}, {seconds(300), "5 minutes"}, {seconds(30), "30 seconds"},
		{days(365), "1 year"}, {days(7), "7 days"}, {days(1), "1 day"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// BenchmarkHome: rendering the home page per request must stay cheap.
func BenchmarkHome(b *testing.B) {
	s, err := New(Options{SessionCookie: "ulm_session", SignupOpen: true,
		Plans: func(context.Context) ([]sqlstore.Plan, error) { return launchPlans(), nil }})
	if err != nil {
		b.Fatal(err)
	}
	h := s.Home(http.NotFoundHandler())
	r := httptest.NewRequest("GET", "/", nil)
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
}

func TestSelfHostedPrices(t *testing.T) {
	_, h := newTestSite(t, launchPlans(), Options{SignupOpen: true,
		SelfHost: func(context.Context) (license.Offer, error) {
			return license.Offer{FreeEnabled: true, FreeHosts: 1, PriceMonthly: 300, PriceYearly: 3000, Currency: "usd"}, nil
		}})
	_, body := get(t, h, "/pricing", false)
	for _, want := range []string{"for 1 host", "More hosts: $3 per host per month, or $30 per host per year"} {
		if !strings.Contains(body, want) {
			t.Errorf("pricing: missing %q", want)
		}
	}
	_, body = get(t, h, "/self-hosted", false)
	for _, want := range []string{"Free for 1 host with a free licence key.", "More hosts cost $3 per host per month or $30 per host per year.", "Admin → Licence"} {
		if !strings.Contains(body, want) {
			t.Errorf("self-hosted: missing %q", want)
		}
	}
}
