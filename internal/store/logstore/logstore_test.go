package logstore

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

func openTest(t testing.TB, dir string) *store {
	t.Helper()
	s, err := openStore(dir, Options{}, nil, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var base = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixNano()

func rec(host int64, level string, ts int64, msg string, fields ...Field) Record {
	return Record{
		Labels: Labels{HostID: host, Host: fmt.Sprintf("web%d", host), Service: "nginx", Source: "/var/log/x.log", Level: level},
		Entry:  Entry{Ts: ts, Msg: msg, Fields: fields},
	}
}

// seed appends n entries one second apart: "request <i> ok" (info) and,
// every 10th, "request <i> failed timeout" (error).
func seed(t testing.TB, s *store, n int) {
	t.Helper()
	recs := make([]Record, 0, n)
	for i := 0; i < n; i++ {
		ts := base + int64(i)*int64(time.Second)
		if i%10 == 0 {
			recs = append(recs, rec(1, "error", ts, fmt.Sprintf("request %d failed timeout", i), Field{"status", "504"}))
		} else {
			recs = append(recs, rec(1, "info", ts, fmt.Sprintf("request %d ok", i), Field{"status", "200"}))
		}
	}
	if err := s.Append(recs); err != nil {
		t.Fatal(err)
	}
}

func all(base int64) Query {
	return Query{Start: base - int64(time.Hour), End: base + int64(48*time.Hour), Limit: 100}
}

func messages(r Result) []string {
	out := make([]string, len(r.Hits))
	for i, h := range r.Hits {
		out[i] = h.Entry.Msg
	}
	return out
}

func checkSearch(t *testing.T, s *store, label string) {
	t.Helper()
	// Newest first, limited.
	q := all(base)
	q.Limit = 3
	r, err := s.Search(q)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(messages(r), "|"); got != "request 999 ok|request 998 ok|request 997 ok" {
		t.Errorf("%s: newest = %s", label, got)
	}
	// Words are whole-token, case-insensitive, AND-ed; field values count.
	q = all(base)
	q.Text = "TIMEOUT 504"
	q.Limit = 1000
	r, _ = s.Search(q)
	if len(r.Hits) != 100 {
		t.Errorf("%s: 'TIMEOUT 504' found %d, want 100", label, len(r.Hits))
	}
	q.Text = "time" // not a whole word
	if r, _ = s.Search(q); len(r.Hits) != 0 {
		t.Errorf("%s: partial word matched %d", label, len(r.Hits))
	}
	q.Text = `"990 failed"`
	if r, _ = s.Search(q); len(r.Hits) != 1 || r.Hits[0].Entry.Msg != "request 990 failed timeout" {
		t.Errorf("%s: phrase = %v", label, messages(r))
	}
	// Label filter.
	q = all(base)
	q.Levels = []string{"error"}
	q.Limit = 1000
	if r, _ = s.Search(q); len(r.Hits) != 100 {
		t.Errorf("%s: level=error found %d", label, len(r.Hits))
	}
	// Time range.
	q = all(base)
	q.Start, q.End = base+10*int64(time.Second), base+19*int64(time.Second)
	if r, _ = s.Search(q); len(r.Hits) != 10 {
		t.Errorf("%s: 10-second range found %d", label, len(r.Hits))
	}
}

func TestSearchHeadAndSealed(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	seed(t, s, 1000)
	checkSearch(t, s, "head")
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	checkSearch(t, s, "sealed")
	if s.head.bytes != 0 || s.flushing != nil {
		t.Error("head not empty after flush")
	}
}

func TestPaginationIsComplete(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	seed(t, s, 500)
	s.Flush()
	seed2 := make([]Record, 0, 100) // more data in the head, same times → ties
	for i := 0; i < 100; i++ {
		seed2 = append(seed2, rec(2, "info", base+int64(i)*int64(time.Second), fmt.Sprintf("other %d", i)))
	}
	s.Append(seed2)

	seen := map[string]bool{}
	q := all(base)
	q.Limit = 37
	pages := 0
	for {
		r, err := s.Search(q)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range r.Hits {
			if seen[h.Entry.Msg] {
				t.Fatalf("duplicate %q on page %d", h.Entry.Msg, pages)
			}
			seen[h.Entry.Msg] = true
		}
		pages++
		if r.Next == "" {
			break
		}
		q.Cursor = r.Next
	}
	if len(seen) != 600 {
		t.Errorf("paged through %d entries, want 600", len(seen))
	}
}

func TestBloomSkipsBlocks(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	// 20 streams (sources), each sealed into its own block.
	for src := 0; src < 20; src++ {
		var recs []Record
		for i := 0; i < 50; i++ {
			r := rec(1, "info", base+int64(i), fmt.Sprintf("line %d from source %d", i, src))
			r.Labels.Source = fmt.Sprintf("/var/log/%d.log", src)
			if src == 7 && i == 25 {
				r.Entry.Msg = "the needle is here"
			}
			recs = append(recs, r)
		}
		s.Append(recs)
	}
	s.Flush()
	q := all(base)
	q.Text = "needle"
	r, err := s.Search(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hits) != 1 {
		t.Fatalf("found %d needles", len(r.Hits))
	}
	if r.BlocksSkipped < 15 { // bloom false positives are ~1%
		t.Errorf("bloom skipped only %d of 20 blocks (scanned %d)", r.BlocksSkipped, r.BlocksScanned)
	}
}

func TestWALReplayAfterCrash(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir)
	seed(t, s, 100)
	if err := s.syncWAL(); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash: close files without sealing the head.
	s.wal.f.Close()
	s.db.Close()

	s2 := openTest(t, dir)
	defer s2.Close()
	q := all(base)
	q.Limit = 1000
	r, err := s2.Search(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hits) != 100 {
		t.Fatalf("after replay found %d entries, want 100", len(r.Hits))
	}
	// After a seal the WAL files are gone and data survives a clean reopen.
	s2.Flush()
	if seqs, _ := walFiles(filepath.Join(dir, "wal")); len(seqs) != 1 { // only the fresh, empty one
		t.Errorf("wal files after flush: %v", seqs)
	}
}

func TestTornWALTailIsIgnored(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir)
	seed(t, s, 10)
	s.syncWAL()
	path := filepath.Join(dir, "wal", walName(s.wal.seq))
	s.wal.f.Close()
	s.db.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.Write([]byte{0xff, 0x00, 0x00, 0x00, 1, 2}) // half a record header + garbage
	f.Close()

	s2 := openTest(t, dir)
	defer s2.Close()
	r, _ := s2.Search(all(base))
	if len(r.Hits) != 10 {
		t.Errorf("found %d, want the 10 intact records", len(r.Hits))
	}
}

func TestRetention(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir)
	defer s.Close()
	seed(t, s, 10)
	s.Flush()
	// 8 days later the 7-day retention removes the segment.
	if err := s.EnforceRetention(time.Unix(0, base).Add(8 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	// The segment that was being written is kept until it is rotated.
	s.segFile.Close()
	s.segFile = nil
	if err := s.EnforceRetention(time.Unix(0, base).Add(8 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Search(all(base))
	if len(r.Hits) != 0 {
		t.Errorf("found %d entries after retention", len(r.Hits))
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "segments"))
	if len(ents) != 0 {
		t.Errorf("segment files left: %d", len(ents))
	}
}

func TestHistogram(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	seed(t, s, 600) // 10 minutes
	q := Query{Start: base, End: base + int64(10*time.Minute) - 1}
	check := func(label string) {
		h, err := s.Histogram(q, 10)
		if err != nil {
			t.Fatal(err)
		}
		var total int64
		for _, c := range h.Counts {
			total += c
		}
		if total != 600 || h.Counts[0] != 60 {
			t.Errorf("%s: counts = %v", label, h.Counts)
		}
		q2 := q
		q2.Text = "timeout"
		h, _ = s.Histogram(q2, 10)
		if h.Counts[3] != 6 {
			t.Errorf("%s: timeout counts = %v", label, h.Counts)
		}
	}
	check("head")
	s.Flush()
	check("sealed")
}

func TestManagerOrgIsolationAndTail(t *testing.T) {
	m := NewManager(t.TempDir(), Options{}, quiet)
	defer m.Close()
	sub := m.Hub.Subscribe(1, Query{Levels: []string{"error"}, Text: "boom"})
	defer m.Hub.Unsubscribe(sub)

	m.Append(1, []Record{rec(1, "error", base, "boom goes org one"), rec(1, "info", base, "boom but info")})
	m.Append(2, []Record{rec(1, "error", base, "boom in org two")})

	select {
	case h := <-sub.C:
		if h.Entry.Msg != "boom goes org one" {
			t.Errorf("tail got %q", h.Entry.Msg)
		}
	case <-time.After(time.Second):
		t.Fatal("no live entry")
	}
	select {
	case h := <-sub.C:
		t.Errorf("unexpected live entry %q", h.Entry.Msg)
	default:
	}

	r, err := m.Search(2, all(base))
	if err != nil || len(r.Hits) != 1 || r.Hits[0].Entry.Msg != "boom in org two" {
		t.Errorf("org 2 search = %v %v", messages(r), err)
	}
	if _, err := m.Search(1, Query{Start: base, End: base + int64(40*24*time.Hour)}); err == nil {
		t.Error("over-long range accepted")
	}
}

func TestBigStreamSplitsIntoBlocks(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	line := strings.Repeat("x", 1000)
	var recs []Record
	for i := 0; i < 3000; i++ { // ~3 MB in one stream
		recs = append(recs, rec(1, "info", base+int64(i), fmt.Sprintf("%d %s", i, line)))
	}
	s.Append(recs)
	s.Flush()
	q := all(base)
	q.Text = "2999"
	r, _ := s.Search(q)
	if len(r.Hits) != 1 {
		t.Fatalf("found %d", len(r.Hits))
	}
	if r.BlocksScanned+r.BlocksSkipped < 3 {
		t.Errorf("expected ≥3 blocks, saw %d", r.BlocksScanned+r.BlocksSkipped)
	}
}

func TestCursorRoundTrip(t *testing.T) {
	k := orderKey{ts: base, stream: 1<<63 + 5, hash: 42}
	got, ok := decodeCursor(encodeCursor(k))
	if !ok || got != k {
		t.Errorf("round trip = %+v %v", got, ok)
	}
	for _, bad := range []string{"", "a.b", "1.2.3.4", "!.y.z", "1..2"} {
		if _, ok := decodeCursor(bad); ok {
			t.Errorf("cursor %q accepted", bad)
		}
	}
}

// ---- Benchmarks (make bench) ----

func benchRecords(n int, start int64) []Record {
	recs := make([]Record, n)
	for i := range recs {
		recs[i] = rec(int64(i%5+1), []string{"info", "info", "info", "warn", "error"}[i%5], start+int64(i)*int64(time.Millisecond),
			fmt.Sprintf(`10.0.0.%d - - "GET /product/%d HTTP/1.1" %d 5123 "-" "Mozilla/5.0" rt=0.%03d`, i%250, i%5000, []int{200, 200, 304, 404, 500}[i%5], i%1000),
			Field{"status", "200"}, Field{"path", fmt.Sprintf("/product/%d", i%5000)})
	}
	return recs
}

// BenchmarkAppend measures ingest into the head + WAL (lines/s). Target:
// 20k lines/s on a 2 vCPU server.
func BenchmarkAppend(b *testing.B) {
	s := openTest(b, b.TempDir())
	defer s.Close()
	batch := benchRecords(500, base)
	b.ReportAllocs()
	for b.Loop() {
		if err := s.Append(batch); err != nil {
			b.Fatal(err)
		}
		if s.head.bytes > 32<<20 {
			s.Flush()
		}
	}
	b.ReportMetric(float64(b.N*len(batch))/b.Elapsed().Seconds(), "lines/s")
}

// BenchmarkSearch7Days searches 7 days × 200k lines/day (1.4M lines, sealed)
// for a rare word. Target: p95 < 1 s.
func BenchmarkSearch7Days(b *testing.B) {
	s := openTest(b, b.TempDir())
	defer s.Close()
	const perDay = 200_000
	for d := 0; d < 7; d++ {
		dayStart := base + int64(d)*int64(24*time.Hour)
		for off := 0; off < perDay; off += 20_000 {
			recs := benchRecords(20_000, dayStart+int64(off)*int64(4*time.Millisecond)*100)
			if d == 3 && off == 0 {
				recs[17].Entry.Msg = "PHP Fatal error: needle_in_haystack exhausted"
			}
			s.Append(recs)
		}
		s.Flush()
	}
	q := Query{Start: base, End: base + int64(8*24*time.Hour), Text: "needle_in_haystack", Limit: 100}
	b.ResetTimer()
	for b.Loop() {
		r, err := s.Search(q)
		if err != nil || len(r.Hits) != 1 {
			b.Fatalf("hits %d err %v", len(r.Hits), err)
		}
	}
}
