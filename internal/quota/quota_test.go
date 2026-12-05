package quota

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func setup(t testing.TB) (*Service, *sqlstore.Store, int64, *time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	org, _ := st.CreateOrg(ctx, "A", "a")
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.now = func() time.Time { return now }
	return s, st, org.ID, &now
}

func status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func TestNoPlanMeansNoLimits(t *testing.T) {
	s, _, org, _ := setup(t)
	s.Load(context.Background())
	if err := s.Take(org, Samples, 1e9); err != nil {
		t.Fatal(err)
	}
	var nilSvc *Service
	if err := nilSvc.Take(org, Spans, 1); err != nil {
		t.Fatal("nil service refused")
	}
}

func TestLimits(t *testing.T) {
	s, st, org, now := setup(t)
	ctx := context.Background()
	st.SavePlan(ctx, sqlstore.Plan{Name: "Free", SamplesPerSec: 10, LogBytesPerDay: 1000, SpansPerDay: 5, MaxHosts: 1, Default: true})
	if err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}

	// Samples: a bucket of 10/s × 60 s = 600, refilled at 10/s.
	if err := s.Take(org, Samples, 600); err != nil {
		t.Fatal(err)
	}
	if status(s.Take(org, Samples, 1)) != http.StatusTooManyRequests {
		t.Fatal("bucket overflow allowed")
	}
	*now = now.Add(10 * time.Second)
	if err := s.Take(org, Samples, 100); err != nil {
		t.Fatalf("refill: %v", err)
	}

	// Logs: 1000 bytes per day.
	if err := s.Take(org, LogBytes, 900); err != nil {
		t.Fatal(err)
	}
	if status(s.Take(org, LogBytes, 200)) != http.StatusTooManyRequests {
		t.Fatal("daily log limit not enforced")
	}
	st1 := s.Status(org)
	if st1.Today.LogBytes != 900 || st1.Today.DroppedLogBytes != 200 || len(st1.Over) != 2 {
		t.Fatalf("status = %+v", st1)
	}

	// Flush, then a "restart" keeps the day's totals.
	s.Flush(ctx)
	s2 := New(st, s.log)
	s2.now = s.now
	s2.Load(ctx)
	if status(s2.Take(org, LogBytes, 200)) != http.StatusTooManyRequests {
		t.Fatal("restart forgot today's log bytes")
	}
	// A new UTC day resets the daily counters.
	*now = now.Add(13 * time.Hour)
	if err := s2.Take(org, LogBytes, 900); err != nil {
		t.Fatalf("new day: %v", err)
	}
	s2.Flush(ctx)
	rows, _ := st.OrgUsage(ctx, org, 20261205, 20261206)
	if len(rows) != 2 || rows[0].LogBytes != 900 || rows[0].DroppedLogBytes != 400 || rows[1].LogBytes != 900 {
		t.Fatalf("usage rows = %+v", rows)
	}

	// Hosts.
	if err := s.AllowNewHost(org, func() int { return 0 }); err != nil {
		t.Fatal(err)
	}
	if status(s.AllowNewHost(org, func() int { return 1 })) != http.StatusTooManyRequests {
		t.Fatal("host limit not enforced")
	}
}

func TestSuspendedAndTrial(t *testing.T) {
	s, st, org, now := setup(t)
	ctx := context.Background()
	p, _ := st.SavePlan(ctx, sqlstore.Plan{Name: "Trial", TrialDays: 14, Default: true})
	st.SetOrgTrial(ctx, org, now.Add(time.Hour))
	s.Load(ctx)
	if s.Blocked(org) != nil {
		t.Fatal("blocked during the trial")
	}
	*now = now.Add(2 * time.Hour)
	if e := s.Blocked(org); e == nil || e.Status != http.StatusForbidden {
		t.Fatalf("trial over not blocked: %v", e)
	}
	// Moving the org to a plan without a trial lifts it.
	paid, _ := st.SavePlan(ctx, sqlstore.Plan{Name: "Paid"})
	st.SetOrgPlan(ctx, org, paid.ID)
	s.Reload(ctx)
	if s.Blocked(org) != nil {
		t.Fatal("still blocked on a plan without a trial")
	}
	_ = p
	st.SuspendOrg(ctx, org, true, "")
	s.Reload(ctx)
	if status(s.Take(org, Spans, 1)) != http.StatusForbidden {
		t.Fatal("suspended org accepted data")
	}
}

// BenchmarkTake is the per-request cost added to every ingest request.
func BenchmarkTake(b *testing.B) {
	s, st, org, _ := setup(b)
	st.SavePlan(context.Background(), sqlstore.Plan{Name: "P", SamplesPerSec: 1e9, Default: true})
	s.Load(context.Background())
	s.now = time.Now
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.Take(org, Samples, 100)
		}
	})
}
