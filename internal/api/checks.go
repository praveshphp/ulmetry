package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

const maxChecksPerOrg = 1000

func (a *API) registerChecks(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/checks", a.requireSession(a.listChecks))
	mux.Handle("POST /api/v1/checks", a.requireWrite(a.createCheck))
	mux.Handle("POST /api/v1/checks/test", a.requireWrite(a.testCheck))
	mux.Handle("GET /api/v1/checks/{id}", a.requireSession(a.getCheck))
	mux.Handle("PUT /api/v1/checks/{id}", a.requireWrite(a.updateCheck))
	mux.Handle("DELETE /api/v1/checks/{id}", a.requireWrite(a.deleteCheck))
}

func parseID(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }

// checkInput is the editable part of a check.
type checkInput struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	IntervalSeconds int    `json:"interval_seconds"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	HTTPMethod      string `json:"http_method"`
	ExpectedStatus  string `json:"expected_status"`
	Keyword         string `json:"keyword"`
	FollowRedirects bool   `json:"follow_redirects"`
	FailuresToAlert int    `json:"failures_to_alert"`
	Public          bool   `json:"public"`
	Enabled         bool   `json:"enabled"`
}

// toCheck validates in and fills defaults.
func (in checkInput) toCheck(orgID int64) (sqlstore.Check, string) {
	c := sqlstore.Check{OrgID: orgID, Name: strings.TrimSpace(in.Name), Kind: in.Kind, Target: strings.TrimSpace(in.Target),
		IntervalSeconds: in.IntervalSeconds, TimeoutSeconds: in.TimeoutSeconds, HTTPMethod: strings.ToUpper(in.HTTPMethod),
		ExpectedStatus: strings.TrimSpace(in.ExpectedStatus), Keyword: in.Keyword, FollowRedirects: in.FollowRedirects,
		FailuresToAlert: in.FailuresToAlert, Public: in.Public, Enabled: in.Enabled}
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 60
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 10
	}
	if c.FailuresToAlert == 0 {
		c.FailuresToAlert = 2
	}
	if c.HTTPMethod == "" {
		c.HTTPMethod = "GET"
	}
	if c.ExpectedStatus == "" {
		c.ExpectedStatus = "200-399"
	}
	switch {
	case c.Name == "" || len(c.Name) > 100:
		return c, "name must be 1–100 characters"
	case c.IntervalSeconds < 30 || c.IntervalSeconds > 300:
		return c, "interval must be 30–300 seconds"
	case c.TimeoutSeconds < 1 || c.TimeoutSeconds > 30 || c.TimeoutSeconds >= c.IntervalSeconds:
		return c, "timeout must be 1–30 seconds and shorter than the interval"
	case c.FailuresToAlert < 1 || c.FailuresToAlert > 10:
		return c, "failures before down must be 1–10"
	case len(c.Keyword) > 200:
		return c, "keyword is too long"
	}
	switch c.Kind {
	case "http":
		u, err := url.Parse(c.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, "HTTP checks need a full URL, e.g. https://example.com/health"
		}
		if c.HTTPMethod != "GET" && c.HTTPMethod != "HEAD" {
			return c, "method must be GET or HEAD"
		}
		if !uptime.ValidStatusSpec(c.ExpectedStatus) {
			return c, `expected status must look like "200-399" or "200,301"`
		}
	case "tcp":
		host, port, err := net.SplitHostPort(c.Target)
		if p, perr := strconv.Atoi(port); err != nil || host == "" || perr != nil || p < 1 || p > 65535 {
			return c, "TCP checks need host:port, e.g. db.example.com:3306"
		}
	case "ping":
		if c.Target == "" || strings.ContainsAny(c.Target, "/: ") {
			return c, "ping checks need a host name or IP address"
		}
	default:
		return c, "kind must be http, tcp or ping"
	}
	return c, ""
}

type checkJSON struct {
	ID              int64      `json:"id"`
	Name            string     `json:"name"`
	Kind            string     `json:"kind"`
	Target          string     `json:"target"`
	IntervalSeconds int        `json:"interval_seconds"`
	TimeoutSeconds  int        `json:"timeout_seconds"`
	HTTPMethod      string     `json:"http_method"`
	ExpectedStatus  string     `json:"expected_status"`
	Keyword         string     `json:"keyword"`
	FollowRedirects bool       `json:"follow_redirects"`
	FailuresToAlert int        `json:"failures_to_alert"`
	Public          bool       `json:"public"`
	Enabled         bool       `json:"enabled"`
	Status          string     `json:"status"` // up, down, unknown, paused
	LastAt          *time.Time `json:"last_at"`
	LastDurationMs  float64    `json:"last_duration_ms"`
	LastError       string     `json:"last_error"`
	StatusCode      int        `json:"status_code"`
	TLSExpiry       *time.Time `json:"tls_expiry"`
	DownSince       *time.Time `json:"down_since"`
	Uptime24h       float64    `json:"uptime_24h"`
	Uptime30d       float64    `json:"uptime_30d"`
	// Regions: the latest result from each region (this server and remote
	// probes). Only set when probes in other regions report.
	Regions []uptime.RegionResult `json:"regions,omitempty"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (a *API) toCheckJSON(ctx context.Context, c sqlstore.Check, st uptime.State, haveState bool) checkJSON {
	j := checkJSON{ID: c.ID, Name: c.Name, Kind: c.Kind, Target: c.Target, IntervalSeconds: c.IntervalSeconds,
		TimeoutSeconds: c.TimeoutSeconds, HTTPMethod: c.HTTPMethod, ExpectedStatus: c.ExpectedStatus, Keyword: c.Keyword,
		FollowRedirects: c.FollowRedirects, FailuresToAlert: c.FailuresToAlert, Public: c.Public, Enabled: c.Enabled,
		Status: uptime.StatusUnknown, Uptime24h: 100, Uptime30d: 100}
	if !c.Enabled {
		j.Status = "paused"
	}
	if haveState {
		if c.Enabled {
			j.Status = st.Status
		}
		j.LastAt, j.LastError, j.StatusCode = timePtr(st.LastAt), st.LastError, st.StatusCode
		j.LastDurationMs = float64(st.LastDuration.Microseconds()) / 1000
		j.TLSExpiry, j.DownSince = timePtr(st.TLSExpiry), timePtr(st.DownSince)
		if len(st.Regions) > 1 {
			j.Regions = st.Regions
		}
	}
	now := a.now()
	if inc, err := a.store.IncidentsSince(ctx, c.OrgID, c.ID, now.Add(-30*24*time.Hour)); err == nil {
		// Measure from creation if the check is younger than the window.
		j.Uptime24h = uptime.UptimePercent(inc, latest(now.Add(-24*time.Hour), c.CreatedAt), now)
		j.Uptime30d = uptime.UptimePercent(inc, latest(now.Add(-30*24*time.Hour), c.CreatedAt), now)
	}
	return j
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (a *API) listChecks(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	list, err := a.store.ListChecks(r.Context(), org)
	if err != nil {
		a.serverError(w, err)
		return
	}
	states := a.Uptime.States(org)
	out := make([]checkJSON, 0, len(list))
	for _, c := range list {
		st, ok := states[c.ID]
		out = append(out, a.toCheckJSON(r.Context(), c, st, ok))
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": out})
}

func (a *API) getCheck(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := a.store.GetCheck(r.Context(), org, id)
	if err != nil {
		a.notFoundOr(w, err, "check")
		return
	}
	st, have := a.Uptime.States(org)[id]
	inc, err := a.store.ListIncidents(r.Context(), org, id, 50)
	if err != nil {
		a.serverError(w, err)
		return
	}
	type incidentJSON struct {
		ID        int64      `json:"id"`
		StartedAt time.Time  `json:"started_at"`
		EndedAt   *time.Time `json:"ended_at"`
		Error     string     `json:"error"`
	}
	incs := make([]incidentJSON, 0, len(inc))
	for _, in := range inc {
		incs = append(incs, incidentJSON{in.ID, in.StartedAt, timePtr(in.EndedAt), in.Error})
	}
	writeJSON(w, http.StatusOK, map[string]any{"check": a.toCheckJSON(r.Context(), c, st, have), "incidents": incs})
}

func (a *API) createCheck(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	in := checkInput{Enabled: true, FollowRedirects: true}
	if !decodeJSON(w, r, &in) {
		return
	}
	c, msg := in.toCheck(org)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if msg := a.checkPlan(org, c.IntervalSeconds); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	limit := maxChecksPerOrg
	if p := a.Quota.Status(org).Plan; p.MaxChecks > 0 && p.MaxChecks < limit {
		limit = p.MaxChecks
	}
	if list, err := a.store.ListChecks(r.Context(), org); err == nil && len(list) >= limit {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("check limit reached (%d on your plan)", limit))
		return
	}
	c, err := a.store.CreateCheck(r.Context(), c)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.Uptime.Reload()
	writeJSON(w, http.StatusCreated, a.toCheckJSON(r.Context(), c, uptime.State{}, false))
}

func (a *API) updateCheck(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in checkInput
	if !decodeJSON(w, r, &in) {
		return
	}
	c, msg := in.toCheck(org)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if msg := a.checkPlan(org, c.IntervalSeconds); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	c.ID = id
	if err := a.store.UpdateCheck(r.Context(), c); err != nil {
		a.notFoundOr(w, err, "check")
		return
	}
	a.Uptime.Reload()
	c, _ = a.store.GetCheck(r.Context(), org, id)
	st, have := a.Uptime.States(org)[id]
	writeJSON(w, http.StatusOK, a.toCheckJSON(r.Context(), c, st, have))
}

func (a *API) deleteCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteCheck(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil {
		a.notFoundOr(w, err, "check")
		return
	}
	a.Uptime.Reload()
	w.WriteHeader(http.StatusNoContent)
}

// testCheck runs a check configuration once without saving it.
func (a *API) testCheck(w http.ResponseWriter, r *http.Request) {
	in := checkInput{Enabled: true, FollowRedirects: true}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Name == "" {
		in.Name = "test"
	}
	c, msg := in.toCheck(sessionFrom(r.Context()).OrgID)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	res := a.Prober.Probe(r.Context(), c)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": res.OK, "error": res.Error, "status_code": res.StatusCode,
		"duration_ms": float64(res.Duration.Microseconds()) / 1000, "tls_expiry": timePtr(res.TLSExpiry),
	})
}

// checkPlan applies the shortest allowed check interval: the server's
// (SaaS mode) or the org's plan, whichever is longer.
func (a *API) checkPlan(org int64, interval int) string {
	min := a.MinCheckSeconds
	if p := a.Quota.Status(org).Plan; p.MinCheckSeconds > min {
		min = p.MinCheckSeconds
	}
	if min > 0 && interval < min {
		return fmt.Sprintf("checks can run at most every %d seconds on this plan", min)
	}
	return ""
}
