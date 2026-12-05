package uptime

// Uptime probes in several regions. The main server runs every check
// itself (its own region, "main" by default); probes elsewhere fetch the
// check list, run the same checks and post their results back (see
// remote.go). A check only counts as failing when at least two regions
// see it fail (or every region, when fewer than two have fresh results),
// so one region's network trouble doesn't page anyone.

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// DefaultRegion names the main server's own probe.
const DefaultRegion = "main"

// RegionResult is one region's latest result for a check.
type RegionResult struct {
	Region     string    `json:"region"`
	At         time.Time `json:"at"`
	OK         bool      `json:"ok"`
	DurationMs float64   `json:"duration_ms"`
	Error      string    `json:"error,omitempty"`
	StatusCode int       `json:"status_code,omitempty"`
}

// ProbeCheck is a check as sent to a remote probe: what running it needs,
// nothing about its org.
type ProbeCheck struct {
	ID              int64  `json:"id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	IntervalSeconds int    `json:"interval"`
	TimeoutSeconds  int    `json:"timeout"`
	HTTPMethod      string `json:"method,omitempty"`
	ExpectedStatus  string `json:"expected_status,omitempty"`
	Keyword         string `json:"keyword,omitempty"`
	FollowRedirects bool   `json:"follow_redirects,omitempty"`
}

// Check turns it back into a check the Prober can run.
func (p ProbeCheck) Check() sqlstore.Check {
	return sqlstore.Check{ID: p.ID, Kind: p.Kind, Target: p.Target, IntervalSeconds: p.IntervalSeconds,
		TimeoutSeconds: p.TimeoutSeconds, HTTPMethod: p.HTTPMethod, ExpectedStatus: p.ExpectedStatus,
		Keyword: p.Keyword, FollowRedirects: p.FollowRedirects, Enabled: true}
}

// ProbeResult is one result posted by a remote probe.
type ProbeResult struct {
	CheckID    int64   `json:"check_id"`
	OK         bool    `json:"ok"`
	DurationMs float64 `json:"duration_ms"`
	Error      string  `json:"error,omitempty"`
	StatusCode int     `json:"status_code,omitempty"`
	TLSExpiry  int64   `json:"tls_expiry,omitempty"` // Unix seconds
}

// SetRegion names this server's own region (before Run).
func (s *Service) SetRegion(name string) {
	if name != "" {
		s.region = name
	}
}

// Region returns this server's own region name.
func (s *Service) Region() string { return s.region }

// ProbeChecks returns every scheduled check, for remote probes.
func (s *Service) ProbeChecks() []ProbeCheck {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ProbeCheck, 0, len(s.entries))
	for _, e := range s.entries {
		c := e.check
		if c.ID == 0 {
			continue // restored incident of a check not loaded yet
		}
		out = append(out, ProbeCheck{ID: c.ID, Kind: c.Kind, Target: c.Target, IntervalSeconds: c.IntervalSeconds,
			TimeoutSeconds: c.TimeoutSeconds, HTTPMethod: c.HTTPMethod, ExpectedStatus: c.ExpectedStatus,
			Keyword: c.Keyword, FollowRedirects: c.FollowRedirects})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// RecordRemote stores results from a remote probe's region. Results for
// unknown checks (deleted, or of a suspended org) are ignored. It returns
// how many were accepted. The decision whether a check is down is taken
// on the main server's own schedule (see record).
func (s *Service) RecordRemote(ctx context.Context, region string, results []ProbeResult) int {
	now := s.now()
	type accepted struct {
		check sqlstore.Check
		rr    RegionResult
	}
	var acc []accepted
	s.mu.Lock()
	for _, r := range results {
		e, ok := s.entries[r.CheckID]
		if !ok || e.check.ID == 0 {
			continue
		}
		// The time of arrival, not the probe's clock, decides freshness.
		rr := RegionResult{Region: region, At: now, OK: r.OK, DurationMs: r.DurationMs, Error: truncate(r.Error, 300), StatusCode: r.StatusCode}
		if e.regions == nil {
			e.regions = map[string]RegionResult{}
		}
		e.regions[region] = rr
		acc = append(acc, accepted{e.check, rr})
	}
	s.mu.Unlock()
	for _, a := range acc {
		s.writeRegionMetrics(ctx, a.check, a.rr)
	}
	return len(acc)
}

// fresh reports whether a region's result is recent enough to vote: from
// the last three intervals (plus slack for a probe's send delay).
func fresh(rr RegionResult, c sqlstore.Check, now time.Time) bool {
	iv := time.Duration(max(c.IntervalSeconds, 10)) * time.Second
	return now.Sub(rr.At) <= 3*iv+30*time.Second
}

// vote combines the regions' latest results: it returns whether the check
// counts as failing, and the failing regions' names. Called with s.mu held.
func vote(e *entry, now time.Time) (failing bool, down []string, freshCount int) {
	for name, rr := range e.regions {
		if !fresh(rr, e.check, now) {
			continue
		}
		freshCount++
		if !rr.OK {
			down = append(down, name)
		}
	}
	sort.Strings(down)
	need := min(2, freshCount)
	return need > 0 && len(down) >= need, down, freshCount
}

// regionList returns the regions' results sorted by name. Called with s.mu held.
func regionList(e *entry) []RegionResult {
	if len(e.regions) == 0 {
		return nil
	}
	out := make([]RegionResult, 0, len(e.regions))
	for _, rr := range e.regions {
		out = append(out, rr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Region < out[j].Region })
	return out
}

// writeRegionMetrics stores one region's result: uptime_region_up and
// uptime_region_response_seconds, labelled with the region.
func (s *Service) writeRegionMetrics(ctx context.Context, c sqlstore.Check, rr RegionResult) {
	if s.metrics == nil {
		return
	}
	id := strconv.FormatInt(c.ID, 10)
	up := 0.0
	if rr.OK {
		up = 1
	}
	ts := rr.At.UnixMilli()
	err := s.metrics.Use(c.OrgID, func(db *tsdb.DB) error {
		app := db.AppenderV2(ctx)
		for _, m := range []struct {
			name string
			v    float64
		}{{"uptime_region_up", up}, {"uptime_region_response_seconds", rr.DurationMs / 1000}} {
			ls := labels.FromStrings("__name__", m.name, "check_id", id, "check", c.Name, "region", rr.Region)
			app.Append(0, ls, 0, ts, m.v, nil, nil, storage.AOptions{})
		}
		return app.Commit()
	})
	if err != nil {
		s.log.Warn("write region metrics", "check_id", c.ID, "err", err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
