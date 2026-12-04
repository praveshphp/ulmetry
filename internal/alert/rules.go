package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

// observation is one rule instance's condition in one evaluation round.
type observation struct {
	instance string // stable identity within the rule
	hostID   int64  // for host silences (0 = not host-specific)
	value    float64
	firing   bool
	summary  string
}

// MetricRuleConfig: compare a metric (averaged over the last minute) per
// series against a threshold. Query, if set, replaces the generated query.
type MetricRuleConfig struct {
	Metric    string            `json:"metric"`
	Op        string            `json:"op"` // > >= < <=
	Threshold float64           `json:"threshold"`
	HostID    int64             `json:"host_id,omitempty"`
	Filter    map[string]string `json:"filter,omitempty"` // extra label filters, e.g. mountpoint=/
	Query     string            `json:"query,omitempty"`
}

// HostDownConfig: no data from a host for Minutes.
type HostDownConfig struct {
	Minutes int     `json:"minutes"`
	HostIDs []int64 `json:"host_ids,omitempty"` // empty = all hosts
}

// UptimeRuleConfig: a check is down (CheckIDs empty = all checks).
type UptimeRuleConfig struct {
	CheckIDs []int64 `json:"check_ids,omitempty"`
}

// TLSRuleConfig: an HTTPS check's certificate expires within Days.
type TLSRuleConfig struct {
	Days     int     `json:"days"`
	CheckIDs []int64 `json:"check_ids,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// ValidateRule checks a rule's kind-specific config (used by the API).
func ValidateRule(r sqlstore.Rule) error {
	if strings.TrimSpace(r.Name) == "" {
		return invalid("name is required")
	}
	if r.Severity != "warning" && r.Severity != "critical" {
		return invalid("severity must be warning or critical")
	}
	if r.ForSeconds < 0 || r.ForSeconds > 86400 || r.RepeatSeconds < 0 || (r.RepeatSeconds > 0 && r.RepeatSeconds < 300) {
		return invalid("for must be 0–86400 s; repeat must be 0 or at least 300 s")
	}
	switch r.Kind {
	case "metric":
		var c MetricRuleConfig
		if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
			return invalid("bad config: %v", err)
		}
		if c.Query == "" && !nameRE.MatchString(c.Metric) {
			return invalid("metric must be a metric name")
		}
		for k := range c.Filter {
			if !nameRE.MatchString(k) {
				return invalid("bad filter label %q", k)
			}
		}
		if !slices.Contains([]string{">", ">=", "<", "<="}, c.Op) {
			return invalid("op must be >, >=, < or <=")
		}
	case "host_down":
		var c HostDownConfig
		if err := json.Unmarshal([]byte(r.Config), &c); err != nil || c.Minutes < 1 || c.Minutes > 1440 {
			return invalid("minutes must be 1–1440")
		}
	case "log":
		var c LogRuleConfig
		if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
			return invalid("bad config: %v", err)
		}
		if c.Threshold < 0 || c.WindowSeconds < 0 || time.Duration(c.WindowSeconds)*time.Second > maxLogWindow {
			return invalid("threshold must be ≥ 0 and window at most 1 hour")
		}
	case "uptime":
		var c UptimeRuleConfig
		if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
			return invalid("bad config: %v", err)
		}
	case "tls":
		var c TLSRuleConfig
		if err := json.Unmarshal([]byte(r.Config), &c); err != nil || c.Days < 1 || c.Days > 365 {
			return invalid("days must be 1–365")
		}
	default:
		return invalid("unknown rule kind %q", r.Kind)
	}
	return nil
}

// metricQuery builds the PromQL for a metric rule.
func metricQuery(c MetricRuleConfig) string {
	if c.Query != "" {
		return c.Query
	}
	var m []string
	if c.HostID > 0 {
		m = append(m, `host_id="`+strconv.FormatInt(c.HostID, 10)+`"`)
	}
	keys := make([]string, 0, len(c.Filter))
	for k := range c.Filter {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		m = append(m, k+"="+strconv.Quote(c.Filter[k]))
	}
	// $window becomes 60 s: each point averages the last minute, so one
	// noisy sample doesn't trigger an alert.
	return fmt.Sprintf("avg_over_time(%s{%s}[$window])", c.Metric, strings.Join(m, ","))
}

func compare(v float64, op string, t float64) bool {
	switch op {
	case ">":
		return v > t
	case ">=":
		return v >= t
	case "<":
		return v < t
	case "<=":
		return v <= t
	}
	return false
}

func (e *Engine) observeMetric(ctx context.Context, r sqlstore.Rule, now time.Time) ([]observation, error) {
	var c MetricRuleConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	samples, err := e.query.QueryInstant(ctx, r.OrgID, metricQuery(c), now)
	if err != nil {
		return nil, err
	}
	out := make([]observation, 0, len(samples))
	for _, s := range samples {
		if math.IsNaN(s.Value) {
			continue
		}
		hostID, _ := strconv.ParseInt(s.Labels["host_id"], 10, 64)
		name := c.Metric
		if name == "" {
			name = s.Labels["__name__"]
		}
		out = append(out, observation{
			instance: instanceKey(s.Labels),
			hostID:   hostID,
			value:    s.Value,
			firing:   compare(s.Value, c.Op, c.Threshold),
			summary:  fmt.Sprintf("%s: %s is %s (threshold %s %s)", describeSeries(s.Labels), prettyName(name), formatValue(name, s.Value), c.Op, formatValue(name, c.Threshold)),
		})
	}
	return out, nil
}

// instanceKey is a stable, sorted label string without the metric name.
func instanceKey(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + strconv.Quote(l[k])
	}
	return strings.Join(parts, ",")
}

// describeSeries names a series for humans: "web1 /var" or "web1 eth0".
func describeSeries(l map[string]string) string {
	parts := []string{}
	if h := l["host"]; h != "" {
		parts = append(parts, h)
	}
	for _, k := range []string{"mountpoint", "device", "interface", "mode", "check"} {
		if v := l[k]; v != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) == 0 {
		return instanceKey(l)
	}
	return strings.Join(parts, " ")
}

func prettyName(metric string) string {
	n := strings.TrimPrefix(metric, "system_")
	return strings.ReplaceAll(n, "_", " ")
}

func formatValue(metric string, v float64) string {
	switch {
	case strings.HasSuffix(metric, "_percent"):
		return strconv.FormatFloat(v, 'f', 1, 64) + "%"
	case strings.HasSuffix(metric, "_bytes") || strings.HasSuffix(metric, "_bytes_per_second"):
		units := []string{"B", "KB", "MB", "GB", "TB"}
		i := 0
		for math.Abs(v) >= 1000 && i < len(units)-1 {
			v /= 1000
			i++
		}
		s := strconv.FormatFloat(v, 'f', 1, 64) + " " + units[i]
		if strings.HasSuffix(metric, "_per_second") {
			s += "/s"
		}
		return s
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

func (e *Engine) observeHostDown(ctx context.Context, r sqlstore.Rule, now time.Time) ([]observation, error) {
	var c HostDownConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	list, err := e.store.ListHosts(ctx, r.OrgID)
	if err != nil {
		return nil, err
	}
	live := e.hosts.ForOrg(r.OrgID)
	limit := time.Duration(max(c.Minutes, 1)) * time.Minute
	var out []observation
	for _, h := range list {
		if len(c.HostIDs) > 0 && !slices.Contains(c.HostIDs, h.ID) {
			continue
		}
		last := h.LastSeenAt
		if l, ok := live[h.ID]; ok && l.LastSeen.After(last) {
			last = l.LastSeen
		}
		silent := now.Sub(last)
		out = append(out, observation{
			instance: "host_id=" + strconv.FormatInt(h.ID, 10),
			hostID:   h.ID,
			value:    silent.Seconds(),
			firing:   silent > limit,
			summary:  fmt.Sprintf("%s has not reported for %s", h.Hostname, silent.Round(time.Second)),
		})
	}
	return out, nil
}

func (e *Engine) observeLog(r sqlstore.Rule) ([]observation, error) {
	var c LogRuleConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	n := e.counters.Count(r.ID, c.window())
	what := "matching log lines"
	switch {
	case strings.HasPrefix(c.Text, `"`): // already a quoted phrase
		what = "log lines matching " + c.Text
	case c.Text != "":
		what = "log lines matching “" + c.Text + "”"
	}
	return []observation{{
		instance: "count",
		hostID:   c.HostID,
		value:    float64(n),
		firing:   n > c.Threshold,
		summary:  fmt.Sprintf("%d %s in the last %s (threshold %d)", n, what, c.window(), c.Threshold),
	}}, nil
}

func (e *Engine) observeUptime(r sqlstore.Rule, states []uptime.State) ([]observation, error) {
	var c UptimeRuleConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	var out []observation
	for _, s := range states {
		if s.OrgID != r.OrgID || (len(c.CheckIDs) > 0 && !slices.Contains(c.CheckIDs, s.CheckID)) || s.Status == uptime.StatusUnknown {
			continue
		}
		summary := fmt.Sprintf("%s (%s) is up", s.Name, s.Target)
		if s.Status == uptime.StatusDown {
			summary = fmt.Sprintf("%s (%s) is DOWN: %s", s.Name, s.Target, s.LastError)
		}
		out = append(out, observation{
			instance: "check_id=" + strconv.FormatInt(s.CheckID, 10),
			value:    float64(s.ConsecutiveFailures),
			firing:   s.Status == uptime.StatusDown,
			summary:  summary,
		})
	}
	return out, nil
}

func (e *Engine) observeTLS(r sqlstore.Rule, states []uptime.State, now time.Time) ([]observation, error) {
	var c TLSRuleConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	var out []observation
	for _, s := range states {
		if s.OrgID != r.OrgID || s.TLSExpiry.IsZero() || (len(c.CheckIDs) > 0 && !slices.Contains(c.CheckIDs, s.CheckID)) {
			continue
		}
		days := s.TLSExpiry.Sub(now).Hours() / 24
		out = append(out, observation{
			instance: "check_id=" + strconv.FormatInt(s.CheckID, 10),
			value:    days,
			firing:   days < float64(c.Days),
			summary:  fmt.Sprintf("TLS certificate of %s expires in %.0f days (%s)", s.Target, math.Floor(days), s.TLSExpiry.UTC().Format("2006-01-02")),
		})
	}
	return out, nil
}
