package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// fakeStripe records every call and answers like Stripe does.
type fakeStripe struct {
	mu    sync.Mutex
	calls []call
	n     int
}

type call struct {
	path string
	form url.Values
	idem string
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, _, _ := r.BasicAuth()
	if user != "sk_test_fake" || r.Header.Get("Stripe-Version") != apiVersion {
		http.Error(w, `{"error":{"message":"bad auth"}}`, http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	f.mu.Lock()
	f.n++
	n := f.n
	f.calls = append(f.calls, call{r.URL.Path, form, r.Header.Get("Idempotency-Key")})
	f.mu.Unlock()
	var out map[string]any
	switch {
	case r.URL.Path == "/v1/customers":
		out = map[string]any{"id": "cus_1"}
	case r.URL.Path == "/v1/checkout/sessions":
		out = map[string]any{"id": "cs_1", "url": "https://checkout.stripe.test/cs_1"}
	case r.URL.Path == "/v1/billing_portal/sessions":
		out = map[string]any{"url": "https://billing.stripe.test/p_1"}
	case r.URL.Path == "/v1/billing/meters":
		out = map[string]any{"id": fmt.Sprintf("mtr_%d", n)}
	case r.URL.Path == "/v1/products":
		out = map[string]any{"id": "prod_1"}
	case r.URL.Path == "/v1/prices":
		out = map[string]any{"id": fmt.Sprintf("price_%d", n)}
	default:
		out = map[string]any{}
	}
	json.NewEncoder(w).Encode(out)
}

func (f *fakeStripe) find(path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.path == path || strings.HasPrefix(c.path, path+"/") {
			out = append(out, c)
		}
	}
	return out
}

func setup(t *testing.T) (*Service, *sqlstore.Store, *fakeStripe, int64, *time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	org, _ := st.CreateOrg(ctx, "Acme", "acme")
	fs := &fakeStripe{}
	srv := httptest.NewServer(fs)
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	s := &Service{Store: st, Client: &Client{Key: "sk_test_fake", BaseURL: srv.URL, HTTP: srv.Client()},
		WebhookSecret: "whsec_test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}
	return s, st, fs, org.ID, &now
}

func paidPlan(t *testing.T, st *sqlstore.Store) sqlstore.Plan {
	p, err := st.SavePlan(context.Background(), sqlstore.Plan{Name: "Paid", PriceMonthly: 1900, PricePerHost: 500, IncludedHosts: 3,
		PricePerLogGB: 50, IncludedLogGB: 10, PricePerMillionSpans: 20, IncludedMillionSpans: 5})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSyncPlanAndCheckout(t *testing.T) {
	s, st, fs, org, _ := setup(t)
	ctx := context.Background()
	p := paidPlan(t, st)

	url, err := s.Checkout(ctx, org, p.ID, "owner@example.test", "https://app.test/ok", "https://app.test/cancel")
	if err != nil || url != "https://checkout.stripe.test/cs_1" {
		t.Fatalf("checkout = %q, %v", url, err)
	}
	if n := len(fs.find("/v1/billing/meters")); n != 3 {
		t.Errorf("meters made: %d", n)
	}
	prices := fs.find("/v1/prices")
	if len(prices) != 4 {
		t.Fatalf("prices made: %d", len(prices))
	}
	flat := prices[0].form
	if flat.Get("unit_amount") != "1900" || flat.Get("recurring[interval]") != "month" || flat.Get("currency") != "usd" {
		t.Errorf("flat price = %v", flat)
	}
	logs := prices[2].form
	if logs.Get("recurring[usage_type]") != "metered" || logs.Get("tiers_mode") != "graduated" || logs.Get("tiers[0][up_to]") != "10240" ||
		logs.Get("tiers[1][unit_amount_decimal]") != "0.048828125000" {
		t.Errorf("logs price = %v", logs)
	}
	co := fs.find("/v1/checkout/sessions")[0].form
	if co.Get("customer") != "cus_1" || co.Get("mode") != "subscription" || co.Get("line_items[0][quantity]") != "1" ||
		co.Get("line_items[3][price]") == "" || co.Get("metadata[plan_id]") != fmt.Sprint(p.ID) || co.Get("subscription_data[metadata][org_id]") != fmt.Sprint(org) {
		t.Errorf("checkout form = %v", co)
	}

	// A second checkout reuses the customer, meters and unchanged prices.
	s.Checkout(ctx, org, p.ID, "owner@example.test", "x", "y")
	if len(fs.find("/v1/customers")) != 1 || len(fs.find("/v1/billing/meters")) != 3 || len(fs.find("/v1/prices")) != 4 {
		t.Error("objects made twice")
	}
	// Changing one amount makes one new price and archives the old one.
	p, _ = st.GetPlan(ctx, p.ID)
	p.PricePerHost = 700
	st.SavePlan(ctx, p)
	p, _ = st.GetPlan(ctx, p.ID)
	if err := s.SyncPlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	if n := len(fs.find("/v1/prices")); n != 6 { // 4 + 1 new + 1 archive call (POST /v1/prices/<id>)
		t.Errorf("price calls after a change: %d", n)
	}
	last := fs.find("/v1/prices")
	if a := last[len(last)-1]; !strings.HasPrefix(a.path, "/v1/prices/price_") || a.form.Get("active") != "false" {
		t.Errorf("archive call = %+v", a)
	}

	// A free plan can't be bought.
	free, _ := st.SavePlan(ctx, sqlstore.Plan{Name: "Free"})
	if _, err := s.Checkout(ctx, org, free.ID, "", "x", "y"); err == nil {
		t.Error("checkout of a free plan")
	}
}

func webhook(t *testing.T, s *Service, id, typ string, obj map[string]any) error {
	payload, _ := json.Marshal(map[string]any{"id": id, "type": typ, "data": map[string]any{"object": obj}})
	return s.HandleWebhook(context.Background(), payload, Sign(payload, "whsec_test", s.now()))
}

func TestWebhooksAndGrace(t *testing.T) {
	s, st, _, org, now := setup(t)
	ctx := context.Background()
	p := paidPlan(t, st)
	st.SetStripeCustomer(ctx, org, "cus_1")
	changed := 0
	s.Changed = func(context.Context) { changed++ }

	// Bad signature.
	payload := []byte(`{"id":"evt_x","type":"invoice.paid","data":{"object":{}}}`)
	if err := s.HandleWebhook(ctx, payload, Sign(payload, "wrong", *now)); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("bad signature: %v", err)
	}
	if err := s.HandleWebhook(ctx, payload, Sign(payload, "whsec_test", now.Add(-time.Hour))); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("stale signature: %v", err)
	}

	// Checkout completed: the org moves to the paid plan.
	meta := map[string]any{"org_id": fmt.Sprint(org), "plan_id": fmt.Sprint(p.ID)}
	if err := webhook(t, s, "evt_1", "checkout.session.completed", map[string]any{"customer": "cus_1", "subscription": "sub_1", "metadata": meta}); err != nil {
		t.Fatal(err)
	}
	o, _ := st.GetOrg(ctx, org)
	b, _ := st.GetBilling(ctx, org)
	if o.PlanID != p.ID || b.Subscription != "sub_1" || b.Status != sqlstore.BillingActive || changed != 1 {
		t.Fatalf("after checkout: plan %d, billing %+v, changed %d", o.PlanID, b, changed)
	}
	// The same event again is ignored.
	webhook(t, s, "evt_1", "checkout.session.completed", map[string]any{})
	if changed != 1 {
		t.Error("duplicate event applied twice")
	}

	// A failed payment starts the grace period; after 7 days, suspension.
	webhook(t, s, "evt_2", "invoice.payment_failed", map[string]any{"customer": "cus_1"})
	b, _ = st.GetBilling(ctx, org)
	if b.Status != sqlstore.BillingPastDue || b.PastDueSince.IsZero() {
		t.Fatalf("after failure: %+v", b)
	}
	s.EnforceGrace(ctx)
	if o, _ := st.GetOrg(ctx, org); !o.SuspendedAt.IsZero() {
		t.Fatal("suspended during the grace period")
	}
	*now = now.Add(GracePeriod + time.Hour)
	s.EnforceGrace(ctx)
	if o, _ := st.GetOrg(ctx, org); o.Suspended != SuspendReason {
		t.Fatalf("not suspended after the grace period: %+v", o)
	}
	// Paying lifts the billing suspension.
	webhook(t, s, "evt_3", "invoice.paid", map[string]any{"customer": "cus_1"})
	o, _ = st.GetOrg(ctx, org)
	b, _ = st.GetBilling(ctx, org)
	if !o.SuspendedAt.IsZero() || b.Status != sqlstore.BillingActive {
		t.Fatalf("after payment: org %+v billing %+v", o, b)
	}
	// A suspension by the administrator is not lifted by a payment.
	st.SuspendOrg(ctx, org, true, "abuse")
	webhook(t, s, "evt_4", "invoice.paid", map[string]any{"customer": "cus_1"})
	if o, _ := st.GetOrg(ctx, org); o.SuspendedAt.IsZero() {
		t.Error("payment lifted an admin suspension")
	}
	// Cancelling returns the org to the default plan.
	webhook(t, s, "evt_5", "customer.subscription.deleted", map[string]any{"id": "sub_1", "customer": "cus_1", "metadata": meta})
	o, _ = st.GetOrg(ctx, org)
	b, _ = st.GetBilling(ctx, org)
	if o.PlanID != 0 || b.Subscription != "" || b.Status != sqlstore.BillingCanceled {
		t.Fatalf("after cancel: plan %d billing %+v", o.PlanID, b)
	}
}

func TestReportUsage(t *testing.T) {
	s, st, fs, org, now := setup(t)
	ctx := context.Background()
	p := paidPlan(t, st)
	st.SetStripeCustomer(ctx, org, "cus_1")
	st.SetSubscription(ctx, org, "sub_1", sqlstore.BillingActive, p.ID)
	day := now.AddDate(0, 0, -1)
	st.AddUsage(ctx, []sqlstore.Usage{{OrgID: org, Day: sqlstore.DayNumber(day), LogBytes: 3*mib + 1, Spans: 2500}})
	st.UpsertHost(ctx, sqlstore.Host{OrgID: org, MachineID: "m1", Hostname: "web1", LastSeenAt: now.Add(-time.Hour)})

	if err := s.ReportUsage(ctx, day); err != nil {
		t.Fatal(err)
	}
	ev := fs.find("/v1/billing/meter_events")
	if len(ev) != 3 {
		t.Fatalf("meter events = %d", len(ev))
	}
	got := map[string]string{}
	for _, e := range ev {
		got[e.form.Get("event_name")] = e.form.Get("payload[value]")
		if e.form.Get("payload[stripe_customer_id]") != "cus_1" || e.form.Get("identifier") == "" {
			t.Errorf("event = %v", e.form)
		}
	}
	if got["ulmetry_hosts"] != "1" || got["ulmetry_log_mib"] != "4" || got["ulmetry_spans_k"] != "3" {
		t.Errorf("values = %v", got)
	}
	// Reported once only.
	s.ReportUsage(ctx, day)
	if n := len(fs.find("/v1/billing/meter_events")); n != 3 {
		t.Errorf("reported twice: %d events", n)
	}
}

func TestEstimate(t *testing.T) {
	p := sqlstore.Plan{Currency: "usd", PriceMonthly: 1900, PricePerHost: 500, IncludedHosts: 3, PricePerLogGB: 50, IncludedLogGB: 10}
	e := EstimateBill(p, 5, 12*mib*mibPerGB, 0)
	// 19.00 + 2 hosts × 5.00 + 2 GB × 0.50
	if e.Total != 1900+1000+100 || len(e.Lines) != 3 {
		t.Fatalf("estimate = %+v", e)
	}
	if e := EstimateBill(sqlstore.Plan{}, 10, 1e12, 1e12); e.Total != 0 || e.Lines == nil {
		t.Errorf("free plan estimate = %+v", e)
	}
}

func TestVerifySignature(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"id":"evt"}`)
	h := Sign(body, "s3cret", now)
	if err := VerifySignature(body, h, "s3cret", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if VerifySignature([]byte(`{"id":"evt2"}`), h, "s3cret", now) == nil {
		t.Error("tampered body accepted")
	}
	// A second v1 (during secret rotation) works.
	if err := VerifySignature(body, h+",v1=deadbeef", "s3cret", now); err != nil {
		t.Error(err)
	}
	if VerifySignature(body, "garbage", "s3cret", now) == nil {
		t.Error("garbage header accepted")
	}
}
