package uptime

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// A check is down only when at least two regions fail (or every region,
// with fewer than two fresh results).
func TestRegionVotes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlstore.Open(ctx, filepath.Join(dir, "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	org, _ := store.CreateOrg(ctx, "A", "a")
	c, _ := store.CreateCheck(ctx, sqlstore.Check{OrgID: org.ID, Name: "shop", Kind: "http", Target: "http://x",
		IntervalSeconds: 60, TimeoutSeconds: 5, FailuresToAlert: 1, Enabled: true})
	m := metricstore.New(filepath.Join(dir, "data"), metricstore.Options{}, slog.New(slog.DiscardHandler))
	defer m.Close()
	s := NewService(store, m, NewProber(false), slog.New(slog.DiscardHandler))
	s.sync(ctx)

	now := time.Now()
	step := func(local bool, remote map[string]bool, at time.Duration) State {
		t.Helper()
		s.now = func() time.Time { return now.Add(at) }
		var rs []ProbeResult
		for region, ok := range remote {
			r := ProbeResult{CheckID: c.ID, OK: ok, DurationMs: 50}
			if !ok {
				r.Error = "connection refused"
			}
			if n := s.RecordRemote(ctx, region, rs[:0:0]); n != 0 {
				t.Fatal("empty batch accepted something")
			}
			if n := s.RecordRemote(ctx, region, append(rs, r)); n != 1 {
				t.Fatalf("result from %s not accepted", region)
			}
		}
		s.probe = func(context.Context, sqlstore.Check) Result {
			if local {
				return Result{OK: true, Duration: 20 * time.Millisecond}
			}
			return Result{Error: "timed out"}
		}
		s.RunOnce(ctx, c)
		return s.States(org.ID)[c.ID]
	}

	// Two other regions fail while this one is fine: down.
	st := step(true, map[string]bool{"eu-west": false, "us-east": false}, 0)
	if st.Status != StatusDown || !strings.HasPrefix(st.LastError, "eu-west: connection refused") || len(st.Regions) != 3 {
		t.Fatalf("2 of 3 failing: %+v", st)
	}
	// Only this region fails: up (its network, not the site).
	st = step(false, map[string]bool{"eu-west": true, "us-east": true}, time.Minute)
	if st.Status != StatusUp || st.LastError != "" {
		t.Fatalf("1 of 3 failing: %+v", st)
	}
	// One remote fails, this one is fine: still up.
	st = step(true, map[string]bool{"eu-west": false}, 2*time.Minute)
	if st.Status != StatusUp {
		t.Fatalf("1 of 3 failing (remote): %+v", st)
	}
	// Remote results go stale (no probe for > 3 intervals): this region
	// alone decides again, as without probes.
	st = step(false, nil, 10*time.Minute)
	if st.Status != StatusDown || st.LastError != "timed out" {
		t.Fatalf("stale remotes, local failing: %+v", st)
	}
	// Results for unknown checks are ignored.
	if n := s.RecordRemote(ctx, "eu-west", []ProbeResult{{CheckID: 424242, OK: true}}); n != 0 {
		t.Errorf("unknown check accepted: %d", n)
	}
}

// The probe fetches checks, runs them and posts the results.
func TestRunRemote(t *testing.T) {
	var mu sync.Mutex
	var got []ProbeResult
	var auth []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/probe/checks", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"region": "eu-west", "checks": []ProbeCheck{
			{ID: 7, Kind: "tcp", Target: "127.0.0.1:1", IntervalSeconds: 60, TimeoutSeconds: 2},
		}})
	})
	mux.HandleFunc("POST /api/v1/probe/results", func(w http.ResponseWriter, r *http.Request) {
		var rs []ProbeResult
		json.NewDecoder(r.Body).Decode(&rs)
		mu.Lock()
		got = append(got, rs...)
		mu.Unlock()
		w.Write([]byte(`{"accepted":1}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunRemote(ctx, RemoteConfig{Server: srv.URL + "/", Token: "ulmp_test", Log: slog.New(slog.DiscardHandler),
			spread: time.Millisecond, sendEvery: 100 * time.Millisecond})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 || got[0].CheckID != 7 || got[0].OK || got[0].Error == "" {
		t.Fatalf("results = %+v", got)
	}
	if auth[0] != "Bearer ulmp_test" {
		t.Errorf("auth header = %q", auth[0])
	}

	// A rejected token fails at start.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) }))
	defer bad.Close()
	err := RunRemote(context.Background(), RemoteConfig{Server: bad.URL, Token: "x", Log: slog.New(slog.DiscardHandler)})
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Errorf("bad token: %v", err)
	}
}
