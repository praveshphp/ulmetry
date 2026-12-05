package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

func (a *API) registerTraces(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/traces/search", a.requireSession(a.tracesSearch))
	mux.Handle("GET /api/v1/traces/{id}", a.requireSession(a.traceGet))
}

type traceSummaryJSON struct {
	TraceID    string  `json:"trace_id"`
	Start      float64 `json:"start"` // Unix ms
	DurationMs float64 `json:"duration_ms"`
	Service    string  `json:"service"`
	Name       string  `json:"name"`
	Route      string  `json:"route"`
	Method     string  `json:"method"`
	HTTPStatus int     `json:"http_status"`
	Error      bool    `json:"error"`
	Spans      int     `json:"spans"`
}

// tracesSearch serves GET /api/v1/traces/search.
//
//	start, end   Unix seconds or RFC 3339 (default: last hour)
//	service, route, errors=1, min_ms, limit, sort=recent|slowest
func (a *API) tracesSearch(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	end, err := parseTime(v.Get("end"), a.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid end")
		return
	}
	start, err := parseTime(v.Get("start"), end.Add(-time.Hour))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid start")
		return
	}
	q := tracestore.Query{Start: start.UnixNano(), End: end.UnixNano(), Service: v.Get("service"), Route: v.Get("route"),
		ErrorsOnly: v.Get("errors") == "1", Slowest: v.Get("sort") == "slowest"}
	if s := v.Get("min_ms"); s != "" {
		ms, err := strconv.ParseFloat(s, 64)
		if err != nil || ms < 0 {
			writeError(w, http.StatusBadRequest, "invalid min_ms")
			return
		}
		q.MinDuration = int64(ms * 1e6)
	}
	if s := v.Get("limit"); s != "" {
		if q.Limit, err = strconv.Atoi(s); err != nil {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
	}
	res, partial, err := a.Traces.Search(sessionFrom(r.Context()).OrgID, q)
	if errors.Is(err, tracestore.ErrBadQuery) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]traceSummaryJSON, 0, len(res))
	for _, s := range res {
		out = append(out, traceSummaryJSON{s.TraceID.String(), float64(s.Start) / 1e6, float64(s.Duration) / 1e6, s.Service,
			s.Name, s.Route, s.Method, s.HTTPStatus, s.Error, s.Spans})
	}
	writeJSON(w, http.StatusOK, map[string]any{"traces": out, "partial": partial})
}

type spanJSON struct {
	SpanID     string      `json:"span_id"`
	ParentID   string      `json:"parent_id,omitempty"`
	Name       string      `json:"name"`
	Kind       string      `json:"kind"`
	Service    string      `json:"service"`
	Host       string      `json:"host,omitempty"`
	Scope      string      `json:"scope,omitempty"`
	OffsetMs   float64     `json:"offset_ms"` // from the trace start
	DurationMs float64     `json:"duration_ms"`
	Error      bool        `json:"error"`
	StatusMsg  string      `json:"status_message,omitempty"`
	Attrs      [][2]string `json:"attributes"`
	Events     []eventJSON `json:"events"`
}

type eventJSON struct {
	OffsetMs float64     `json:"offset_ms"` // from the span start
	Name     string      `json:"name"`
	Attrs    [][2]string `json:"attributes"`
}

var kindNames = []string{"unspecified", "internal", "server", "client", "producer", "consumer"}

// traceGet serves GET /api/v1/traces/{id}: every stored span of a trace.
func (a *API) traceGet(w http.ResponseWriter, r *http.Request) {
	id, err := tracestore.ParseTraceID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	spans, err := a.Traces.Get(sessionFrom(r.Context()).OrgID, id)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if len(spans) == 0 {
		writeError(w, http.StatusNotFound, "trace not found (it may have been sampled out or expired)")
		return
	}
	start, end := spans[0].Start, spans[0].End
	for _, s := range spans {
		start, end = min(start, s.Start), max(end, s.End)
	}
	attrs := func(in []tracestore.Attr) [][2]string {
		out := make([][2]string, 0, len(in))
		for _, x := range in {
			out = append(out, [2]string{x.Key, x.Value})
		}
		return out
	}
	out := make([]spanJSON, 0, len(spans))
	for _, s := range spans {
		j := spanJSON{SpanID: s.SpanID.String(), Name: s.Name, Service: s.Service, Host: s.Host, Scope: s.Scope,
			OffsetMs: float64(s.Start-start) / 1e6, DurationMs: float64(s.End-s.Start) / 1e6,
			Error: s.StatusCode == tracestore.StatusError, StatusMsg: s.StatusMsg, Attrs: attrs(s.Attrs), Events: []eventJSON{}}
		if int(s.Kind) < len(kindNames) {
			j.Kind = kindNames[s.Kind]
		}
		if !s.ParentID.IsZero() {
			j.ParentID = s.ParentID.String()
		}
		for _, e := range s.Events {
			j.Events = append(j.Events, eventJSON{float64(e.Time-s.Start) / 1e6, e.Name, attrs(e.Attrs)})
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trace_id": id.String(), "start": float64(start) / 1e6, "duration_ms": float64(end-start) / 1e6, "spans": out,
	})
}
