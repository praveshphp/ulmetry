package metricstore

import (
	"context"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// seedRaw writes 10 s samples for [start, end): a gauge alternating 10/30
// (average 20) and a counter growing by 1 per sample.
func seedRaw(t *testing.T, m *Manager, org int64, start, end time.Time) {
	t.Helper()
	err := m.Use(org, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		gauge := labels.FromStrings("__name__", "system_load1", "host_id", "1")
		counter := labels.FromStrings("__name__", "http_server_requests_total", "route", "/")
		i := 0
		for ts := start; ts.Before(end); ts = ts.Add(10 * time.Second) {
			g := 10.0
			if i%2 == 1 {
				g = 30
			}
			app.Append(0, gauge, 0, ts.UnixMilli(), g, nil, nil, storage.AOptions{})
			app.Append(0, counter, 0, ts.UnixMilli(), float64(i), nil, nil, storage.AOptions{})
			i++
		}
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
}

// samples reads all (t, v) of a metric from a queryable.
func samples(t *testing.T, q storage.Queryable, name string, mint, maxt int64) (ts []int64, vs []float64) {
	t.Helper()
	qr, err := q.Querier(mint, maxt)
	if err != nil {
		t.Fatal(err)
	}
	defer qr.Close()
	ss := qr.Select(context.Background(), false, nil, labels.MustNewMatcher(labels.MatchEqual, "__name__", name))
	for ss.Next() {
		it := ss.At().Iterator(nil)
		for it.Next() == chunkenc.ValFloat {
			t, v := it.At()
			ts, vs = append(ts, t), append(vs, v)
		}
	}
	return ts, vs
}

func TestRollups(t *testing.T) {
	m := newTest(t)
	now := time.Now().Truncate(time.Hour)
	start := now.Add(-5 * time.Hour)
	seedRaw(t, m, 1, start, now)

	if err := m.RollupOrg(context.Background(), 1, now); err != nil {
		t.Fatal(err)
	}
	wm := m.Watermark(1, Res1m)
	if want := now.Add(-rollupLag).Truncate(time.Minute); !wm.Equal(want) {
		t.Fatalf("1m watermark = %v, want %v", wm, want)
	}
	if h := m.Watermark(1, Res1h); !h.Equal(wm.Truncate(time.Hour)) {
		t.Errorf("1h watermark = %v", h)
	}

	m.UseRes(1, Res1m, func(db *tsdb.DB) error {
		ts, vs := samples(t, db, "system_load1", 0, math.MaxInt64)
		wantN := int(wm.Sub(start) / time.Minute)
		if len(vs) != wantN {
			t.Errorf("1m gauge samples = %d, want %d", len(vs), wantN)
		}
		for i, v := range vs {
			if v != 20 {
				t.Fatalf("1m gauge avg at %d = %v, want 20", i, v)
			}
			if (ts[i]+1)%time.Minute.Milliseconds() != 0 {
				t.Fatalf("sample not at bucket end: %d", ts[i])
			}
		}
		_, cs := samples(t, db, "http_server_requests_total", 0, math.MaxInt64)
		// Counter: last value of each minute = 6 samples per minute → 5, 11, 17…
		if len(cs) < 2 || cs[0] != 5 || cs[1] != 11 {
			t.Errorf("1m counter = %v…", cs[:min(3, len(cs))])
		}
		return nil
	})
	m.UseRes(1, Res1h, func(db *tsdb.DB) error {
		_, vs := samples(t, db, "system_load1", 0, math.MaxInt64)
		if len(vs) != 2 || vs[0] != 20 {
			t.Errorf("1h gauge = %v (want 2 hours of 20)", vs)
		}
		_, cs := samples(t, db, "http_server_requests_total", 0, math.MaxInt64)
		if len(cs) != 2 || cs[0] != 359 { // 360 samples per hour, counting from 0
			t.Errorf("1h counter = %v", cs)
		}
		return nil
	})

	// A repeated run (e.g. after a crash before saving state) is harmless.
	m.stateMu.Lock()
	m.states = map[int64]*rollupState{}
	m.stateMu.Unlock()
	os.Remove(m.statePath(1))
	if err := m.RollupOrg(context.Background(), 1, now); err != nil {
		t.Fatalf("repeated rollup: %v", err)
	}

	// The merged view: 1-minute samples before the watermark, raw after.
	err := m.UseQueryable(1, Res1m, 0, func(q storage.Queryable) error {
		ts, _ := samples(t, q, "system_load1", start.UnixMilli(), now.UnixMilli())
		var before, after int
		for _, x := range ts {
			if x <= wm.UnixMilli() {
				before++
			} else {
				after++
			}
		}
		if before != int(wm.Sub(start)/time.Minute) || after != int(now.Sub(wm)/(10*time.Second))-1 {
			t.Errorf("merged view: %d rollup + %d raw samples", before, after)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIsCounter(t *testing.T) {
	for name, want := range map[string]bool{
		"http_server_requests_total": true, "http_server_request_duration_seconds_bucket": true,
		"http_server_request_duration_seconds_sum": true, "system_load1": false, "system_processes_total": false,
	} {
		if isCounter(name) != want {
			t.Errorf("isCounter(%q) = %v", name, !want)
		}
	}
}

// BenchmarkDiskBytesPerSample measures compressed TSDB size: one host's
// day (50 series at 10 s: constants, counters and noisy gauges, like an
// agent sends) written, compacted into a block, and measured on disk.
// Run with -benchtime=1x.
func BenchmarkDiskBytesPerSample(b *testing.B) {
	for b.Loop() {
		dir := b.TempDir()
		m := New(dir, Options{}, slog.New(slog.DiscardHandler))
		start := time.Now().Add(-26 * time.Hour).Truncate(time.Hour)
		n := 0
		m.Use(1, func(db *tsdb.DB) error {
			app := db.AppenderV2(context.Background())
			for i := 0; i < 8640; i++ {
				ts := start.Add(time.Duration(i) * 10 * time.Second).UnixMilli()
				for s := 0; s < 50; s++ {
					var v float64
					switch s % 3 {
					case 0: // sizes, totals: rarely change
						v = float64(8 << 30)
					case 1: // counters
						v = float64(i * (s + 1) * 37)
					default: // percentages and rates: noisy, two decimals
						v = math.Round((50+20*math.Sin(float64(i)/90+float64(s))+5*math.Sin(float64(i*7+s)))*100) / 100
					}
					app.Append(0, labels.FromStrings("__name__", "m", "s", strconv.Itoa(s), "host", "h1"), 0, ts, v, nil, nil, storage.AOptions{})
					n++
				}
				if i%360 == 359 {
					app.Commit()
					app = db.AppenderV2(context.Background())
				}
			}
			app.Commit()
			return db.Compact(context.Background())
		})
		m.Close()
		var blocks int64
		filepath.WalkDir(m.Dir(1), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && !strings.Contains(p, "wal") && !strings.Contains(p, "chunks_head") {
				info, _ := d.Info()
				blocks += info.Size()
			}
			return nil
		})
		b.ReportMetric(float64(blocks)/float64(n), "bytes/sample")
		b.ReportMetric(float64(n), "samples")
	}
}
