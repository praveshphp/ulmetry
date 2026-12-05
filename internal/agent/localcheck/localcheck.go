// Package localcheck runs TCP and HTTP checks from the agent's own host,
// for services the server can't reach (e.g. MySQL bound to 127.0.0.1).
package localcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Check is one `checks:` entry of the agent config.
type Check struct {
	Name           string        `yaml:"name"`
	Type           string        `yaml:"type"`   // tcp or http
	Target         string        `yaml:"target"` // host:port, or a URL
	Interval       time.Duration `yaml:"interval"`
	Timeout        time.Duration `yaml:"timeout"`
	ExpectedStatus string        `yaml:"expected_status"` // http: e.g. "200-399" (default)
	Keyword        string        `yaml:"keyword"`         // http: body must contain
}

// Validate fills defaults and checks the fields.
func (c *Check) Validate() error {
	if c.Name == "" || c.Target == "" {
		return errors.New("checks need a name and a target")
	}
	if c.Interval <= 0 {
		c.Interval = 30 * time.Second
	}
	if c.Interval < 10*time.Second {
		return fmt.Errorf("check %q: interval must be at least 10s", c.Name)
	}
	if c.Timeout <= 0 || c.Timeout >= c.Interval {
		c.Timeout = min(5*time.Second, c.Interval/2)
	}
	switch c.Type {
	case "tcp":
		if _, _, err := net.SplitHostPort(c.Target); err != nil {
			return fmt.Errorf("check %q: tcp target must be host:port", c.Name)
		}
	case "http":
		if !strings.HasPrefix(c.Target, "http://") && !strings.HasPrefix(c.Target, "https://") {
			return fmt.Errorf("check %q: http target must be a URL", c.Name)
		}
	default:
		return fmt.Errorf("check %q: type must be tcp or http", c.Name)
	}
	return nil
}

// Runner runs every check on its own schedule (one goroutine each) and
// keeps the results until the metrics loop collects them.
type Runner struct {
	checks []Check
	client *http.Client

	mu      sync.Mutex
	results []*pb.LocalCheckResult
}

// NewRunner returns a runner for validated checks.
func NewRunner(checks []Check) *Runner {
	tr := &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second}
	return &Runner{checks: checks, client: &http.Client{Transport: tr,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		}}}
}

// Run starts the checks and blocks until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, c := range r.checks {
		wg.Add(1)
		go func(c Check) { // each check runs in its own goroutine
			defer wg.Done()
			t := time.NewTicker(c.Interval)
			defer t.Stop()
			for {
				r.record(r.probe(ctx, c))
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}(c)
	}
	wg.Wait()
}

func (r *Runner) record(res *pb.LocalCheckResult) {
	r.mu.Lock()
	r.results = append(r.results, res)
	if len(r.results) > 1000 { // nobody collecting: keep the newest
		r.results = r.results[len(r.results)-1000:]
	}
	r.mu.Unlock()
}

// Take returns the results since the last call, and their samples.
func (r *Runner) Take() ([]*pb.LocalCheckResult, []*pb.Sample) {
	r.mu.Lock()
	res := r.results
	r.results = nil
	r.mu.Unlock()
	// Only the newest result per check becomes samples (one per batch).
	latest := map[string]*pb.LocalCheckResult{}
	for _, x := range res {
		latest[x.Name] = x
	}
	var samples []*pb.Sample
	for name, x := range latest {
		up := 0.0
		if x.Ok {
			up = 1
		}
		lbl := []*pb.Label{{Name: "check", Value: name}}
		samples = append(samples,
			&pb.Sample{Name: "agent_check_up", Value: up, Labels: lbl},
			&pb.Sample{Name: "agent_check_response_seconds", Value: x.DurationMs / 1000, Labels: lbl})
	}
	return res, samples
}

func (r *Runner) probe(ctx context.Context, c Check) *pb.LocalCheckResult {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	res := &pb.LocalCheckResult{Name: c.Name, Kind: c.Type, Target: c.Target, AtUnixMs: time.Now().UnixMilli()}
	start := time.Now()
	var err error
	switch c.Type {
	case "tcp":
		var d net.Dialer
		var conn net.Conn
		if conn, err = d.DialContext(ctx, "tcp", c.Target); err == nil {
			conn.Close()
		}
	case "http":
		err = r.probeHTTP(ctx, c)
	}
	res.DurationMs = float64(time.Since(start).Microseconds()) / 1000
	if err != nil {
		res.Error = shortErr(err)
	} else {
		res.Ok = true
	}
	return res
}

func (r *Runner) probeHTTP(ctx context.Context, c Check) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Ulmetry-Agent-Check")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if !statusOK(c.ExpectedStatus, resp.StatusCode) {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	if c.Keyword != "" && !strings.Contains(string(body), c.Keyword) {
		return fmt.Errorf("keyword %q not found", c.Keyword)
	}
	return nil
}

func statusOK(spec string, code int) bool {
	if spec == "" {
		spec = "200-399"
	}
	for _, part := range strings.Split(spec, ",") {
		lo, hi, isRange := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			b, _ = strconv.Atoi(hi)
		}
		if code >= a && code <= b {
			return true
		}
	}
	return false
}

func shortErr(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case strings.Contains(err.Error(), "refused"):
		return "connection refused"
	}
	return err.Error()
}
