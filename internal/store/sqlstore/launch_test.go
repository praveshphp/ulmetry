package sqlstore

import (
	"context"
	"testing"
	"time"
)

func TestTrialsAndReminders(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	free, _ := s.SavePlan(ctx, Plan{Name: "Free", Default: true})
	other, _ := s.SavePlan(ctx, Plan{Name: "Big"})
	a, _ := s.CreateOrg(ctx, "A", "a") // default plan
	b, _ := s.CreateOrg(ctx, "B", "b")
	s.SetOrgPlan(ctx, b.ID, other.ID)
	c, _ := s.CreateOrg(ctx, "C", "c") // default plan, but subscribed
	s.SetSubscription(ctx, c.ID, "sub_1", "active", 0)

	ends := time.Now().Add(10 * 24 * time.Hour).Truncate(time.Second)
	n, err := s.StartTrials(ctx, free.ID, ends)
	if err != nil || n != 1 {
		t.Fatalf("StartTrials = %d, %v (want only org A)", n, err)
	}
	// The plan has no trial days yet, so the trial doesn't count.
	if l, _ := s.TrialsEndingBefore(ctx, time.Now(), time.Now().Add(30*24*time.Hour)); len(l) != 0 {
		t.Fatalf("trial counted on a plan without trial days: %+v", l)
	}
	free.TrialDays = 30
	s.SavePlan(ctx, free)
	l, err := s.TrialsEndingBefore(ctx, time.Now(), time.Now().Add(30*24*time.Hour))
	if err != nil || len(l) != 1 || l[0].OrgID != a.ID || !l[0].TrialEndsAt.Equal(ends) {
		t.Fatalf("trials = %+v, %v", l, err)
	}
	if err := s.MarkTrialReminded(ctx, a.ID, ends, 7); err != nil {
		t.Fatal(err)
	}
	l, _ = s.TrialsEndingBefore(ctx, time.Now(), time.Now().Add(30*24*time.Hour))
	if l[0].RemindedDays != 7 || !l[0].RemindedFor.Equal(ends) {
		t.Errorf("reminder not recorded: %+v", l[0])
	}
	if emails, _ := s.OwnerEmails(ctx, a.ID); len(emails) != 0 {
		t.Errorf("owners of an org without members = %v", emails)
	}
}

func TestLegalProbesScrub(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()

	if _, err := s.LatestLegal(ctx, "terms"); err != ErrNotFound {
		t.Errorf("no terms yet: %v", err)
	}
	if _, err := s.PublishLegal(ctx, "cookies", "x"); err != ErrNotFound {
		t.Errorf("unknown kind: %v", err)
	}
	s.PublishLegal(ctx, "terms", "v1")
	d, _ := s.PublishLegal(ctx, "terms", "v2")
	s.PublishLegal(ctx, "privacy", "p1")
	if d.Version != 2 {
		t.Errorf("second version = %d", d.Version)
	}
	if v, _ := s.LegalVersions(ctx); v["terms"] != 2 || v["privacy"] != 1 || v["dpa"] != 0 {
		t.Errorf("versions = %v", v)
	}
	if latest, _ := s.LatestLegal(ctx, "terms"); latest.Body != "v2" {
		t.Errorf("latest = %+v", latest)
	}

	p, token, err := s.CreateProbe(ctx, " EU-West ")
	if err != nil || p.Name != "eu-west" {
		t.Fatalf("probe = %+v, %v", p, err)
	}
	if _, _, err := s.CreateProbe(ctx, "eu-west"); err == nil {
		t.Error("duplicate region accepted")
	}
	if got, err := s.ProbeByToken(ctx, token); err != nil || got.ID != p.ID {
		t.Errorf("by token = %+v, %v", got, err)
	}
	if _, err := s.ProbeByToken(ctx, "ulm_"+token[5:]); err != ErrNotFound {
		t.Errorf("an ingest-style token matched: %v", err)
	}
	s.TouchProbe(ctx, p.ID, time.Now(), "1.2.3")
	if ps, _ := s.ListProbes(ctx); len(ps) != 1 || ps[0].Version != "1.2.3" || ps[0].LastSeen.IsZero() {
		t.Errorf("probes = %+v", ps)
	}

	o, _ := s.CreateOrg(ctx, "A", "a")
	if err := s.SetOrgScrub(ctx, o.ID, 5); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetOrg(ctx, o.ID); got.Scrub != 5 {
		t.Errorf("scrub = %d", got.Scrub)
	}
	if l, _ := s.OrgLimitFor(ctx, o.ID); l.Scrub != 5 {
		t.Errorf("limit scrub = %d", l.Scrub)
	}
}
