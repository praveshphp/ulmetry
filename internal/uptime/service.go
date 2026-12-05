package uptime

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

	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Status of a check.
const (
	StatusUnknown = "unknown" // no result yet
	StatusUp      = "up"
	StatusDown    = "down" // failed FailuresToAlert times in a row
)

// State is a check's current condition.
type State struct {
	CheckID             int64
	Name                string
	Target              string
	Kind                string
	OrgID               int64
	Status              string
	LastAt              time.Time
	LastDuration        time.Duration
	LastError           string
	StatusCode          int
	ConsecutiveFailures int
	TLSExpiry           time.Time
	IncidentID          int64          // open incident, 0 if none
	DownSince           time.Time      // start of the open incident
	Regions             []RegionResult // latest result per region (with remote probes)
}

// maxConcurrent bounds how many probes run at once across all orgs.
const maxConcurrent = 64

// Service schedules and runs every enabled check. Safe for concurrent use.
type Service struct {
	store   *sqlstore.Store
	metrics *metricstore.Manager
	log     *slog.Logger
	probe   func(ctx context.Context, c sqlstore.Check) Result // replaced in tests
	now     func() time.Time
	region  string // this server's own region name

	mu      sync.Mutex
	entries map[int64]*entry
	reload  chan struct{}
	sem     chan struct{}
}

type entry struct {
	check     sqlstore.Check
	next      time.Time
	running   bool
	firstFail time.Time // first failure of the current failure run
	state     State
	regions   map[string]RegionResult // latest result per region, this server's included
}

// NewService creates the check scheduler.
func NewService(store *sqlstore.Store, metrics *metricstore.Manager, prober *Prober, log *slog.Logger) *Service {
	return &Service{
		store: store, metrics: metrics, log: log, probe: prober.Probe, now: time.Now, region: DefaultRegion,
		entries: map[int64]*entry{},
		reload:  make(chan struct{}, 1),
		sem:     make(chan struct{}, maxConcurrent),
	}
}

// Reload asks the scheduler to re-read checks (after an API change).
func (s *Service) Reload() {
	select {
	case s.reload <- struct{}{}:
	default:
	}
}

// Run schedules checks until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	s.restoreIncidents(ctx)
	s.sync(ctx)
	tick := time.NewTicker(time.Second)
	resync := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	defer resync.Stop()
	var wg sync.WaitGroup
	defer wg.Wait() // let running probes finish recording
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.reload:
			s.sync(ctx)
		case <-resync.C:
			s.sync(ctx)
		case <-tick.C:
			for _, c := range s.due() {
				wg.Add(1)
				go func(c sqlstore.Check) { // one goroutine per due probe, bounded by sem
					defer wg.Done()
					s.sem <- struct{}{}
					defer func() { <-s.sem }()
					s.RunOnce(ctx, c)
				}(c)
			}
		}
	}
}

// restoreIncidents marks checks with an open incident as down after a
// restart, so the incident isn't duplicated.
func (s *Service) restoreIncidents(ctx context.Context) {
	open, err := s.store.OpenIncidents(ctx)
	if err != nil {
		s.log.Warn("load open incidents", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, in := range open {
		s.entries[in.CheckID] = &entry{state: State{CheckID: in.CheckID, OrgID: in.OrgID, Status: StatusDown,
			IncidentID: in.ID, DownSince: in.StartedAt, LastError: in.Error}}
	}
}

// sync reconciles the schedule with the enabled checks in SQLite.
func (s *Service) sync(ctx context.Context) {
	checks, err := s.store.EnabledChecks(ctx)
	if err != nil {
		s.log.Warn("load checks", "err", err)
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[int64]bool{}
	for _, c := range checks {
		seen[c.ID] = true
		e, ok := s.entries[c.ID]
		if !ok {
			e = &entry{state: State{CheckID: c.ID, OrgID: c.OrgID, Status: StatusUnknown}}
			s.entries[c.ID] = e
		}
		changed := e.check.Target != c.Target || e.check.Kind != c.Kind || e.check.IntervalSeconds != c.IntervalSeconds
		e.check = c
		e.state.Name, e.state.Target, e.state.Kind = c.Name, c.Target, c.Kind
		if e.next.IsZero() || changed {
			// Spread first runs over the interval so checks created
			// together don't all fire in the same second.
			iv := time.Duration(c.IntervalSeconds) * time.Second
			e.next = now.Add(time.Duration(rand.Int64N(int64(min(iv, 10*time.Second)) + 1)))
		}
	}
	for id, e := range s.entries {
		if !seen[id] && !e.running {
			delete(s.entries, id) // deleted or disabled
		}
	}
}

// due returns the checks whose time has come and marks them running.
func (s *Service) due() []sqlstore.Check {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sqlstore.Check
	for _, e := range s.entries {
		if e.check.ID == 0 || e.running || now.Before(e.next) {
			continue
		}
		e.running = true
		e.next = now.Add(time.Duration(max(e.check.IntervalSeconds, 10)) * time.Second)
		out = append(out, e.check)
	}
	return out
}

// RunOnce probes c and records the result.
func (s *Service) RunOnce(ctx context.Context, c sqlstore.Check) Result {
	at := s.now()
	r := s.probe(ctx, c)
	s.record(ctx, c, at, r)
	return r
}

func (s *Service) record(ctx context.Context, c sqlstore.Check, at time.Time, r Result) {
	s.mu.Lock()
	e, ok := s.entries[c.ID]
	if !ok {
		e = &entry{check: c, state: State{CheckID: c.ID, OrgID: c.OrgID}}
		s.entries[c.ID] = e
	}
	e.running = false
	// This server's result is its region's vote; with remote probes, the
	// check fails only when enough regions agree (see vote).
	local := RegionResult{Region: s.region, At: at, OK: r.OK, DurationMs: float64(r.Duration) / float64(time.Millisecond),
		Error: truncate(r.Error, 300), StatusCode: r.StatusCode}
	if e.regions == nil {
		e.regions = map[string]RegionResult{}
	}
	e.regions[s.region] = local
	if failing, down, n := vote(e, at); n > 1 {
		if failing && r.OK {
			r.OK = false
			r.Error = down[0] + ": " + e.regions[down[0]].Error
		} else if !failing && !r.OK {
			r.OK, r.Error = true, "" // only this region fails: not down
		}
	}
	st := &e.state
	st.Name, st.Target, st.Kind = c.Name, c.Target, c.Kind
	st.LastAt, st.LastDuration, st.LastError, st.StatusCode = at, r.Duration, r.Error, r.StatusCode
	if !r.TLSExpiry.IsZero() {
		st.TLSExpiry = r.TLSExpiry
	}
	var openIncident, closeIncident int64
	if r.OK {
		st.ConsecutiveFailures = 0
		e.firstFail = time.Time{}
		closeIncident = st.IncidentID
		st.IncidentID, st.DownSince, st.Status = 0, time.Time{}, StatusUp
	} else {
		if st.ConsecutiveFailures == 0 {
			e.firstFail = at
		}
		st.ConsecutiveFailures++
		if st.ConsecutiveFailures >= max(c.FailuresToAlert, 1) {
			st.Status = StatusDown
			if st.IncidentID == 0 {
				openIncident = -1 // open below, outside the lock
				st.DownSince = e.firstFail
			}
		} else if st.Status == StatusUnknown {
			st.Status = StatusUp // one failure isn't "down" yet
		}
	}
	downSince := st.DownSince
	s.mu.Unlock()

	// SQLite and TSDB writes happen outside the lock.
	if closeIncident > 0 {
		if err := s.store.CloseIncident(ctx, closeIncident, at); err != nil {
			s.log.Warn("close incident", "check_id", c.ID, "err", err)
		}
	}
	if openIncident != 0 {
		id, err := s.store.OpenIncident(ctx, c.OrgID, c.ID, downSince, r.Error)
		if err != nil {
			s.log.Warn("open incident", "check_id", c.ID, "err", err)
		} else {
			s.mu.Lock()
			if e.state.Status == StatusDown && e.state.IncidentID == 0 {
				e.state.IncidentID = id
			}
			s.mu.Unlock()
		}
	}
	s.writeMetrics(ctx, c, at, r)
	s.writeRegionMetrics(ctx, c, local)
}

// writeMetrics stores the result in the org's TSDB.
func (s *Service) writeMetrics(ctx context.Context, c sqlstore.Check, at time.Time, r Result) {
	id := strconv.FormatInt(c.ID, 10)
	ts := at.UnixMilli()
	up := 0.0
	if r.OK {
		up = 1
	}
	err := s.metrics.Use(c.OrgID, func(db *tsdb.DB) error {
		app := db.AppenderV2(ctx)
		add := func(name string, v float64) {
			// FromStrings sorts the labels, as the TSDB requires.
			ls := labels.FromStrings("__name__", name, "check_id", id, "check", c.Name)
			app.Append(0, ls, 0, ts, v, nil, nil, storage.AOptions{})
		}
		add("uptime_up", up)
		add("uptime_response_seconds", r.Duration.Seconds())
		if !r.TLSExpiry.IsZero() {
			add("uptime_tls_days_left", r.TLSExpiry.Sub(at).Hours()/24)
		}
		return app.Commit()
	})
	if err != nil {
		s.log.Warn("write check metrics", "check_id", c.ID, "err", err)
	}
}

// States returns the state of org's checks, by check id.
func (s *Service) States(orgID int64) map[int64]State {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int64]State{}
	for id, e := range s.entries {
		if e.state.OrgID == orgID {
			st := e.state
			st.Regions = regionList(e)
			out[id] = st
		}
	}
	return out
}

// AllStates returns every check's state (for the alert engine).
func (s *Service) AllStates() []State {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]State, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, e.state)
	}
	return out
}

// UptimePercent returns the share of [since, now] not covered by incidents.
func UptimePercent(incidents []sqlstore.Incident, since, now time.Time) float64 {
	window := now.Sub(since)
	if window <= 0 {
		return 100
	}
	var down time.Duration
	for _, in := range incidents {
		start, end := in.StartedAt, in.EndedAt
		if end.IsZero() {
			end = now
		}
		start, end = maxTime(start, since), minTime(end, now)
		if end.After(start) {
			down += end.Sub(start)
		}
	}
	return 100 * (1 - float64(down)/float64(window))
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
