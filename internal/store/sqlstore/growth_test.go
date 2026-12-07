package sqlstore

import (
	"context"
	"testing"
	"time"
)

func TestOrgsWithoutData(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	mk := func(name, source string) int64 {
		o, err := s.CreateOrg(ctx, name, name)
		if err != nil {
			t.Fatal(err)
		}
		if source != "" {
			s.SetSignupSource(ctx, o.ID, source)
		}
		return o.ID
	}
	empty := mk("empty", SourceDirect)
	withHost := mk("host", "reddit")
	s.UpsertHost(ctx, Host{OrgID: withHost, MachineID: "m", Hostname: "h", FirstSeenAt: time.Now(), LastSeenAt: time.Now()})
	withCheck := mk("check", "reddit")
	s.CreateCheck(ctx, Check{OrgID: withCheck, Name: "c", Kind: "http", Target: "https://example.com", IntervalSeconds: 60, TimeoutSeconds: 10})
	mk("dashboard", "") // made in the dashboard: no source
	suspended := mk("suspended", SourceDirect)
	s.SuspendOrg(ctx, suspended, true, "")
	demo := mk("demo", SourceDirect)
	mailedTwice := mk("mailed", SourceDirect)
	s.MarkOnboardMailed(ctx, mailedTwice, 2)
	mailedOnce := mk("once", SourceDirect)
	s.MarkOnboardMailed(ctx, mailedOnce, 1)

	now := time.Now()
	got, err := s.OrgsWithoutData(ctx, now.Add(-time.Hour), now.Add(time.Hour), 2, demo)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]int{}
	for _, o := range got {
		ids[o.OrgID] = o.Mailed
	}
	if len(ids) != 2 || ids[empty] != 0 || ids[mailedOnce] != 1 {
		t.Errorf("got %+v, want only %d and %d", got, empty, mailedOnce)
	}
	// Outside the window: nothing.
	if got, _ := s.OrgsWithoutData(ctx, now.Add(time.Hour), now.Add(2*time.Hour), 2, 0); len(got) != 0 {
		t.Errorf("window ignored: %+v", got)
	}
}
