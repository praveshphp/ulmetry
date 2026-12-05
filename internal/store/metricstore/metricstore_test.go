package metricstore

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
)

func newTest(t *testing.T) *Manager {
	t.Helper()
	m := New(t.TempDir(), Options{IdleTimeout: time.Minute}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { m.Close() })
	return m
}

func appendOne(t *testing.T, m *Manager, org int64, name string, ts int64, v float64) {
	t.Helper()
	err := m.Use(org, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		if _, err := app.Append(0, labels.FromStrings("__name__", name), 0, ts, v, nil, nil, storage.AOptions{}); err != nil {
			return err
		}
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func countSeries(t *testing.T, m *Manager, org int64, name string) int {
	t.Helper()
	n := 0
	err := m.Use(org, func(db *tsdb.DB) error {
		q, err := db.Querier(0, time.Now().UnixMilli()+1)
		if err != nil {
			return err
		}
		defer q.Close()
		ss := q.Select(context.Background(), false, nil, labels.MustNewMatcher(labels.MatchEqual, "__name__", name))
		for ss.Next() {
			n++
		}
		return ss.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOrgsAreIsolated(t *testing.T) {
	m := newTest(t)
	now := time.Now().UnixMilli()
	appendOne(t, m, 1, "secret_metric", now, 42)
	if got := countSeries(t, m, 1, "secret_metric"); got != 1 {
		t.Errorf("org 1 sees %d series, want 1", got)
	}
	if got := countSeries(t, m, 2, "secret_metric"); got != 0 {
		t.Errorf("org 2 sees %d series of org 1", got)
	}
	if m.Dir(1) == m.Dir(2) {
		t.Error("orgs share a directory")
	}
}

func TestIdleCloseAndReopen(t *testing.T) {
	m := newTest(t)
	now := time.Now().UnixMilli()
	appendOne(t, m, 7, "m", now, 1)
	if m.OpenCount() != 1 {
		t.Fatalf("open = %d", m.OpenCount())
	}
	m.closeIdle(time.Now()) // just used: stays open
	if m.OpenCount() != 1 {
		t.Fatal("closed a recently used TSDB")
	}
	m.closeIdle(time.Now().Add(2 * time.Minute))
	if m.OpenCount() != 0 {
		t.Fatal("idle TSDB not closed")
	}
	// Reopening replays the WAL: the sample is still there.
	if got := countSeries(t, m, 7, "m"); got != 1 {
		t.Errorf("after reopen: %d series, want 1", got)
	}
}

func TestInvalidOrg(t *testing.T) {
	m := newTest(t)
	if err := m.Use(0, func(*tsdb.DB) error { return nil }); err == nil {
		t.Error("org 0 accepted")
	}
}

// An org's plan caps its retention, and a change reaches open TSDBs.
func TestOrgRetention(t *testing.T) {
	var mu sync.Mutex
	caps := map[int64]time.Duration{1: 7 * 24 * time.Hour}
	m := New(t.TempDir(), Options{IdleTimeout: time.Minute, OrgRetention: func(org int64) time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return caps[org]
	}}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { m.Close() })

	if got := m.Retention(1, Raw); got != 7*24*time.Hour {
		t.Errorf("org 1 raw = %v, want the plan's 7 days", got)
	}
	if got := m.Retention(1, Res1h); got != 7*24*time.Hour {
		t.Errorf("org 1 rollups = %v, want 7 days too", got)
	}
	if got := m.Retention(2, Raw); got != 15*24*time.Hour {
		t.Errorf("org 2 = %v, want the server's 15 days", got)
	}
	mu.Lock()
	caps[2] = 400 * 24 * time.Hour // longer than the server allows
	mu.Unlock()
	if got := m.Retention(2, Res1h); got != 365*24*time.Hour {
		t.Errorf("org 2 capped at %v, want the server maximum", got)
	}

	appendOne(t, m, 1, "up", time.Now().UnixMilli(), 1)
	mu.Lock()
	caps[1] = 2 * 24 * time.Hour
	mu.Unlock()
	m.applyRetention()
	m.mu.Lock()
	got := m.dbs[dbKey{1, Raw}].retention
	m.mu.Unlock()
	if got != 2*24*time.Hour {
		t.Errorf("open TSDB retention = %v after the change", got)
	}
	if countSeries(t, m, 1, "up") != 1 {
		t.Error("data lost by applying the new retention")
	}
}
