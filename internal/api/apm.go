package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/query"
)

// APM views are built from the request metrics the agent derives from
// access logs (and, from milestone 5, from traces): all queries below go
// through the normal PromQL engine, scoped to the session's org.

// keySep joins label values into one map key (a NUL can't occur in them).
const keySep = "\x00"

var apmRanges = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour}

func (a *API) registerAPM(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/apm/services", a.requireSession(a.apmServices))
	mux.Handle("GET /api/v1/apm/endpoints", a.requireSession(a.apmEndpoints))
}

// apmParams reads ?range= (default 1h) and ?host=, and returns the window
// string for PromQL plus the extra label matchers.
func apmParams(r *http.Request) (time.Duration, string, []string, error) {
	q := r.URL.Query()
	rng := q.Get("range")
	if rng == "" {
		rng = "1h"
	}
	d, ok := apmRanges[rng]
	if !ok {
		return 0, "", nil, errors.New("range must be 15m, 1h, 6h or 24h")
	}
	var sel []string
	if h := q.Get("host"); h != "" {
		id, err := strconv.ParseInt(h, 10, 64)
		if err != nil {
			return 0, "", nil, errors.New("invalid host")
		}
		sel = append(sel, `host_id="`+strconv.FormatInt(id, 10)+`"`)
	}
	return d, rng, sel, nil
}

// instantBy runs qs and returns values keyed by the given labels joined
// with "\x00".
func (a *API) instantBy(r *http.Request, qs string, keys ...string) (map[string]float64, error) {
	samples, err := a.query.QueryInstant(r.Context(), sessionFrom(r.Context()).OrgID, qs, a.now())
	if err != nil {
		return nil, err
	}
	out := make(map[string]float64, len(samples))
	for _, s := range samples {
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = s.Labels[k]
		}
		out[strings.Join(parts, keySep)] = s.Value
	}
	return out, nil
}

// num makes NaN/Inf JSON-safe (null).
func num(v float64, ok bool) *float64 {
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

type apmRow struct {
	Service         string    `json:"service,omitempty"`
	Source          string    `json:"source,omitempty"` // access_log or trace
	Method          string    `json:"method,omitempty"`
	Route           string    `json:"route,omitempty"`
	RPS             float64   `json:"rps"`
	ErrorRate       *float64  `json:"error_rate"`        // % 5xx
	ClientErrorRate *float64  `json:"client_error_rate"` // % 4xx
	P50Ms           *float64  `json:"p50_ms,omitempty"`
	P95Ms           *float64  `json:"p95_ms"`
	P99Ms           *float64  `json:"p99_ms,omitempty"`
	AvgMs           *float64  `json:"avg_ms"`
	TimeShare       float64   `json:"time_share,omitempty"` // share of the service's total time spent here
	Spark           []float64 `json:"spark,omitempty"`      // requests/s over the range
}

// apmQueries runs the standard set of queries grouped by `by`.
func (a *API) apmQueries(r *http.Request, w string, sel []string, by []string, quantiles []string) (map[string]*apmRow, error) {
	s := strings.Join(sel, ",")
	join := func(extra string) string {
		if s == "" {
			return extra
		}
		if extra == "" {
			return s
		}
		return s + "," + extra
	}
	b := strings.Join(by, ", ")
	q := func(format string, args ...any) string { return fmt.Sprintf(format, args...) }

	total, err := a.instantBy(r, q(`sum by (%s) (rate(http_server_requests_total{%s}[%s]))`, b, join(""), w), by...)
	if err != nil {
		return nil, err
	}
	e5, err := a.instantBy(r, q(`sum by (%s) (rate(http_server_requests_total{%s}[%s]))`, b, join(`status_class="5xx"`), w), by...)
	if err != nil {
		return nil, err
	}
	e4, err := a.instantBy(r, q(`sum by (%s) (rate(http_server_requests_total{%s}[%s]))`, b, join(`status_class="4xx"`), w), by...)
	if err != nil {
		return nil, err
	}
	sum, err := a.instantBy(r, q(`sum by (%s) (rate(http_server_request_duration_seconds_sum{%s}[%s]))`, b, join(""), w), by...)
	if err != nil {
		return nil, err
	}
	cnt, err := a.instantBy(r, q(`sum by (%s) (rate(http_server_request_duration_seconds_count{%s}[%s]))`, b, join(""), w), by...)
	if err != nil {
		return nil, err
	}
	pq := map[string]map[string]float64{}
	for _, qt := range quantiles {
		m, err := a.instantBy(r, q(`1000 * histogram_quantile(%s, sum by (%s, le) (rate(http_server_request_duration_seconds_bucket{%s}[%s])))`, qt, b, join(""), w), by...)
		if err != nil {
			return nil, err
		}
		pq[qt] = m
	}

	rows := map[string]*apmRow{}
	for k, rps := range total {
		if rps <= 0 {
			continue
		}
		row := &apmRow{RPS: rps}
		row.ErrorRate = num(100*e5[k]/rps, true)
		row.ClientErrorRate = num(100*e4[k]/rps, true)
		if c, ok := cnt[k]; ok && c > 0 {
			row.AvgMs = num(1000*sum[k]/c, true)
		}
		for qt, m := range pq {
			v, ok := m[k]
			switch qt {
			case "0.5":
				row.P50Ms = num(v, ok)
			case "0.95":
				row.P95Ms = num(v, ok)
			case "0.99":
				row.P99Ms = num(v, ok)
			}
		}
		rows[k] = row
	}
	return rows, nil
}

func (a *API) apmServices(w http.ResponseWriter, r *http.Request) {
	d, rng, sel, err := apmParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, err := a.apmQueries(r, rng, sel, []string{"service", "source"}, []string{"0.95"})
	if err != nil {
		a.apmError(w, err)
		return
	}
	// Sparklines: requests/s over the range, ~30 points per service.
	end := a.now()
	step := max(d/30, 30*time.Second)
	spark, err := a.query.QueryRange(r.Context(), query.RangeRequest{
		OrgID: sessionFrom(r.Context()).OrgID,
		Query: fmt.Sprintf(`sum by (service, source) (rate(http_server_requests_total{%s}[$window]))`, strings.Join(sel, ",")),
		Start: end.Add(-d), End: end, Step: step,
	})
	if err == nil {
		for _, s := range spark.Series {
			if row, ok := rows[s.Labels["service"]+keySep+s.Labels["source"]]; ok {
				row.Spark = make([]float64, len(s.Values))
				for i, v := range s.Values {
					if math.IsNaN(v) {
						v = 0
					}
					row.Spark[i] = v
				}
			}
		}
	}
	out := make([]*apmRow, 0, len(rows))
	for k, row := range rows {
		row.Service, row.Source, _ = strings.Cut(k, keySep)
		out = append(out, row)
	}
	slices.SortFunc(out, func(x, y *apmRow) int { return cmpFloat(y.RPS, x.RPS) })
	writeJSON(w, http.StatusOK, map[string]any{"services": out, "range": rng})
}

func (a *API) apmEndpoints(w http.ResponseWriter, r *http.Request) {
	_, rng, sel, err := apmParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	svc := r.URL.Query().Get("service")
	if svc == "" || len(svc) > 256 {
		writeError(w, http.StatusBadRequest, "service is required")
		return
	}
	sel = append(sel, "service="+strconv.Quote(svc))
	if src := r.URL.Query().Get("source"); src != "" {
		sel = append(sel, "source="+strconv.Quote(src))
	}
	rows, err := a.apmQueries(r, rng, sel, []string{"method", "route"}, []string{"0.5", "0.95", "0.99"})
	if err != nil {
		a.apmError(w, err)
		return
	}
	// Total time spent per endpoint = calls × average latency; sorting by
	// it puts the endpoints worth optimising first.
	var all float64
	out := make([]*apmRow, 0, len(rows))
	for k, row := range rows {
		method, route, _ := strings.Cut(k, keySep)
		row.Method, row.Route = method, route
		if row.AvgMs != nil {
			all += row.RPS * *row.AvgMs
		}
		out = append(out, row)
	}
	timeOf := func(x *apmRow) float64 {
		if x.AvgMs == nil {
			return 0
		}
		return x.RPS * *x.AvgMs
	}
	for _, row := range out {
		if all > 0 {
			row.TimeShare = timeOf(row) / all
		}
	}
	slices.SortFunc(out, func(x, y *apmRow) int {
		if c := cmpFloat(timeOf(y), timeOf(x)); c != 0 {
			return c
		}
		return cmpFloat(y.RPS, x.RPS)
	})
	if len(out) > 500 {
		out = out[:500]
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": svc, "endpoints": out, "range": rng})
}

func (a *API) apmError(w http.ResponseWriter, err error) {
	if errors.Is(err, query.ErrBadRequest) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.serverError(w, err)
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
