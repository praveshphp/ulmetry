// Package query runs metric queries for the dashboard and API.
//
// Queries use the upstream Prometheus PromQL engine against the calling
// org's own TSDB, restricted to a small subset of PromQL (see allowed.go).
// Every query is bounded: a time range, a maximum number of points and
// series, a sample budget and a timeout.
package query

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/store/metricstore"
)

// Limits on a single range query.
const (
	MaxQueryLength = 4096
	MaxRange       = 400 * 24 * time.Hour // 1-hour rollups are kept a year
	MaxPoints      = 11000                // per series, same cap as Prometheus
	TargetPoints   = 600                  // what automatic step aims for (300–1,000 per the plan)
	MinStep        = 10 * time.Second
	MaxSeries      = 500
	queryTimeout   = 15 * time.Second
	maxSamples     = 5_000_000
	// minWindow is the smallest value $window expands to. Agents report
	// every 10 s, so a 30 s window always contains at least two samples.
	minWindow = 30 * time.Second
)

// ErrBadRequest wraps errors caused by the query itself (shown to the user
// as 400); anything else is a server error.
var ErrBadRequest = errors.New("bad query")

func badRequest(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadRequest, fmt.Sprintf(format, args...))
}

// RangeRequest is one range query. OrgID comes from the caller's session.
type RangeRequest struct {
	OrgID int64
	Query string
	Start time.Time
	End   time.Time
	Step  time.Duration // 0 = choose automatically
}

// RangeResult is columnar: every series has one value per step between
// Start and End, NaN where there is no data. That is exactly the shape uPlot
// draws, so the browser does no reshaping.
type RangeResult struct {
	StartMs int64
	EndMs   int64
	StepMs  int64
	Series  []Series
}

// Points returns the number of timestamps in the result.
func (r *RangeResult) Points() int {
	if r.StepMs == 0 {
		return 0
	}
	return int((r.EndMs-r.StartMs)/r.StepMs) + 1
}

// Series is one result line.
type Series struct {
	Labels map[string]string
	Values []float64
}

// Engine runs queries. It is safe for concurrent use.
type Engine struct {
	engine  *promql.Engine
	parser  parser.Parser
	metrics *metricstore.Manager
	cache   *resultCache
}

// NewEngine creates an Engine reading from metrics.
func NewEngine(metrics *metricstore.Manager, log *slog.Logger) *Engine {
	p := newRestrictedParser()
	return &Engine{
		engine: promql.NewEngine(promql.EngineOpts{
			Logger:     log,
			MaxSamples: maxSamples,
			Timeout:    queryTimeout,
			// How far back a query looks for the latest sample at each step.
			// 2 min (Prometheus uses 5) so a host that stops reporting shows
			// a gap quickly instead of a flat line.
			LookbackDelta: 2 * time.Minute,
			Parser:        p,
		}),
		parser:  p,
		metrics: metrics,
		cache:   newResultCache(10*time.Second, 2000),
	}
}

// QueryRange runs a range query for one org.
func (e *Engine) QueryRange(ctx context.Context, req RangeRequest) (*RangeResult, error) {
	if len(req.Query) == 0 || len(req.Query) > MaxQueryLength {
		return nil, badRequest("query must be 1–%d characters", MaxQueryLength)
	}
	if !req.End.After(req.Start) {
		return nil, badRequest("end must be after start")
	}
	span := req.End.Sub(req.Start)
	if span > MaxRange {
		return nil, badRequest("time range too long (max %s)", MaxRange)
	}
	step := req.Step
	if step <= 0 {
		step = AutoStep(span)
	}
	// On rollups a step spans at least two buckets, so every point's window
	// holds two samples and none straddles the rollup/raw switch point.
	resol := e.resolution(req.OrgID, req.Start, span)
	step = max(step, 2*resol.Step())
	if step < time.Second {
		return nil, badRequest("step must be at least 1s")
	}
	if int(span/step)+1 > MaxPoints {
		return nil, badRequest("too many points: raise step or shorten the range")
	}

	// Align to step multiples, so the same chart opened in several tabs
	// asks for identical ranges and hits the cache.
	stepMs := step.Milliseconds()
	startMs := req.Start.UnixMilli() / stepMs * stepMs
	endMs := (req.End.UnixMilli() + stepMs - 1) / stepMs * stepMs

	qs := expandWindow(req.Query, step, resol.Step())
	if err := e.check(qs); err != nil {
		return nil, err
	}

	key := cacheKey(req.OrgID, resol.String()+qs, startMs, endMs, stepMs)
	if r, ok := e.cache.get(key); ok {
		return r, nil
	}

	var res *RangeResult
	err := e.metrics.UseQueryable(req.OrgID, resol, step, func(db storage.Queryable) error {
		// Rollup samples are a bucket apart, so a plain selector must look
		// back further than the default 2 min to find one.
		opts := promql.NewPrometheusQueryOpts(false, lookback(resol), nil)
		q, err := e.engine.NewRangeQuery(ctx, db, opts, qs, time.UnixMilli(startMs), time.UnixMilli(endMs), step)
		if err != nil {
			return badRequest("%v", err)
		}
		// Close releases the query's resources; defer runs it when this
		// closure returns.
		defer q.Close()
		r := q.Exec(ctx)
		if r.Err != nil {
			return classify(r.Err)
		}
		m, err := r.Matrix()
		if err != nil {
			return badRequest("query must return a range of series (got %s)", r.Value.Type())
		}
		if len(m) > MaxSeries {
			return badRequest("query returned %d series; the limit is %d, add filters or aggregate", len(m), MaxSeries)
		}
		res = toColumns(m, startMs, endMs, stepMs)
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.cache.put(key, res)
	return res, nil
}

// classify turns engine errors into user or server errors.
func classify(err error) error {
	var (
		timeout  promql.ErrQueryTimeout
		tooMany  promql.ErrTooManySamples
		canceled promql.ErrQueryCanceled
	)
	switch {
	case errors.As(err, &timeout):
		return badRequest("query timed out; shorten the range or simplify it")
	case errors.As(err, &tooMany):
		return badRequest("query reads too many samples; shorten the range or add filters")
	case errors.As(err, &canceled):
		return err
	}
	return err
}

// toColumns converts the engine's per-series points into aligned columns.
func toColumns(m promql.Matrix, startMs, endMs, stepMs int64) *RangeResult {
	res := &RangeResult{StartMs: startMs, EndMs: endMs, StepMs: stepMs, Series: make([]Series, 0, len(m))}
	n := res.Points()
	for _, s := range m {
		vals := make([]float64, n)
		for i := range vals {
			vals[i] = math.NaN()
		}
		for _, p := range s.Floats {
			idx := (p.T - startMs) / stepMs
			if idx >= 0 && idx < int64(n) {
				vals[idx] = p.F
			}
		}
		res.Series = append(res.Series, Series{Labels: s.Metric.Map(), Values: vals})
	}
	return res
}

// niceSteps are the step sizes AutoStep picks from, so chart buckets land
// on round times.
var niceSteps = []time.Duration{
	10 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// AutoStep picks the smallest nice step giving at most TargetPoints points.
func AutoStep(span time.Duration) time.Duration {
	for _, s := range niceSteps {
		if span/s <= TargetPoints {
			return s
		}
	}
	return niceSteps[len(niceSteps)-1]
}

// ExpandWindow replaces the $window placeholder with a range for
// *_over_time and rate functions: the step, but at least 30 s. The dashboard
// writes e.g. avg_over_time(system_load1{host_id="3"}[$window]) so each
// point averages its whole bucket instead of sampling one value.
func ExpandWindow(q string, step time.Duration) string { return expandWindow(q, step, 0) }

// expandWindow also makes the window at least two rollup buckets, so
// rate() always has two samples to compare.
func expandWindow(q string, step, bucket time.Duration) string {
	if !strings.Contains(q, "$window") {
		return q
	}
	w := max(step, minWindow, 2*bucket)
	return strings.ReplaceAll(q, "$window", strconv.FormatInt(int64(w/time.Second), 10)+"s")
}

func cacheKey(org int64, q string, start, end, step int64) string {
	return fmt.Sprintf("%d\x00%d\x00%d\x00%d\x00%s", org, start, end, step, q)
}

// InstantSample is one series' value at a single point in time.
type InstantSample struct {
	Labels map[string]string
	Value  float64
}

// QueryInstant evaluates qs at time t for one org (used by alert rules).
// The same PromQL subset and limits apply as for range queries.
func (e *Engine) QueryInstant(ctx context.Context, orgID int64, qs string, t time.Time) ([]InstantSample, error) {
	if len(qs) == 0 || len(qs) > MaxQueryLength {
		return nil, badRequest("query must be 1–%d characters", MaxQueryLength)
	}
	qs = ExpandWindow(qs, time.Minute)
	if err := e.check(qs); err != nil {
		return nil, err
	}
	var out []InstantSample
	err := e.metrics.Use(orgID, func(db *tsdb.DB) error {
		opts := promql.NewPrometheusQueryOpts(false, 0, nil)
		q, err := e.engine.NewInstantQuery(ctx, db, opts, qs, t)
		if err != nil {
			return badRequest("%v", err)
		}
		defer q.Close()
		r := q.Exec(ctx)
		if r.Err != nil {
			return classify(r.Err)
		}
		v, err := r.Vector()
		if err != nil {
			return badRequest("query must return a set of series (got %s)", r.Value.Type())
		}
		if len(v) > MaxSeries*4 {
			return badRequest("query returned %d series; add filters", len(v))
		}
		out = make([]InstantSample, 0, len(v))
		for _, s := range v {
			out = append(out, InstantSample{Labels: s.Metric.Map(), Value: s.F})
		}
		return nil
	})
	return out, err
}

// Resolution thresholds (from the plan): up to 6 h of range reads raw
// data, up to 7 days reads 1-minute rollups, longer reads 1-hour rollups.
const (
	rawMaxSpan = 6 * time.Hour
	m1MaxSpan  = 7 * 24 * time.Hour
)

// resolution picks the data a range query reads. Queries starting before
// a resolution's retention move to the next coarser one, so old ranges
// still find data.
func (e *Engine) resolution(org int64, start time.Time, span time.Duration) metricstore.Resolution {
	res := metricstore.Raw
	switch {
	case span > m1MaxSpan:
		res = metricstore.Res1h
	case span > rawMaxSpan:
		res = metricstore.Res1m
	}
	age := time.Since(start)
	if res == metricstore.Raw && age > e.metrics.Retention(org, metricstore.Raw) {
		res = metricstore.Res1m
	}
	if res == metricstore.Res1m && age > e.metrics.Retention(org, metricstore.Res1m) {
		res = metricstore.Res1h
	}
	return res
}

// lookback is how far a plain selector looks back for a sample.
func lookback(res metricstore.Resolution) time.Duration {
	return max(2*time.Minute, 2*res.Step())
}

// Validate checks a dashboard query without running it: the PromQL subset
// and syntax, with $window and $host placeholders filled in.
func (e *Engine) Validate(q string) error {
	if len(q) == 0 || len(q) > MaxQueryLength {
		return badRequest("query must be 1–%d characters", MaxQueryLength)
	}
	q = strings.ReplaceAll(ExpandWindow(q, time.Minute), "$host", ".+")
	return e.check(q)
}

// MetricNames lists the metric names an org has written in the last day,
// for the dashboard query builder.
func (e *Engine) MetricNames(ctx context.Context, orgID int64) ([]string, error) {
	var out []string
	err := e.metrics.Use(orgID, func(db *tsdb.DB) error {
		now := time.Now()
		q, err := db.Querier(now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli())
		if err != nil {
			return err
		}
		defer q.Close()
		names, _, err := q.LabelValues(ctx, "__name__", nil)
		if err != nil {
			return err
		}
		out = append([]string(nil), names...) // copy: the querier owns its strings
		return nil
	})
	return out, err
}
