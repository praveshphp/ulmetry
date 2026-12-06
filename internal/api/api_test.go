package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/agentconf"
	"github.com/praveshphp/ulmetry/internal/alert"
	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/query"
	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/secrets"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

type testEnv struct {
	srv     *httptest.Server
	store   *sqlstore.Store
	reg     *hosts.Registry
	logs    *logstore.Manager
	up      *uptime.Service
	metrics *metricstore.Manager
	traces  *tracestore.Manager
	backups *backup.Service
	api     *API
	keys    *auth.KeyCache
	quota   *quota.Service
	mails   *[]sentMail // account emails "sent"
	orgA    int64
	orgB    int64
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	store, err := sqlstore.Open(ctx, filepath.Join(dir, "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	a, _ := store.CreateOrg(ctx, "Org A", "a")
	b, _ := store.CreateOrg(ctx, "Org B", "b")
	alice, _ := store.CreateUser(ctx, a.ID, "alice@example.com", "alice-password", "owner")
	store.SetSuperAdmin(ctx, alice.ID, true) // like `ulm-server init`
	store.CreateUser(ctx, b.ID, "bob@example.com", "bob-password", "owner")

	store.CreateUser(ctx, a.ID, "viewer@example.com", "viewer-password", "viewer")

	// Plan limits and retention caps, wired like internal/server does.
	qs := quota.New(store, log)
	qs.Load(ctx)
	m := metricstore.New(filepath.Join(dir, "data"), metricstore.Options{OrgRetention: qs.MetricRetention}, log)
	t.Cleanup(func() { m.Close() })
	reg := hosts.NewRegistry(store, log)
	lm := logstore.NewManager(filepath.Join(dir, "data"), logstore.Options{}, log)
	lm.RetentionFor = qs.LogRetention
	t.Cleanup(func() { lm.Close() })
	q := query.NewEngine(m, log)
	tm := tracestore.NewManager(filepath.Join(dir, "data"), tracestore.Options{}, log)
	tm.RetentionFor = qs.TraceRetention
	t.Cleanup(func() { tm.Close() })
	box, _ := secrets.New(make([]byte, 32))
	prober := uptime.NewProber(false)
	up := uptime.NewService(store, m, prober, log)
	d := alert.NewDispatcher(store, box, alert.SMTPConfig{}, log)
	eng := alert.NewEngine(store, q, reg, up, alert.NewLogCounters(), d, "", log)
	bk := &backup.Service{Src: backup.Sources{DataDir: filepath.Join(dir, "data"), SQL: store, Metrics: m, Logs: lm, Traces: tm},
		Dir: filepath.Join(dir, "backups"), Keep: 3, Log: log}
	keys := auth.NewKeyCache(store, log)
	keys.Reload(ctx)
	mails := &[]sentMail{}
	var mailMu sync.Mutex
	api := New(Deps{Store: store, Sessions: auth.NewSessionCache(store, time.Minute), Keys: keys, Quota: qs, Hosts: reg, Query: q, Logs: lm,
		Uptime: up, Prober: prober, Alerts: eng, Notify: d, Secrets: box, Traces: tm, Metrics: m, Backups: bk, AgentConf: agentconf.New(store), Log: log,
		Mail: func(to, subject, body string) error {
			mailMu.Lock()
			defer mailMu.Unlock()
			*mails = append(*mails, sentMail{to, subject, body})
			return nil
		}})
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &testEnv{srv: srv, store: store, reg: reg, logs: lm, up: up, metrics: m, traces: tm, backups: bk, orgA: a.ID, orgB: b.ID,
		api: api, keys: keys, quota: qs, mails: mails}
}

// send makes a JSON request and decodes the response into out (if set).
func (e *testEnv) send(t *testing.T, method, path, session string, body any, out any) int {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// login returns the session cookie value for the given user.
func (e *testEnv) login(t *testing.T, email, password string) string {
	t.Helper()
	body := `{"email":"` + email + `","password":"` + password + `"}`
	resp, err := http.Post(e.srv.URL+"/api/v1/auth/login", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status %d", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookie {
			if !c.HttpOnly {
				t.Error("session cookie must be HttpOnly")
			}
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

func (e *testEnv) get(t *testing.T, path, session string, into any) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+path, nil)
	if session != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if into != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return resp.StatusCode
}

func TestLogin(t *testing.T) {
	e := newTestEnv(t)
	resp, _ := http.Post(e.srv.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"email":"alice@example.com","password":"nope"}`))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: %d", resp.StatusCode)
	}
	resp, _ = http.Post(e.srv.URL+"/api/v1/auth/login", "application/x-www-form-urlencoded", strings.NewReader("email=x"))
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d, want 415", resp.StatusCode)
	}

	sess := e.login(t, "alice@example.com", "alice-password")
	var me meResponse
	if code := e.get(t, "/api/v1/auth/me", sess, &me); code != 200 || me.Org.ID != e.orgA || me.User.Email != "alice@example.com" {
		t.Errorf("me = %d %+v", code, me)
	}
}

func TestEndpointsRequireSession(t *testing.T) {
	e := newTestEnv(t)
	for _, p := range []string{"/api/v1/auth/me", "/api/v1/hosts", "/api/v1/hosts/1", "/api/v1/metrics/query_range?query=up"} {
		if code := e.get(t, p, "", nil); code != http.StatusUnauthorized {
			t.Errorf("%s without session: %d", p, code)
		}
		if code := e.get(t, p, "forged-token", nil); code != http.StatusUnauthorized {
			t.Errorf("%s with forged session: %d", p, code)
		}
	}
	if code := e.get(t, "/api/v1/health", "", nil); code != 200 {
		t.Errorf("health: %d", code)
	}
	if code := e.get(t, "/api/v1/nope", "", nil); code != 404 {
		t.Errorf("unknown endpoint: %d", code)
	}
}

func TestHostsAreOrgScoped(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	now := time.Now()
	idA, _ := e.reg.Observe(ctx, sqlstore.Host{OrgID: e.orgA, MachineID: "m-a", Hostname: "alpha", IntervalSeconds: 10, LastSeenAt: now})
	idB, _ := e.reg.Observe(ctx, sqlstore.Host{OrgID: e.orgB, MachineID: "m-b", Hostname: "bravo", IntervalSeconds: 10, LastSeenAt: now})
	cpu := 42.0
	e.reg.SetLatest(idA, hosts.Latest{CPUPercent: &cpu, Processes: []hosts.Process{{PID: 1, Name: "init"}}})

	alice := e.login(t, "alice@example.com", "alice-password")
	var list struct {
		Hosts []hostJSON `json:"hosts"`
	}
	e.get(t, "/api/v1/hosts", alice, &list)
	if len(list.Hosts) != 1 || list.Hosts[0].Hostname != "alpha" || !list.Hosts[0].Online || *list.Hosts[0].CPUPercent != 42 {
		t.Errorf("alice's hosts = %+v", list.Hosts)
	}

	var detail hostDetailJSON
	if code := e.get(t, "/api/v1/hosts/"+itoa(idA), alice, &detail); code != 200 || len(detail.Processes) != 1 {
		t.Errorf("own host: %d %+v", code, detail)
	}
	// Alice asking for Bob's host by ID gets 404, not Bob's data.
	if code := e.get(t, "/api/v1/hosts/"+itoa(idB), alice, nil); code != http.StatusNotFound {
		t.Errorf("cross-org host read: %d, want 404", code)
	}
}

func TestQueryRangeJSON(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	var res struct {
		Start  int64 `json:"start"`
		End    int64 `json:"end"`
		Step   float64
		Series []struct {
			Labels map[string]string `json:"labels"`
			Values []*float64        `json:"values"`
		} `json:"series"`
	}
	// A recent range: older ones are served from rollups with a coarser step.
	start := time.Now().Add(-time.Hour).Unix() / 60 * 60
	code := e.get(t, fmt.Sprintf("/api/v1/metrics/query_range?query=vector(1)&start=%d&end=%d&step=60", start, start+600), alice, &res)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	if res.Start != start || res.Step != 60 || len(res.Series) != 1 || len(res.Series[0].Values) != 11 {
		t.Errorf("result = %+v", res)
	}
	// Bad query → 400 with an error message, not 500.
	if code := e.get(t, "/api/v1/metrics/query_range?query=sum(", alice, nil); code != http.StatusBadRequest {
		t.Errorf("bad query: %d", code)
	}
}

func TestAppendRangeJSONIsValid(t *testing.T) {
	res := &query.RangeResult{StartMs: 1000, EndMs: 3000, StepMs: 1000, Series: []query.Series{{
		Labels: map[string]string{"weird": "quote\" back\\slash \x01 ctrl \xff bad-utf8 ünïcode"},
		Values: []float64{1.5, math.NaN(), math.Inf(1)},
	}}}
	out := appendRangeJSON(nil, res)
	var v map[string]any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("invalid JSON %s: %v", out, err)
	}
	if !strings.Contains(string(out), `"values":[1.5,null,null]`) {
		t.Errorf("values encoded wrong: %s", out)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

type sentMail struct{ to, subject, body string }

func TestDeleteHost(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	now := time.Now()
	idA, _ := e.reg.Observe(ctx, sqlstore.Host{OrgID: e.orgA, MachineID: "m-a", Hostname: "alpha", IntervalSeconds: 10, LastSeenAt: now})
	idB, _ := e.reg.Observe(ctx, sqlstore.Host{OrgID: e.orgB, MachineID: "m-b", Hostname: "bravo", IntervalSeconds: 10, LastSeenAt: now})
	alice := e.login(t, "alice@example.com", "alice-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")
	if code, _, _ := e.call(t, "DELETE", "/api/v1/hosts/"+itoa(idA), viewer, "", nil); code != http.StatusForbidden {
		t.Errorf("viewer removed a host: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/hosts/"+itoa(idB), alice, "", nil); code != http.StatusNotFound {
		t.Errorf("alice removed another org's host: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/hosts/"+itoa(idA), alice, "", nil); code != http.StatusNoContent {
		t.Fatalf("remove own host: %d", code)
	}
	if n, _ := e.store.CountHosts(ctx, e.orgA); n != 0 {
		t.Errorf("host still counted: %d", n)
	}
	if _, ok := e.reg.Get(e.orgA, idA); ok {
		t.Error("registry still knows the removed host")
	}
	// Its agent reporting again makes it a new host.
	again, err := e.reg.Observe(ctx, sqlstore.Host{OrgID: e.orgA, MachineID: "m-a", Hostname: "alpha", IntervalSeconds: 10, LastSeenAt: now})
	if err != nil || again == idA {
		t.Errorf("re-registration: id %d (old %d), %v", again, idA, err)
	}
}
