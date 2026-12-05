package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/billing"
)

// stripeStub answers the Stripe calls billing makes.
type stripeStub struct {
	mu    sync.Mutex
	paths []string
	n     int
}

func (s *stripeStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	s.n++
	n := s.n
	s.paths = append(s.paths, r.URL.Path)
	s.mu.Unlock()
	out := map[string]any{"id": fmt.Sprintf("obj_%d", n)}
	switch r.URL.Path {
	case "/v1/checkout/sessions":
		out["url"] = "https://checkout.stripe.test/s"
	case "/v1/billing_portal/sessions":
		out["url"] = "https://billing.stripe.test/p"
	}
	json.NewEncoder(w).Encode(out)
}

func (e *testEnv) withStripe(t *testing.T) *stripeStub {
	stub := &stripeStub{}
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	e.api.Billing = &billing.Service{Store: e.store, WebhookSecret: "whsec_t", Log: e.api.log,
		Client: &billing.Client{Key: "sk_test_x", BaseURL: srv.URL, HTTP: srv.Client()}}
	return stub
}

func (e *testEnv) signedWebhook(t *testing.T, id, typ string, obj map[string]any) int {
	payload, _ := json.Marshal(map[string]any{"id": id, "type": typ, "data": map[string]any{"object": obj}})
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/billing/webhook", strings.NewReader(string(payload)))
	req.Header.Set("Stripe-Signature", billing.Sign(payload, "whsec_t", time.Now()))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestBillingFlow(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password") // super-admin
	bob := e.login(t, "bob@example.com", "bob-password")       // owner of org B
	viewer := e.login(t, "viewer@example.com", "viewer-password")

	// Billing off: the page still shows the plan and an estimate.
	code, body, _ := e.call(t, "GET", "/api/v1/billing", bob, "", nil)
	if code != 200 || body["enabled"] != false || body["estimate"] == nil {
		t.Fatalf("billing (off) = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/billing/checkout", bob, "", map[string]int{"plan_id": 1}); code != http.StatusNotFound {
		t.Errorf("checkout with billing off: %d", code)
	}

	stub := e.withStripe(t)
	// Saving a paid plan creates its Stripe prices at once.
	code, body, _ = e.call(t, "POST", "/api/v1/super/plans", alice, "", map[string]any{"name": "Pro", "price_monthly": 1900, "price_per_host": 500, "included_hosts": 2})
	if code != http.StatusCreated || body["warning"] != nil {
		t.Fatalf("save plan = %d %v", code, body)
	}
	plan := int64(body["id"].(float64))
	if len(stub.paths) < 5 { // 3 meters, product, 2 prices
		t.Errorf("stripe calls after saving a plan: %v", stub.paths)
	}

	if code, _, _ := e.call(t, "POST", "/api/v1/billing/checkout", viewer, "", map[string]int64{"plan_id": plan}); code != http.StatusForbidden {
		t.Errorf("viewer checkout: %d", code)
	}
	code, body, _ = e.call(t, "POST", "/api/v1/billing/checkout", bob, "", map[string]int64{"plan_id": plan})
	if code != 200 || body["url"] != "https://checkout.stripe.test/s" {
		t.Fatalf("checkout = %d %v", code, body)
	}

	// Stripe confirms: org B is on Pro.
	meta := map[string]any{"org_id": fmt.Sprint(e.orgB), "plan_id": fmt.Sprint(plan)}
	if c := e.signedWebhook(t, "evt_a", "checkout.session.completed", map[string]any{"customer": "cus_b", "subscription": "sub_b", "metadata": meta}); c != 200 {
		t.Fatalf("webhook: %d", c)
	}
	code, body, _ = e.call(t, "GET", "/api/v1/billing", bob, "", nil)
	if body["has_subscription"] != true || body["status"] != "active" || body["plan"].(map[string]any)["name"] != "Pro" {
		t.Fatalf("after checkout: %v", body)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/billing/checkout", bob, "", map[string]int64{"plan_id": plan}); code != http.StatusConflict {
		t.Errorf("second checkout: %d", code)
	}
	// An unsigned webhook is refused.
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/billing/webhook", strings.NewReader(`{"id":"evt_z","type":"invoice.paid"}`))
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unsigned webhook: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Suspended for non-payment, the owner can still open the portal.
	e.store.SuspendOrg(context.Background(), e.orgB, true, billing.SuspendReason)
	e.api.sessions.Clear()
	code, body, _ = e.call(t, "POST", "/api/v1/billing/portal", bob, "", nil)
	if code != 200 || body["url"] != "https://billing.stripe.test/p" {
		t.Fatalf("portal while suspended = %d %v", code, body)
	}
}

func TestStatusDomain(t *testing.T) {
	e := newTestEnv(t)
	e.api.StatusTarget = "status.ulmetry.test"
	e.api.ServerNames = []string{"app.ulmetry.test", "status.ulmetry.test"}
	dns := map[string]string{}
	e.api.LookupCNAME = func(_ context.Context, host string) (string, error) {
		if c, ok := dns[host]; ok {
			return c + ".", nil
		}
		return "", errors.New("no such host")
	}
	e.api.LookupTXT = func(context.Context, string) ([]string, error) { return nil, errors.New("none") }
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")

	if code, _, _ := e.call(t, "PUT", "/api/v1/status-page/domain", alice, "", map[string]string{"domain": "app.ulmetry.test"}); code != http.StatusBadRequest {
		t.Errorf("server's own name accepted: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/status-page/domain", alice, "", map[string]string{"domain": "not a domain"}); code != http.StatusBadRequest {
		t.Errorf("bad name accepted: %d", code)
	}
	code, body, _ := e.call(t, "PUT", "/api/v1/status-page/domain", alice, "", map[string]string{"domain": "Status.Acme.test"})
	if code != 200 || body["domain"] != "status.acme.test" || body["verified"] != false || !strings.HasPrefix(body["txt_value"].(string), "ulmetry-verify=") {
		t.Fatalf("set domain = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/status-page/domain", bob, "", map[string]string{"domain": "status.acme.test"}); code != http.StatusConflict {
		t.Errorf("second org took the same domain: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/status-page/domain/verify", alice, "", nil); code != http.StatusConflict {
		t.Errorf("verified without DNS: %d", code)
	}
	dns["status.acme.test"] = "status.ulmetry.test"
	code, body, _ = e.call(t, "POST", "/api/v1/status-page/domain/verify", alice, "", nil)
	if code != 200 || body["verified"] != true {
		t.Fatalf("verify = %d %v", code, body)
	}
	list, _ := e.store.VerifiedStatusDomains(context.Background())
	if len(list) != 1 || list[0].Domain != "status.acme.test" {
		t.Errorf("verified domains = %+v", list)
	}
}
