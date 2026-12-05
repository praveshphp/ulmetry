package uptime

// The remote probe: `ulm-server probe` on a small server in another
// region. It fetches the check list from the main server every 30 s, runs
// each check on its interval with the same Prober as the main server, and
// posts the results back every 5 s. It keeps no state on disk; if the
// main server is unreachable, results queue in memory (bounded) and old
// ones are dropped, since a stale result can't vote anyway.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/version"
)

// RemoteConfig configures a remote probe.
type RemoteConfig struct {
	Server string // main server URL, e.g. https://app.example.com
	Token  string // probe token (ulmp_…) from Admin → Probes
	Log    *slog.Logger
	Client *http.Client // nil = a client with a 15 s timeout

	// Tests shorten these (defaults: first runs spread over 10 s, results
	// sent every 5 s, checks fetched every 30 s).
	spread, sendEvery, fetchEvery time.Duration
}

// probeList is the main server's answer to GET /api/v1/probe/checks.
type probeList struct {
	Region       string       `json:"region"`
	BlockPrivate bool         `json:"block_private"`
	Checks       []ProbeCheck `json:"checks"`
}

// remoteEntry is one scheduled check on the probe.
type remoteEntry struct {
	check   ProbeCheck
	next    time.Time
	running bool
}

// maxQueued bounds results waiting to be sent.
const maxQueued = 5000

// RunRemote runs a probe until ctx is cancelled. It returns an error only
// for a bad configuration or a rejected token.
func RunRemote(ctx context.Context, cfg RemoteConfig) error {
	cfg.Server = strings.TrimRight(cfg.Server, "/")
	if cfg.Server == "" || cfg.Token == "" {
		return errors.New("probe: the server URL and token are required")
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.spread == 0 {
		cfg.spread = 10 * time.Second
	}
	if cfg.sendEvery == 0 {
		cfg.sendEvery = 5 * time.Second
	}
	if cfg.fetchEvery == 0 {
		cfg.fetchEvery = 30 * time.Second
	}
	r := &remote{cfg: cfg, entries: map[int64]*remoteEntry{}}
	// The first fetch must work, so a wrong URL or token fails loudly.
	if err := r.fetch(ctx); err != nil {
		return err
	}
	cfg.Log.Info("probe started", "region", r.region, "server", cfg.Server, "checks", len(r.entries))

	results := make(chan ProbeResult, 256)
	var wg sync.WaitGroup
	defer wg.Wait()
	sem := make(chan struct{}, 32) // checks running at once

	fetchT := time.NewTicker(cfg.fetchEvery)
	sendT := time.NewTicker(cfg.sendEvery)
	tick := time.NewTicker(min(time.Second, cfg.sendEvery))
	defer fetchT.Stop()
	defer sendT.Stop()
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			r.send(context.Background()) // last results, best effort
			return nil
		case <-fetchT.C:
			if err := r.fetch(ctx); err != nil {
				cfg.Log.Warn("fetch checks", "err", err)
			}
		case <-sendT.C:
			r.send(ctx)
		case res := <-results:
			r.queue(res)
		case now := <-tick.C:
			for _, j := range r.due(now) {
				wg.Add(1)
				go func(e *remoteEntry, c ProbeCheck, prober *Prober) { // one goroutine per due check, bounded by sem
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					res := prober.Probe(ctx, c.Check())
					r.mu.Lock()
					e.running = false
					r.mu.Unlock()
					pr := ProbeResult{CheckID: c.ID, OK: res.OK, DurationMs: float64(res.Duration) / float64(time.Millisecond),
						Error: res.Error, StatusCode: res.StatusCode}
					if !res.TLSExpiry.IsZero() {
						pr.TLSExpiry = res.TLSExpiry.Unix()
					}
					select {
					case results <- pr:
					case <-ctx.Done():
					}
				}(j.e, j.c, r.prober)
			}
		}
	}
}

type remote struct {
	cfg    RemoteConfig
	region string
	prober *Prober
	block  bool

	mu      sync.Mutex // guards entries (probe goroutines clear running)
	entries map[int64]*remoteEntry
	pending []ProbeResult // only touched by RunRemote's goroutine
}

// fetch reloads the check list.
func (r *remote) fetch(ctx context.Context) error {
	var list probeList
	if err := r.call(ctx, http.MethodGet, "/api/v1/probe/checks", nil, &list); err != nil {
		return err
	}
	if r.prober == nil || r.block != list.BlockPrivate {
		r.prober, r.block = NewProber(list.BlockPrivate), list.BlockPrivate
	}
	r.region = list.Region
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[int64]bool{}
	for _, c := range list.Checks {
		seen[c.ID] = true
		e, ok := r.entries[c.ID]
		if !ok {
			// Spread first runs so checks don't all start in the same second.
			e = &remoteEntry{next: now.Add(time.Duration(rand.Int64N(int64(r.cfg.spread))))}
			r.entries[c.ID] = e
		}
		e.check = c
	}
	for id, e := range r.entries {
		if !seen[id] && !e.running {
			delete(r.entries, id)
		}
	}
	return nil
}

// job is a check to run: its entry and a copy of the check (fetch may
// replace e.check while it runs).
type job struct {
	e *remoteEntry
	c ProbeCheck
}

// due returns the checks to run now and marks them running.
func (r *remote) due(now time.Time) []job {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []job
	for _, e := range r.entries {
		if e.running || now.Before(e.next) {
			continue
		}
		e.running = true
		e.next = now.Add(time.Duration(max(e.check.IntervalSeconds, 10)) * time.Second)
		out = append(out, job{e, e.check})
	}
	return out
}

func (r *remote) queue(res ProbeResult) {
	if len(r.pending) >= maxQueued {
		r.pending = r.pending[1:] // drop the oldest
	}
	r.pending = append(r.pending, res)
}

// send posts the queued results; on failure they stay queued.
func (r *remote) send(ctx context.Context) {
	if len(r.pending) == 0 {
		return
	}
	batch := r.pending[:min(len(r.pending), 1000)]
	if err := r.call(ctx, http.MethodPost, "/api/v1/probe/results", batch, nil); err != nil {
		r.cfg.Log.Warn("send results", "err", err, "queued", len(r.pending))
		return
	}
	r.pending = append(r.pending[:0], r.pending[len(batch):]...)
}

// call does one authenticated JSON request.
func (r *remote) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.cfg.Server+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	req.Header.Set("User-Agent", "ulmetry-probe/"+version.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return errors.New("the server rejected the probe token (deleted, or a typo?)")
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: %s %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
	}
	return nil
}
