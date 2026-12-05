package containers

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/dockerapi"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// fakeDocker serves one running and one exited container; each stats call
// advances the cumulative counters.
func fakeDocker(t *testing.T) string {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	var round atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all") != "1" {
			http.Error(w, "want all=1", 400)
			return
		}
		fmt.Fprint(w, `[{"Id":"aaaaaaaaaaaaaaaa","Names":["/shop-web-1"],"Image":"nginx:1.27","State":"running","Labels":{"com.docker.compose.service":"web"}},
			{"Id":"bbbbbbbbbbbbbbbb","Names":["/old-job"],"Image":"busybox","State":"exited","Labels":{}}]`)
	})
	mux.HandleFunc("/containers/aaaaaaaaaaaaaaaa/json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"RestartCount":4,"State":{"Status":"running","StartedAt":"2026-12-05T10:00:00Z","Health":{"Status":"unhealthy"}},"Config":{"Image":"nginx:1.27"}}`)
	})
	mux.HandleFunc("/containers/bbbbbbbbbbbbbbbb/json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"RestartCount":0,"State":{"Status":"exited"},"Config":{}}`)
	})
	mux.HandleFunc("/containers/aaaaaaaaaaaaaaaa/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("one-shot") != "true" {
			http.Error(w, "want one-shot", 400)
			return
		}
		n := uint64(round.Add(1))
		// Per round: +0.5 s of container CPU, +2 s of host CPU on 4 CPUs
		// → 0.5/2*4*100 = 100% (one full core). +10 MB received.
		fmt.Fprintf(w, `{"cpu_stats":{"cpu_usage":{"total_usage":%d},"system_cpu_usage":%d,"online_cpus":4},
			"memory_stats":{"usage":%d,"limit":%d,"stats":{"inactive_file":%d}},
			"networks":{"eth0":{"rx_bytes":%d,"tx_bytes":%d}},
			"blkio_stats":{"io_service_bytes_recursive":[{"op":"read","value":%d},{"op":"write","value":0}]}}`,
			n*500_000_000, n*2_000_000_000, 300<<20, 1<<30, 100<<20, n*10_000_000, n*1_000, n*4096)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func value(samples []*pb.Sample, name, container string) (float64, bool) {
	for _, s := range samples {
		if s.Name == name && s.Labels[0].Value == container {
			return s.Value, true
		}
	}
	return 0, false
}

func TestCollect(t *testing.T) {
	c := New(dockerapi.New(fakeDocker(t)), slog.New(slog.DiscardHandler))
	ctx := context.Background()
	t0 := time.Now()
	samples, snaps, err := c.Collect(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 2 {
		t.Fatalf("snapshots = %d", len(snaps))
	}
	web := snaps[0]
	if web.Name != "shop-web-1" || web.Service != "web" || web.Health != "unhealthy" || web.RestartCount != 4 ||
		web.MemBytes != 200<<20 || web.Id != "aaaaaaaaaaaa" {
		t.Errorf("web snapshot = %+v", web)
	}
	if v, _ := value(samples, "container_up", "old-job"); v != 0 {
		t.Error("exited container reported as up")
	}
	if _, ok := value(samples, "container_cpu_percent", "shop-web-1"); ok {
		t.Error("CPU % reported before a previous reading existed")
	}

	samples, _, _ = c.Collect(ctx, t0.Add(10*time.Second))
	checks := map[string]float64{
		"container_cpu_percent":                      100,
		"container_network_receive_bytes_per_second": 1_000_000,
		"container_restarts_total":                   4,
		"container_unhealthy":                        1,
		"container_memory_used_bytes":                200 << 20,
	}
	for name, want := range checks {
		if got, ok := value(samples, name, "shop-web-1"); !ok || got != want {
			t.Errorf("%s = %v (ok=%v), want %v", name, got, ok, want)
		}
	}
	for _, s := range samples {
		if s.Labels[1].Name != "service" {
			t.Errorf("labels = %v", s.Labels)
		}
	}
}
