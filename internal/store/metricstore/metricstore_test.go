package metricstore

import (
	"context"
	"log/slog"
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
