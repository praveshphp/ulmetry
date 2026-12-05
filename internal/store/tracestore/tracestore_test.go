package tracestore

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

var base = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC).UnixNano()

func tid(i int) TraceID {
	var t TraceID
	t[0], t[15] = byte(i>>8), byte(i)
	t[7] = 0xAB
	return t
}

// trace builds a root SERVER span plus n child spans.
func trace(i int, start int64, dur time.Duration, service, route string, failing bool, children int) []Span {
	root := Span{TraceID: tid(i), SpanID: SpanID{1, byte(i)}, Name: "GET " + route, Kind: KindServer, Start: start,
		End: start + int64(dur), Service: service, Attrs: []Attr{{"http.route", route}, {"http.request.method", "GET"}, {"http.response.status_code", "200"}}}
	if failing {
		root.StatusCode = StatusError
		root.Attrs[2].Value = "500"
		root.Events = []Event{{Time: start + 10, Name: "exception", Attrs: []Attr{{"exception.message", "boom"}}}}
	}
	out := []Span{root}
	for c := 0; c < children; c++ {
		out = append(out, Span{TraceID: tid(i), SpanID: SpanID{2, byte(i), byte(c)}, ParentID: root.SpanID, Name: "SELECT orders",
			Kind: KindClient, Start: start + int64(c)*1000, End: start + int64(c)*1000 + 500, Service: service, Attrs: []Attr{{"db.system", "mysql"}}})
	}
	return out
}

func open(t testing.TB, dir string) *store {
	t.Helper()
	s, err := openStore(dir, Options{}, nil, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func seed(t testing.TB, s *store) {
	for i := 0; i < 100; i++ {
		dur := time.Duration(10+i) * time.Millisecond
		route := []string{"/checkout", "/product/:id"}[i%2]
		if err := s.Append(trace(i, base+int64(i)*int64(time.Second), dur, "shop", route, i%10 == 0, 3)); err != nil {
			t.Fatal(err)
		}
	}
}

func check(t *testing.T, s *store, label string) {
	t.Helper()
	spans, err := s.Get(tid(42))
	if err != nil || len(spans) != 4 || spans[0].Name != "GET /checkout" || spans[1].Attr("db.system") != "mysql" {
		t.Fatalf("%s: Get = %d spans %v", label, len(spans), err)
	}
	q := Query{Start: base, End: base + int64(time.Hour), Limit: 5}
	got, _, err := s.Search(q)
	if err != nil || len(got) != 5 || got[0].TraceID != tid(99) || got[0].Spans != 4 || got[0].Route != "/product/:id" {
		t.Fatalf("%s: recent = %+v %v", label, got, err)
	}
	q.ErrorsOnly, q.Limit = true, 100
	if got, _, _ = s.Search(q); len(got) != 10 || got[0].HTTPStatus != 500 {
		t.Errorf("%s: errors only = %d", label, len(got))
	}
	q = Query{Start: base, End: base + int64(time.Hour), Limit: 3, Slowest: true, Route: "/checkout"}
	if got, _, _ = s.Search(q); len(got) != 3 || got[0].TraceID != tid(98) || got[0].Duration != int64(108*time.Millisecond) {
		t.Errorf("%s: slowest = %+v", label, got)
	}
	q = Query{Start: base, End: base + int64(time.Hour), Limit: 100, MinDuration: int64(100 * time.Millisecond)}
	if got, _, _ = s.Search(q); len(got) != 10 {
		t.Errorf("%s: min duration = %d", label, len(got))
	}
}

func TestStoreHeadSealedAndReopen(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	seed(t, s)
	check(t, s, "head")
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	check(t, s, "sealed")
	s.Close()
	s2 := open(t, dir)
	defer s2.Close()
	check(t, s2, "reopened")
}

func TestLateSpansMergeAcrossSeals(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	spans := trace(7, base, 50*time.Millisecond, "shop", "/cart", false, 2)
	s.Append(spans[1:]) // children first, no root yet
	s.Flush()
	s.Append(spans[:1]) // the root arrives after a seal
	got, _ := s.Get(tid(7))
	if len(got) != 3 {
		t.Fatalf("Get = %d spans", len(got))
	}
	res, _, _ := s.Search(Query{Start: base - int64(time.Minute), End: base + int64(time.Minute), Limit: 10})
	if len(res) != 1 || res[0].Spans != 3 || res[0].Name != "GET /cart" {
		t.Errorf("merged summary = %+v", res)
	}
}

func TestWALReplay(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Append(trace(1, base, time.Millisecond, "a", "/", false, 1))
	s.syncWAL()
	s.wal.Close() // crash: no seal
	s.db.Close()
	s2 := open(t, dir)
	defer s2.Close()
	if got, _ := s2.Get(tid(1)); len(got) != 2 {
		t.Errorf("after replay: %d spans", len(got))
	}
}

func TestManagerIsolationAndRetention(t *testing.T) {
	m := NewManager(t.TempDir(), Options{}, quiet)
	defer m.Close()
	m.Append(1, trace(5, base, time.Millisecond, "secret", "/", false, 0))
	if got, _ := m.Get(2, tid(5)); len(got) != 0 {
		t.Error("org 2 read org 1's trace")
	}
	if res, _, _ := m.Search(2, Query{Start: base - 1, End: base + int64(time.Hour)}); len(res) != 0 {
		t.Error("org 2 found org 1's trace")
	}
	if _, _, err := m.Search(1, Query{Start: base, End: base + int64(30*24*time.Hour)}); err == nil {
		t.Error("over-long range accepted")
	}
	s, _ := m.get(1)
	s.Flush()
	s.segFile.Close()
	s.segFile = nil
	if err := s.EnforceRetention(time.Unix(0, base).Add(4 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(1, tid(5)); len(got) != 0 {
		t.Error("trace survived retention")
	}
}

func TestParseTraceID(t *testing.T) {
	id, err := ParseTraceID("0af7651916cd43dd8448eb211c80319c")
	if err != nil || id.String() != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("round trip: %v %v", id, err)
	}
	for _, bad := range []string{"", "xyz", "0af7651916cd43dd8448eb211c80319"} {
		if _, err := ParseTraceID(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// BenchmarkGetByID: lookup of one trace among 200k sealed traces (target
// < 50 ms).
func BenchmarkGetByID(b *testing.B) {
	s := open(b, filepath.Join(b.TempDir(), "t"))
	defer s.Close()
	for batch := 0; batch < 20; batch++ {
		var spans []Span
		for i := 0; i < 10000; i++ {
			n := batch*10000 + i
			spans = append(spans, trace(n, base+int64(n)*int64(time.Millisecond), time.Millisecond, "shop", fmt.Sprintf("/r%d", n%50), false, 4)...)
		}
		s.Append(spans)
		s.Flush()
	}
	b.ResetTimer()
	for b.Loop() {
		n := rand.IntN(200000)
		var t TraceID
		t[0], t[15], t[7] = byte(n>>8), byte(n), 0xAB
		spans, err := s.Get(t)
		if err != nil || len(spans) == 0 {
			b.Fatalf("trace %d: %d spans %v", n, len(spans), err)
		}
	}
}

// BenchmarkAppend: span ingest into the head + WAL.
func BenchmarkAppend(b *testing.B) {
	s := open(b, b.TempDir())
	defer s.Close()
	spans := trace(1, base, time.Millisecond, "shop", "/checkout", false, 9) // 10 spans
	b.ReportAllocs()
	for b.Loop() {
		s.Append(spans)
		if s.head.bytes > 32<<20 {
			s.Flush()
		}
	}
	b.ReportMetric(float64(b.N*len(spans))/b.Elapsed().Seconds(), "spans/s")
}

func TestSearchMatchesDownstreamService(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	spans := trace(9, base, 300*time.Millisecond, "shop-web", "/checkout", false, 1)
	// payments handles part of the request (its own SERVER span), sealed
	// separately to exercise merge.
	pay := Span{TraceID: tid(9), SpanID: SpanID{3, 9}, ParentID: spans[1].SpanID, Name: "POST /charge", Kind: KindServer,
		Start: base + 1000, End: base + 2000, Service: "payments", Attrs: []Attr{{"http.route", "/charge"}}}
	s.Append(spans)
	s.Flush()
	s.Append([]Span{pay})
	win := Query{Start: base - int64(time.Minute), End: base + int64(time.Minute), Limit: 10}
	for _, tc := range []struct {
		service, route string
		want           int
	}{{"payments", "", 1}, {"payments", "/charge", 1}, {"shop-web", "/checkout", 1}, {"payments", "/checkout", 0}, {"other", "", 0}} {
		q := win
		q.Service, q.Route = tc.service, tc.route
		if res, _, _ := s.Search(q); len(res) != tc.want {
			t.Errorf("service=%q route=%q: %d traces, want %d", tc.service, tc.route, len(res), tc.want)
		}
	}
}

func TestDecodeSummaryWithoutEndpoints(t *testing.T) {
	// Summaries written before the endpoint list existed end after Method.
	full := encodeSummary(Summary{Duration: 5, Spans: 2, Service: "a", Name: "n", Route: "/r", Method: "GET"})
	old := full[:len(full)-1] // drop the (empty) endpoint count
	s, err := decodeSummary(tid(1), base, old)
	if err != nil || s.Route != "/r" || s.Method != "GET" || len(s.Endpoints) != 0 {
		t.Errorf("decode old summary = %+v, %v", s, err)
	}
}
