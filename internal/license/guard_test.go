package license

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func openStore(t *testing.T, name string) *sqlstore.Store {
	t.Helper()
	st, err := sqlstore.Open(context.Background(), filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// clock is a settable time for tests.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)} }
func hostsOf(t *testing.T, st *sqlstore.Store, org int64, n int) []int64 {
	t.Helper()
	var ids []int64
	for i := 0; i < n; i++ {
		id, err := st.UpsertHost(context.Background(), sqlstore.Host{OrgID: org, MachineID: fmt.Sprintf("m%d-%d", org, i),
			Hostname: fmt.Sprintf("h%d", i), IntervalSeconds: 10, FirstSeenAt: time.Now(), LastSeenAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func newGuard(t *testing.T, st *sqlstore.Store, c *clock, server string) *Guard {
	t.Helper()
	g := &Guard{Store: st, Pub: PublicKey(), ServerURL: server, Version: "test", Log: quiet, Now: c.now, noAutoCheckin: true}
	if err := g.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return g
}

func refused(err error) bool {
	var qe *quota.Error
	return errors.As(err, &qe) && qe.Status == http.StatusTooManyRequests
}

func TestTrialThenNoKey(t *testing.T) {
	ctx := context.Background()
	st, c := openStore(t, "self.db"), newClock()
	org, _ := st.CreateOrg(ctx, "Self", "self")
	g := newGuard(t, st, c, "http://127.0.0.1:1")

	s := g.Status(ctx)
	if s.State != StateTrial || s.HostsAllow != 1 || s.Notice == "" || len(s.InstallID) != 37 {
		t.Fatalf("fresh server: %+v", s)
	}
	if err := g.AllowNewHost(0); err != nil {
		t.Fatal("first host refused in the trial")
	}
	if !refused(g.AllowNewHost(1)) {
		t.Fatal("second host accepted in the trial")
	}
	ids := hostsOf(t, st, org.ID, 2) // e.g. hosts that existed before (limits shrink)
	if err := g.HostAllowed(ctx, ids[0]); err != nil {
		t.Fatal("oldest host refused")
	}
	if !refused(g.HostAllowed(ctx, ids[1])) {
		t.Fatal("second host's data accepted in the trial")
	}

	// The install ID and start time survive a restart.
	again := newGuard(t, st, c, "http://127.0.0.1:1")
	if again.Status(ctx).InstallID != s.InstallID {
		t.Fatal("install ID changed after a restart")
	}

	c.add(TrialPeriod + time.Hour)
	g.Refresh(ctx)
	if s := g.Status(ctx); s.State != StateNoKey || s.HostsAllow != 0 {
		t.Fatalf("after the trial: %+v", s)
	}
	if !refused(g.HostAllowed(ctx, ids[0])) {
		t.Fatal("data accepted without a key after the trial")
	}
}

func TestKeyLimitsAndExpiry(t *testing.T) {
	ctx := context.Background()
	st, c := openStore(t, "self.db"), newClock()
	org, _ := st.CreateOrg(ctx, "Self", "self")
	other, _ := st.CreateOrg(ctx, "Other", "other")
	g := newGuard(t, st, c, "http://127.0.0.1:1")

	if err := g.SetKey(ctx, "ULM1.not-a-key"); err == nil {
		t.Fatal("bad key accepted")
	}
	exp := c.t.Add(60 * 24 * time.Hour)
	key, _ := Sign(Payload{ID: 9, Customer: "Self Ltd", Hosts: 3, Kind: KindMonthly, Expires: exp.Unix()}, devKey(t))
	if err := g.SetKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	// Hosts of every org count against one server licence.
	ids := append(hostsOf(t, st, org.ID, 2), hostsOf(t, st, other.ID, 2)...)
	g.Refresh(ctx)
	for i, id := range ids {
		err := g.HostAllowed(ctx, id)
		if (i < 3) != (err == nil) {
			t.Fatalf("host %d (id %d): %v", i, id, err)
		}
	}
	s := g.Status(ctx)
	if s.State != StateActive || s.HostsAllow != 3 || s.HostsUsed != 4 || s.Customer != "Self Ltd" || s.Notice == "" {
		t.Fatalf("status: %+v", s)
	}
	if !refused(g.AllowNewHost(4)) || g.AllowNewHost(2) != nil {
		t.Fatal("AllowNewHost does not follow the key")
	}

	steps := []struct {
		at    time.Time
		state string
		hosts int
	}{
		{exp.Add(-10 * 24 * time.Hour), StateExpiring, 3},
		{exp.Add(time.Hour), StateGrace, 3},
		{exp.Add(GracePeriod + time.Hour), StateExpired, 0},
	}
	for _, step := range steps {
		c.t = step.at
		g.Refresh(ctx)
		if s := g.Status(ctx); s.State != step.state || s.HostsAllow != step.hosts || s.Notice == "" {
			t.Fatalf("at %s: %+v", step.at, s)
		}
	}
	if !refused(g.HostAllowed(ctx, ids[0])) {
		t.Fatal("data accepted after expiry and grace")
	}
	// Removing the key: back to "no key" (the trial is long over).
	g.SetKey(ctx, "")
	if s := g.Status(ctx); s.State != StateNoKey || s.HasKey {
		t.Fatalf("after removing the key: %+v", s)
	}
}

// TestCheckinRenewsAndRevokes runs a guard against an issuer over HTTP.
func TestCheckinRenewsAndRevokes(t *testing.T) {
	ctx := context.Background()
	c := newClock()
	// app.aivapour.com side.
	saas := openStore(t, "saas.db")
	iss := &Issuer{Store: saas, Priv: devKey(t), Log: quiet, Now: c.now}
	customer, _ := saas.CreateOrg(ctx, "Customer Co", "customer")
	lic, err := iss.FreeLicense(ctx, customer, "owner@customer.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req CheckinRequest
		json.NewDecoder(r.Body).Decode(&req)
		resp, err := iss.Checkin(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	// Self-hosted side, with the free key.
	self := openStore(t, "self.db")
	org, _ := self.CreateOrg(ctx, "Self", "self")
	g := newGuard(t, self, c, srv.URL)
	key, _ := iss.Key(lic)
	if err := g.SetKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	firstExp := g.Status(ctx).ExpiresAt

	// 20 days later the check-in brings a renewed free key.
	c.add(20 * 24 * time.Hour)
	if err := g.Checkin(ctx); err != nil {
		t.Fatal(err)
	}
	s := g.Status(ctx)
	if !s.ExpiresAt.After(firstExp) || s.State != StateActive || s.LastCheckin.IsZero() || s.Kind != KindFree {
		t.Fatalf("not renewed: %+v (first expiry %s)", s, firstExp)
	}
	installs, _ := saas.ListInstalls(ctx)
	if len(installs) != 1 || installs[0].LicenseID != lic.ID || installs[0].Customer != "Customer Co" || installs[0].Orgs != 1 {
		t.Fatalf("install not recorded: %+v", installs)
	}

	// Upgraded to paid on app.aivapour.com: the next check-in brings the
	// paid key for the same licence, no pasting needed.
	l, _ := saas.GetLicense(ctx, lic.ID)
	l.Kind, l.Hosts, l.ExpiresAt = KindMonthly, 5, c.t.Add(33*24*time.Hour)
	saas.UpdateLicense(ctx, l)
	g.Checkin(ctx)
	if s := g.Status(ctx); s.HostsAllow != 5 || s.Kind != KindMonthly {
		t.Fatalf("paid key not picked up: %+v", s)
	}

	// Revoked: data stops at once.
	ids := hostsOf(t, self, org.ID, 1)
	l, _ = saas.GetLicense(ctx, lic.ID)
	l.Status, l.Note = sqlstore.LicenseRevoked, "Payment reversed."
	saas.UpdateLicense(ctx, l)
	g.Checkin(ctx)
	if s := g.Status(ctx); s.State != StateRevoked || s.HostsAllow != 0 || s.Message != "This licence key was withdrawn. Payment reversed." {
		t.Fatalf("revocation not applied: %+v", s)
	}
	if !refused(g.HostAllowed(ctx, ids[0])) {
		t.Fatal("data accepted from a revoked server")
	}

	// The licence server unreachable: nothing changes but the message.
	l.Status = sqlstore.LicenseActive
	saas.UpdateLicense(ctx, l)
	g.Checkin(ctx) // restored
	srv.Close()
	if err := g.Checkin(ctx); err == nil {
		t.Fatal("check-in to a closed server succeeded")
	}
	if s := g.Status(ctx); s.State != StateActive || s.HostsAllow != 5 || s.Message == "" {
		t.Fatalf("offline check-in changed the licence: %+v", s)
	}
}

func BenchmarkHostAllowed(b *testing.B) {
	g := &Guard{}
	g.limit.Store(5)
	g.cutoff.Store(100)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		g.HostAllowed(ctx, 42)
	}
}
