package ship

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"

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
	s, err := New(srv.URL, "secret", 1<<20, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(batch("web1")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Flush(context.Background()); err != nil || n != 1 {
		t.Fatalf("Flush = %d, %v", n, err)
	}
	if len(fs.got) != 1 || fs.got[0].Host.Hostname != "web1" || fs.got[0].Seq != 1 {
		t.Fatalf("server got %+v", fs.got)
	}
	if fs.protos[0] != 2 {
		t.Errorf("request used HTTP/%d, want HTTP/2", fs.protos[0])
	}
}

func TestRetryKeepsOrder(t *testing.T) {
	fs := &fakeServer{statuses: []int{http.StatusServiceUnavailable}}
	srv := startH2C(t, fs)
	s, _ := New(srv.URL, "secret", 1<<20, slog.New(slog.DiscardHandler))

	s.Enqueue(batch("a"))
	if _, err := s.Flush(context.Background()); err == nil {
		t.Fatal("expected error on 503")
	}
	if s.Pending() != 1 {
		t.Fatalf("pending = %d, want 1 (kept for retry)", s.Pending())
	}
	s.Enqueue(batch("b"))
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
	s, _ := New(srv.URL, "secret", 1<<20, slog.New(slog.DiscardHandler))
	s.Enqueue(batch("bad"))
	s.Enqueue(batch("good"))
	if n, err := s.Flush(context.Background()); err != nil || n != 1 {
		t.Fatalf("Flush = %d, %v; want 1 sent, bad one dropped", n, err)
	}
	if s.Pending() != 0 {
		t.Errorf("pending = %d", s.Pending())
	}
}

func TestQueueIsBounded(t *testing.T) {
	s, _ := New("http://127.0.0.1:1", "secret", 200, slog.New(slog.DiscardHandler))
	for range 50 {
		s.Enqueue(batch("host-with-a-longish-name"))
	}
	if s.queued > 200 && s.Pending() > 1 {
		t.Errorf("queue holds %d bytes in %d batches, cap is 200", s.queued, s.Pending())
	}
	if s.Dropped() == 0 {
		t.Error("expected drops")
	}
}
