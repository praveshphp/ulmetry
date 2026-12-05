package metricstore

// Rollups (downsampling): every org has two extra TSDBs holding 1-minute
// and 1-hour summaries of its raw data, so charts over weeks or months read
// a few thousand samples instead of millions, and history outlives the
// raw retention.
//
//   - Counters (names ending _total, _bucket, _sum, _count) keep their last
//     value in each bucket; rate() and histogram_quantile() work on them
//     unchanged.
//   - Everything else is a gauge and keeps the average of the bucket.
//
// Each rollup sample is stamped at the last millisecond of its bucket. A
// per-org watermark records how far rollups are complete; queries read
// rollups before the watermark and raw data after it (see Queryable).

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// Resolution selects an org's raw TSDB or one of its rollups.
type Resolution int

const (
	Raw Resolution = iota
	Res1m
	Res1h
)

// Step is the bucket size of a rollup (0 for Raw).
func (r Resolution) Step() time.Duration {
	switch r {
	case Res1m:
		return time.Minute
	case Res1h:
		return time.Hour
	}
	return 0
}

func (r Resolution) String() string {
	switch r {
	case Res1m:
		return "1m"
	case Res1h:
		return "1h"
	}
	return "raw"
}

func (r Resolution) dirName() string {
	if r == Raw {
		return "tsdb"
	}
	return "tsdb-" + r.String()
}

// retention is how long an org keeps data at a resolution: the server
// value, capped by the org's plan.
func (m *Manager) retention(org int64, r Resolution) time.Duration {
	d := m.opts.Retention
	switch r {
	case Res1m:
		d = m.opts.Retention1m
	case Res1h:
		d = m.opts.Retention1h
	}
	if m.opts.OrgRetention != nil {
		if c := m.opts.OrgRetention(org); c > 0 && c < d {
			d = c
		}
	}
	return d
}

// Retention returns how long an org keeps data at a resolution.
func (m *Manager) Retention(org int64, r Resolution) time.Duration { return m.retention(org, r) }

// rollupLag: raw data younger than this is not rolled up yet, because
// agents may still deliver late samples (the raw TSDB accepts samples up
// to 2 h out of order).
const rollupLag = 2*time.Hour + 10*time.Minute

// rollupChunk is how much source time one pass reads per org, so a large
// backlog (first run on old data) is processed in bounded steps.
const rollupChunk = 6 * time.Hour

// rollupState is an org's progress, saved as <org>/rollup.json. Each value
// is a Unix-ms watermark: rollups hold every bucket ending at or before it.
type rollupState struct {
	M1 int64 `json:"1m"`
	H1 int64 `json:"1h"`
}

func (m *Manager) statePath(org int64) string { return filepath.Join(m.OrgDir(org), "rollup.json") }

// loadState returns the cached state, reading the file the first time.
// Caller holds stateMu.
func (m *Manager) loadState(org int64) *rollupState {
	if st, ok := m.states[org]; ok {
		return st
	}
	st := &rollupState{}
	if b, err := os.ReadFile(m.statePath(org)); err == nil {
		_ = json.Unmarshal(b, st) // a damaged file means "start over", which is safe
	}
	m.states[org] = st
	return st
}

func (m *Manager) saveState(org int64, st rollupState) error {
	b, _ := json.Marshal(st)
	tmp := m.statePath(org) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, m.statePath(org)) // atomic replace
}

// Watermark returns the time up to which an org's rollups at res are
// complete (zero time for Raw or if nothing is rolled up yet).
func (m *Manager) Watermark(org int64, res Resolution) time.Time {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	st := m.loadState(org)
	var ms int64
	switch res {
	case Res1m:
		ms = st.M1
	case Res1h:
		ms = st.H1
	}
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// RunRollups rolls up every org once an hour (and once at start) until ctx
// is cancelled. Run it in its own goroutine.
func (m *Manager) RunRollups(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		m.RollupAll(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RollupAll processes every org folder that has raw data.
func (m *Manager) RollupAll(ctx context.Context, now time.Time) {
	entries, err := os.ReadDir(filepath.Join(m.dataDir, "orgs"))
	if err != nil {
		return // no orgs yet
	}
	for _, e := range entries {
		org, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || !e.IsDir() {
			continue
		}
		if _, err := os.Stat(m.Dir(org)); err != nil {
			continue
		}
		if err := m.RollupOrg(ctx, org, now); err != nil {
			if ctx.Err() != nil {
				return
			}
			m.log.Warn("rollup", "org_id", org, "err", err)
		}
	}
}

// RollupOrg brings an org's 1-minute rollups up to now-rollupLag, then its
// 1-hour rollups up to the 1-minute watermark.
func (m *Manager) RollupOrg(ctx context.Context, org int64, now time.Time) error {
	m.stateMu.Lock()
	st := *m.loadState(org)
	m.stateMu.Unlock()

	target1m := floor(now.Add(-rollupLag).UnixMilli(), time.Minute)
	if err := m.rollupRange(ctx, org, Raw, Res1m, &st.M1, target1m, &st); err != nil {
		return err
	}
	target1h := floor(st.M1, time.Hour)
	return m.rollupRange(ctx, org, Res1m, Res1h, &st.H1, target1h, &st)
}

// rollupRange advances *wm to target in rollupChunk steps, reading src and
// writing dst, saving state after each step.
func (m *Manager) rollupRange(ctx context.Context, org int64, src, dst Resolution, wm *int64, target int64, st *rollupState) error {
	if *wm == 0 {
		// First run: start where the source's data starts.
		first, err := m.firstSample(org, src)
		if err != nil || first == 0 {
			return err
		}
		*wm = floor(first, dst.Step())
	}
	// Nothing older than the destination's retention is worth writing.
	if oldest := floor(time.Now().Add(-m.retention(org, dst)).UnixMilli(), dst.Step()); *wm < oldest {
		*wm = oldest
	}
	for *wm < target {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(*wm+rollupChunk.Milliseconds(), target)
		if err := m.rollupWindow(ctx, org, src, dst, *wm, end); err != nil {
			return err
		}
		*wm = end
		m.stateMu.Lock()
		*m.loadState(org) = *st
		m.stateMu.Unlock()
		if err := m.saveState(org, *st); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) firstSample(org int64, res Resolution) (int64, error) {
	var first int64
	err := m.UseRes(org, res, func(db *tsdb.DB) error {
		if blocks := db.Blocks(); len(blocks) > 0 {
			first = blocks[0].Meta().MinTime
		} else if h := db.Head(); h.NumSeries() > 0 {
			first = h.MinTime()
		}
		return nil
	})
	return first, err
}

// rollupWindow summarises src samples with timestamps in [from, to) into
// dst buckets. from and to are multiples of the destination step.
func (m *Manager) rollupWindow(ctx context.Context, org int64, src, dst Resolution, from, to int64) error {
	step := dst.Step().Milliseconds()
	var out []rolled
	err := m.UseRes(org, src, func(db *tsdb.DB) error {
		q, err := db.Querier(from, to-1)
		if err != nil {
			return err
		}
		defer q.Close()
		ss := q.Select(ctx, false, nil, labels.MustNewMatcher(labels.MatchRegexp, labels.MetricName, ".+"))
		var it chunkenc.Iterator
		for ss.Next() {
			series := ss.At()
			ls := series.Labels()
			counter := isCounter(ls.Get(labels.MetricName))
			it = series.Iterator(it) // reuse the iterator between series
			var bucket, n int64 = -1, 0
			var sum, last float64
			flush := func() {
				if n == 0 {
					return
				}
				v := last
				if !counter {
					v = sum / float64(n)
				}
				out = append(out, rolled{ls, bucket + step - 1, v})
			}
			for vt := it.Next(); vt != chunkenc.ValNone; vt = it.Next() {
				if vt != chunkenc.ValFloat {
					continue // native histograms aren't used
				}
				t, v := it.At()
				if value.IsStaleNaN(v) || math.IsNaN(v) {
					continue
				}
				if b := t / step * step; b != bucket {
					flush()
					bucket, n, sum = b, 0, 0
				}
				n++
				sum += v
				last = v
			}
			flush()
			if err := it.Err(); err != nil {
				return err
			}
		}
		return ss.Err()
	})
	if err != nil || len(out) == 0 {
		return err
	}
	return m.UseRes(org, dst, func(db *tsdb.DB) error { return appendRolled(ctx, db, out) })
}

type rolled struct {
	ls labels.Labels
	t  int64
	v  float64
}

// appendRolled writes samples, committing every 50k to bound memory.
// Samples identical to ones already stored (a repeated run) are accepted.
func appendRolled(ctx context.Context, db *tsdb.DB, out []rolled) error {
	app := db.AppenderV2(ctx)
	for i, r := range out {
		if _, err := app.Append(0, r.ls, 0, r.t, r.v, nil, nil, storage.AOptions{}); err != nil &&
			!errors.Is(err, storage.ErrDuplicateSampleForTimestamp) && !errors.Is(err, storage.ErrOutOfBounds) {
			_ = app.Rollback()
			return err
		}
		if (i+1)%50_000 == 0 {
			if err := app.Commit(); err != nil {
				return err
			}
			app = db.AppenderV2(ctx)
		}
	}
	return app.Commit()
}

// gaugesNamedTotal are gauges despite the _total suffix.
var gaugesNamedTotal = map[string]bool{"system_processes_total": true}

func isCounter(name string) bool {
	if gaugesNamedTotal[name] {
		return false
	}
	return strings.HasSuffix(name, "_total") || strings.HasSuffix(name, "_bucket") ||
		strings.HasSuffix(name, "_sum") || strings.HasSuffix(name, "_count")
}

func floor(ms int64, d time.Duration) int64 {
	step := d.Milliseconds()
	return ms / step * step
}

// UseQueryable runs fn with a queryable for an org at res: for Raw, the
// raw TSDB; for a rollup, the rollup up to its watermark and raw data
// after it, merged into one view so recent hours are never missing.
//
// The switch point is the watermark rounded down to a multiple of align
// (the query step). With windows no longer than the step, no rate()
// window then mixes 1-minute and 10-second samples, which would make
// PromQL's extrapolation underestimate the points at the boundary.
func (m *Manager) UseQueryable(org int64, res Resolution, align time.Duration, fn func(q storage.Queryable) error) error {
	if res == Raw {
		return m.UseRes(org, Raw, func(db *tsdb.DB) error { return fn(db) })
	}
	wm := m.Watermark(org, res)
	if wm.IsZero() { // no rollups yet
		return m.UseRes(org, Raw, func(db *tsdb.DB) error { return fn(db) })
	}
	return m.UseRes(org, res, func(roll *tsdb.DB) error {
		return m.UseRes(org, Raw, func(raw *tsdb.DB) error {
			split := wm.UnixMilli()
			if align > 0 {
				split = floor(split, align)
			}
			return fn(splitQueryable{roll: roll, raw: raw, split: split})
		})
	})
}

// splitQueryable reads times up to split from roll (rollup samples sit at
// bucket ends minus 1 ms, so all of them are < split) and times after
// split from raw. A raw sample exactly at split is left out: it would
// fall in the last rollup-only window.
type splitQueryable struct {
	roll, raw storage.Queryable
	split     int64
}

func (s splitQueryable) Querier(mint, maxt int64) (storage.Querier, error) {
	var qs []storage.Querier
	if mint <= s.split {
		hi := min(maxt, s.split)
		q, err := s.roll.Querier(mint, hi)
		if err != nil {
			return nil, err
		}
		qs = append(qs, clampQuerier{q, mint, hi})
	}
	if maxt > s.split {
		lo := max(mint, s.split+1)
		q, err := s.raw.Querier(lo, maxt)
		if err != nil {
			for _, x := range qs {
				x.Close()
			}
			return nil, err
		}
		qs = append(qs, clampQuerier{q, lo, maxt})
	}
	if len(qs) == 1 {
		return qs[0], nil
	}
	// The two parts never overlap in time, so chaining same-label series
	// joins them into one continuous series.
	return storage.NewMergeQuerier(qs, nil, storage.ChainedSeriesMerge), nil
}

// clampQuerier keeps a querier inside [mint, maxt]. The TSDB querier
// replaces its own range with the engine's select hints, which would let
// each side of a split view read past the switch point.
type clampQuerier struct {
	storage.Querier
	mint, maxt int64
}

func (c clampQuerier) Select(ctx context.Context, sorted bool, hints *storage.SelectHints, ms ...*labels.Matcher) storage.SeriesSet {
	if hints != nil {
		h := *hints // copy: the engine may reuse its hints
		h.Start, h.End = max(h.Start, c.mint), min(h.End, c.maxt)
		hints = &h
	}
	return c.Querier.Select(ctx, sorted, hints, ms...)
}

// Snapshot writes an org's metrics into dst (which must not exist): a TSDB
// snapshot (hard-linked blocks plus the in-memory head written as a block)
// for raw data and each rollup, and the rollup watermarks.
func (m *Manager) Snapshot(org int64, dst string) error {
	for _, res := range []Resolution{Raw, Res1m, Res1h} {
		if _, err := os.Stat(m.dir(dbKey{org, res})); err != nil {
			continue
		}
		out := filepath.Join(dst, res.dirName())
		if err := m.UseRes(org, res, func(db *tsdb.DB) error { return db.Snapshot(out, true) }); err != nil {
			return err
		}
	}
	m.stateMu.Lock()
	st := *m.loadState(org)
	m.stateMu.Unlock()
	if st == (rollupState{}) {
		return nil
	}
	b, _ := json.Marshal(st)
	return os.WriteFile(filepath.Join(dst, "rollup.json"), b, 0o640)
}
