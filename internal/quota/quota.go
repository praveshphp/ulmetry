// Package quota enforces each org's plan limits at ingest, so one noisy
// customer can't slow the others down: metric samples per second, log
// bytes and trace spans per UTC day, and the number of hosts. Data over a
// limit is dropped (the agent is told not to retry it) and counted, and the
// dashboard shows a warning.
//
// Checks run on every ingest request, so they are in-memory only: a map
// lookup under a read lock plus a small per-org mutex. Counters are flushed
// to SQLite (org_usage) about once a minute, so a restart keeps the day's
// totals.
package quota

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Kind is what is being counted.
type Kind int

const (
	Samples  Kind = iota // metric samples
	LogBytes             // log message bytes
	Spans                // trace spans
)

func (k Kind) String() string {
	return [...]string{"metrics", "logs", "traces"}[k]
}

// Error is a refused request: the status to answer with and why.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

// DropHeader is set on a response refusing data over a limit: the agent
// drops that batch instead of keeping it for a retry.
const DropHeader = "Ulm-Drop"

// warnFor is how long the dashboard keeps warning after a drop.
const warnFor = 10 * time.Minute

// Service tracks every org's limits and usage.
type Service struct {
	store *sqlstore.Store
	log   *slog.Logger
	now   func() time.Time

	mu   sync.RWMutex // guards orgs (the map itself; each org has its own lock)
	orgs map[int64]*orgState

	leftMu   sync.Mutex
	leftover []sqlstore.Usage // usage of a finished day, waiting for the next flush
}

type orgState struct {
	mu        sync.Mutex
	limit     sqlstore.OrgLimit
	tokens    float64   // sample bucket: up to SamplesPerSec*60, refilled SamplesPerSec per second
	last      time.Time // last bucket refill
	day       int
	saved     sqlstore.Usage // today's totals already in SQLite
	pending   sqlstore.Usage // today's amounts not flushed yet
	droppedAt [3]time.Time   // last drop per Kind
}

// New creates the service; call Load before serving.
func New(store *sqlstore.Store, log *slog.Logger) *Service {
	return &Service{store: store, log: log, now: time.Now, orgs: make(map[int64]*orgState)}
}

// Load reads every org's plan and today's saved usage.
func (s *Service) Load(ctx context.Context) error {
	if err := s.Reload(ctx); err != nil {
		return err
	}
	day := sqlstore.DayNumber(s.now())
	rows, err := s.store.UsageOn(ctx, day)
	if err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range rows {
		if o := s.orgs[u.OrgID]; o != nil {
			o.mu.Lock()
			o.day, o.saved = day, u
			o.mu.Unlock()
		}
	}
	return nil
}

// Reload refreshes plans and statuses (after a super-admin change, and
// every 30 s from Run).
func (s *Service) Reload(ctx context.Context) error {
	limits, err := s.store.OrgLimits(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[int64]bool, len(limits))
	for _, l := range limits {
		seen[l.OrgID] = true
		o := s.orgs[l.OrgID]
		if o == nil {
			o = &orgState{last: now, day: sqlstore.DayNumber(now)}
			o.tokens = float64(l.Plan.SamplesPerSec) * 60 // start with a full bucket
			s.orgs[l.OrgID] = o
		}
		o.mu.Lock()
		o.limit = l
		o.mu.Unlock()
	}
	for id := range s.orgs {
		if !seen[id] { // deleted org
			delete(s.orgs, id)
		}
	}
	return nil
}

func (s *Service) get(orgID int64) *orgState {
	s.mu.RLock()
	o := s.orgs[orgID]
	s.mu.RUnlock()
	return o
}

// Blocked returns why an org may not send data at all (suspended, trial
// over), or nil.
func (s *Service) Blocked(orgID int64) *Error {
	if s == nil {
		return nil
	}
	o := s.get(orgID)
	if o == nil {
		return nil // unknown org (just created): allowed until the next reload
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.blocked(s.now())
}

func (o *orgState) blocked(now time.Time) *Error {
	if o.limit.Suspended {
		return &Error{http.StatusForbidden, "organisation suspended: data is not accepted"}
	}
	if trialOver(o.limit, now) {
		return &Error{http.StatusForbidden, "free trial has ended: data is not accepted until a plan is chosen"}
	}
	return nil
}

// trialOver: a trial only applies while the org is on a plan that has one,
// so moving an org to a plan without a trial ends the restriction.
func trialOver(l sqlstore.OrgLimit, now time.Time) bool {
	return l.Plan.TrialDays > 0 && !l.TrialEndsAt.IsZero() && now.After(l.TrialEndsAt)
}

// Take records n units of kind for an org, or refuses them when the org is
// blocked or over its limit (the refused amount is counted as dropped).
// A nil Service allows everything.
func (s *Service) Take(orgID int64, kind Kind, n int64) error {
	if s == nil || n <= 0 {
		return nil
	}
	o := s.get(orgID)
	if o == nil {
		return nil
	}
	now := s.now()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rollDay(s, now)
	if e := o.blocked(now); e != nil {
		o.addDropped(kind, n, now)
		return e
	}
	p := o.limit.Plan
	switch kind {
	case Samples:
		if rate := float64(p.SamplesPerSec); rate > 0 {
			o.tokens = min(rate*60, o.tokens+now.Sub(o.last).Seconds()*rate)
			o.last = now
			if o.tokens < float64(n) {
				o.addDropped(kind, n, now)
				return &Error{http.StatusTooManyRequests, fmt.Sprintf("metrics over the plan limit of %d samples/s: data dropped", p.SamplesPerSec)}
			}
			o.tokens -= float64(n)
		}
		o.pending.Samples += n
	case LogBytes:
		if lim := p.LogBytesPerDay; lim > 0 && o.saved.LogBytes+o.pending.LogBytes+n > lim {
			o.addDropped(kind, n, now)
			return &Error{http.StatusTooManyRequests, "daily log volume of the plan reached: logs dropped until midnight UTC"}
		}
		o.pending.LogBytes += n
	case Spans:
		if lim := p.SpansPerDay; lim > 0 && o.saved.Spans+o.pending.Spans+n > lim {
			o.addDropped(kind, n, now)
			return &Error{http.StatusTooManyRequests, "daily trace span limit of the plan reached: spans dropped until midnight UTC"}
		}
		o.pending.Spans += n
	}
	return nil
}

func (o *orgState) addDropped(kind Kind, n int64, now time.Time) {
	switch kind {
	case Samples:
		o.pending.DroppedSamples += n
	case LogBytes:
		o.pending.DroppedLogBytes += n
	case Spans:
		o.pending.DroppedSpans += n
	}
	o.droppedAt[kind] = now
}

// rollDay starts a new day's counters at UTC midnight; the old day's
// unflushed amounts go to the next flush.
func (o *orgState) rollDay(s *Service, now time.Time) {
	day := sqlstore.DayNumber(now)
	if day == o.day {
		return
	}
	if o.pending != (sqlstore.Usage{}) {
		u := o.pending
		u.OrgID, u.Day = o.limit.OrgID, o.day
		s.leftMu.Lock()
		s.leftover = append(s.leftover, u)
		s.leftMu.Unlock()
	}
	o.day, o.saved, o.pending = day, sqlstore.Usage{}, sqlstore.Usage{}
}

// AllowNewHost checks the host limit before a new host is registered;
// count returns how many the org has now.
func (s *Service) AllowNewHost(orgID int64, count func() int) error {
	if s == nil {
		return nil
	}
	o := s.get(orgID)
	if o == nil {
		return nil
	}
	o.mu.Lock()
	max := o.limit.Plan.MaxHosts
	o.mu.Unlock()
	if max > 0 && count() >= max {
		return &Error{http.StatusTooManyRequests, fmt.Sprintf("the plan allows %d hosts: this new host is not accepted", max)}
	}
	return nil
}

// Status is an org's limits and today's usage, for the dashboard.
type Status struct {
	Plan        sqlstore.Plan  `json:"plan"`
	Today       sqlstore.Usage `json:"today"`
	Over        []string       `json:"over"`    // kinds with drops in the last 10 minutes
	Blocked     string         `json:"blocked"` // why no data is accepted ("" = fine)
	TrialEndsAt int64          `json:"trial_ends_at,omitempty"`
}

// Status returns an org's current quota status.
func (s *Service) Status(orgID int64) Status {
	var st Status
	if s == nil {
		return st
	}
	o := s.get(orgID)
	if o == nil {
		return st
	}
	now := s.now()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rollDay(s, now)
	st.Plan = o.limit.Plan
	st.Today = sumUsage(o.saved, o.pending)
	st.Today.Day = o.day
	for k, at := range o.droppedAt {
		if !at.IsZero() && now.Sub(at) < warnFor {
			st.Over = append(st.Over, Kind(k).String())
		}
	}
	if e := o.blocked(now); e != nil {
		st.Blocked = e.Msg
	}
	if l := o.limit; l.Plan.TrialDays > 0 && !l.TrialEndsAt.IsZero() {
		st.TrialEndsAt = l.TrialEndsAt.Unix()
	}
	return st
}

func sumUsage(a, b sqlstore.Usage) sqlstore.Usage {
	return sqlstore.Usage{
		Samples: a.Samples + b.Samples, LogBytes: a.LogBytes + b.LogBytes, Spans: a.Spans + b.Spans,
		DroppedSamples: a.DroppedSamples + b.DroppedSamples, DroppedLogBytes: a.DroppedLogBytes + b.DroppedLogBytes,
		DroppedSpans: a.DroppedSpans + b.DroppedSpans,
	}
}

// Run reloads limits every 30 s and flushes usage every minute until ctx
// ends (with a final flush).
func (s *Service) Run(ctx context.Context) {
	reload := time.NewTicker(30 * time.Second)
	flush := time.NewTicker(time.Minute)
	defer reload.Stop()
	defer flush.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s.Flush(final)
			cancel()
			return
		case <-reload.C:
			if err := s.Reload(ctx); err != nil {
				s.log.Warn("reload quotas", "err", err)
			}
		case <-flush.C:
			s.Flush(ctx)
		}
	}
}

// Flush writes pending usage to SQLite.
func (s *Service) Flush(ctx context.Context) {
	s.leftMu.Lock()
	rows := s.leftover
	s.leftover = nil
	s.leftMu.Unlock()

	type taken struct {
		o *orgState
		u sqlstore.Usage
	}
	var moved []taken
	s.mu.RLock()
	for id, o := range s.orgs {
		o.mu.Lock()
		if o.pending != (sqlstore.Usage{}) {
			u := o.pending
			u.OrgID, u.Day = id, o.day
			rows = append(rows, u)
			moved = append(moved, taken{o, u})
			o.saved = sumUsage(o.saved, o.pending)
			o.pending = sqlstore.Usage{}
		}
		o.mu.Unlock()
	}
	s.mu.RUnlock()
	if err := s.store.AddUsage(ctx, rows); err != nil {
		s.log.Warn("flush usage", "err", err)
		// Put the amounts back so they are written next time.
		for _, t := range moved {
			t.o.mu.Lock()
			if t.o.day == t.u.Day {
				t.o.pending = sumUsage(t.o.pending, t.u)
				t.o.saved = subUsage(t.o.saved, t.u)
			}
			t.o.mu.Unlock()
		}
	}
}

func subUsage(a, b sqlstore.Usage) sqlstore.Usage {
	return sqlstore.Usage{
		Samples: a.Samples - b.Samples, LogBytes: a.LogBytes - b.LogBytes, Spans: a.Spans - b.Spans,
		DroppedSamples: a.DroppedSamples - b.DroppedSamples, DroppedLogBytes: a.DroppedLogBytes - b.DroppedLogBytes,
		DroppedSpans: a.DroppedSpans - b.DroppedSpans,
	}
}

// plan returns an org's effective plan and scrub flags (zero values for an
// unknown org or a nil Service).
func (s *Service) plan(orgID int64) (sqlstore.Plan, int) {
	if s == nil {
		return sqlstore.Plan{}, 0
	}
	o := s.get(orgID)
	if o == nil {
		return sqlstore.Plan{}, 0
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.limit.Plan, o.limit.Scrub
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// MetricRetention returns the org plan's cap on metric retention (0 = none).
func (s *Service) MetricRetention(orgID int64) time.Duration {
	p, _ := s.plan(orgID)
	return days(p.MetricDays)
}

// LogRetention returns the org plan's cap on log retention (0 = none).
func (s *Service) LogRetention(orgID int64) time.Duration {
	p, _ := s.plan(orgID)
	return days(p.LogDays)
}

// TraceRetention returns the org plan's cap on trace retention (0 = none).
func (s *Service) TraceRetention(orgID int64) time.Duration {
	p, _ := s.plan(orgID)
	return days(p.TraceDays)
}

// ScrubFlags returns what to scrub from an org's logs and spans at ingest.
func (s *Service) ScrubFlags(orgID int64) int {
	_, f := s.plan(orgID)
	return f
}
