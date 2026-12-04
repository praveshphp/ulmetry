// Package uptime runs the server's uptime checks (HTTP, TCP, ping) on a
// schedule, tracks up/down state and incidents, and writes each result to
// the org's TSDB so response times can be charted.
package uptime

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/version"
)

// Result is the outcome of one probe.
type Result struct {
	OK         bool
	Duration   time.Duration
	Error      string    // why it failed (empty when OK)
	StatusCode int       // HTTP only
	TLSExpiry  time.Time // HTTPS only: leaf certificate NotAfter
}

// Prober runs single checks. Safe for concurrent use.
type Prober struct {
	dialer    *net.Dialer
	tlsConfig *tls.Config // nil = system roots (tests inject their own CA)
}

// errBlocked is returned when a target resolves to a refused address.
var errBlocked = errors.New("target address is private/loopback and private targets are blocked on this server")

// NewProber returns a Prober. With blockPrivate, connections to private,
// loopback, link-local (incl. cloud metadata 169.254.169.254) and
// unspecified addresses are refused at dial time — after DNS resolution,
// so a hostname pointing at 10.0.0.1 is caught too, as are redirects.
func NewProber(blockPrivate bool) *Prober {
	d := &net.Dialer{}
	if blockPrivate {
		// Control runs after the address is resolved, just before connect.
		d.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip := net.ParseIP(host); ip == nil || isBlocked(ip) {
				return errBlocked
			}
			return nil
		}
	}
	return &Prober{dialer: d}
}

func isBlocked(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast()
}

// Probe runs one check with its timeout.
func (p *Prober) Probe(ctx context.Context, c sqlstore.Check) Result {
	timeout := time.Duration(max(c.TimeoutSeconds, 1)) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch c.Kind {
	case "http":
		return p.probeHTTP(ctx, c)
	case "tcp":
		return p.probeTCP(ctx, c.Target)
	case "ping":
		return p.probePing(ctx, c.Target)
	}
	return Result{Error: "unknown check kind " + c.Kind}
}

func (p *Prober) probeTCP(ctx context.Context, target string) Result {
	start := time.Now()
	conn, err := p.dialer.DialContext(ctx, "tcp", target)
	d := time.Since(start)
	if err != nil {
		return Result{Duration: d, Error: cleanErr(err)}
	}
	conn.Close()
	return Result{OK: true, Duration: d}
}

const maxBodyScan = 1 << 20 // keyword search looks at the first 1 MB

func (p *Prober) probeHTTP(ctx context.Context, c sqlstore.Check) Result {
	method := c.HTTPMethod
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Target, nil)
	if err != nil {
		return Result{Error: "invalid URL: " + err.Error()}
	}
	req.Header.Set("User-Agent", "Ulmetry-Uptime/"+version.Version)

	// A fresh transport per probe with keep-alives off: every check pays
	// for DNS + connect + TLS, like a real first visit, and a broken
	// connection pool can't hide an outage.
	tr := &http.Transport{
		DialContext:         p.dialer.DialContext,
		TLSClientConfig:     p.tlsConfig,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	if c.FollowRedirects {
		client.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("more than 5 redirects")
			}
			return nil
		}
	} else {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return Result{Duration: time.Since(start), Error: cleanErr(err)}
	}
	defer resp.Body.Close()
	r := Result{StatusCode: resp.StatusCode}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		r.TLSExpiry = resp.TLS.PeerCertificates[0].NotAfter
	}
	var body []byte
	if c.Keyword != "" {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxBodyScan))
	} else {
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyScan))
	}
	r.Duration = time.Since(start) // includes reading the body

	if !StatusMatches(c.ExpectedStatus, resp.StatusCode) {
		r.Error = fmt.Sprintf("unexpected status %d (expected %s)", resp.StatusCode, c.ExpectedStatus)
		return r
	}
	if c.Keyword != "" && !strings.Contains(string(body), c.Keyword) {
		r.Error = fmt.Sprintf("keyword %q not found in the response", c.Keyword)
		return r
	}
	r.OK = true
	return r
}

// StatusMatches reports whether code is in spec, a list like "200-399" or
// "200,301,302". An empty spec means 200-399.
func StatusMatches(spec string, code int) bool {
	if strings.TrimSpace(spec) == "" {
		spec = "200-399"
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil {
				continue
			}
		}
		if code >= a && code <= b {
			return true
		}
	}
	return false
}

// ValidStatusSpec reports whether spec parses (for API validation).
func ValidStatusSpec(spec string) bool {
	if strings.TrimSpace(spec) == "" {
		return true
	}
	for _, part := range strings.Split(spec, ",") {
		lo, hi, isRange := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil || a < 100 || a > 599 {
			return false
		}
		if isRange {
			b, err := strconv.Atoi(strings.TrimSpace(hi))
			if err != nil || b < a || b > 599 {
				return false
			}
		}
	}
	return true
}

// cleanErr shortens Go's error chains to the useful part for the UI.
func cleanErr(err error) string {
	var de *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, errBlocked):
		return errBlocked.Error()
	case errors.As(err, &de):
		return "DNS lookup failed: " + de.Err
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	}
	msg := err.Error()
	if strings.Contains(msg, "actively refused") || strings.Contains(msg, "connection refused") {
		return "connection refused" // Windows words it differently from Linux
	}
	// "Get \"https://x\": tls: ..." → "tls: ..."
	if i := strings.Index(msg, "\": "); i >= 0 {
		msg = msg[i+3:]
	}
	return msg
}
