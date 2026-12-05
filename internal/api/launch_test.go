package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/scrub"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

func TestLegalAndTerms(t *testing.T) {
	e := newTestEnv(t)
	e.api.Signup = SignupOpen
	e.api.Mail = nil // no email confirmation: sign-up logs straight in
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")

	// Nothing published: sign-up works without accepting anything.
	code, body, _ := e.call(t, "GET", "/api/v1/legal", "", "", nil)
	if code != 200 || len(body) != 0 {
		t.Fatalf("legal index = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/legal/terms", "", "", nil); code != http.StatusNotFound {
		t.Errorf("unpublished terms: %d", code)
	}

	// Only super-admins edit. A fresh document starts from a template,
	// which can't be published until its draft note is removed.
	if code, _, _ := e.call(t, "GET", "/api/v1/super/legal/terms", bob, "", nil); code != http.StatusForbidden {
		t.Errorf("bob read the legal editor: %d", code)
	}
	code, body, _ = e.call(t, "GET", "/api/v1/super/legal/terms", alice, "", nil)
	tmpl, _ := body["body"].(string)
	if code != 200 || body["template"] != true || !strings.Contains(tmpl, templateMarker) || !strings.Contains(tmpl, e.srv.URL) {
		t.Fatalf("template = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/legal/terms", alice, "", map[string]string{"body": tmpl}); code != http.StatusBadRequest {
		t.Errorf("published a draft template: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/legal/nonsense", alice, "", map[string]string{"body": "x"}); code != http.StatusNotFound {
		t.Errorf("unknown kind: %d", code)
	}
	for i, text := range []string{"# Terms\n\nVersion one.", "# Terms\n\nVersion two."} {
		code, body, _ = e.call(t, "PUT", "/api/v1/super/legal/terms", alice, "", map[string]string{"body": text})
		if code != 200 || body["version"] != float64(i+1) {
			t.Fatalf("publish %d = %d %v", i+1, code, body)
		}
	}
	code, body, _ = e.call(t, "GET", "/api/v1/legal/terms", "", "", nil)
	if code != 200 || body["version"] != float64(2) || !strings.Contains(body["body"].(string), "two") {
		t.Fatalf("public terms = %d %v", code, body)
	}

	// Now sign-up needs the box ticked, and records the version.
	req := map[string]any{"email": "carol@example.com", "password": "carol-password"}
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/signup", "", "", req); code != http.StatusBadRequest {
		t.Fatalf("signup without accepting terms: %d", code)
	}
	req["accept_terms"] = true
	if code, body, _ := e.call(t, "POST", "/api/v1/auth/signup", "", "", req); code != 200 {
		t.Fatalf("signup = %d %v", code, body)
	}
	u, _ := e.store.UserByEmail(context.Background(), "carol@example.com")
	if v, at, _ := e.store.TermsAccepted(context.Background(), u.ID); v != 2 || at.IsZero() {
		t.Errorf("terms accepted = %d at %v", v, at)
	}
}

func TestDeleteAccountAndOrg(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	bob := e.login(t, "bob@example.com", "bob-password") // only member of org B

	if code, _, _ := e.call(t, "DELETE", "/api/v1/account", bob, "", map[string]string{"password": "wrong"}); code != http.StatusForbidden {
		t.Fatalf("delete with a wrong password: %d", code)
	}
	// A subscription must be cancelled first.
	e.store.SetSubscription(ctx, e.orgB, "sub_1", "active", 0)
	if code, _, _ := e.call(t, "DELETE", "/api/v1/account", bob, "", map[string]string{"password": "bob-password"}); code != http.StatusConflict {
		t.Fatalf("delete with a subscription: %d", code)
	}
	e.store.EndSubscription(ctx, e.orgB, 0)
	if code, _, _ := e.call(t, "DELETE", "/api/v1/account", bob, "", map[string]string{"password": "bob-password"}); code != http.StatusNoContent {
		t.Fatalf("delete account: %d", code)
	}
	if _, err := e.store.UserByEmail(ctx, "bob@example.com"); err == nil {
		t.Error("bob still exists")
	}
	if _, err := e.store.GetOrg(ctx, e.orgB); err == nil {
		t.Error("bob's sole-member org still exists")
	}

	// Alice owns org A, which has another member: she can't delete her
	// account, but she can delete the org (slug + password).
	alice := e.login(t, "alice@example.com", "alice-password")
	if code, _, _ := e.call(t, "DELETE", "/api/v1/account", alice, "", map[string]string{"password": "alice-password"}); code != http.StatusConflict {
		t.Errorf("last owner deleted their account: %d", code)
	}
	viewer := e.login(t, "viewer@example.com", "viewer-password")
	if code, _, _ := e.call(t, "DELETE", "/api/v1/org", viewer, "", map[string]string{"confirm": "a", "password": "viewer-password"}); code != http.StatusForbidden {
		t.Errorf("viewer deleted the org: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/org", alice, "", map[string]string{"confirm": "nope", "password": "alice-password"}); code != http.StatusBadRequest {
		t.Errorf("wrong slug accepted: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/org", alice, "", map[string]string{"confirm": "a", "password": "alice-password"}); code != http.StatusNoContent {
		t.Fatalf("delete org: %d", code)
	}
	if _, err := e.store.GetOrg(ctx, e.orgA); err == nil {
		t.Error("org A still exists")
	}
}

func TestTrialSwitch(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	alice := e.login(t, "alice@example.com", "alice-password")
	free, _ := e.store.SavePlan(ctx, sqlstore.Plan{Name: "Free", Default: true, MaxHosts: 1})
	paid, _ := e.store.SavePlan(ctx, sqlstore.Plan{Name: "Paid", PriceMonthly: 1900})
	e.store.SetOrgPlan(ctx, e.orgA, paid.ID) // org A pays; org B is on the default (Free) plan

	if code, _, _ := e.call(t, "POST", "/api/v1/super/plans/"+itoa(paid.ID)+"/trial", alice, "", map[string]any{"trial_days": 30, "notice_days": 30}); code != http.StatusBadRequest {
		t.Errorf("paid plan became a trial: %d", code)
	}
	code, body, _ := e.call(t, "POST", "/api/v1/super/plans/"+itoa(free.ID)+"/trial", alice, "",
		map[string]any{"trial_days": 30, "notice_days": 14, "offer": "Use code LAUNCH for 20% off"})
	if code != 200 || body["orgs"] != float64(1) {
		t.Fatalf("trial switch = %d %v", code, body)
	}
	b, _ := e.store.GetOrg(ctx, e.orgB)
	if d := time.Until(b.TrialEndsAt); d < 13*24*time.Hour || d > 15*24*time.Hour {
		t.Errorf("org B trial ends in %v, want ~14 days", d)
	}
	if a, _ := e.store.GetOrg(ctx, e.orgA); !a.TrialEndsAt.IsZero() {
		t.Error("the paying org got a trial")
	}
	if p, _ := e.store.GetPlan(ctx, free.ID); p.TrialDays != 30 {
		t.Errorf("plan trial days = %d", p.TrialDays)
	}
	// Bob sees the offer; ingest still works until the trial ends.
	bob := e.login(t, "bob@example.com", "bob-password")
	var me meResponse
	e.get(t, "/api/v1/auth/me", bob, &me)
	if me.Org == nil || me.TrialOffer != "Use code LAUNCH for 20% off" || me.Org.TrialEndsAt == 0 {
		t.Errorf("me = offer %q, trial %d", me.TrialOffer, me.Org.TrialEndsAt)
	}
	if e.quota.Blocked(e.orgB) != nil {
		t.Error("blocked during the notice period")
	}
	// Running it again doesn't move existing trials.
	e.call(t, "POST", "/api/v1/super/plans/"+itoa(free.ID)+"/trial", alice, "", map[string]any{"trial_days": 30, "notice_days": 60})
	if b2, _ := e.store.GetOrg(ctx, e.orgB); !b2.TrialEndsAt.Equal(b.TrialEndsAt) {
		t.Error("a second switch moved the trial")
	}
}

func TestScrubAndRetentionSettings(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	alice := e.login(t, "alice@example.com", "alice-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")
	if code, _, _ := e.call(t, "PUT", "/api/v1/org", viewer, "", map[string]any{"scrub": scrub.Emails}); code != http.StatusForbidden {
		t.Errorf("viewer changed scrubbing: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/org", alice, "", map[string]any{"scrub": 999}); code != http.StatusBadRequest {
		t.Errorf("bad flags accepted: %d", code)
	}
	code, body, _ := e.call(t, "PUT", "/api/v1/org", alice, "", map[string]any{"scrub": scrub.Emails | scrub.Cards})
	if code != 200 || body["scrub"] != float64(scrub.Emails|scrub.Cards) {
		t.Fatalf("set scrub = %d %v", code, body)
	}
	if f := e.quota.ScrubFlags(e.orgA); f != scrub.Emails|scrub.Cards {
		t.Errorf("ingest sees flags %d", f)
	}

	// Retention: server values, capped by the plan.
	p, _ := e.store.SavePlan(ctx, sqlstore.Plan{Name: "Short", LogDays: 1, MetricDays: 30})
	e.store.SetOrgPlan(ctx, e.orgA, p.ID)
	e.quota.Reload(ctx)
	_, body, _ = e.call(t, "GET", "/api/v1/org", alice, "", nil)
	ret := body["retention"].(map[string]any)
	if ret["logs_days"] != float64(1) || ret["metrics_days"] != float64(30) || ret["metrics_raw_days"] != float64(15) || ret["traces_days"] != float64(3) {
		t.Errorf("retention = %v", ret)
	}

	// The SaaS default applies to new orgs.
	e.store.SetSetting(ctx, sqlstore.SettingDefaultScrub, "1")
	o, _ := e.store.NewOrgFor(ctx, 1, "Fresh")
	if o.Scrub != scrub.Emails {
		t.Errorf("new org scrub = %d", o.Scrub)
	}
	code, body, _ = e.call(t, "PUT", "/api/v1/super/settings", alice, "", map[string]any{"default_scrub": 0, "trial_offer": " Hi "})
	if code != 200 || body["default_scrub"] != float64(0) || body["trial_offer"] != "Hi" {
		t.Errorf("settings = %d %v", code, body)
	}
}

func TestProbes(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	alice := e.login(t, "alice@example.com", "alice-password")
	if code, _, _ := e.call(t, "POST", "/api/v1/super/probes", alice, "", map[string]string{"name": "main"}); code != http.StatusBadRequest {
		t.Errorf("probe named like this server's region: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/super/probes", alice, "", map[string]string{"name": "Bad Name!"}); code != http.StatusBadRequest {
		t.Errorf("invalid region name: %d", code)
	}
	code, body, _ := e.call(t, "POST", "/api/v1/super/probes", alice, "", map[string]string{"name": "eu-west"})
	token, _ := body["token"].(string)
	if code != http.StatusCreated || !strings.HasPrefix(token, sqlstore.ProbeTokenPrefix) {
		t.Fatalf("create probe = %d %v", code, body)
	}

	// A check for the probe to run.
	c, err := e.store.CreateCheck(ctx, sqlstore.Check{OrgID: e.orgA, Name: "site", Kind: "tcp", Target: "127.0.0.1:1", IntervalSeconds: 60, TimeoutSeconds: 5, FailuresToAlert: 1, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	e.up.Reload()
	syncChecks(t, e)

	if code, _, _ := e.call(t, "GET", "/api/v1/probe/checks", "", "ulmp_wrong", nil); code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d", code)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/probe/checks", "", "", nil); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	code, body, _ = e.call(t, "GET", "/api/v1/probe/checks", "", token, nil)
	checks, _ := body["checks"].([]any)
	if code != 200 || body["region"] != "eu-west" || len(checks) != 1 {
		t.Fatalf("probe checks = %d %v", code, body)
	}
	if first := checks[0].(map[string]any); first["target"] != "127.0.0.1:1" || first["org_id"] != nil {
		t.Errorf("check sent to the probe = %v", first)
	}
	results := []uptime.ProbeResult{{CheckID: c.ID, OK: true, DurationMs: 12}, {CheckID: 999999, OK: false}}
	code, body, _ = e.call(t, "POST", "/api/v1/probe/results", "", token, results)
	if code != 200 || body["accepted"] != float64(1) {
		t.Fatalf("results = %d %v", code, body)
	}
	st := e.up.States(e.orgA)[c.ID]
	if len(st.Regions) != 1 || st.Regions[0].Region != "eu-west" || !st.Regions[0].OK {
		t.Errorf("regions = %+v", st.Regions)
	}
	code, body, _ = e.call(t, "GET", "/api/v1/super/probes", alice, "", nil)
	probes, _ := body["probes"].([]any)
	if code != 200 || len(probes) != 1 || probes[0].(map[string]any)["online"] != true || body["region"] != "main" {
		t.Errorf("probes = %d %v", code, body)
	}
	id := int64(probes[0].(map[string]any)["id"].(float64))
	e.call(t, "DELETE", "/api/v1/super/probes/"+itoa(id), alice, "", nil)
	if code, _, _ := e.call(t, "GET", "/api/v1/probe/checks", "", token, nil); code != http.StatusUnauthorized {
		t.Errorf("deleted probe's token still works: %d", code)
	}
}

// syncChecks waits until the uptime service has loaded the checks (Reload
// only works while Run is going, so run a short scheduler here).
func syncChecks(t *testing.T, e *testEnv) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.up.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(e.up.ProbeChecks()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

// Leaving your only org keeps you signed in without one, and you can sign
// in again later (this used to fail with a 500).
func TestNoOrgLogin(t *testing.T) {
	e := newTestEnv(t)
	viewer := e.login(t, "viewer@example.com", "viewer-password")
	var me meResponse
	e.get(t, "/api/v1/auth/me", viewer, &me)
	if code, _, _ := e.call(t, "DELETE", "/api/v1/members/"+itoa(me.User.ID), viewer, "", nil); code != http.StatusNoContent {
		t.Fatalf("leave: %d", code)
	}
	code, body, _ := e.call(t, "GET", "/api/v1/auth/me", viewer, "", nil)
	if code != 200 || body["org"] != nil {
		t.Fatalf("me after leaving = %d %v", code, body)
	}
	if code, body, _ := e.call(t, "GET", "/api/v1/hosts", viewer, "", nil); code != http.StatusForbidden || body["code"] != "no_org" {
		t.Errorf("data without an org = %d %v", code, body)
	}
	code, body, _ = e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "viewer@example.com", "password": "viewer-password"})
	if code != 200 || body["org"] != nil {
		t.Fatalf("login without an org = %d %v", code, body)
	}
}
