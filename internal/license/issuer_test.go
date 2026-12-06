package license

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

const install = "inst_0123456789abcdef0123456789abcdef"

func TestFreeKeysAndOffer(t *testing.T) {
	ctx := context.Background()
	st, c := openStore(t, "saas.db"), newClock()
	iss := &Issuer{Store: st, Priv: devKey(t), Log: quiet, Now: c.now}
	org, _ := st.CreateOrg(ctx, "Acme", "acme")

	if o, _ := iss.Offer(ctx); !o.FreeEnabled || o.FreeHosts != 1 || o.Currency != "usd" {
		t.Fatalf("default offer: %+v", o)
	}
	l, err := iss.FreeLicense(ctx, org, "boss@acme.test")
	if err != nil || l.Kind != KindFree || l.Hosts != 1 || l.Customer != "Acme" {
		t.Fatalf("free licence: %+v, %v", l, err)
	}
	// Asking again returns the same licence (one per organisation).
	again, _ := iss.FreeLicense(ctx, org, "boss@acme.test")
	if again.ID != l.ID {
		t.Fatal("a second free licence was made")
	}
	key, _ := iss.Key(l)
	p, err := Parse(key, PublicKey())
	if err != nil || p.ID != l.ID || p.Hosts != 1 || p.Email != "boss@acme.test" {
		t.Fatalf("key: %+v, %v", p, err)
	}

	// The super-admin raises free hosts to 2: the next renewal follows.
	if err := iss.SaveOffer(ctx, Offer{FreeEnabled: true, FreeHosts: 2, PriceMonthly: 300, PriceYearly: 3000, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	resp, err := iss.Checkin(ctx, CheckinRequest{InstallID: install, Key: key, Hosts: 1})
	if err != nil || resp.Status != "ok" || resp.Key == "" {
		t.Fatalf("check-in: %+v, %v", resp, err)
	}
	if p, _ := Parse(resp.Key, PublicKey()); p.Hosts != 2 {
		t.Fatalf("renewed key has %d hosts, want 2", p.Hosts)
	}

	// Free keys switched off: no renewal, a message, and no new free keys.
	iss.SaveOffer(ctx, Offer{FreeEnabled: false, FreeHosts: 1, Currency: "usd"})
	c.add(20 * 24 * time.Hour)
	l, _ = st.GetLicense(ctx, l.ID)
	key, _ = iss.Key(l)
	resp, _ = iss.Checkin(ctx, CheckinRequest{InstallID: install, Key: key})
	if resp.Key != "" || !strings.Contains(resp.Message, "no longer renewed") {
		t.Fatalf("free keys off: %+v", resp)
	}
	other, _ := st.CreateOrg(ctx, "Other", "other")
	if _, err := iss.FreeLicense(ctx, other, "x@other.test"); err == nil {
		t.Fatal("free key issued while free keys are off")
	}
	for _, bad := range []Offer{{FreeHosts: -1, Currency: "usd"}, {Currency: "dollars"}, {PriceMonthly: -5, Currency: "usd"}} {
		if err := iss.SaveOffer(ctx, bad); err == nil {
			t.Errorf("offer %+v accepted", bad)
		}
	}
}

func TestCheckinAnswers(t *testing.T) {
	ctx := context.Background()
	st, c := openStore(t, "saas.db"), newClock()
	iss := &Issuer{Store: st, Priv: devKey(t), Log: quiet, Now: c.now}

	if _, err := iss.Checkin(ctx, CheckinRequest{InstallID: "x"}); err == nil {
		t.Fatal("bad install ID accepted")
	}
	if r, _ := iss.Checkin(ctx, CheckinRequest{InstallID: install, Version: "v1", OS: "linux/amd64", Hosts: 1}); r.Status != "trial" {
		t.Fatalf("no key: %+v", r)
	}
	if r, _ := iss.Checkin(ctx, CheckinRequest{InstallID: install, Key: "ULM1.junk.junk"}); r.Status != "invalid" {
		t.Fatalf("junk key: %+v", r)
	}
	offline, _ := Sign(Payload{ID: 999, Customer: "Offline", Hosts: 2, Kind: KindManual, Expires: c.t.Add(time.Hour).Unix()}, devKey(t))
	if r, _ := iss.Checkin(ctx, CheckinRequest{InstallID: install, Key: offline}); r.Status != "unknown" {
		t.Fatalf("key not in the database: %+v", r)
	}
	// A manual licence is never changed by check-ins.
	m, _ := st.CreateLicense(ctx, sqlstore.License{Customer: "Partner", Kind: KindManual, Hosts: 50, ExpiresAt: c.t.Add(365 * 24 * time.Hour)})
	key, _ := iss.Key(m)
	if r, _ := iss.Checkin(ctx, CheckinRequest{InstallID: install, Key: key}); r.Status != "ok" || r.Key != "" {
		t.Fatalf("manual licence: %+v", r)
	}
	installs, _ := st.ListInstalls(ctx)
	if len(installs) != 1 || installs[0].LicenseID != m.ID || installs[0].Version != "" && installs[0].Version != "v1" {
		t.Fatalf("installs: %+v", installs)
	}
	list, _ := st.ListLicenses(ctx, 0)
	if len(list) != 1 || list[0].Installs != 1 || list[0].LastSeen.IsZero() {
		t.Fatalf("licence list: %+v", list)
	}
}
