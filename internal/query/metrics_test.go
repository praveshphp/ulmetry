package query

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/store/metricstore"
)

// seed writes one sample every 10 s for the last hour into org's TSDB.
func seed(t testing.TB, m *metricstore.Manager, org int64, name, host string, value func(i int) float64, end time.Time) {
	t.Helper()
	err := m.Use(org, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		ls := labels.FromStrings("__name__", name, "host", host)
		for i := 0; i < 360; i++ {
			ts := end.Add(-time.Hour + time.Duration(i)*10*time.Second).UnixMilli()
			if _, err := app.Append(0, ls, 0, ts, value(i), nil, nil, storage.AOptions{}); err != nil {
				return err
			}
		}
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func newTestEngine(t testing.TB) (*Engine, *metricstore.Manager) {
	m := metricstore.New(t.TempDir(), metricstore.Options{}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { m.Close() })
	return NewEngine(m, slog.New(slog.DiscardHandler)), m
}

func TestQueryRange(t *testing.T) {
	e, m := newTestEngine(t)
	end := time.Now().Truncate(time.Minute)
	seed(t, m, 1, "system_load1", "web1", func(int) float64 { return 2 }, end)
	seed(t, m, 1, "system_load1", "web2", func(int) float64 { return 4 }, end)

	res, err := e.QueryRange(context.Background(), RangeRequest{
		OrgID: 1, Query: `avg(avg_over_time(system_load1[$window]))`,
		Start: end.Add(-30 * time.Minute), End: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.StepMs != 10_000 { // 30 min / 600 points → 10 s
		t.Errorf("step = %d ms", res.StepMs)
	}
	if len(res.Series) != 1 || res.Points() != 181 {
		t.Fatalf("series=%d points=%d", len(res.Series), res.Points())
	}
	last := res.Series[0].Values[res.Points()-1]
	if last != 3 {
		t.Errorf("avg = %v, want 3", last)
	}
}

func TestQueryIsOrgScoped(t *testing.T) {
	e, m := newTestEngine(t)
	end := time.Now().Truncate(time.Minute)
	seed(t, m, 1, "secret", "a", func(int) float64 { return 1 }, end)
	res, err := e.QueryRange(context.Background(), RangeRequest{OrgID: 2, Query: `secret`, Start: end.Add(-time.Hour), End: end})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Series) != 0 {
		t.Errorf("org 2 sees org 1's data: %+v", res.Series)
	}
}

func TestQueryGapsAreNaN(t *testing.T) {
	e, m := newTestEngine(t)
	end := time.Now().Truncate(time.Minute)
	seed(t, m, 1, "up", "a", func(int) float64 { return 1 }, end.Add(-2*time.Hour)) // data ended 2 h ago
	res, err := e.QueryRange(context.Background(), RangeRequest{OrgID: 1, Query: `up`, Start: end.Add(-3 * time.Hour), End: end})
	if err != nil {
		t.Fatal(err)
	}
	vals := res.Series[0].Values
	if !math.IsNaN(vals[len(vals)-1]) {
		t.Errorf("latest point = %v, want NaN (no recent data)", vals[len(vals)-1])
	}
}

func TestQueryRejectsOutsideSubset(t *testing.T) {
	e, _ := newTestEngine(t)
	end := time.Now()
	start := end.Add(-time.Hour)
	bad := map[string]string{
		"subquery":      `max_over_time(rate(x[1m])[1h:1m])`,
		"unknown func":  `predict_linear(x[1h], 3600)`,
		"label_replace": `label_replace(x, "a", "b", "c", "d")`,
		"aggregation":   `stddev(x)`,
		"at modifier":   `x @ 1700000000`,
		"long selector": `rate(x[30d])`,
		"syntax":        `sum(`,
	}
	for name, q := range bad {
		_, err := e.QueryRange(context.Background(), RangeRequest{OrgID: 1, Query: q, Start: start, End: end})
		if !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: err = %v, want ErrBadRequest", name, err)
		}
	}
	limits := []RangeRequest{
		{OrgID: 1, Query: "x", Start: end, End: start},                                      // reversed
		{OrgID: 1, Query: "x", Start: end.Add(-500 * 24 * time.Hour), End: end},             // too long
		{OrgID: 1, Query: "x", Start: start, End: end, Step: 100 * time.Millisecond},        // step too small
		{OrgID: 1, Query: "x", Start: end.Add(-5 * time.Hour), End: end, Step: time.Second}, // too many points
	}
	for i, r := range limits {
		if _, err := e.QueryRange(context.Background(), r); !errors.Is(err, ErrBadRequest) {
			t.Errorf("limit case %d: err = %v", i, err)
		}
	}
}

func TestAutoStepAndWindow(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		time.Hour:          10 * time.Second,
		6 * time.Hour:      time.Minute,
		24 * time.Hour:     5 * time.Minute,
		7 * 24 * time.Hour: 30 * time.Minute,
	}
	for span, want := range cases {
		if got := AutoStep(span); got != want {
			t.Errorf("AutoStep(%s) = %s, want %s", span, got, want)
		}
	}
	if got := ExpandWindow("rate(x[$window])", 10*time.Second); got != "rate(x[30s])" {
		t.Errorf("small step: %s", got)
	}
	if got := ExpandWindow("rate(x[$window])", 5*time.Minute); got != "rate(x[300s])" {
		t.Errorf("big step: %s", got)
	}
}

func BenchmarkQueryRange24h(b *testing.B) {
	e, m := newTestEngine(b)
	end := time.Now().Truncate(time.Minute)
	// 10 series × 1 h of 10 s data (the bench measures engine + columnar
	// conversion; the cache is bypassed by varying the range).
	for i := range 10 {
		seed(b, m, 1, "system_cpu_usage_percent", string(rune('a'+i)), func(j int) float64 { return float64(j % 100) }, end)
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		_, err := e.QueryRange(context.Background(), RangeRequest{
			OrgID: 1, Query: `avg_over_time(system_cpu_usage_percent[$window])`,
			Start: end.Add(-24*time.Hour - time.Duration(i)*5*time.Minute), End: end,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestQueryInstant(t *testing.T) {
	e, m := newTestEngine(t)
	end := time.Now().Truncate(time.Minute)
	seed(t, m, 1, "system_load1", "web1", func(int) float64 { return 2 }, end)
	seed(t, m, 1, "system_load1", "web2", func(int) float64 { return 7 }, end)
	got, err := e.QueryInstant(context.Background(), 1, `avg_over_time(system_load1[$window]) > 5`, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Labels["host"] != "web2" || got[0].Value != 7 {
		t.Errorf("got %+v", got)
	}
	if _, err := e.QueryInstant(context.Background(), 1, `sum(`, end); !errors.Is(err, ErrBadRequest) {
		t.Errorf("bad query: %v", err)
	}
}

// TestRollupResolutions: long ranges read rollups (merged with recent raw
// data) and give the same rates and averages as raw data would.
func TestRollupResolutions(t *testing.T) {
	e, m := newTestEngine(t)
	end := time.Now().Truncate(time.Minute)
	start := end.Add(-9 * 24 * time.Hour)
	err := m.Use(1, func(db *tsdb.DB) error {
		app := db.AppenderV2(context.Background())
		c := labels.FromStrings("__name__", "http_server_requests_total", "route", "/")
		g := labels.FromStrings("__name__", "system_load1", "host", "web1")
		n := 0.0
		for ts := start; !ts.After(end); ts = ts.Add(30 * time.Second) {
			n += 3 // 0.1 per second
			app.Append(0, c, 0, ts.UnixMilli(), n, nil, nil, storage.AOptions{})
			app.Append(0, g, 0, ts.UnixMilli(), 5, nil, nil, storage.AOptions{})
		}
		return app.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RollupOrg(context.Background(), 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if m.Watermark(1, metricstore.Res1h).IsZero() {
		t.Fatal("no 1h rollups")
	}
	for _, span := range []time.Duration{48 * time.Hour, 8 * 24 * time.Hour} {
		for q, want := range map[string]float64{
			`sum(rate(http_server_requests_total[$window]))`: 0.1,
			`avg(avg_over_time(system_load1[$window]))`:      5,
			`avg(system_load1)`:                              5, // plain selector: needs the longer lookback
		} {
			res, err := e.QueryRange(context.Background(), RangeRequest{OrgID: 1, Query: q, Start: end.Add(-span), End: end})
			if err != nil {
				t.Fatalf("%s over %s: %v", q, span, err)
			}
			if len(res.Series) != 1 {
				t.Fatalf("%s over %s: %d series", q, span, len(res.Series))
			}
			vals := res.Series[0].Values
			missing := 0
			for i, v := range vals[1 : len(vals)-1] { // edges may be partial
				if math.IsNaN(v) {
					missing++
					continue
				}
				if math.Abs(v-want) > want*0.02 {
					t.Fatalf("%s over %s: point %d = %v, want %v", q, span, i+1, v, want)
				}
			}
			if missing > 0 {
				t.Errorf("%s over %s: %d gaps of %d points", q, span, missing, len(vals))
			}
		}
	}
}
