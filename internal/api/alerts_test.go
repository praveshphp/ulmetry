package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func TestChecksCRUDAndIsolation(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")

	var bad map[string]string
	if code := e.send(t, "POST", "/api/v1/checks", alice, map[string]any{"name": "x", "kind": "http", "target": "not a url"}, &bad); code != 400 {
		t.Errorf("bad URL: %d %v", code, bad)
	}
	if code := e.send(t, "POST", "/api/v1/checks", alice, map[string]any{"name": "x", "kind": "tcp", "target": "db:99999"}, nil); code != 400 {
		t.Errorf("bad port: %d", code)
	}
	if code := e.send(t, "POST", "/api/v1/checks", alice, map[string]any{"name": "x", "kind": "http", "target": "https://a.example", "interval_seconds": 5}, nil); code != 400 {
		t.Errorf("5 s interval accepted: %d", code)
	}
	if code := e.send(t, "POST", "/api/v1/checks", viewer, map[string]any{"name": "x", "kind": "ping", "target": "a.example"}, nil); code != 403 {
		t.Errorf("viewer created a check: %d", code)
	}

	var c checkJSON
	code := e.send(t, "POST", "/api/v1/checks", alice, map[string]any{"name": "Shop", "kind": "http", "target": "https://shop.example", "public": true}, &c)
	if code != 201 || c.ID == 0 || c.IntervalSeconds != 60 || c.ExpectedStatus != "200-399" || !c.Enabled || c.Status != "unknown" {
		t.Fatalf("create = %d %+v", code, c)
	}
	path := "/api/v1/checks/" + strconv.FormatInt(c.ID, 10)
	if code := e.get(t, path, bob, nil); code != 404 {
		t.Errorf("bob read alice's check: %d", code)
	}
	if code := e.send(t, "PUT", path, bob, map[string]any{"name": "pwn", "kind": "ping", "target": "x.example"}, nil); code != 404 {
		t.Errorf("bob updated alice's check: %d", code)
	}
	if code := e.send(t, "DELETE", path, bob, nil, nil); code != 404 {
		t.Errorf("bob deleted alice's check: %d", code)
	}
	var list struct{ Checks []checkJSON }
	e.get(t, "/api/v1/checks", bob, &list)
	if len(list.Checks) != 0 {
		t.Errorf("bob sees %d checks", len(list.Checks))
	}
	if code := e.send(t, "DELETE", path, alice, nil, nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
}

func TestTestCheckEndpoint(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hello")) }))
	defer target.Close()
	var res struct {
		OK         bool   `json:"ok"`
		StatusCode int    `json:"status_code"`
		Error      string `json:"error"`
	}
	e.send(t, "POST", "/api/v1/checks/test", alice, map[string]any{"kind": "http", "target": target.URL, "keyword": "hello"}, &res)
	if !res.OK || res.StatusCode != 200 {
		t.Errorf("test check = %+v", res)
	}
}

func TestRulesChannelsSilencesAPI(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")

	// Channel: secrets come back redacted, and survive an edit that sends
	// the redacted value back.
	var ch channelJSON
	code := e.send(t, "POST", "/api/v1/alerts/channels", alice, map[string]any{
		"name": "Ops TG", "kind": "telegram", "config": map[string]any{"bot_token": "123456:SECRET-TOKEN", "chat_id": "-100"}}, &ch)
	if code != 201 || ch.Config.BotToken != "…OKEN" || ch.Config.ChatID != "-100" {
		t.Fatalf("create channel = %d %+v", code, ch)
	}
	stored, _ := e.store.GetChannel(context.Background(), e.orgA, ch.ID)
	if strings.Contains(string(stored.Config), "SECRET") {
		t.Error("channel secret stored in plain text")
	}
	chPath := "/api/v1/alerts/channels/" + strconv.FormatInt(ch.ID, 10)
	e.send(t, "PUT", chPath, alice, map[string]any{"name": "Ops", "config": map[string]any{"bot_token": "…OKEN", "chat_id": "-200"}}, &ch)
	if ch.Name != "Ops" || ch.Config.ChatID != "-200" || ch.Config.BotToken != "…OKEN" {
		t.Errorf("update channel = %+v", ch)
	}
	if code := e.send(t, "PUT", chPath, bob, map[string]any{"name": "x", "config": map[string]any{}}, nil); code != 404 {
		t.Errorf("bob edited alice's channel: %d", code)
	}

	// Rule with the channel; invalid configs are 400.
	var r ruleJSON
	code = e.send(t, "POST", "/api/v1/alerts/rules", alice, map[string]any{
		"name": "Fatal errors", "kind": "log", "config": map[string]any{"text": "Fatal", "threshold": 5}, "channel_ids": []int64{ch.ID}}, &r)
	if code != 201 || len(r.ChannelIDs) != 1 || r.Severity != "critical" {
		t.Fatalf("create rule = %d %+v", code, r)
	}
	var cfg map[string]any
	json.Unmarshal(r.Config, &cfg)
	if cfg["text"] != "Fatal" {
		t.Errorf("config round trip = %s", r.Config)
	}
	if code := e.send(t, "POST", "/api/v1/alerts/rules", alice, map[string]any{"name": "x", "kind": "metric", "config": map[string]any{"metric": "a b", "op": ">"}}, nil); code != 400 {
		t.Errorf("bad metric rule: %d", code)
	}
	var rules struct{ Rules []ruleJSON }
	e.get(t, "/api/v1/alerts/rules", bob, &rules)
	for _, x := range rules.Rules {
		if x.ID == r.ID {
			t.Error("bob sees alice's rule")
		}
	}

	// Silence on someone else's rule is refused.
	if code := e.send(t, "POST", "/api/v1/alerts/silences", bob, map[string]any{"rule_id": r.ID, "minutes": 60}, nil); code != 404 {
		t.Errorf("bob silenced alice's rule: %d", code)
	}
	var sl silenceJSON
	if code := e.send(t, "POST", "/api/v1/alerts/silences", alice, map[string]any{"rule_id": r.ID, "minutes": 60, "reason": "deploy"}, &sl); code != 201 || sl.CreatedBy != "alice@example.com" {
		t.Errorf("silence = %d %+v", code, sl)
	}
	var active struct{ Alerts []any }
	if code := e.get(t, "/api/v1/alerts/active", alice, &active); code != 200 {
		t.Errorf("active: %d", code)
	}
}

func TestPublicStatusPage(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	alice := e.login(t, "alice@example.com", "alice-password")
	e.store.CreateCheck(ctx, sqlstore.Check{OrgID: e.orgA, Name: "Website", Kind: "http", Target: "https://secret-internal.example",
		IntervalSeconds: 60, TimeoutSeconds: 5, FailuresToAlert: 2, Public: true, Enabled: true})
	e.store.CreateCheck(ctx, sqlstore.Check{OrgID: e.orgA, Name: "Internal DB", Kind: "tcp", Target: "10.0.0.5:3306",
		IntervalSeconds: 60, TimeoutSeconds: 5, FailuresToAlert: 2, Enabled: true})

	if code := e.get(t, "/api/v1/public/status/a", "", nil); code != 404 {
		t.Errorf("disabled status page: %d", code)
	}
	e.send(t, "PUT", "/api/v1/status-page", alice, map[string]any{"enabled": true, "title": "Org A status"}, nil)
	resp, err := http.Get(e.srv.URL + "/api/v1/public/status/a") // no cookie
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw strings.Builder
	var buf [4096]byte
	n, _ := resp.Body.Read(buf[:])
	raw.Write(buf[:n])
	body := raw.String()
	if resp.StatusCode != 200 || !strings.Contains(body, `"Website"`) || strings.Contains(body, "Internal DB") ||
		strings.Contains(body, "secret-internal") || !strings.Contains(body, "Org A status") {
		t.Errorf("public page = %d %s", resp.StatusCode, body)
	}
}
