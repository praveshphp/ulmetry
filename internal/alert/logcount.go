package alert

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Log-match rules are counted at ingest: every stored batch passes through
// Observe, which bumps per-rule counters in 10-second buckets. Evaluating
// "more than 20 matches in 5 min" is then a sum over 30 buckets, with no
// log search at all.
const (
	bucketSeconds = 10
	bucketCount   = 361 // a little over an hour, the longest window allowed
	maxLogWindow  = time.Hour
)

// LogCounters is safe for concurrent use.
type LogCounters struct {
	mu    sync.Mutex
	rules map[int64]*logRule   // by rule id
	byOrg map[int64][]*logRule // for Observe
	now   func() time.Time
}

type logRule struct {
	orgID  int64
	cfg    string
	filter *logstore.Filter
	counts [bucketCount]int64
	slot   [bucketCount]int64 // which 10 s period each bucket holds
}

// LogRuleConfig is the config of a "log" rule.
type LogRuleConfig struct {
	Text          string `json:"text"`
	Service       string `json:"service,omitempty"`
	Level         string `json:"level,omitempty"`
	HostID        int64  `json:"host_id,omitempty"`
	Threshold     int64  `json:"threshold"`      // fire when count > threshold
	WindowSeconds int    `json:"window_seconds"` // default 300
}

func (c *LogRuleConfig) query() logstore.Query {
	q := logstore.Query{Text: c.Text}
	if c.Service != "" {
		q.Services = []string{c.Service}
	}
	if c.Level != "" {
		q.Levels = []string{c.Level}
	}
	if c.HostID > 0 {
		q.HostIDs = []int64{c.HostID}
	}
	return q
}

func (c *LogRuleConfig) window() time.Duration {
	w := time.Duration(c.WindowSeconds) * time.Second
	if w <= 0 {
		w = 5 * time.Minute
	}
	return min(w, maxLogWindow)
}

// NewLogCounters returns empty counters.
func NewLogCounters() *LogCounters {
	return &LogCounters{rules: map[int64]*logRule{}, byOrg: map[int64][]*logRule{}, now: time.Now}
}

// Sync matches the counters to the current set of log rules: new rules
// start counting, changed ones restart, removed ones are dropped.
func (lc *LogCounters) Sync(rules []sqlstore.Rule) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	keep := map[int64]bool{}
	for _, r := range rules {
		if r.Kind != "log" {
			continue
		}
		keep[r.ID] = true
		if old, ok := lc.rules[r.ID]; ok && old.cfg == r.Config {
			continue
		}
		var cfg LogRuleConfig
		if json.Unmarshal([]byte(r.Config), &cfg) != nil {
			continue
		}
		lc.rules[r.ID] = &logRule{orgID: r.OrgID, cfg: r.Config, filter: logstore.NewFilter(cfg.query())}
	}
	for id := range lc.rules {
		if !keep[id] {
			delete(lc.rules, id)
		}
	}
	lc.byOrg = map[int64][]*logRule{}
	for _, lr := range lc.rules {
		lc.byOrg[lr.orgID] = append(lc.byOrg[lr.orgID], lr)
	}
}

// Observe counts matching records (called from the log store on ingest).
func (lc *LogCounters) Observe(orgID int64, recs []logstore.Record) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	rules := lc.byOrg[orgID]
	if len(rules) == 0 {
		return
	}
	period := lc.now().Unix() / bucketSeconds
	i := period % bucketCount
	for _, lr := range rules {
		var n int64
		for j := range recs {
			if lr.filter.Match(&recs[j]) {
				n++
			}
		}
		if n == 0 {
			continue
		}
		if lr.slot[i] != period { // bucket holds an old period: reuse it
			lr.slot[i], lr.counts[i] = period, 0
		}
		lr.counts[i] += n
	}
}

// Count returns rule's matches in the last window.
func (lc *LogCounters) Count(ruleID int64, window time.Duration) int64 {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lr, ok := lc.rules[ruleID]
	if !ok {
		return 0
	}
	now := lc.now().Unix() / bucketSeconds
	oldest := now - int64(window/time.Second)/bucketSeconds
	var total int64
	for i := range lr.counts {
		if lr.slot[i] > oldest && lr.slot[i] <= now {
			total += lr.counts[i]
		}
	}
	return total
}
