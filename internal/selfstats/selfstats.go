// Package selfstats counts what the server itself does (samples, log lines
// and spans ingested), for the Server page. Counters are atomic, so the
// ingest hot paths pay one atomic add per request.
package selfstats

import (
	"sync"
	"sync/atomic"
	"time"
)

// Counters since the server started.
var (
	MetricSamples atomic.Int64
	LogLines      atomic.Int64
	Spans         atomic.Int64
)

// Rates are per-second averages over the last sampling window.
type Rates struct {
	MetricSamples float64 `json:"metric_samples"`
	LogLines      float64 `json:"log_lines"`
	Spans         float64 `json:"spans"`
}

// Totals are counts since start.
type Totals struct {
	MetricSamples int64 `json:"metric_samples"`
	LogLines      int64 `json:"log_lines"`
	Spans         int64 `json:"spans"`
}

func snapshot() Totals {
	return Totals{MetricSamples.Load(), LogLines.Load(), Spans.Load()}
}

// Sampler keeps the rate over the last window (one minute by default).
type Sampler struct {
	mu    sync.Mutex
	prev  Totals
	at    time.Time
	rates Rates
}

// Run samples every interval until stop is closed or ctx done.
func (s *Sampler) Run(done <-chan struct{}, interval time.Duration) {
	s.mu.Lock()
	s.prev, s.at = snapshot(), time.Now()
	s.mu.Unlock()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case now := <-t.C:
			cur := snapshot()
			s.mu.Lock()
			secs := now.Sub(s.at).Seconds()
			s.rates = Rates{
				MetricSamples: float64(cur.MetricSamples-s.prev.MetricSamples) / secs,
				LogLines:      float64(cur.LogLines-s.prev.LogLines) / secs,
				Spans:         float64(cur.Spans-s.prev.Spans) / secs,
			}
			s.prev, s.at = cur, now
			s.mu.Unlock()
		}
	}
}

// Rates returns the latest per-second rates.
func (s *Sampler) Rates() Rates {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rates
}

// TotalsNow returns the counters.
func TotalsNow() Totals { return snapshot() }
