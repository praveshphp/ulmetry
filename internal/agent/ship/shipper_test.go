package ship

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/praveshphp/ulmetry/internal/agent/diskqueue"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// fakeServer records decoded batches and answers with the next queued status.
type fakeServer struct {
	mu       sync.Mutex
	statuses []int
	got      []*pb.MetricBatch
	protos   []int
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := http.StatusOK
	if len(f.statuses) > 0 {
		status, f.statuses = f.statuses[0], f.statuses[1:]
	}
	f.protos = append(f.protos, r.ProtoMajor)
	if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("Content-Encoding") != "zstd" {
		http.Error(w, "bad headers", http.StatusBadRequest)
		return
	}
	if status == http.StatusOK {
		body, _ := io.ReadAll(r.Body)
		dec, _ := zstd.NewReader(nil)
		raw, err := dec.DecodeAll(body, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		b := &pb.MetricBatch{}
		if err := b.UnmarshalVT(raw); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.got = append(f.got, b)
	}
	w.WriteHeader(status)
}

func startH2C(t *testing.T, h http.Handler) *httptest.Server {
	srv := httptest.NewUnstartedServer(h)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func batch(host string) *pb.MetricBatch {
	return &pb.MetricBatch{
		Host:        &pb.HostInfo{Hostname: host},
		TimestampMs: 1700000000000,
		Samples:     []*pb.Sample{{Name: "system_load1", Value: 1.5}},
	}
}

func TestShipOverH2C(t *testing.T) {
	fs := &fakeServer{}
	srv := startH2C(t, fs)
	s, err := New(srv.URL, "secret", 1<<20, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(MetricsPath, batch("web1")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Flush(context.Background()); err != nil || n != 1 {
		t.Fatalf("Flush = %d, %v", n, err)
	}
	if len(fs.got) != 1 || fs.got[0].Host.Hostname != "web1" {
		t.Fatalf("server got %+v", fs.got)
	}
	if fs.protos[0] != 2 {
		t.Errorf("request used HTTP/%d, want HTTP/2", fs.protos[0])
	}
}

func TestRetryKeepsOrder(t *testing.T) {
	fs := &fakeServer{statuses: []int{http.StatusServiceUnavailable}}
	srv := startH2C(t, fs)
	s, _ := New(srv.URL, "secret", 1<<20, nil, slog.New(slog.DiscardHandler))

	s.Enqueue(MetricsPath, batch("a"))
	if _, err := s.Flush(context.Background()); err == nil {
		t.Fatal("expected error on 503")
	}
	if s.Pending() != 1 {
		t.Fatalf("pending = %d, want 1 (kept for retry)", s.Pending())
	}
	s.Enqueue(MetricsPath, batch("b"))
	if n, err := s.Flush(context.Background()); err != nil || n != 2 {
		t.Fatalf("Flush = %d, %v", n, err)
	}
	if fs.got[0].Host.Hostname != "a" || fs.got[1].Host.Hostname != "b" {
		t.Errorf("order: %s, %s", fs.got[0].Host.Hostname, fs.got[1].Host.Hostname)
	}
}

func TestPermanentErrorDropsBatch(t *testing.T) {
	fs := &fakeServer{statuses: []int{http.StatusBadRequest}}
	srv := startH2C(t, fs)
	s, _ := New(srv.URL, "secret", 1<<20, nil, slog.New(slog.DiscardHandler))
	s.Enqueue(MetricsPath, batch("bad"))
	s.Enqueue(MetricsPath, batch("good"))
	if n, err := s.Flush(context.Background()); err != nil || n != 1 {
		t.Fatalf("Flush = %d, %v; want 1 sent, bad one dropped", n, err)
	}
	if s.Pending() != 0 {
		t.Errorf("pending = %d", s.Pending())
	}
}

func TestQueueIsBounded(t *testing.T) {
	s, _ := New("http://127.0.0.1:1", "secret", 200, nil, slog.New(slog.DiscardHandler))
	for range 50 {
		s.Enqueue(MetricsPath, batch("host-with-a-longish-name"))
	}
	if s.queued > 200 && s.Pending() > 1 {
		t.Errorf("queue holds %d bytes in %d batches, cap is 200", s.queued, s.Pending())
	}
	if s.Dropped() == 0 {
		t.Error("expected drops")
	}
}

func TestSpillToDiskAndReplayInOrder(t *testing.T) {
	dir := t.TempDir()
	q, err := diskqueue.Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	// Server down: a tiny memory cap pushes all but the newest batch to disk.
	s, _ := New("http://127.0.0.1:1", "secret", 10, q, slog.New(slog.DiscardHandler))
	for _, h := range []string{"a", "b", "c"} {
		s.Enqueue(MetricsPath, batch(h))
	}
	if s.Pending() != 1 || s.Dropped() != 0 {
		t.Fatalf("pending %d dropped %d; want 1 in memory, none dropped", s.Pending(), s.Dropped())
	}
	// Stopping spills the rest; a new shipper (after a restart) replays all.
	s.spillAll()
	q.Close()

	fs := &fakeServer{}
	srv := startH2C(t, fs)
	q2, _ := diskqueue.Open(dir, 1<<20)
	defer q2.Close()
	s2, _ := New(srv.URL, "secret", 1<<20, q2, slog.New(slog.DiscardHandler))
	s2.Enqueue(MetricsPath, batch("d"))
	if n, err := s2.Flush(context.Background()); err != nil || n != 4 {
		t.Fatalf("Flush = %d, %v", n, err)
	}
	var order []string
	for _, b := range fs.got {
		order = append(order, b.Host.Hostname)
	}
	if strings.Join(order, "") != "abcd" {
		t.Errorf("replay order = %v, want a b c d", order)
	}
}

func TestOutageWritesStraightToDisk(t *testing.T) {
	q, _ := diskqueue.Open(t.TempDir(), 1<<20)
	defer q.Close()
	s, _ := New("http://127.0.0.1:1", "secret", 1<<20, q, slog.New(slog.DiscardHandler))
	s.Enqueue(MetricsPath, batch("a"))
	if _, err := s.Flush(context.Background()); err == nil {
		t.Fatal("expected a send error")
	}
	s.Enqueue(MetricsPath, batch("b"))
	if s.Pending() != 0 {
		t.Errorf("pending in memory = %d during an outage; want everything on disk", s.Pending())
	}
	if q.Bytes() == 0 {
		t.Error("nothing on disk")
	}
}

// A batch refused over the plan limit (Ulm-Drop header) is dropped, not
// retried, even though 429 is otherwise a "retry later" status.
func TestOverLimitIsDropped(t *testing.T) {
	srv := startH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(dropHeader, "1")
		http.Error(w, "over the plan limit", http.StatusTooManyRequests)
	}))
	s, _ := New(srv.URL, "secret", 1<<20, nil, slog.New(slog.DiscardHandler))
	s.Enqueue(MetricsPath, batch("a"))
	if _, err := s.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if s.Pending() != 0 {
		t.Fatalf("pending = %d, want 0 (dropped)", s.Pending())
	}
}
