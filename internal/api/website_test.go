package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// demoVisit opens /demo without following the redirect and returns the
// status, Location and session cookie.
func (e *testEnv) demoVisit(t *testing.T, cookie string) (int, string, string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("GET", e.srv.URL+"/demo", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookie {
			return resp.StatusCode, resp.Header.Get("Location"), c.Value
		}
	}
	return resp.StatusCode, resp.Header.Get("Location"), ""
}

func TestWebsiteSettings(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password") // super-admin
	bob := e.login(t, "bob@example.com", "bob-password")

	code, body, _ := e.call(t, "GET", "/api/v1/super/site", alice, "", nil)
	// "compare" must be a list, never null: the Admin page reads it.
	if code != 200 || body["focus"] != "general" || len(body["products"].([]any)) != 5 || body["compare"] == nil {
		t.Fatalf("defaults = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/super/site", bob, "", nil); code != http.StatusForbidden {
		t.Errorf("non-super read: %d", code)
	}
	bad := []map[string]any{
		{"focus": "everyone"},
		{"focus": "general", "products": []string{"billing"}},
		{"focus": "general", "demo_org": 9999}, // no such org
	}
	for _, b := range bad {
		if code, _, _ := e.call(t, "PUT", "/api/v1/super/site", alice, "", b); code != http.StatusBadRequest {
			t.Errorf("%v: %d, want 400", b, code)
		}
	}
	good := map[string]any{"focus": "agencies", "headline": " Hi ", "products": []string{"uptime", "logs"}, "agencies": true, "compare": []string{"datadog"}}
	code, body, _ = e.call(t, "PUT", "/api/v1/super/site", alice, "", good)
	if code != 200 || body["headline"] != "Hi" || body["agencies"] != true {
		t.Fatalf("save = %d %v", code, body)
	}
	c, _ := e.api.SiteContent(context.Background())
	if c.Focus != "agencies" || len(c.Products) != 2 || c.Compare[0] != "datadog" {
		t.Errorf("stored = %+v", c)
	}
}

func TestDemo(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	alice := e.login(t, "alice@example.com", "alice-password")

	// No demo set up: /demo goes to the home page without a session.
	if code, loc, cookie := e.demoVisit(t, ""); code != http.StatusSeeOther || loc != "/" || cookie != "" {
		t.Fatalf("demo off = %d %q %q", code, loc, cookie)
	}
	e.call(t, "PUT", "/api/v1/super/site", alice, "", map[string]any{"focus": "general", "demo_org": e.orgB})

	code, loc, demo := e.demoVisit(t, "")
	if code != http.StatusSeeOther || loc != "/" || demo == "" {
		t.Fatalf("demo visit = %d %q", code, loc)
	}
	// A viewer of org B, flagged as demo, signed out after demoTTL.
	code, me, _ := e.call(t, "GET", "/api/v1/auth/me", demo, "", nil)
	if code != 200 || me["demo"] != true || me["user"].(map[string]any)["role"] != "viewer" || me["org"].(map[string]any)["id"] != float64(e.orgB) {
		t.Fatalf("demo me = %d %v", code, me)
	}
	sess, _ := e.store.LookupSession(ctx, demo)
	if left := time.Until(sess.ExpiresAt); left > demoTTL+time.Minute || left < demoTTL-time.Minute {
		t.Errorf("demo session lasts %v", left)
	}
	// Reads work; writes and private reads don't.
	if code, _, _ := e.call(t, "GET", "/api/v1/hosts", demo, "", nil); code != 200 {
		t.Errorf("demo can't read hosts: %d", code)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/members"}, {"GET", "/api/v1/alerts/channels"}, {"GET", "/api/v1/billing"},
		{"POST", "/api/v1/checks"}, {"POST", "/api/v1/orgs"}, {"POST", "/api/v1/account/password"}, {"DELETE", "/api/v1/account"},
	} {
		code, body, _ := e.call(t, c.method, c.path, demo, "", map[string]any{"name": "x"})
		if code != http.StatusForbidden || body["code"] != "demo" {
			t.Errorf("demo %s %s = %d %v", c.method, c.path, code, body)
		}
	}
	// Logging out still works.
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/logout", demo, "", nil); code != 200 && code != http.StatusNoContent {
		t.Errorf("demo logout: %d", code)
	}

	// Someone signed in with their own account keeps it.
	if code, _, cookie := e.demoVisit(t, alice); code != http.StatusSeeOther || cookie != "" {
		t.Errorf("signed-in visitor got a demo session: %d %q", code, cookie)
	}

	// Moving the demo to another org signs demo visitors out.
	_, _, demo2 := e.demoVisit(t, "")
	e.call(t, "PUT", "/api/v1/super/site", alice, "", map[string]any{"focus": "general", "demo_org": e.orgA})
	if code, _, _ := e.call(t, "GET", "/api/v1/hosts", demo2, "", nil); code != http.StatusUnauthorized {
		t.Errorf("old demo session still works: %d", code)
	}
	_, _, demo3 := e.demoVisit(t, "")
	_, me, _ = e.call(t, "GET", "/api/v1/auth/me", demo3, "", nil)
	if me["org"].(map[string]any)["id"] != float64(e.orgA) || len(me["orgs"].([]any)) != 1 {
		t.Errorf("demo after move = %v", me)
	}

	// Nobody can sign up or be invited with the demo address.
	e.api.Signup, e.api.Mail = SignupOpen, nil
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/signup", "", "", map[string]any{"email": sqlstore.DemoEmail, "password": "whatever-123"}); code != http.StatusBadRequest {
		t.Errorf("signup with the demo address: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/invites", alice, "", map[string]any{"email": "x@y.invalid", "role": "viewer"}); code != http.StatusBadRequest {
		t.Errorf("invite to a .invalid address: %d", code)
	}
	// The demo login can never be a super-admin.
	u, _ := e.store.UserByEmail(ctx, sqlstore.DemoEmail)
	e.store.SetSuperAdmin(ctx, u.ID, true)
	if code, _, cookie := e.demoVisit(t, ""); code != http.StatusInternalServerError || cookie != "" {
		t.Errorf("demo as super-admin = %d", code)
	}
}

func TestGrowthAndSignupSource(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	e.api.Signup, e.api.Mail = SignupOpen, nil
	alice := e.login(t, "alice@example.com", "alice-password")

	signup := func(email, source, cookie string) int64 {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/auth/signup",
			strings.NewReader(`{"email":"`+email+`","password":"long-password","source":"`+source+`"}`))
		req.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "ulm_src", Value: cookie})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("signup %s: %v %d", email, err, resp.StatusCode)
		}
		resp.Body.Close()
		u, _ := e.store.UserByEmail(ctx, email)
		return u.LastOrgID
	}
	o1 := signup("one@example.com", "LowEndTalk", "")
	signup("two@example.com", "", "reddit")       // from the website's cookie
	signup("three@example.com", "", "")           // direct
	signup("four@example.com", "<bad>", "reddit") // a bad form value falls back to the cookie
	// One of them connects a server and pays.
	if _, err := e.store.UpsertHost(ctx, sqlstore.Host{OrgID: o1, MachineID: "m1", Hostname: "web-1", FirstSeenAt: time.Now(), LastSeenAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	e.store.SetSubscription(ctx, o1, "sub_1", "active", 0)

	code, body, _ := e.call(t, "GET", "/api/v1/super/growth?days=30", alice, "", nil)
	if code != 200 {
		t.Fatalf("growth = %d %v", code, body)
	}
	g := body["growth"].(map[string]any)
	total := g["total"].(map[string]any)
	if total["signups"] != float64(4) || total["with_server"] != float64(1) || total["paying"] != float64(1) {
		t.Errorf("total = %v", total)
	}
	got := map[string]float64{}
	for _, s := range g["sources"].([]any) {
		row := s.(map[string]any)
		got[row["source"].(string)] = row["signups"].(float64)
	}
	if got["lowendtalk"] != 1 || got["reddit"] != 2 || got["direct"] != 1 {
		t.Errorf("sources = %v", got)
	}
	// Orgs A and B were made without sign-up: counted apart.
	if g["other_orgs"] != float64(2) {
		t.Errorf("other orgs = %v", g["other_orgs"])
	}
	recent := g["recent"].([]any)
	if len(recent) != 4 || recent[3].(map[string]any)["owner"] != "one@example.com" || recent[3].(map[string]any)["hosts"] != float64(1) {
		t.Errorf("recent = %v", recent)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/super/growth", e.login(t, "bob@example.com", "bob-password"), "", nil); code != http.StatusForbidden {
		t.Errorf("non-super growth: %d", code)
	}
}
