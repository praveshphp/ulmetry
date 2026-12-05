package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSplitDomains(t *testing.T) {
	cfg := Config{AppDomain: "app.example.com", IngestDomain: "ingest.example.com"}
	applyDomainDefaults(&cfg)
	if cfg.PublicURL != "https://app.example.com" || len(cfg.TLS.Domains) != 2 {
		t.Fatalf("defaults: %q %v", cfg.PublicURL, cfg.TLS.Domains)
	}
	if ingestURL(cfg) != "https://ingest.example.com" {
		t.Errorf("ingest URL = %q", ingestURL(cfg))
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) })
	h := splitDomains(cfg, ok)
	cases := []struct {
		host, path string
		want       int
	}{
		{"app.example.com", "/", 299},
		{"app.example.com", "/api/v1/hosts", 299},
		{"app.example.com", "/ingest/v1/metrics", http.StatusNotFound},
		{"app.example.com", "/v1/traces", http.StatusNotFound},
		{"ingest.example.com", "/ingest/v1/metrics", 299},
		{"ingest.example.com:443", "/v1/traces", 299},
		{"ingest.example.com", "/install.sh", 299},
		{"ingest.example.com", "/api/v1/hosts", http.StatusNotFound},
		{"ingest.example.com", "/", http.StatusFound},
		{"203.0.113.5", "/api/v1/hosts", 299}, // other names get everything
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.Host = c.host
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s%s = %d, want %d", c.host, c.path, rec.Code, c.want)
		}
	}
	// SaaS mode implies open sign-up and blocked private targets.
	s := Config{SaaS: true}
	applyDomainDefaults(&s)
	if s.Signup != "open" || !s.BlockPrivateTargets {
		t.Errorf("saas defaults: %+v", s)
	}
}
