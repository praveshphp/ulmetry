package apm

import (
	"fmt"
	"testing"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

func TestNormalize(t *testing.T) {
	cfg := Config{
		Routes: []RouteRule{{Match: "/product/*", Name: "/product/:slug"}, {Match: "/api/v2/**", Name: "/api/v2/*"}},
		Ignore: []string{"/health", "/wp-admin/**"},
	}
	cases := map[string]string{
		"/":          "/",
		"/post/123":  "/post/:id",
		"/post/123/": "/post/:id",
		"/order/550e8400-e29b-41d4-a716-446655440000": "/order/:uuid",
		"/file/d41d8cd98f00b204e9800998ecf8427e":      "/file/:hash",
		"/archive/2026-12-05":                         "/archive/:date",
		"/reset/aB3dE5gH7jK9mN1pQ3sT":                 "/reset/:token",
		"/blog/my-first-post-2026":                    "/blog/my-first-post-2026",
		"/shop?page=2&sort=price":                     "/shop",
		"/product/blue-shoes":                         "/product/:slug",
		"/api/v2/users/7/orders":                      "/api/v2/*",
		"/wp-content/themes/x/style.css?ver=6":        "(static)",
		"/logo.PNG":                                   "(static)",
	}
	for in, want := range cases {
		got, ok := cfg.Normalize(in)
		if !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, ignored := range []string{"/health", "/wp-admin/admin-ajax.php", "/wp-admin"} {
		if _, ok := cfg.Normalize(ignored); ok {
			t.Errorf("%q should be ignored", ignored)
		}
	}
	cfg.StaticAssets = "ignore"
	if _, ok := cfg.Normalize("/app.js"); ok {
		t.Error("static asset not ignored")
	}
}

func sample(samples []*pb.Sample, name string, labels map[string]string) (float64, bool) {
next:
	for _, s := range samples {
		if s.Name != name {
			continue
		}
		for k, v := range labels {
			found := false
			for _, l := range s.Labels {
				if l.Name == k && l.Value == v {
					found = true
				}
			}
			if !found {
				continue next
			}
		}
		return s.Value, true
	}
	return 0, false
}

func TestAggregatorCountsAndHistogram(t *testing.T) {
	a := New(Config{})
	for i := 0; i < 8; i++ {
		a.Observe("nginx", "get", fmt.Sprintf("/post/%d", i), 200, 0.03, true) // ≤ 0.05 bucket
	}
	a.Observe("nginx", "GET", "/post/9", 502, 2, true) // ≤ 2.5
	a.Observe("nginx", "GET", "/post/10", 404, 0, false)
	a.Observe("nginx", "BREW", "/coffee", 418, 0.001, true)

	if s := a.Samples(); len(s) == 0 || s[0].Value != 0 {
		t.Fatalf("first flush should send new series at 0: %v", s)
	}
	s := a.Samples()
	route := map[string]string{"service": "nginx", "method": "GET", "route": "/post/:id", "source": "access_log"}
	with := func(k, v string) map[string]string {
		m := map[string]string{k: v}
		for a, b := range route {
			m[a] = b
		}
		return m
	}
	checks := []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"http_server_requests_total", with("status_class", "2xx"), 8},
		{"http_server_requests_total", with("status_class", "5xx"), 1},
		{"http_server_requests_total", with("status_class", "4xx"), 1},
		{"http_server_request_duration_seconds_bucket", with("le", "0.025"), 0},
		{"http_server_request_duration_seconds_bucket", with("le", "0.05"), 8},
		{"http_server_request_duration_seconds_bucket", with("le", "2.5"), 9},
		{"http_server_request_duration_seconds_bucket", with("le", "+Inf"), 9},
		{"http_server_request_duration_seconds_count", route, 9}, // the untimed 404 isn't in the histogram
	}
	for _, c := range checks {
		if got, ok := sample(s, c.name, c.labels); !ok || got != c.want {
			t.Errorf("%s %v = %v (ok=%v), want %v", c.name, c.labels, got, ok, c.want)
		}
	}
	if _, ok := sample(s, "http_server_requests_total", map[string]string{"method": "OTHER", "route": "/coffee"}); !ok {
		t.Error("unknown method not mapped to OTHER")
	}
}

func TestRouteCapAndIdleExpiry(t *testing.T) {
	a := New(Config{MaxRoutes: 2})
	now := time.Now()
	a.now = func() time.Time { return now }
	a.Observe("s", "GET", "/a", 200, 0, false)
	a.Observe("s", "GET", "/b", 200, 0, false)
	a.Observe("s", "GET", "/c", 200, 0, false) // over the cap
	if _, ok := sample(a.Samples(), "http_server_requests_total", map[string]string{"route": "(other)"}); !ok || a.Overflow != 1 {
		t.Errorf("cap not applied (overflow %d)", a.Overflow)
	}
	now = now.Add(2 * time.Hour)
	if got := a.Samples(); len(got) != 0 {
		t.Errorf("idle routes still sent: %d samples", len(got))
	}
}

func TestObserveEntry(t *testing.T) {
	a := New(Config{})
	a.ObserveEntry(&pb.LogEntry{Service: "nginx", Fields: []*pb.Label{
		{Name: "method", Value: "POST"}, {Name: "path", Value: "/checkout"}, {Name: "status", Value: "500"}, {Name: "duration_ms", Value: "1500.0"}}})
	a.ObserveEntry(&pb.LogEntry{Service: "app", Message: "not a request"})
	a.Samples() // the first flush sends new series at 0
	s := a.Samples()
	if v, ok := sample(s, "http_server_request_duration_seconds_sum", map[string]string{"route": "/checkout"}); !ok || v != 1.5 {
		t.Errorf("sum = %v %v", v, ok)
	}
	if len(s) != 1+12+2 {
		t.Errorf("got %d samples, want 15 (1 counter + 12 buckets + sum + count)", len(s))
	}
}

// BenchmarkObserve: access-log lines per second the agent can turn into
// metrics (target: far above any single server's request rate).
func BenchmarkObserve(b *testing.B) {
	a := New(Config{})
	paths := make([]string, 1000)
	for i := range paths {
		paths[i] = fmt.Sprintf("/product/%d?ref=home", i)
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		a.Observe("nginx", "GET", paths[i%len(paths)], 200, 0.042, true)
		i++
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "lines/s")
}
