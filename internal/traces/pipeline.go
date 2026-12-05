// Package traces processes incoming spans: it derives request metrics from
// every span, holds spans until their trace is complete, decides which
// traces to keep (tail sampling) and hands kept traces to the trace store.
package traces

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/agent/apm"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

// Options tune sampling. Zero values mean defaults.
type Options struct {
	SampleRate      float64       // share of ordinary traces kept (default 0.1)
	Idle            time.Duration // a trace is complete after this quiet time (default 10 s)
	MaxPendingBytes int           // per org (default 64 MB)
}

// Pipeline is safe for concurrent use.
type Pipeline struct {
	store   *tracestore.Manager
	metrics *metricstore.Manager
	log     *slog.Logger
	opts    Options
	now     func() time.Time
	random  func() float64

	mu   sync.Mutex
	orgs map[int64]*orgState
}

type orgState struct {
	red          *apm.Aggregator // request metrics, source="trace"
	pending      map[tracestore.TraceID]*pendingTrace
	pendingBytes int
	decided      map[tracestore.TraceID]decision
}

type pendingTrace struct {
	spans       []tracestore.Span
	first, last time.Time
	bytes       int
}

type decision struct {
	keep bool
	at   time.Time
}

// Stats counts what happened to traces (for logs and tests).
type Stats struct {
	Kept, Dropped int
}

// New creates a pipeline writing kept traces to store and request
// metrics to metrics.
func New(store *tracestore.Manager, metrics *metricstore.Manager, opts Options, log *slog.Logger) *Pipeline {
	if opts.SampleRate <= 0 {
		opts.SampleRate = 0.1
	}
	if opts.Idle <= 0 {
		opts.Idle = 10 * time.Second
	}
	if opts.MaxPendingBytes <= 0 {
		opts.MaxPendingBytes = 64 << 20
	}
	return &Pipeline{store: store, metrics: metrics, log: log, opts: opts, now: time.Now, random: rand.Float64,
		orgs: map[int64]*orgState{}}
}

func (p *Pipeline) org(id int64) *orgState {
	st, ok := p.orgs[id]
	if !ok {
		red := apm.New(apm.Config{})
		red.Source = "trace"
		st = &orgState{red: red, pending: map[tracestore.TraceID]*pendingTrace{}, decided: map[tracestore.TraceID]decision{}}
		p.orgs[id] = st
	}
	return st
}

// Ingest takes one export request's spans for org.
func (p *Pipeline) Ingest(orgID int64, spans []tracestore.Span) error {
	now := p.now()
	var keepNow []tracestore.Span
	p.mu.Lock()
	st := p.org(orgID)
	for i := range spans {
		sp := &spans[i]
		p.observeRED(st, sp)
		if d, ok := st.decided[sp.TraceID]; ok { // a late span: follow its trace
			if d.keep {
				keepNow = append(keepNow, *sp)
			}
			continue
		}
		pt := st.pending[sp.TraceID]
		if pt == nil {
			pt = &pendingTrace{first: now}
			st.pending[sp.TraceID] = pt
		}
		pt.spans = append(pt.spans, *sp)
		pt.last = now
		sz := approxSize(sp)
		pt.bytes += sz
		st.pendingBytes += sz
	}
	var early []tracestore.Span
	if st.pendingBytes > p.opts.MaxPendingBytes {
		early = p.decideOldest(st, now) // memory cap: decide the oldest traces now
	}
	p.mu.Unlock()
	keepNow = append(keepNow, early...)
	if len(keepNow) > 0 {
		return p.store.Append(orgID, keepNow)
	}
	return nil
}

func approxSize(s *tracestore.Span) int {
	n := 128 + len(s.Name) + len(s.StatusMsg)
	for _, a := range s.Attrs {
		n += len(a.Key) + len(a.Value) + 16
	}
	return n
}

// isRequest: server spans and root spans represent requests (or jobs).
func isRequest(s *tracestore.Span) bool {
	return s.Kind == tracestore.KindServer || s.ParentID.IsZero()
}

// routeOf returns the request route of a span: http.route, else the
// normalised URL path, else the span name.
func routeOf(s *tracestore.Span, cfg *apm.Config) string {
	if r := s.Attr("http.route"); r != "" {
		return r
	}
	if p := firstNonEmpty(s.Attr("url.path"), s.Attr("http.target")); p != "" {
		if r, ok := cfg.Normalize(p); ok {
			return r
		}
	}
	return s.Name
}

func httpStatus(s *tracestore.Span) int {
	v, _ := strconv.Atoi(firstNonEmpty(s.Attr("http.response.status_code"), s.Attr("http.status_code")))
	if v == 0 { // not HTTP: map the span status so error rates still work
		if s.StatusCode == tracestore.StatusError {
			return 500
		}
		return 200
	}
	return v
}

var normCfg = apm.Config{}

func (p *Pipeline) observeRED(st *orgState, s *tracestore.Span) {
	if !isRequest(s) || s.End < s.Start {
		return
	}
	service := s.Service
	if service == "" {
		service = "unknown_service"
	}
	method := firstNonEmpty(s.Attr("http.request.method"), s.Attr("http.method"))
	route := routeOf(s, &normCfg)
	if s.Attr("http.route") == "" && route != s.Name {
		// Record the normalised route on the span, so trace search by route
		// matches the APM endpoint list (/orders/:id, not /orders/123).
		s.Attrs = append(s.Attrs, tracestore.Attr{Key: tracestore.RouteAttr, Value: route})
	}
	st.red.ObserveRoute(service, method, route, httpStatus(s), float64(s.End-s.Start)/1e9, true)
}

// Run decides complete traces every second and flushes request metrics
// every 10 s until ctx is cancelled; then it decides everything pending.
func (p *Pipeline) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	flush := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	defer flush.Stop()
	for {
		select {
		case <-ctx.Done():
			p.decideDue(p.now().Add(24 * time.Hour)) // everything is "idle" now
			p.flushRED(context.Background())
			return
		case <-tick.C:
			p.decideDue(p.now())
		case <-flush.C:
			p.flushRED(ctx)
		}
	}
}

// decideDue decides traces quiet for opts.Idle and stores the kept ones.
func (p *Pipeline) decideDue(now time.Time) Stats {
	var stats Stats
	keep := map[int64][]tracestore.Span{}
	p.mu.Lock()
	for orgID, st := range p.orgs {
		for t, pt := range st.pending {
			if now.Sub(pt.last) < p.opts.Idle {
				continue
			}
			if p.decide(st, t, pt, now) {
				keep[orgID] = append(keep[orgID], pt.spans...)
				stats.Kept++
			} else {
				stats.Dropped++
			}
		}
		for t, d := range st.decided {
			if now.Sub(d.at) > 10*time.Minute {
				delete(st.decided, t)
			}
		}
	}
	p.mu.Unlock()
	for orgID, spans := range keep {
		if err := p.store.Append(orgID, spans); err != nil {
			p.log.Warn("store traces", "org_id", orgID, "err", err)
		}
	}
	return stats
}

// decideOldest decides the oldest pending traces until the org is under
// 80% of its memory cap. Caller holds p.mu. Returns kept spans.
func (p *Pipeline) decideOldest(st *orgState, now time.Time) []tracestore.Span {
	var keep []tracestore.Span
	for st.pendingBytes > p.opts.MaxPendingBytes*8/10 && len(st.pending) > 0 {
		var oldest tracestore.TraceID
		var ot *pendingTrace
		for t, pt := range st.pending {
			if ot == nil || pt.first.Before(ot.first) {
				oldest, ot = t, pt
			}
		}
		if p.decide(st, oldest, ot, now) {
			keep = append(keep, ot.spans...)
		}
	}
	return keep
}

// decide applies the sampling policy to one complete trace. Caller holds
// p.mu.
func (p *Pipeline) decide(st *orgState, t tracestore.TraceID, pt *pendingTrace, now time.Time) bool {
	delete(st.pending, t)
	st.pendingBytes -= pt.bytes
	keep := p.shouldKeep(st, pt.spans)
	st.decided[t] = decision{keep: keep, at: now}
	return keep
}

func (p *Pipeline) shouldKeep(st *orgState, spans []tracestore.Span) bool {
	var root *tracestore.Span
	for i := range spans {
		s := &spans[i]
		if s.StatusCode == tracestore.StatusError || httpStatus(s) >= 500 {
			return true // every error trace is kept
		}
		if s.ParentID.IsZero() {
			root = s
		}
	}
	if root != nil {
		dur := float64(root.End-root.Start) / 1e9
		service := root.Service
		if service == "" {
			service = "unknown_service"
		}
		method := firstNonEmpty(root.Attr("http.request.method"), root.Attr("http.method"))
		threshold, ok := st.red.Quantile(service, method, routeOf(root, &normCfg), 0.95)
		if !ok {
			threshold = 1 // not enough history yet: "slow" means ≥ 1 s
		}
		if dur >= threshold {
			return true // slow trace
		}
	}
	return p.random() < p.opts.SampleRate
}

// flushRED writes every org's request counters to its TSDB.
func (p *Pipeline) flushRED(ctx context.Context) {
	p.mu.Lock()
	type job struct {
		org int64
		red *apm.Aggregator
	}
	var jobs []job
	for id, st := range p.orgs {
		jobs = append(jobs, job{id, st.red})
	}
	p.mu.Unlock()
	ts := p.now().UnixMilli()
	for _, j := range jobs {
		samples := j.red.Samples()
		if len(samples) == 0 {
			continue
		}
		err := p.metrics.Use(j.org, func(db *tsdb.DB) error {
			app := db.AppenderV2(ctx)
			kv := make([]string, 0, 14)
			for _, s := range samples {
				kv = append(kv[:0], "__name__", s.Name)
				for _, l := range s.Labels {
					kv = append(kv, l.Name, l.Value)
				}
				app.Append(0, labels.FromStrings(kv...), 0, ts, s.Value, nil, nil, storage.AOptions{})
			}
			return app.Commit()
		})
		if err != nil {
			p.log.Warn("write trace metrics", "org_id", j.org, "err", err)
		}
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
