package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func TestStatusHosts(t *testing.T) {
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o, _ := st.CreateOrg(ctx, "Acme", "acme")
	st.SetStatusDomain(ctx, o.ID, "status.acme.test")
	h := newStatusHosts(st, "status.ulmetry.test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.Reload(ctx)
	if h.Allow("status.acme.test") {
		t.Fatal("unverified domain allowed")
	}
	st.MarkStatusDomainVerified(ctx, o.ID, time.Now())
	h.Reload(ctx)
	if !h.Allow("status.acme.test") || !h.Allow("status.ulmetry.test") || h.Allow("evil.test") {
		t.Fatal("host policy wrong")
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) })
	wrapped := h.Wrap(next)
	cases := []struct {
		host, path string
		want       int
	}{
		{"status.acme.test", "/", 0}, // the status page itself (200 when the dashboard is built, else 404)
		{"status.acme.test", "/api/v1/public/status/acme", 299},
		{"status.acme.test", "/api/v1/public/status/other", 404},
		{"status.acme.test", "/api/v1/auth/login", 404},
		{"status.acme.test", "/settings", 404},
		{"status.acme.test", "/assets/index.js", 299},
		{"status.ulmetry.test", "/acme", 0},
		{"status.ulmetry.test", "/api/v1/public/status/acme", 299}, // the page loads its data
		{"status.ulmetry.test", "/api/v1/hosts", 404},
		{"app.example.test", "/api/v1/hosts", 299}, // other names pass through
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.Host = c.host
		wrapped.ServeHTTP(rec, req)
		if c.want == 0 {
			if rec.Code != 200 && rec.Code != 404 {
				t.Errorf("%s%s = %d", c.host, c.path, rec.Code)
			}
			continue
		}
		if rec.Code != c.want {
			t.Errorf("%s%s = %d, want %d", c.host, c.path, rec.Code, c.want)
		}
	}
}
