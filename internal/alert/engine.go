package alert

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/query"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

// EvalInterval is how often every rule is evaluated.
const EvalInterval = 30 * time.Second

// Engine evaluates all orgs' rules and drives each alert instance through
// pending → firing → resolved.
type Engine struct {
	store    *sqlstore.Store
	query    *query.Engine
	hosts    *hosts.Registry
	uptime   *uptime.Service
	counters *LogCounters
	notify   *Dispatcher
	log      *slog.Logger
	baseURL  string // dashboard URL for links in notifications ("" = none)
	now      func() time.Time

	mu     sync.Mutex // guards states (Evaluate may be called from tests and Run)
	states map[stateKey]*sqlstore.AlertState
}

type stateKey struct {
	rule     int64
	instance string
}

// NewEngine wires the engine. counters must also be connected to the log
// store (logstore.Manager.OnAppend = counters.Observe).
func NewEngine(store *sqlstore.Store, q *query.Engine, reg *hosts.Registry, up *uptime.Service,
	counters *LogCounters, d *Dispatcher, baseURL string, log *slog.Logger) *Engine {
	return &Engine{store: store, query: q, hosts: reg, uptime: up, counters: counters, notify: d,
		baseURL: baseURL, log: log, now: time.Now, states: map[stateKey]*sqlstore.AlertState{}}
}

// Run loads saved alert states, then evaluates every EvalInterval until
// ctx is cancelled.
func (e *Engine) Run(ctx context.Context) {
	if err := e.load(ctx); err != nil {
		e.log.Error("load alert states", "err", err)
	}
	t := time.NewTicker(EvalInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.Evaluate(ctx)
		}
	}
}

func (e *Engine) load(ctx context.Context) error {
	states, err := e.store.AlertStates(ctx, 0)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range states {
		s := states[i]
		e.states[stateKey{s.RuleID, s.Instance}] = &s
	}
	return nil
}

// Evaluate runs one round over every enabled rule of every org.
func (e *Engine) Evaluate(ctx context.Context) {
	now := e.now()
	rules, err := e.store.EnabledRules(ctx)
	if err != nil {
		e.log.Error("load rules", "err", err)
		return
	}
	e.counters.Sync(rules)
	silences, err := e.store.Silences(ctx, 0, now)
	if err != nil {
		e.log.Warn("load silences", "err", err)
	}
	checkStates := e.uptime.AllStates()

	e.mu.Lock()
	defer e.mu.Unlock()
	active := map[int64]bool{}
	for _, r := range rules {
		active[r.ID] = true
		obs, err := e.observe(ctx, r, checkStates, now)
		if err != nil {
			e.log.Warn("evaluate rule", "rule", r.Name, "org_id", r.OrgID, "err", err)
			continue // keep existing states: a failed query is not "resolved"
		}
		e.apply(ctx, r, obs, silences, now)
	}
	// Rules deleted or disabled: forget their states quietly.
	for k := range e.states {
		if !active[k.rule] {
			delete(e.states, k)
			e.store.DeleteAlertState(ctx, k.rule, k.instance)
		}
	}
}

func (e *Engine) observe(ctx context.Context, r sqlstore.Rule, checks []uptime.State, now time.Time) ([]observation, error) {
	switch r.Kind {
	case "metric":
		return e.observeMetric(ctx, r, now)
	case "host_down":
		return e.observeHostDown(ctx, r, now)
	case "log":
		return e.observeLog(r)
	case "uptime":
		return e.observeUptime(r, checks)
	case "tls":
		return e.observeTLS(r, checks, now)
	case "apm":
		return e.observeAPM(ctx, r, now)
	case "container":
		return e.observeContainer(ctx, r, now)
	}
	return nil, nil
}

// apply moves each instance of rule r through its states. Instances that
// were active but aren't firing (or weren't observed at all) resolve.
func (e *Engine) apply(ctx context.Context, r sqlstore.Rule, obs []observation, silences []sqlstore.Silence, now time.Time) {
	seen := map[string]bool{}
	forDur := time.Duration(r.ForSeconds) * time.Second
	repeat := time.Duration(r.RepeatSeconds) * time.Second
	for _, o := range obs {
		seen[o.instance] = true
		k := stateKey{r.ID, o.instance}
		st, ok := e.states[k]
		switch {
		case !o.firing && !ok:
			// all quiet
		case !o.firing && ok:
			e.resolve(ctx, r, st, o, silences, now)
		case o.firing && !ok:
			st = &sqlstore.AlertState{OrgID: r.OrgID, RuleID: r.ID, Instance: o.instance, State: "pending",
				Since: now, Value: o.value, Summary: o.summary, HostID: o.hostID}
			e.states[k] = st
			if forDur <= 0 {
				e.fire(ctx, r, st, o, silences, now)
			} else {
				e.save(ctx, st)
			}
		case o.firing && st.State == "pending":
			st.Value, st.Summary = o.value, o.summary
			if now.Sub(st.Since) >= forDur {
				e.fire(ctx, r, st, o, silences, now)
			} else {
				e.save(ctx, st)
			}
		case o.firing && st.State == "firing":
			st.Value, st.Summary = o.value, o.summary
			if repeat > 0 && now.Sub(st.LastNotified) >= repeat {
				e.emit(ctx, r, st, "reminder", silences, now)
				st.LastNotified = now
			}
			e.save(ctx, st)
		}
	}
	for k, st := range e.states {
		if k.rule == r.ID && !seen[k.instance] {
			e.resolve(ctx, r, st, observation{instance: k.instance, hostID: st.HostID, value: st.Value,
				summary: st.Summary + " (no longer reported)"}, silences, now)
		}
	}
}

func (e *Engine) fire(ctx context.Context, r sqlstore.Rule, st *sqlstore.AlertState, o observation, silences []sqlstore.Silence, now time.Time) {
	st.State, st.FiredAt, st.LastNotified = "firing", now, now
	e.emit(ctx, r, st, "firing", silences, now)
	e.save(ctx, st)
}

func (e *Engine) resolve(ctx context.Context, r sqlstore.Rule, st *sqlstore.AlertState, o observation, silences []sqlstore.Silence, now time.Time) {
	delete(e.states, stateKey{r.ID, st.Instance})
	e.store.DeleteAlertState(ctx, r.ID, st.Instance)
	if st.State != "firing" {
		return // a pending alert that cleared was never announced
	}
	st.Value, st.Summary = o.value, o.summary
	e.emit(ctx, r, st, "resolved", silences, now)
}

func (e *Engine) save(ctx context.Context, st *sqlstore.AlertState) {
	if err := e.store.UpsertAlertState(ctx, *st); err != nil {
		e.log.Warn("save alert state", "err", err)
	}
}

// emit records a history event and, unless silenced, notifies channels.
func (e *Engine) emit(ctx context.Context, r sqlstore.Rule, st *sqlstore.AlertState, kind string, silences []sqlstore.Silence, now time.Time) {
	silenced := isSilenced(silences, r.OrgID, r.ID, st.HostID, now)
	ev := sqlstore.AlertEvent{OrgID: r.OrgID, RuleID: r.ID, RuleName: r.Name, Severity: r.Severity,
		Instance: st.Instance, Event: kind, At: now, Value: st.Value, Summary: st.Summary, Silenced: silenced}
	id, err := e.store.AddAlertEvent(ctx, ev)
	if err != nil {
		e.log.Warn("record alert event", "err", err)
	}
	e.log.Info("alert "+kind, "org_id", r.OrgID, "rule", r.Name, "instance", st.Instance, "silenced", silenced)
	if silenced {
		return
	}
	url := ""
	if e.baseURL != "" {
		url = e.baseURL + "/alerts"
	}
	e.notify.Notify(r.OrgID, r.ChannelIDs, Event{
		ID: id, OrgID: r.OrgID, RuleID: r.ID, RuleName: r.Name, Severity: r.Severity, Kind: kind,
		Instance: st.Instance, Summary: st.Summary, Value: st.Value, At: now, Since: st.FiredAt, URL: url,
	})
}

func isSilenced(silences []sqlstore.Silence, org, rule, host int64, now time.Time) bool {
	for _, s := range silences {
		if s.OrgID == org && !now.Before(s.StartsAt) && now.Before(s.EndsAt) &&
			(s.RuleID == 0 || s.RuleID == rule) && (s.HostID == 0 || s.HostID == host) {
			return true
		}
	}
	return false
}

// Active returns org's pending and firing alerts.
func (e *Engine) Active(orgID int64) []sqlstore.AlertState {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []sqlstore.AlertState
	for _, s := range e.states {
		if s.OrgID == orgID {
			out = append(out, *s)
		}
	}
	return out
}
