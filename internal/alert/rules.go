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
	case "apm":
		return validateAPM(r.Config)
	case "container":
		return validateContainer(r.Config)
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

// APMRuleConfig: request metrics (from access logs now, traces in M5) per
// service — or per endpoint when Route is set.
type APMRuleConfig struct {
	Service       string  `json:"service,omitempty"`
	Source        string  `json:"source,omitempty"` // access_log or trace (empty = both)
	Route         string  `json:"route,omitempty"`
	Method        string  `json:"method,omitempty"`
	Metric        string  `json:"metric"` // error_rate (% of 5xx), p50, p95, p99 (ms), rps
	Op            string  `json:"op"`
	Threshold     float64 `json:"threshold"`
	MinRPS        float64 `json:"min_rps,omitempty"`        // ignore groups quieter than this (default 0.05)
	WindowMinutes int     `json:"window_minutes,omitempty"` // default 5
}

// ContainerRuleConfig: restarts within a window, unhealthy, or not running.
type ContainerRuleConfig struct {
	Metric        string  `json:"metric"` // restarts, unhealthy, not_running
	Threshold     float64 `json:"threshold,omitempty"`
	WindowMinutes int     `json:"window_minutes,omitempty"` // restarts: default 10
	Container     string  `json:"container,omitempty"`      // name filter (exact)
	HostID        int64   `json:"host_id,omitempty"`
}

func validateAPM(cfg string) error {
	var c APMRuleConfig
	if err := json.Unmarshal([]byte(cfg), &c); err != nil {
		return invalid("bad config: %v", err)
	}
	if !slices.Contains([]string{"error_rate", "p50", "p95", "p99", "rps"}, c.Metric) {
		return invalid("metric must be error_rate, p50, p95, p99 or rps")
	}
	if !slices.Contains([]string{">", ">=", "<", "<="}, c.Op) {
		return invalid("op must be >, >=, < or <=")
	}
	if c.WindowMinutes < 0 || c.WindowMinutes > 60 || c.MinRPS < 0 {
		return invalid("window must be 1–60 minutes and min_rps ≥ 0")
	}
	return nil
}

func validateContainer(cfg string) error {
	var c ContainerRuleConfig
	if err := json.Unmarshal([]byte(cfg), &c); err != nil {
		return invalid("bad config: %v", err)
	}
	if !slices.Contains([]string{"restarts", "unhealthy", "not_running"}, c.Metric) {
		return invalid("metric must be restarts, unhealthy or not_running")
	}
	if c.WindowMinutes < 0 || c.WindowMinutes > 1440 {
		return invalid("window must be at most 1440 minutes")
	}
	return nil
}

// matchers builds a PromQL label selector body from label → value pairs
// (values quoted safely), skipping empty values.
func matchers(kv ...string) string {
	var m []string
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			m = append(m, kv[i]+"="+strconv.Quote(kv[i+1]))
		}
	}
	return strings.Join(m, ",")
}

// apmQuery builds the instant query for an APM rule. Groups (by service,
// or by service+method+route when a route is given) with less traffic
// than min_rps are dropped by the "and" filter, so a quiet endpoint with
// one failed request can't fire an error-rate alert.
func apmQuery(c APMRuleConfig) string {
	w := strconv.Itoa(max(c.WindowMinutes, 1)) + "m"
	if c.WindowMinutes == 0 {
		w = "5m"
	}
	sel := matchers("service", c.Service, "route", c.Route, "method", c.Method, "source", c.Source)
	by := "service"
	if c.Route != "" {
		by = "service, method, route"
	}
	sel5 := sel
	if sel5 != "" {
		sel5 += ","
	}
	sel5 += `status_class="5xx"`
	total := fmt.Sprintf("sum by (%s) (rate(http_server_requests_total{%s}[%s]))", by, sel, w)
	var expr string
	switch c.Metric {
	case "rps":
		expr = total
	case "error_rate":
		// "or … * 0" makes groups without any 5xx report 0% instead of
		// vanishing (so a resolved alert says 0%, not "no data").
		errs := fmt.Sprintf("sum by (%s) (rate(http_server_requests_total{%s}[%s]))", by, sel5, w)
		expr = fmt.Sprintf("100 * (%s or on (%s) (%s * 0)) / %s", errs, by, total, total)
	default: // p50, p95, p99 in milliseconds
		q := map[string]string{"p50": "0.5", "p95": "0.95", "p99": "0.99"}[c.Metric]
		expr = fmt.Sprintf("1000 * histogram_quantile(%s, sum by (%s, le) (rate(http_server_request_duration_seconds_bucket{%s}[%s])))", q, by, sel, w)
	}
	minRPS := c.MinRPS
	if minRPS == 0 {
		minRPS = 0.05
	}
	return fmt.Sprintf("(%s) and on (%s) (%s >= %s)", expr, by, total, strconv.FormatFloat(minRPS, 'f', -1, 64))
}

func (e *Engine) observeAPM(ctx context.Context, r sqlstore.Rule, now time.Time) ([]observation, error) {
	var c APMRuleConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	samples, err := e.query.QueryInstant(ctx, r.OrgID, apmQuery(c), now)
	if err != nil {
		return nil, err
	}
	unit, label := "", map[string]string{"error_rate": "error rate", "rps": "requests/s", "p50": "p50 latency", "p95": "p95 latency", "p99": "p99 latency"}[c.Metric]
	switch c.Metric {
	case "error_rate":
		unit = "%"
	case "p50", "p95", "p99":
		unit = " ms"
	}
	var out []observation
	for _, s := range samples {
		if math.IsNaN(s.Value) {
			continue
		}
		what := s.Labels["service"]
		if s.Labels["route"] != "" {
			what += " " + s.Labels["method"] + " " + s.Labels["route"]
		}
		out = append(out, observation{
			instance: instanceKey(s.Labels),
			value:    s.Value,
			firing:   compare(s.Value, c.Op, c.Threshold),
			summary: fmt.Sprintf("%s: %s is %s%s (threshold %s %s%s)", what, label,
				strconv.FormatFloat(s.Value, 'f', 1, 64), unit, c.Op, strconv.FormatFloat(c.Threshold, 'f', -1, 64), unit),
		})
	}
	return out, nil
}

func containerQuery(c ContainerRuleConfig) string {
	host := ""
	if c.HostID > 0 {
		host = strconv.FormatInt(c.HostID, 10)
	}
	sel := matchers("host_id", host, "container", c.Container)
	switch c.Metric {
	case "restarts":
		w := max(c.WindowMinutes, 1)
		if c.WindowMinutes == 0 {
			w = 10
		}
		return fmt.Sprintf("increase(container_restarts_total{%s}[%dm])", sel, w)
	case "unhealthy":
		return fmt.Sprintf("max_over_time(container_unhealthy{%s}[2m])", sel)
	}
	return fmt.Sprintf("1 - min_over_time(container_up{%s}[2m])", sel) // not_running: 1 = stopped
}

func (e *Engine) observeContainer(ctx context.Context, r sqlstore.Rule, now time.Time) ([]observation, error) {
	var c ContainerRuleConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return nil, err
	}
	samples, err := e.query.QueryInstant(ctx, r.OrgID, containerQuery(c), now)
	if err != nil {
		return nil, err
	}
	var out []observation
	for _, s := range samples {
		if math.IsNaN(s.Value) {
			continue
		}
		hostID, _ := strconv.ParseInt(s.Labels["host_id"], 10, 64)
		name := s.Labels["container"] + " on " + s.Labels["host"]
		o := observation{instance: instanceKey(s.Labels), hostID: hostID, value: s.Value}
		switch c.Metric {
		case "restarts":
			th := c.Threshold
			if th == 0 {
				th = 3
			}
			w := c.WindowMinutes
			if w == 0 {
				w = 10
			}
			// increase() extrapolates; round so "4 restarts" reads naturally.
			o.firing = math.Round(s.Value) > th
			o.summary = fmt.Sprintf("container %s restarted %.0f times in %d min (threshold %.0f)", name, math.Round(s.Value), w, th)
		case "unhealthy":
			o.firing = s.Value >= 1
			o.summary = fmt.Sprintf("container %s health check is failing", name)
			if !o.firing {
				o.summary = fmt.Sprintf("container %s is healthy", name)
			}
		default:
			o.firing = s.Value >= 1
			o.summary = fmt.Sprintf("container %s is not running", name)
			if !o.firing {
				o.summary = fmt.Sprintf("container %s is running", name)
			}
		}
		out = append(out, o)
	}
	return out, nil
}
