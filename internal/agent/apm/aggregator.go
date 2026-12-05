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
}

// Aggregator counts requests. Observe is called by the log collector,
// Samples by the metrics loop; a mutex keeps them apart.
type Aggregator struct {
	cfg Config
	now func() time.Time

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
	return &Aggregator{cfg: cfg, now: time.Now, routes: map[routeKey]*routeStats{}, perSvc: map[string]int{}}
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

// Observe counts one request.
func (a *Aggregator) Observe(service, method, rawPath string, status int, seconds float64, timed bool) {
	route, ok := a.cfg.Normalize(rawPath)
	if !ok {
		return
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
				{Name: "route", Value: k.route}, {Name: "source", Value: "access_log"}}
			for i := 0; i+1 < len(extra); i += 2 {
				l = append(l, &pb.Label{Name: extra[i], Value: extra[i+1]})
			}
			return l
		}
		for c, n := range st.byClass {
			if n > 0 {
				out = append(out, &pb.Sample{Name: "http_server_requests_total", Value: float64(n), Labels: base("status_class", classNames[c])})
			}
		}
		if st.timed == 0 {
			continue
		}
		var cum uint64
		for i, n := range st.buckets {
			cum += n // histogram buckets are cumulative: count of requests ≤ le
			out = append(out, &pb.Sample{Name: "http_server_request_duration_seconds_bucket", Value: float64(cum), Labels: base("le", bucketLabels[i])})
		}
		out = append(out,
			&pb.Sample{Name: "http_server_request_duration_seconds_sum", Value: st.sum, Labels: base()},
			&pb.Sample{Name: "http_server_request_duration_seconds_count", Value: float64(st.timed), Labels: base()})
	}
	return out
}
