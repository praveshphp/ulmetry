package traces

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

var quiet = slog.New(slog.DiscardHandler)

func newTest(t *testing.T) (*Pipeline, *tracestore.Manager, *metricstore.Manager) {
	dir := t.TempDir()
	ts := tracestore.NewManager(filepath.Join(dir, "t"), tracestore.Options{}, quiet)
	ms := metricstore.New(filepath.Join(dir, "m"), metricstore.Options{}, quiet)
	t.Cleanup(func() { ts.Close(); ms.Close() })
	return New(ts, ms, Options{SampleRate: 0.1}, quiet), ts, ms
}

func span(trace byte, id byte, parent byte, dur time.Duration, status string, start time.Time) tracestore.Span {
	s := tracestore.Span{TraceID: tracestore.TraceID{trace}, SpanID: tracestore.SpanID{id}, Name: "GET /checkout",
		Start: start.UnixNano(), End: start.Add(dur).UnixNano(), Service: "shop"}
	if parent != 0 {
		s.ParentID = tracestore.SpanID{parent}
		s.Kind = tracestore.KindClient
		s.Name = "SELECT"
	} else {
		s.Kind = tracestore.KindServer
		s.Attrs = []tracestore.Attr{{Key: "http.route", Value: "/checkout"}, {Key: "http.request.method", Value: "GET"},
			{Key: "http.response.status_code", Value: status}}
	}
	return s
}

func TestSamplingPolicy(t *testing.T) {
	p, ts, _ := newTest(t)
	now := time.Now()
	p.now = func() time.Time { return now }
	p.random = func() float64 { return 0.5 } // never under the 10% rate

	// Build 30 fast OK traces (history for p95), one error, one slow.
	for i := byte(1); i <= 30; i++ {
		p.Ingest(1, []tracestore.Span{span(i, 1, 0, 20*time.Millisecond, "200", now)})
	}
	p.Ingest(1, []tracestore.Span{span(100, 1, 0, 20*time.Millisecond, "502", now), span(100, 2, 1, 5*time.Millisecond, "", now)})
	p.Ingest(1, []tracestore.Span{span(101, 1, 0, 3*time.Second, "200", now)})

	if st := p.decideDue(now.Add(5 * time.Second)); st.Kept+st.Dropped != 0 {
		t.Fatalf("decided before the trace went quiet: %+v", st)
	}
	st := p.decideDue(now.Add(11 * time.Second))
	if st.Kept != 2 || st.Dropped != 30 {
		t.Errorf("stats = %+v, want 2 kept (error + slow), 30 dropped", st)
	}
	if got, _ := ts.Get(1, tracestore.TraceID{100}); len(got) != 2 {
		t.Errorf("error trace spans stored = %d", len(got))
	}
	if got, _ := ts.Get(1, tracestore.TraceID{5}); len(got) != 0 {
		t.Error("ordinary trace kept at a 0% draw")
	}
	// A late span of the kept error trace follows it; one of a dropped
	// trace is dropped too.
	p.Ingest(1, []tracestore.Span{span(100, 3, 1, time.Millisecond, "", now), span(5, 2, 1, time.Millisecond, "", now)})
	if got, _ := ts.Get(1, tracestore.TraceID{100}); len(got) != 3 {
		t.Errorf("late span not added: %d", len(got))
	}
	if got, _ := ts.Get(1, tracestore.TraceID{5}); len(got) != 0 {
		t.Error("late span of a dropped trace stored")
	}
}

func TestREDMetricsFromAllSpans(t *testing.T) {
	p, _, ms := newTest(t)
	now := time.Now()
	p.random = func() float64 { return 0.99 } // drop everything ordinary
	for i := byte(1); i <= 10; i++ {
		status := "200"
		if i == 10 {
			status = "500"
		}
		p.Ingest(7, []tracestore.Span{span(i, 1, 0, 40*time.Millisecond, status, now), span(i, 2, 1, time.Millisecond, "", now)})
	}
	p.flushRED(context.Background()) // new series are sent at 0 first
	p.now = func() time.Time { return now.Add(10 * time.Second) }
	p.flushRED(context.Background())
	got := map[string]float64{}
	ms.Use(7, func(db *tsdb.DB) error {
		q, _ := db.Querier(0, time.Now().Add(time.Hour).UnixMilli())
		defer q.Close()
		ss := q.Select(context.Background(), false, nil, labels.MustNewMatcher(labels.MatchEqual, "__name__", "http_server_requests_total"))
		for ss.Next() {
			l := ss.At().Labels()
			it := ss.At().Iterator(nil)
			for it.Next() != 0 {
				_, v := it.At()
				got[l.Get("status_class")+"/"+l.Get("source")+"/"+l.Get("route")] = v
			}
		}
		return nil
	})
	// Child spans aren't requests; counts include sampled-out traces.
	if got["2xx/trace//checkout"] != 9 || got["5xx/trace//checkout"] != 1 || len(got) != 2 {
		t.Errorf("request counters = %v", got)
	}
}

func TestMemoryCapDecidesEarly(t *testing.T) {
	p, _, _ := newTest(t)
	p.opts.MaxPendingBytes = 2000
	now := time.Now()
	for i := byte(1); i <= 50; i++ {
		p.Ingest(1, []tracestore.Span{span(i, 1, 0, time.Millisecond, "200", now)})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if b := p.orgs[1].pendingBytes; b > 2000 {
		t.Errorf("pending bytes %d over the cap", b)
	}
}

// BenchmarkIngest: request metrics + buffering for 10-span traces.
func BenchmarkIngest(b *testing.B) {
	dir := b.TempDir()
	ts := tracestore.NewManager(filepath.Join(dir, "t"), tracestore.Options{}, quiet)
	ms := metricstore.New(filepath.Join(dir, "m"), metricstore.Options{}, quiet)
	defer ts.Close()
	defer ms.Close()
	p := New(ts, ms, Options{MaxPendingBytes: 1 << 30}, quiet)
	now := time.Now()
	batch := make([]tracestore.Span, 0, 10)
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		batch = batch[:0]
		id := byte(i)
		root := span(id, 1, 0, 30*time.Millisecond, "200", now)
		root.TraceID[1], root.TraceID[2], root.TraceID[3] = byte(i>>8), byte(i>>16), byte(i>>24)
		batch = append(batch, root)
		for c := byte(2); c <= 10; c++ {
			s := span(id, c, 1, time.Millisecond, "", now)
			s.TraceID = root.TraceID
			batch = append(batch, s)
		}
		p.Ingest(1, batch)
		i++
		if i%10000 == 0 { // decide periodically, as Run does
			p.decideDue(now.Add(time.Hour))
		}
	}
	b.ReportMetric(float64(b.N*10)/b.Elapsed().Seconds(), "spans/s")
}
