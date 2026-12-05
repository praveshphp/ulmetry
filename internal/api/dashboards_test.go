package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
)

func TestDashboardsAPI(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")

	spec := json.RawMessage(`{"version":1,"panels":[
	  {"id":"cpu","title":"CPU","type":"timeseries","width":6,"unit":"percent",
	   "queries":[{"query":"avg by (host) (avg_over_time(system_cpu_usage_percent{host_id=~\"$host\"}[$window]))","label":"{{host}}"}]},
	  {"id":"errs","title":"Errors","type":"logs","width":6,"logs":{"text":"error","level":"error"}}]}`)
	var created dashboardJSON
	if code := e.send(t, http.MethodPost, "/api/v1/dashboards", alice, map[string]any{"name": "Web", "spec": spec}, &created); code != http.StatusCreated || created.ID == 0 {
		t.Fatalf("create: %d %+v", code, created)
	}
	path := "/api/v1/dashboards/" + itoa(created.ID)

	for name, bad := range map[string]string{
		"unknown type":  `{"panels":[{"id":"a","title":"x","type":"pie","width":6}]}`,
		"bad width":     `{"panels":[{"id":"a","title":"x","type":"stat","width":5,"queries":[{"query":"up"}]}]}`,
		"duplicate id":  `{"panels":[{"id":"a","title":"x","type":"uptime","width":6},{"id":"a","title":"y","type":"uptime","width":6}]}`,
		"subquery":      `{"panels":[{"id":"a","title":"x","type":"stat","width":6,"queries":[{"query":"max_over_time(up[1h:1m])"}]}]}`,
		"no query":      `{"panels":[{"id":"a","title":"x","type":"timeseries","width":6}]}`,
		"unknown field": `{"panels":[{"id":"a","title":"x","type":"uptime","width":6,"script":"alert(1)"}]}`,
	} {
		var res struct{ Error string }
		if code := e.send(t, http.MethodPut, path, alice, map[string]any{"name": "Web", "spec": json.RawMessage(bad)}, &res); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, code, res.Error)
		}
	}

	var got dashboardJSON
	e.get(t, path, alice, &got)
	if got.Name != "Web" || !strings.Contains(string(got.Spec), `"cpu"`) {
		t.Errorf("get = %+v", got)
	}
	if code := e.send(t, http.MethodPut, path, viewer, map[string]any{"name": "X", "spec": spec}, nil); code != http.StatusForbidden {
		t.Errorf("viewer edit: %d", code)
	}
	if code := e.get(t, path, bob, nil); code != http.StatusNotFound {
		t.Errorf("bob read alice's dashboard: %d", code)
	}
	if code := e.send(t, http.MethodDelete, path, bob, nil, nil); code != http.StatusNotFound {
		t.Errorf("bob deleted alice's dashboard: %d", code)
	}
	var list struct{ Dashboards []dashboardJSON }
	e.get(t, "/api/v1/dashboards", bob, &list)
	if len(list.Dashboards) != 0 {
		t.Errorf("bob lists %d dashboards", len(list.Dashboards))
	}
	if code := e.send(t, http.MethodDelete, path, alice, nil, nil); code != http.StatusNoContent {
		t.Errorf("delete: %d", code)
	}
}

func TestMetricNames(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	e.metrics.Use(e.orgA, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		app.Append(0, labels.FromStrings("__name__", "system_load1"), 0, time.Now().UnixMilli(), 1, nil, nil, storage.AOptions{})
		return app.Commit()
	})
	var res struct{ Names []string }
	if code := e.get(t, "/api/v1/metrics/names", alice, &res); code != 200 || len(res.Names) != 1 || res.Names[0] != "system_load1" {
		t.Errorf("names = %d %v", code, res.Names)
	}
}
