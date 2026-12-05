package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func httpCheck(url string) sqlstore.Check {
	return sqlstore.Check{ID: 1, OrgID: 1, Name: "web", Kind: "http", Target: url, TimeoutSeconds: 2,
		HTTPMethod: "GET", ExpectedStatus: "200-399", FollowRedirects: true, FailuresToAlert: 2}
}

func TestHTTPProbe(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("Welcome to the shop")) })
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) { time.Sleep(3 * time.Second) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := NewProber(false)
	ctx := context.Background()

	// Duration can read 0 on Windows, whose clock ticks every ~0.5 ms; a
	// localhost request is faster than that (/slow below checks timing).
	if r := p.Probe(ctx, httpCheck(srv.URL+"/ok")); !r.OK || r.StatusCode != 200 || r.Duration < 0 {
		t.Errorf("/ok = %+v", r)
	}
	if r := p.Probe(ctx, httpCheck(srv.URL+"/boom")); r.OK || !strings.Contains(r.Error, "unexpected status 500") {
		t.Errorf("/boom = %+v", r)
	}
	c := httpCheck(srv.URL + "/ok")
	c.Keyword = "shop"
	if r := p.Probe(ctx, c); !r.OK {
		t.Errorf("keyword present: %+v", r)
	}
	c.Keyword = "checkout"
	if r := p.Probe(ctx, c); r.OK || !strings.Contains(r.Error, "keyword") {
		t.Errorf("keyword missing: %+v", r)
	}
	c = httpCheck(srv.URL + "/moved")
	if r := p.Probe(ctx, c); !r.OK || r.StatusCode != 200 {
		t.Errorf("redirect followed: %+v", r)
	}
	c.FollowRedirects, c.ExpectedStatus = false, "200"
	if r := p.Probe(ctx, c); r.OK || r.StatusCode != 302 {
		t.Errorf("redirect not followed: %+v", r)
	}
	if r := p.Probe(ctx, httpCheck(srv.URL+"/slow")); r.OK || r.Error != "timed out" {
		t.Errorf("/slow = %+v", r)
	}
}

func TestHTTPSProbeReadsCertExpiry(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	p := NewProber(false)
	// Without trusting the test CA the certificate is rejected: down.
	if r := p.Probe(context.Background(), httpCheck(srv.URL)); r.OK || !strings.Contains(r.Error, "certificate") {
		t.Errorf("untrusted cert = %+v", r)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	p.tlsConfig = &tls.Config{RootCAs: pool}
	r := p.Probe(context.Background(), httpCheck(srv.URL))
	if !r.OK || !r.TLSExpiry.Equal(srv.Certificate().NotAfter) {
		t.Errorf("trusted cert = %+v", r)
	}
}

func TestTCPProbeAndBlockPrivate(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	tcp := sqlstore.Check{Kind: "tcp", Target: ln.Addr().String(), TimeoutSeconds: 2}
	if r := NewProber(false).Probe(context.Background(), tcp); !r.OK {
		t.Errorf("open port = %+v", r)
	}
	if r := NewProber(true).Probe(context.Background(), tcp); r.OK || !strings.Contains(r.Error, "blocked") {
		t.Errorf("blocked loopback = %+v", r)
	}
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := closed.Addr().String()
	closed.Close()
	if r := NewProber(false).Probe(context.Background(), sqlstore.Check{Kind: "tcp", Target: addr, TimeoutSeconds: 2}); r.OK {
		t.Errorf("closed port = %+v", r)
	}
}

func TestStatusSpec(t *testing.T) {
	cases := []struct {
		spec string
		code int
		want bool
	}{{"200-399", 301, true}, {"200-399", 404, false}, {"200,301", 301, true}, {"200, 404 ", 404, true}, {"", 204, true}, {"", 500, false}}
	for _, c := range cases {
		if got := StatusMatches(c.spec, c.code); got != c.want {
			t.Errorf("StatusMatches(%q, %d) = %v", c.spec, c.code, got)
		}
	}
	for spec, ok := range map[string]bool{"200-399": true, "200,301": true, "abc": false, "399-200": false, "99": false} {
		if ValidStatusSpec(spec) != ok {
			t.Errorf("ValidStatusSpec(%q) != %v", spec, ok)
		}
	}
}

// TestServiceIncidents drives the state machine with a scripted prober.
func TestServiceIncidents(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlstore.Open(ctx, filepath.Join(dir, "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	org, _ := store.CreateOrg(ctx, "A", "a")
	c, _ := store.CreateCheck(ctx, sqlstore.Check{OrgID: org.ID, Name: "shop", Kind: "http", Target: "http://x",
		IntervalSeconds: 60, TimeoutSeconds: 5, FailuresToAlert: 2, Enabled: true})
	m := metricstore.New(filepath.Join(dir, "data"), metricstore.Options{}, slog.New(slog.DiscardHandler))
	defer m.Close()
	s := NewService(store, m, NewProber(false), slog.New(slog.DiscardHandler))

	results := []Result{{OK: true}, {Error: "boom"}, {Error: "boom again"}, {OK: true}}
	now := time.Now()
	for i, r := range results {
		r := r
		s.probe = func(context.Context, sqlstore.Check) Result { return r }
		s.now = func() time.Time { return now.Add(time.Duration(i) * time.Minute) }
		s.RunOnce(ctx, c)
		st := s.States(org.ID)[c.ID]
		switch i {
		case 1:
			if st.Status != StatusUp || st.ConsecutiveFailures != 1 {
				t.Errorf("after 1 failure: %+v (one failure is not down)", st)
			}
		case 2:
			if st.Status != StatusDown || st.IncidentID == 0 || !st.DownSince.Equal(now.Add(time.Minute)) {
				t.Errorf("after 2 failures: %+v", st)
			}
		case 3:
			if st.Status != StatusUp || st.IncidentID != 0 {
				t.Errorf("after recovery: %+v", st)
			}
		}
	}
	inc, _ := store.ListIncidents(ctx, org.ID, c.ID, 10)
	if len(inc) != 1 || inc[0].EndedAt.IsZero() || inc[0].EndedAt.Sub(inc[0].StartedAt) != 2*time.Minute {
		t.Errorf("incidents = %+v", inc)
	}
	pct := UptimePercent(inc, now, now.Add(10*time.Minute))
	if pct != 80 {
		t.Errorf("uptime = %v%%, want 80", pct)
	}
}

func TestPingLoopback(t *testing.T) {
	r := NewProber(false).Probe(context.Background(), sqlstore.Check{Kind: "ping", Target: "127.0.0.1", TimeoutSeconds: 2})
	if strings.Contains(r.Error, "not permitted") {
		t.Skip("ICMP not permitted for this user:", r.Error)
	}
	if !r.OK {
		t.Errorf("ping 127.0.0.1 = %+v", r)
	}
}

// BenchmarkRecord1000Checks: scheduling + recording overhead for 1,000
// checks with a no-op probe (network time excluded) — what one second of
// the scheduler costs when every check is due.
func BenchmarkRecord1000Checks(b *testing.B) {
	ctx := context.Background()
	dir := b.TempDir()
	store, _ := sqlstore.Open(ctx, filepath.Join(dir, "config.db"))
	defer store.Close()
	org, _ := store.CreateOrg(ctx, "A", "a")
	for i := 0; i < 1000; i++ {
		store.CreateCheck(ctx, sqlstore.Check{OrgID: org.ID, Name: "c", Kind: "tcp", Target: "x:1", IntervalSeconds: 30, TimeoutSeconds: 5, FailuresToAlert: 2, Enabled: true})
	}
	m := metricstore.New(filepath.Join(dir, "data"), metricstore.Options{}, slog.New(slog.DiscardHandler))
	defer m.Close()
	s := NewService(store, m, NewProber(false), slog.New(slog.DiscardHandler))
	s.probe = func(context.Context, sqlstore.Check) Result { return Result{OK: true, Duration: time.Millisecond} }
	s.sync(ctx)
	now := time.Now()
	b.ResetTimer()
	for b.Loop() {
		now = now.Add(31 * time.Second)
		s.now = func() time.Time { return now }
		for _, c := range s.due() {
			s.RunOnce(ctx, c)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N)/1000, "µs/check")
}
