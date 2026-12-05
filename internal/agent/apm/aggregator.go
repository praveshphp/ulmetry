package apm

import (
	"strconv"
	"strings"
	"sync"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Buckets are the latency histogram's upper bounds in seconds (+Inf is
// implicit). They match Prometheus defaults closely so quantiles are
// accurate in the 5 ms – 10 s range web requests live in.
var Buckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

var bucketLabels = func() []string {
	out := make([]string, len(Buckets)+1)
	for i, b := range Buckets {
		out[i] = strconv.FormatFloat(b, 'f', -1, 64)
	}
	out[len(Buckets)] = "+Inf"
	return out
}()

// idleAfter: routes not seen for this long stop being sent.
const idleAfter = time.Hour

type routeKey struct {
	service, method, route string
}

// routeStats are cumulative since the agent started (Prometheus-style
// counters; rate() on the server handles agent restarts).
type routeStats struct {
	byClass  [6]uint64 // index = status/100 (1xx..5xx; 0 = unknown)
	buckets  [12]uint64
	sum      float64
	timed    uint64 // requests with a known duration
	lastSeen time.Time
	// Which series have been sent before (bit per status class, plus the
	// histogram). A brand-new series is first sent as 0, so rate() on the
	// server sees its first requests as an increase instead of dropping them.
	sentClass uint8
	sentHist  bool
}

// Aggregator counts requests. Observe is called by the log collector,
// Samples by the metrics loop; a mutex keeps them apart.
type Aggregator struct {
	cfg Config
	now func() time.Time
	// Source is the value of the "source" label (default "access_log";
	// the server uses "trace" for span-derived metrics).
	Source string

	mu       sync.Mutex
	routes   map[routeKey]*routeStats
	perSvc   map[string]int // distinct routes per service, for the cap
	Overflow uint64         // requests folded into (other)
}

// New returns an aggregator with cfg.
func New(cfg Config) *Aggregator {
	if cfg.MaxRoutes <= 0 {
		cfg.MaxRoutes = 300
	}
	return &Aggregator{cfg: cfg, now: time.Now, Source: "access_log", routes: map[routeKey]*routeStats{}, perSvc: map[string]int{}}
}

var knownMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true}

// ObserveEntry counts one log entry if it carries request fields (method,
// path, status, and optionally duration_ms), as access-log lines do.
func (a *Aggregator) ObserveEntry(e *pb.LogEntry) {
	var method, p, status, dur string
	for _, f := range e.Fields {
		switch f.Name {
		case "method":
			method = f.Value
		case "path":
			p = f.Value
		case "status":
			status = f.Value
		case "duration_ms":
			dur = f.Value
		}
	}
	if p == "" || status == "" {
		return
	}
	code, err := strconv.Atoi(status)
	if err != nil {
		return
	}
	ms, err := strconv.ParseFloat(dur, 64)
	a.Observe(e.Service, method, p, code, ms/1000, err == nil && dur != "")
}

// Observe counts one request, normalising its raw URL path to a route.
func (a *Aggregator) Observe(service, method, rawPath string, status int, seconds float64, timed bool) {
	route, ok := a.cfg.Normalize(rawPath)
	if !ok {
		return
	}
	a.ObserveRoute(service, method, route, status, seconds, timed)
}

// ObserveRoute counts one request whose route is already a template (e.g.
// OpenTelemetry's http.route), skipping normalisation.
func (a *Aggregator) ObserveRoute(service, method, route string, status int, seconds float64, timed bool) {
	if route == "" {
		route = "/"
	}
	method = strings.ToUpper(method)
	if !knownMethods[method] {
		method = "OTHER"
	}
	if service == "" {
		service = "web"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	k := routeKey{service, method, route}
	st, ok := a.routes[k]
	if !ok {
		if a.perSvc[service] >= a.cfg.MaxRoutes {
			a.Overflow++
			k.route = routeOther
			st = a.routes[k]
		}
		if st == nil {
			st = &routeStats{}
			a.routes[k] = st
			a.perSvc[service]++
		}
	}
	st.lastSeen = a.now()
	class := status / 100
	if class < 1 || class > 5 {
		class = 0
	}
	st.byClass[class]++
	if timed && seconds >= 0 {
		st.timed++
		st.sum += seconds
		i := len(Buckets) // +Inf
		for j, b := range Buckets {
			if seconds <= b {
				i = j
				break
			}
		}
		st.buckets[i]++
	}
}

var classNames = [6]string{"unknown", "1xx", "2xx", "3xx", "4xx", "5xx"}

// Samples returns the current cumulative counters as samples, and forgets
// routes idle for an hour.
func (a *Aggregator) Samples() []*pb.Sample {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	var out []*pb.Sample
	for k, st := range a.routes {
		if now.Sub(st.lastSeen) > idleAfter {
			delete(a.routes, k)
			a.perSvc[k.service]--
			continue
		}
		base := func(extra ...string) []*pb.Label {
			l := []*pb.Label{{Name: "service", Value: k.service}, {Name: "method", Value: k.method},
				{Name: "route", Value: k.route}, {Name: "source", Value: a.Source}}
			for i := 0; i+1 < len(extra); i += 2 {
				l = append(l, &pb.Label{Name: extra[i], Value: extra[i+1]})
			}
			return l
		}
		for c, n := range st.byClass {
			if n == 0 {
				continue
			}
			v := float64(n)
			if st.sentClass&(1<<c) == 0 { // new series: start it at 0
				v = 0
				st.sentClass |= 1 << c
			}
			out = append(out, &pb.Sample{Name: "http_server_requests_total", Value: v, Labels: base("status_class", classNames[c])})
		}
		if st.timed == 0 {
			continue
		}
		scale := 1.0
		if !st.sentHist { // new histogram: start every series at 0
			scale = 0
			st.sentHist = true
		}
		var cum uint64
		for i, n := range st.buckets {
			cum += n // histogram buckets are cumulative: count of requests ≤ le
			out = append(out, &pb.Sample{Name: "http_server_request_duration_seconds_bucket", Value: scale * float64(cum), Labels: base("le", bucketLabels[i])})
		}
		out = append(out,
			&pb.Sample{Name: "http_server_request_duration_seconds_sum", Value: scale * st.sum, Labels: base()},
			&pb.Sample{Name: "http_server_request_duration_seconds_count", Value: scale * float64(st.timed), Labels: base()})
	}
	return out
}

// Quantile returns the upper bound of the latency bucket holding the q-th
// quantile (e.g. 0.95) of a route's requests so far, in seconds, and
// whether enough requests (≥ 20) were timed to say.
func (a *Aggregator) Quantile(service, method, route string, q float64) (float64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, ok := a.routes[routeKey{service, strings.ToUpper(method), route}]
	if !ok || st.timed < 20 {
		return 0, false
	}
	target := uint64(q * float64(st.timed))
	var cum uint64
	for i, n := range st.buckets {
		cum += n
		if cum >= target {
			if i == len(Buckets) {
				return Buckets[len(Buckets)-1], true // beyond the last bound
			}
			return Buckets[i], true
		}
	}
	return Buckets[len(Buckets)-1], true
}
