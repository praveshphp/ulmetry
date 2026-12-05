package alert

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/query"
	"github.com/praveshphp/ulmetry/internal/secrets"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

var quiet = slog.New(slog.DiscardHandler)

// inbox is a fake Slack webhook that records message texts.
type inbox struct {
	mu   sync.Mutex
	msgs []string
}

func (b *inbox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct{ Text string }
	json.NewDecoder(r.Body).Decode(&body)
	b.mu.Lock()
	b.msgs = append(b.msgs, body.Text)
	b.mu.Unlock()
}

func (b *inbox) wait(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		got := append([]string(nil), b.msgs...)
		b.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected %d notifications", n)
	return nil
}

func (b *inbox) count() int {
	time.Sleep(100 * time.Millisecond) // let the dispatcher catch up
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.msgs)
}

type env struct {
	store    *sqlstore.Store
	metrics  *metricstore.Manager
	engine   *Engine
	counters *LogCounters
	reg      *hosts.Registry
	org      int64
	channel  int64
	inbox    *inbox
	now      time.Time
}

func newEnv(t *testing.T) *env { return newEnvB(t) }

func newEnvB(t testing.TB) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir := t.TempDir()
	store, err := sqlstore.Open(ctx, filepath.Join(dir, "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	org, _ := store.CreateOrg(ctx, "A", "a")
	m := metricstore.New(filepath.Join(dir, "data"), metricstore.Options{}, quiet)
	t.Cleanup(func() { m.Close() })
	box, _ := secrets.New(make([]byte, 32))

	ib := &inbox{}
	srv := httptest.NewServer(ib)
	t.Cleanup(srv.Close)
	cfg := ChannelConfig{WebhookURL: srv.URL}
	sealed, _ := cfg.Seal(box)
	ch, _ := store.CreateChannel(ctx, sqlstore.Channel{OrgID: org.ID, Name: "slack", Kind: "slack", Config: sealed})

	d := NewDispatcher(store, box, SMTPConfig{}, quiet)
	go d.Run(ctx)
	reg := hosts.NewRegistry(store, quiet)
	up := uptime.NewService(store, m, uptime.NewProber(false), quiet)
	counters := NewLogCounters()
	e := NewEngine(store, query.NewEngine(m, quiet), reg, up, counters, d, "https://ulm.example", quiet)
	ev := &env{store: store, metrics: m, engine: e, counters: counters, reg: reg, org: org.ID, channel: ch.ID, inbox: ib,
		now: time.Now().Truncate(time.Second)}
	e.now = func() time.Time { return ev.now }
	counters.now = e.now
	return ev
}

func (e *env) rule(t testing.TB, r sqlstore.Rule) sqlstore.Rule {
	t.Helper()
	r.OrgID, r.Enabled, r.ChannelIDs = e.org, true, []int64{e.channel}
	if r.Severity == "" {
		r.Severity = "critical"
	}
	if err := ValidateRule(r); err != nil {
		t.Fatal(err)
	}
	r, err := e.store.CreateRule(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (e *env) logLines(n int, msg string) {
	recs := make([]logstore.Record, n)
	for i := range recs {
		recs[i] = logstore.Record{Labels: logstore.Labels{HostID: 1, Service: "php"}, Entry: logstore.Entry{Msg: msg}}
	}
	e.counters.Observe(e.org, recs)
}

func (e *env) events(t *testing.T) []string {
	evs, _ := e.store.ListAlertEvents(context.Background(), e.org, 0, 100)
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[len(evs)-1-i] = ev.Event // oldest first
	}
	return out
}

func TestLogRuleFiresAndResolves(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.rule(t, sqlstore.Rule{Name: "PHP fatals", Kind: "log", Config: `{"text":"Fatal error","threshold":2,"window_seconds":300}`})
	e.engine.Evaluate(ctx) // first round syncs the counters

	e.logLines(2, "PHP Fatal error: boom")
	e.logLines(5, "all fine")
	e.engine.Evaluate(ctx)
	if got := e.inbox.count(); got != 0 {
		t.Fatalf("fired at the threshold (2 is not > 2): %d", got)
	}
	e.logLines(1, "PHP Fatal error: again")
	e.engine.Evaluate(ctx)
	msgs := e.inbox.wait(t, 1)
	if !strings.Contains(msgs[0], "FIRING [critical]: PHP fatals") || !strings.Contains(msgs[0], "3 log lines matching") ||
		!strings.Contains(msgs[0], "https://ulm.example/alerts") {
		t.Errorf("firing message = %q", msgs[0])
	}
	e.engine.Evaluate(ctx) // still firing: no second message
	if e.inbox.count() != 1 {
		t.Error("duplicate notification while firing")
	}
	e.now = e.now.Add(6 * time.Minute) // matches age out of the window
	e.engine.Evaluate(ctx)
	msgs = e.inbox.wait(t, 2)
	if !strings.Contains(msgs[1], "RESOLVED: PHP fatals") || !strings.Contains(msgs[1], "Was firing for 6m0s") {
		t.Errorf("resolved message = %q", msgs[1])
	}
	if got := strings.Join(e.events(t), ","); got != "firing,resolved" {
		t.Errorf("history = %s", got)
	}
}

// seedCPU writes cpu samples for host 3 from -15m to +15m around now.
func (e *env) seedCPU(t *testing.T, value float64) {
	err := e.metrics.Use(e.org, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		ls := labels.FromStrings("__name__", "system_cpu_usage_percent", "host", "web1", "host_id", "3")
		for s := -900; s <= 900; s += 10 {
			app.Append(0, ls, 0, e.now.Add(time.Duration(s)*time.Second).UnixMilli(), value, nil, nil, storage.AOptions{})
		}
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMetricRuleForDurationRemindersAndRestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.seedCPU(t, 95)
	e.rule(t, sqlstore.Rule{Name: "High CPU", Kind: "metric", Config: `{"metric":"system_cpu_usage_percent","op":">","threshold":90}`,
		ForSeconds: 60, RepeatSeconds: 300, Severity: "warning"})

	e.engine.Evaluate(ctx)
	if act := e.engine.Active(e.org); len(act) != 1 || act[0].State != "pending" {
		t.Fatalf("after first round: %+v (should be pending)", act)
	}
	if e.inbox.count() != 0 {
		t.Fatal("notified while pending")
	}
	e.now = e.now.Add(61 * time.Second)
	e.engine.Evaluate(ctx)
	msgs := e.inbox.wait(t, 1)
	if !strings.Contains(msgs[0], "web1: cpu usage percent is 95.0% (threshold > 90.0%)") {
		t.Errorf("firing = %q", msgs[0])
	}

	// A restarted server loads the firing state: no duplicate notification.
	e2 := NewEngine(e.store, e.engine.query, e.reg, e.engine.uptime, e.counters, e.engine.notify, "", quiet)
	e2.now = func() time.Time { return e.now }
	if err := e2.load(ctx); err != nil {
		t.Fatal(err)
	}
	e2.Evaluate(ctx)
	if e.inbox.count() != 1 {
		t.Error("restart re-sent the firing notification")
	}
	e.now = e.now.Add(301 * time.Second)
	e2.Evaluate(ctx)
	msgs = e.inbox.wait(t, 2)
	if !strings.Contains(msgs[1], "STILL FIRING") {
		t.Errorf("reminder = %q", msgs[1])
	}
}

func TestSilenceMutesNotifications(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rule(t, sqlstore.Rule{Name: "Errors", Kind: "log", Config: `{"text":"boom","threshold":0}`})
	e.store.CreateSilence(ctx, sqlstore.Silence{OrgID: e.org, RuleID: r.ID, StartsAt: e.now.Add(-time.Minute), EndsAt: e.now.Add(time.Hour)})
	e.engine.Evaluate(ctx)
	e.logLines(1, "boom")
	e.engine.Evaluate(ctx)
	if e.inbox.count() != 0 {
		t.Error("silenced alert notified")
	}
	evs, _ := e.store.ListAlertEvents(ctx, e.org, 0, 10)
	if len(evs) != 1 || !evs[0].Silenced {
		t.Errorf("history = %+v (event recorded as silenced)", evs)
	}
}

func TestHostDownRule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.reg.Observe(ctx, sqlstore.Host{OrgID: e.org, MachineID: "m1", Hostname: "web1", IntervalSeconds: 10, LastSeenAt: e.now.Add(-5 * time.Minute)})
	e.reg.Observe(ctx, sqlstore.Host{OrgID: e.org, MachineID: "m2", Hostname: "web2", IntervalSeconds: 10, LastSeenAt: e.now})
	e.rule(t, sqlstore.Rule{Name: "Host down", Kind: "host_down", Config: `{"minutes":2}`})
	e.engine.Evaluate(ctx)
	msgs := e.inbox.wait(t, 1)
	if !strings.Contains(msgs[0], "web1 has not reported for 5m0s") || e.inbox.count() != 1 {
		t.Errorf("messages = %q", msgs)
	}
}

func TestValidateRule(t *testing.T) {
	bad := []sqlstore.Rule{
		{Name: "", Kind: "log", Config: `{}`, Severity: "critical"},
		{Name: "x", Kind: "metric", Config: `{"metric":"cpu; drop","op":">"}`, Severity: "critical"},
		{Name: "x", Kind: "metric", Config: `{"metric":"cpu","op":"=="}`, Severity: "critical"},
		{Name: "x", Kind: "host_down", Config: `{"minutes":0}`, Severity: "critical"},
		{Name: "x", Kind: "tls", Config: `{"days":14}`, Severity: "urgent"},
		{Name: "x", Kind: "log", Config: `{}`, Severity: "critical", RepeatSeconds: 10},
		{Name: "x", Kind: "nope", Config: `{}`, Severity: "critical"},
	}
	for i, r := range bad {
		if err := ValidateRule(r); err == nil {
			t.Errorf("case %d accepted: %+v", i, r)
		}
	}
	q := metricQuery(MetricRuleConfig{Metric: "system_filesystem_used_percent", HostID: 3, Filter: map[string]string{"mountpoint": `/my "disk"`}})
	if q != `avg_over_time(system_filesystem_used_percent{host_id="3",mountpoint="/my \"disk\""}[$window])` {
		t.Errorf("query = %s", q)
	}
}

func TestNotifiers(t *testing.T) {
	var got struct {
		path, sig, body string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.path, got.sig, got.body = r.URL.Path, r.Header.Get("X-Ulmetry-Signature"), string(b)
	}))
	defer srv.Close()
	var mail struct {
		from string
		to   []string
		msg  string
	}
	s := &senders{client: srv.Client(), telegramAPI: srv.URL, smtp: SMTPConfig{Host: "mail.example", Port: 587, From: "alerts@example.com"},
		sendMail: func(_ string, _ smtp.Auth, from string, to []string, msg []byte) error {
			mail.from, mail.to, mail.msg = from, to, string(msg)
			return nil
		}}
	ev := Event{Kind: "firing", Severity: "critical", RuleName: "Disk", Summary: "web1 / is 95%", At: time.Now()}
	ctx := context.Background()

	if err := s.send(ctx, "telegram", ChannelConfig{BotToken: "123:abc", ChatID: "42"}, ev); err != nil {
		t.Fatal(err)
	}
	if got.path != "/bot123:abc/sendMessage" || !strings.Contains(got.body, `"chat_id":"42"`) {
		t.Errorf("telegram: %s %s", got.path, got.body)
	}
	s.send(ctx, "discord", ChannelConfig{WebhookURL: srv.URL + "/d"}, ev)
	if !strings.Contains(got.body, `"content":"🔴 FIRING [critical]: Disk`) {
		t.Errorf("discord body = %s", got.body)
	}
	if err := s.send(ctx, "webhook", ChannelConfig{URL: srv.URL + "/hook", Secret: "s3cret"}, ev); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(got.body))
	if got.sig != "sha256="+hex.EncodeToString(mac.Sum(nil)) || !strings.Contains(got.body, `"rule":"Disk"`) {
		t.Errorf("webhook sig %q body %s", got.sig, got.body)
	}
	if err := s.send(ctx, "email", ChannelConfig{To: []string{"ops@example.com"}}, ev); err != nil {
		t.Fatal(err)
	}
	if mail.from != "alerts@example.com" || mail.to[0] != "ops@example.com" || !strings.Contains(mail.msg, "Subject: =?utf-8?b?") {
		t.Errorf("email = %+v", mail)
	}
	s.smtp = SMTPConfig{}
	if err := s.send(ctx, "email", ChannelConfig{To: []string{"a@b.c"}}, ev); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("unconfigured email: %v", err)
	}
}

func TestChannelConfigSecrets(t *testing.T) {
	c := ChannelConfig{URL: "https://hooks.example/abcdefgh123"}
	if err := c.Validate("webhook"); err != nil || len(c.Secret) != 48 {
		t.Fatalf("validate: %v secret %q", err, c.Secret)
	}
	red := c.Redacted()
	if red.URL != "…h123" || red.Secret != c.Secret {
		t.Errorf("redacted = %+v", red)
	}
	edited := red // user changes nothing secret
	edited.MergeSecrets(c)
	if edited.URL != c.URL {
		t.Errorf("merge lost the URL: %+v", edited)
	}
	for kind, cfg := range map[string]ChannelConfig{
		"telegram": {BotToken: "x"}, "email": {To: []string{"not-an-email"}}, "slack": {WebhookURL: "ftp://x"},
	} {
		if err := cfg.Validate(kind); err == nil {
			t.Errorf("%s accepted %+v", kind, cfg)
		}
	}
}

// BenchmarkEvaluate1000Hosts: one evaluation round of a metric rule and a
// host-down rule over 1,000 hosts (the engine runs this every 30 s).
func BenchmarkEvaluate1000Hosts(b *testing.B) {

	e := newEnvB(b)
	ctx := context.Background()
	err := e.metrics.Use(e.org, func(db *tsdb.DB) error {
		app := db.AppenderV2(ctx)
		for h := 0; h < 1000; h++ {
			ls := labels.FromStrings("__name__", "system_cpu_usage_percent", "host", "web"+strconv.Itoa(h), "host_id", strconv.Itoa(h+1))
			for s := -120; s <= 0; s += 10 {
				app.Append(0, ls, 0, e.now.Add(time.Duration(s)*time.Second).UnixMilli(), float64(h%100), nil, nil, storage.AOptions{})
			}
		}
		return app.Commit()
	})
	if err != nil {
		b.Fatal(err)
	}
	for h := 0; h < 1000; h++ {
		e.reg.Observe(ctx, sqlstore.Host{OrgID: e.org, MachineID: "m" + strconv.Itoa(h), Hostname: "web" + strconv.Itoa(h), IntervalSeconds: 10, LastSeenAt: e.now})
	}
	e.rule(b, sqlstore.Rule{Name: "CPU", Kind: "metric", Config: `{"metric":"system_cpu_usage_percent","op":">","threshold":95}`, ForSeconds: 300})
	e.rule(b, sqlstore.Rule{Name: "Down", Kind: "host_down", Config: `{"minutes":2}`})
	e.engine.Evaluate(ctx)
	b.ResetTimer()
	for b.Loop() {
		e.engine.Evaluate(ctx)
	}
}

// seedCounter writes a cumulative counter growing by perSec per second,
// every 10 s for the 15 minutes up to now.
func (e *env) seedCounter(t testing.TB, perSec float64, kv ...string) {
	err := e.metrics.Use(e.org, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		ls := labels.FromStrings(kv...)
		for s := -900; s <= 0; s += 10 {
			app.Append(0, ls, 0, e.now.Add(time.Duration(s)*time.Second).UnixMilli(), perSec*float64(s+900), nil, nil, storage.AOptions{})
		}
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAPMRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	req := func(service, class string, rate float64) {
		e.seedCounter(t, rate, "__name__", "http_server_requests_total", "service", service, "method", "GET",
			"route", "/checkout", "status_class", class, "source", "access_log", "host_id", "1")
	}
	req("shop", "2xx", 9) // 10 req/s, 10% 5xx
	req("shop", "5xx", 1)
	req("blog", "2xx", 0.005) // quiet: 0.01 req/s, 50% errors — below min_rps
	req("blog", "5xx", 0.005)
	// Latency histogram for shop: 90% ≤ 0.1 s, the rest ≤ 2.5 s.
	for le, frac := range map[string]float64{"0.1": 0.9, "2.5": 1, "+Inf": 1} {
		e.seedCounter(t, 10*frac, "__name__", "http_server_request_duration_seconds_bucket", "service", "shop", "method", "GET",
			"route", "/checkout", "le", le, "source", "access_log", "host_id", "1")
	}
	e.rule(t, sqlstore.Rule{Name: "Errors", Kind: "apm", Config: `{"metric":"error_rate","op":">","threshold":5,"min_rps":0.1}`})
	e.rule(t, sqlstore.Rule{Name: "Slow checkout", Kind: "apm", Config: `{"service":"shop","route":"/checkout","metric":"p95","op":">","threshold":1000}`})
	e.engine.Evaluate(ctx)
	msgs := e.inbox.wait(t, 2)
	all := strings.Join(msgs, "\n")
	if !strings.Contains(all, "shop: error rate is 10.0% (threshold > 5%)") {
		t.Errorf("error-rate alert missing:\n%s", all)
	}
	if strings.Contains(all, "blog") {
		t.Errorf("quiet service fired despite min_rps:\n%s", all)
	}
	// p95 falls in the 0.1–2.5 s bucket: interpolated ≈ 1.9 s.
	if !strings.Contains(all, "shop GET /checkout: p95 latency is") {
		t.Errorf("latency alert missing:\n%s", all)
	}
}

func TestContainerRestartRule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// 0.5 restarts/minute → 5 in 10 min.
	e.seedCounter(t, 0.5/60, "__name__", "container_restarts_total", "container", "shop-web-1", "service", "web", "host", "web1", "host_id", "3")
	e.seedCounter(t, 0, "__name__", "container_restarts_total", "container", "db-1", "service", "db", "host", "web1", "host_id", "3")
	e.rule(t, sqlstore.Rule{Name: "Restarting", Kind: "container", Config: `{"metric":"restarts","threshold":3,"window_minutes":10}`})
	e.engine.Evaluate(ctx)
	msgs := e.inbox.wait(t, 1)
	if !strings.Contains(msgs[0], "container shop-web-1 on web1 restarted 5 times in 10 min (threshold 3)") || e.inbox.count() != 1 {
		t.Errorf("messages = %q", msgs)
	}
}
