package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func TestSelfHostIssuerEndpoints(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password") // super-admin, owner of Org A
	bob := e.login(t, "bob@example.com", "bob-password")       // owner of Org B
	viewer := e.login(t, "viewer@example.com", "viewer-password")

	// Without a signing key the endpoints don't exist.
	if code, _, _ := e.call(t, "GET", "/api/v1/selfhost", bob, "", nil); code != http.StatusNotFound {
		t.Fatalf("no issuer: %d", code)
	}
	priv, _ := license.ParseSeed(license.DevSigningKey())
	e.api.Issuer = &license.Issuer{Store: e.store, Priv: priv, Log: e.api.log}

	code, body, _ := e.call(t, "GET", "/api/v1/selfhost", bob, "", nil)
	if code != 200 || body["offer"].(map[string]any)["free_enabled"] != true || len(body["licenses"].([]any)) != 0 {
		t.Fatalf("selfhost = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/selfhost", viewer, "", nil); code != http.StatusForbidden {
		t.Errorf("a viewer saw licence keys: %d", code)
	}
	// Bob gets a free key; it is emailed and works.
	before := len(*e.mails)
	code, body, _ = e.call(t, "POST", "/api/v1/selfhost/free", bob, "", nil)
	key, _ := body["key"].(string)
	if code != 200 || body["kind"] != "free" || body["hosts"] != float64(1) || !strings.HasPrefix(key, "ULM1.") {
		t.Fatalf("free key = %d %v", code, body)
	}
	if p, err := license.Parse(key, license.PublicKey()); err != nil || p.Customer != "Org B" || p.Email != "bob@example.com" {
		t.Fatalf("key payload: %+v %v", p, err)
	}
	if len(*e.mails) != before+1 {
		t.Fatalf("%d licence emails", len(*e.mails)-before)
	}
	if m := (*e.mails)[before]; m.to != "bob@example.com" || !strings.Contains(m.body, key) {
		t.Errorf("licence email: %+v", m)
	}
	// Checkout needs Stripe.
	if code, _, _ := e.call(t, "POST", "/api/v1/selfhost/checkout", bob, "", map[string]any{"hosts": 3, "interval": "month"}); code != http.StatusNotFound {
		t.Errorf("checkout without Stripe: %d", code)
	}

	// A self-hosted server checks in with it (no session needed).
	req := map[string]any{"install_id": "inst_0123456789abcdef0123456789abcdef", "key": key, "version": "v1.0.0", "os": "linux/amd64", "hosts": 1, "orgs": 1}
	if code, body, _ := e.call(t, "POST", "/api/v1/license/checkin", "", "", req); code != 200 || body["status"] != "ok" {
		t.Fatalf("check-in = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/license/checkin", "", "", map[string]any{"install_id": "nope"}); code != http.StatusBadRequest {
		t.Errorf("bad install id: %d", code)
	}

	// Super-admin: offer, licences, installs, manual keys, revoke.
	if code, _, _ := e.call(t, "GET", "/api/v1/super/selfhost", bob, "", nil); code != http.StatusForbidden {
		t.Errorf("bob opened the super-admin page: %d", code)
	}
	code, body, _ = e.call(t, "GET", "/api/v1/super/selfhost", alice, "", nil)
	if code != 200 || len(body["licenses"].([]any)) != 1 || len(body["installs"].([]any)) != 1 {
		t.Fatalf("super selfhost = %d %v", code, body)
	}
	if inst := body["installs"].([]any)[0].(map[string]any); inst["customer"] != "Org B" || inst["version"] != "v1.0.0" {
		t.Errorf("install = %v", inst)
	}
	offer := map[string]any{"free_enabled": false, "free_hosts": 1, "price_monthly": 300, "price_yearly": 3000, "currency": "usd"}
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/selfhost/offer", alice, "", offer); code != 200 {
		t.Fatalf("save offer: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/selfhost/free", alice, "", nil); code != http.StatusConflict {
		t.Errorf("free key with free keys off: %d", code)
	}
	manual := map[string]any{"customer": "Partner GmbH", "email": "it@partner.test", "hosts": 25, "expires": "2099-12-31", "note": "Partner deal"}
	code, body, _ = e.call(t, "POST", "/api/v1/super/selfhost/licenses", alice, "", manual)
	if code != http.StatusCreated || body["kind"] != "manual" || body["hosts"] != float64(25) {
		t.Fatalf("manual licence = %d %v", code, body)
	}
	mid := itoa(int64(body["id"].(float64)))
	for _, bad := range []map[string]any{{"customer": "X", "hosts": 0, "expires": "2099-01-01"}, {"customer": "X", "hosts": 1, "expires": "2001-01-01"}, {"hosts": 1, "expires": "2099-01-01"}} {
		if code, _, _ := e.call(t, "POST", "/api/v1/super/selfhost/licenses", alice, "", bad); code != http.StatusBadRequest {
			t.Errorf("bad manual licence %v: %d", bad, code)
		}
	}
	code, body, _ = e.call(t, "PATCH", "/api/v1/super/selfhost/licenses/"+mid, alice, "", map[string]any{"revoke": true, "note": "Unpaid"})
	if code != 200 || body["status"] != "revoked" {
		t.Fatalf("revoke = %d %v", code, body)
	}
	if code, body, _ := e.call(t, "GET", "/api/v1/super/selfhost/licenses/"+mid+"/key", alice, "", nil); code != 200 || !strings.HasPrefix(body["key"].(string), "ULM1.") {
		t.Errorf("key = %d %v", code, body)
	}

	// /me tells the dashboard which licence pages to show.
	_, me, _ := e.call(t, "GET", "/api/v1/auth/me", bob, "", nil)
	if me["licensing"] != "issuer" {
		t.Errorf("me licensing = %v", me["licensing"])
	}
}

func TestDeleteOrgWithPaidLicence(t *testing.T) {
	e := newTestEnv(t)
	bob := e.login(t, "bob@example.com", "bob-password")
	priv, _ := license.ParseSeed(license.DevSigningKey())
	e.api.Issuer = &license.Issuer{Store: e.store, Priv: priv, Log: e.api.log}
	e.store.CreateLicense(context.Background(), sqlstore.License{OrgID: e.orgB, Customer: "Org B", Kind: license.KindMonthly,
		Hosts: 3, ExpiresAt: e.api.now().AddDate(0, 1, 0), StripeSubscription: "sub_x"})
	code, body, _ := e.call(t, "DELETE", "/api/v1/org", bob, "", map[string]string{"confirm": "b", "password": "bob-password"})
	if code != http.StatusConflict || !strings.Contains(body["error"].(string), "licence") {
		t.Fatalf("delete org with a paid licence = %d %v", code, body)
	}
}

func TestSelfHostedLicensePage(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")
	if code, _, _ := e.call(t, "GET", "/api/v1/super/license", alice, "", nil); code != http.StatusNotFound {
		t.Fatalf("no guard: %d", code)
	}
	g := &license.Guard{Store: e.store, Pub: license.PublicKey(), ServerURL: "http://127.0.0.1:1", Log: e.api.log}
	if err := g.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.api.Guard = g
	code, body, _ := e.call(t, "GET", "/api/v1/super/license", alice, "", nil)
	if code != 200 || body["state"] != "trial" || body["hosts_allowed"] != float64(1) {
		t.Fatalf("status = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/super/license", bob, "", nil); code != http.StatusForbidden {
		t.Errorf("a non-super-admin saw the licence: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/license", alice, "", map[string]string{"key": "ULM1.bad"}); code != http.StatusBadRequest {
		t.Errorf("bad key: %d", code)
	}
	priv, _ := license.ParseSeed(license.DevSigningKey())
	key, _ := license.Sign(license.Payload{ID: 3, Customer: "Self", Hosts: 10, Kind: license.KindManual, Expires: e.api.now().AddDate(1, 0, 0).Unix()}, priv)
	code, body, _ = e.call(t, "PUT", "/api/v1/super/license", alice, "", map[string]string{"key": key})
	if code != 200 || body["state"] != "active" || body["hosts_allowed"] != float64(10) {
		t.Fatalf("set key = %d %v", code, body)
	}
	// Super-admins see a notice in /me while something needs attention.
	g.SetKey(context.Background(), "")
	_, me, _ := e.call(t, "GET", "/api/v1/auth/me", alice, "", nil)
	if me["licensing"] != "guard" || !strings.Contains(me["license_notice"].(string), "No licence key") {
		t.Errorf("me = %v / %v", me["licensing"], me["license_notice"])
	}
	_, me, _ = e.call(t, "GET", "/api/v1/auth/me", bob, "", nil)
	if me["license_notice"] != nil {
		t.Error("non-super-admin got the licence notice")
	}
}
