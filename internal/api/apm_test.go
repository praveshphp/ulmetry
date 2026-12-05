package api

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
)

// seedRequests writes request counters for one route of org A: rate req/s,
// errRate of them 5xx, all completing within 50 ms.
func (e *testEnv) seedRequests(t *testing.T, org int64, service, route string, rate, errRate float64) {
	now := time.Now()
	err := e.metrics.Use(org, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		add := func(v float64, kv ...string) {
			base := []string{"service", service, "method", "GET", "route", route, "source", "access_log", "host_id", "1"}
			ls := labels.FromStrings(append(base, kv...)...)
			for s := -1800; s <= 0; s += 10 {
				app.Append(0, ls, 0, now.Add(time.Duration(s)*time.Second).UnixMilli(), v*float64(s+1800), nil, nil, storage.AOptions{})
			}
		}
		add(rate*(1-errRate), "__name__", "http_server_requests_total", "status_class", "2xx")
		add(rate*errRate, "__name__", "http_server_requests_total", "status_class", "5xx")
		for _, le := range []string{"0.05", "+Inf"} {
			add(rate, "__name__", "http_server_request_duration_seconds_bucket", "le", le)
		}
		add(rate*0.03, "__name__", "http_server_request_duration_seconds_sum")
		add(rate, "__name__", "http_server_request_duration_seconds_count")
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAPMServicesAndEndpoints(t *testing.T) {
	e := newTestEnv(t)
	e.seedRequests(t, e.orgA, "shop", "/checkout", 2, 0.1)
	e.seedRequests(t, e.orgA, "shop", "/product/:id", 8, 0)
	e.seedRequests(t, e.orgB, "secret-svc", "/", 5, 0)
	alice := e.login(t, "alice@example.com", "alice-password")

	var svc struct {
		Services []apmRow `json:"services"`
	}
	if code := e.get(t, "/api/v1/apm/services?range=15m", alice, &svc); code != 200 {
		t.Fatalf("services: %d", code)
	}
	if len(svc.Services) != 1 || svc.Services[0].Service != "shop" || svc.Services[0].Source != "access_log" {
		t.Fatalf("services = %+v (org B's service must not appear)", svc.Services)
	}
	s := svc.Services[0]
	if s.RPS < 9.9 || s.RPS > 10.1 || s.ErrorRate == nil || *s.ErrorRate < 1.9 || *s.ErrorRate > 2.1 ||
		s.AvgMs == nil || *s.AvgMs < 29 || *s.AvgMs > 31 || len(s.Spark) == 0 {
		t.Errorf("shop = %+v (want 10 rps, 2%% errors, 30 ms avg)", s)
	}

	var ep struct {
		Endpoints []apmRow `json:"endpoints"`
	}
	e.get(t, "/api/v1/apm/endpoints?service=shop&range=15m", alice, &ep)
	if len(ep.Endpoints) != 2 || ep.Endpoints[0].Route != "/product/:id" || ep.Endpoints[0].TimeShare < 0.79 {
		t.Errorf("endpoints = %+v (busiest by total time first)", ep.Endpoints)
	}
	if code := e.get(t, "/api/v1/apm/services?range=7d", alice, nil); code != 400 {
		t.Errorf("bad range: %d", code)
	}
	if code := e.get(t, "/api/v1/apm/endpoints?range=1h", alice, nil); code != 400 {
		t.Errorf("missing service: %d", code)
	}
}
