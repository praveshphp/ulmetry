package billing

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func withIssuer(t *testing.T, s *Service, st *sqlstore.Store, offer license.Offer) {
	t.Helper()
	priv, _ := license.ParseSeed(license.DevSigningKey())
	s.Issuer = &license.Issuer{Store: st, Priv: priv, Log: s.Log}
	if err := s.Issuer.SaveOffer(context.Background(), offer); err != nil {
		t.Fatal(err)
	}
}

func TestLicenseCheckoutAndLifecycle(t *testing.T) {
	s, st, fs, orgID, now := setup(t)
	ctx := context.Background()
	org, _ := st.GetOrg(ctx, orgID)

	withIssuer(t, s, st, license.Offer{FreeEnabled: true, FreeHosts: 1, PriceMonthly: 300, PriceYearly: 3000, Currency: "usd"})
	// The org has a free key first.
	free, err := s.Issuer.FreeLicense(ctx, org, "boss@acme.test")
	if err != nil {
		t.Fatal(err)
	}

	// Checkout for 5 hosts per month: 4 paid (the first is free).
	if _, err := s.LicenseCheckout(ctx, org, "boss@acme.test", 1, "month", "https://ok", "https://cancel"); err == nil {
		t.Fatal("checkout for only the free host accepted")
	}
	url, err := s.LicenseCheckout(ctx, org, "boss@acme.test", 5, "month", "https://ok", "https://cancel")
	if err != nil || url == "" {
		t.Fatalf("checkout: %q %v", url, err)
	}
	co := fs.find("/v1/checkout/sessions")
	f := co[len(co)-1].form
	if f.Get("line_items[0][quantity]") != "4" || f.Get("metadata[kind]") != "license" ||
		f.Get("subscription_data[metadata][kind]") != "license" || f.Get("metadata[hosts]") != "5" {
		t.Fatalf("checkout form: %v", f)
	}
	prices := fs.find("/v1/prices")
	if len(prices) != 1 || prices[0].form.Get("unit_amount") != "300" || prices[0].form.Get("recurring[interval]") != "month" {
		t.Fatalf("price: %+v", prices)
	}
	// A second checkout reuses the price.
	s.LicenseCheckout(ctx, org, "boss@acme.test", 3, "month", "https://ok", "https://cancel")
	if n := len(fs.find("/v1/prices")); n != 1 {
		t.Fatalf("price made %d times", n)
	}

	// Paid: the free licence becomes the paid one (same ID, so servers
	// using the free key get the paid key at their next check-in).
	meta := map[string]any{"kind": "license", "org_id": fmt.Sprint(orgID), "hosts": "5", "free_hosts": "1", "interval": "month"}
	if err := webhook(t, s, "evt_l1", "checkout.session.completed", map[string]any{"customer": "cus_1", "subscription": "sub_lic", "metadata": meta}); err != nil {
		t.Fatal(err)
	}
	l, _ := st.GetLicense(ctx, free.ID)
	if l.Kind != license.KindMonthly || l.Hosts != 5 || l.StripeSubscription != "sub_lic" || l.Status != sqlstore.LicenseActive {
		t.Fatalf("after checkout: %+v", l)
	}
	// The hosted plan is untouched by licence events.
	if o, _ := st.GetOrg(ctx, orgID); o.PlanID != 0 {
		t.Fatal("licence checkout changed the plan")
	}
	if b, _ := st.GetBilling(ctx, orgID); b.Subscription != "" {
		t.Fatal("licence subscription stored as the plan subscription")
	}
	if _, err := s.LicenseCheckout(ctx, org, "boss@acme.test", 9, "month", "https://ok", "https://cancel"); err == nil {
		t.Fatal("second paid licence checkout accepted")
	}

	// Renewal: the subscription's new period extends the key; a quantity
	// change in the portal changes the hosts.
	periodEnd := now.Add(31 * 24 * time.Hour)
	webhook(t, s, "evt_l2", "customer.subscription.updated", map[string]any{"id": "sub_lic", "customer": "cus_1", "status": "active",
		"current_period_end": periodEnd.Unix(), "metadata": meta, "items": map[string]any{"data": []any{map[string]any{"quantity": 7}}}})
	l, _ = st.GetLicense(ctx, free.ID)
	if l.Hosts != 8 || !l.ExpiresAt.Equal(periodEnd.Add(license.PaidMargin).Truncate(time.Second)) {
		t.Fatalf("after renewal: hosts %d, expires %s", l.Hosts, l.ExpiresAt)
	}
	// A failed licence payment doesn't mark the plan past due.
	webhook(t, s, "evt_l3", "invoice.payment_failed", map[string]any{"customer": "cus_1", "subscription": "sub_lic"})
	if b, _ := st.GetBilling(ctx, orgID); b.Status == sqlstore.BillingPastDue {
		t.Fatal("licence payment failure marked the plan past due")
	}

	// Cancelled: with free keys on, back to a free licence.
	webhook(t, s, "evt_l4", "customer.subscription.deleted", map[string]any{"id": "sub_lic", "customer": "cus_1", "metadata": meta})
	l, _ = st.GetLicense(ctx, free.ID)
	if l.Kind != license.KindFree || l.Hosts != 1 || l.StripeSubscription != "" || l.Status != sqlstore.LicenseActive {
		t.Fatalf("after cancel: %+v", l)
	}
}

func TestLicenseCheckoutWithoutFreeKeys(t *testing.T) {
	s, st, fs, orgID, _ := setup(t)
	ctx := context.Background()
	org, _ := st.GetOrg(ctx, orgID)
	withIssuer(t, s, st, license.Offer{FreeEnabled: false, FreeHosts: 1, PriceYearly: 3000, Currency: "eur"})

	if _, err := s.LicenseCheckout(ctx, org, "a@b.c", 2, "month", "https://ok", "https://c"); err == nil {
		t.Fatal("monthly checkout accepted without a monthly price")
	}
	if _, err := s.LicenseCheckout(ctx, org, "a@b.c", 2, "year", "https://ok", "https://c"); err != nil {
		t.Fatal(err)
	}
	co := fs.find("/v1/checkout/sessions")
	if q := co[len(co)-1].form.Get("line_items[0][quantity]"); q != "2" { // nothing free: every host is paid
		t.Fatalf("quantity %s, want 2", q)
	}
	// A new paid licence (the org had none), cancelled later: canceled,
	// valid until it expires.
	meta := map[string]any{"kind": "license", "org_id": fmt.Sprint(orgID), "hosts": "2", "free_hosts": "0", "interval": "year"}
	webhook(t, s, "evt_y1", "checkout.session.completed", map[string]any{"customer": "cus_1", "subscription": "sub_y", "metadata": meta})
	l, err := st.OrgLicense(ctx, orgID)
	if err != nil || l.Kind != license.KindYearly || l.Hosts != 2 {
		t.Fatalf("yearly licence: %+v %v", l, err)
	}
	webhook(t, s, "evt_y2", "customer.subscription.deleted", map[string]any{"id": "sub_y", "customer": "cus_1"})
	if l, _ := st.GetLicense(ctx, l.ID); l.Status != sqlstore.LicenseCanceled {
		t.Fatalf("after cancel without free keys: %+v", l)
	}
}
