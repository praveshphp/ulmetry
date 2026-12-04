package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
)

// logQuery reads the shared log filter parameters:
//
//	start, end      Unix seconds or RFC 3339 (default: the last hour)
//	host            host id (repeatable)
//	service, source, level   (repeatable)
//	q               search text: words and "quoted phrases"
//	limit, cursor   paging (search only)
func (a *API) logQuery(r *http.Request) (logstore.Query, error) {
	v := r.URL.Query()
	now := a.now()
	end, err := parseTime(v.Get("end"), now)
	if err != nil {
		return logstore.Query{}, errors.New("invalid end")
	}
	start, err := parseTime(v.Get("start"), end.Add(-time.Hour))
	if err != nil {
		return logstore.Query{}, errors.New("invalid start")
	}
	q := logstore.Query{
		Start:    start.UnixNano(),
		End:      end.UnixNano(),
		Services: v["service"],
		Sources:  v["source"],
		Levels:   v["level"],
		Text:     v.Get("q"),
		Cursor:   v.Get("cursor"),
	}
	for _, h := range v["host"] {
		id, err := strconv.ParseInt(h, 10, 64)
		if err != nil {
			return q, errors.New("invalid host id")
		}
		q.HostIDs = append(q.HostIDs, id)
	}
	if l := v.Get("limit"); l != "" {
		if q.Limit, err = strconv.Atoi(l); err != nil {
			return q, errors.New("invalid limit")
		}
	}
	return q, nil
}

// logsSearch serves GET /api/v1/logs/search: newest entries first.
//
//	{"entries":[{"ts":1733400000123,"ts_ns":"…","host_id":1,"host":"web1",
//	  "service":"nginx","source":"/var/log/…","level":"error",
//	  "message":"…","fields":{"status":"500"}}],
//	 "next":"<cursor or empty>","blocks_scanned":3,"blocks_skipped":120}
func (a *API) logsSearch(w http.ResponseWriter, r *http.Request) {
	q, err := a.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.logs.Search(sessionFrom(r.Context()).OrgID, q)
	if errors.Is(err, logstore.ErrBadQuery) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	bufp := jsonBufPool.Get().(*[]byte)
	defer jsonBufPool.Put(bufp)
	b := append((*bufp)[:0], `{"entries":[`...)
	for i := range res.Hits {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendHitJSON(b, &res.Hits[i])
	}
	b = append(b, `],"next":`...)
	b = appendJSONString(b, res.Next)
	b = append(b, `,"blocks_scanned":`...)
	b = strconv.AppendInt(b, int64(res.BlocksScanned), 10)
	b = append(b, `,"blocks_skipped":`...)
	b = strconv.AppendInt(b, int64(res.BlocksSkipped), 10)
	b = append(b, '}')
	*bufp = b
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// appendHitJSON writes one log entry. Timestamps go out as milliseconds
// (a JS number) plus the exact nanoseconds as a string, because a JS number
// can't hold nanoseconds since 1970 precisely.
func appendHitJSON(b []byte, h *logstore.Hit) []byte {
	b = append(b, `{"ts":`...)
	b = strconv.AppendInt(b, h.Entry.Ts/1e6, 10)
	b = append(b, `,"ts_ns":"`...)
	b = strconv.AppendInt(b, h.Entry.Ts, 10)
	b = append(b, `","host_id":`...)
	b = strconv.AppendInt(b, h.Labels.HostID, 10)
	for _, kv := range [...][2]string{
		{"host", h.Labels.Host}, {"service", h.Labels.Service}, {"source", h.Labels.Source},
		{"level", h.Labels.Level}, {"message", h.Entry.Msg},
	} {
		b = append(b, `,"`...)
		b = append(b, kv[0]...)
		b = append(b, `":`...)
		b = appendJSONString(b, kv[1])
	}
	b = append(b, `,"fields":{`...)
	for i, f := range h.Entry.Fields {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendJSONString(b, f.Key)
		b = append(b, ':')
		b = appendJSONString(b, f.Value)
	}
	return append(b, "}}"...)
}

// logsHistogram serves GET /api/v1/logs/histogram (?buckets=, default 60).
func (a *API) logsHistogram(w http.ResponseWriter, r *http.Request) {
	q, err := a.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	buckets := 60
	if s := r.URL.Query().Get("buckets"); s != "" {
		if buckets, err = strconv.Atoi(s); err != nil {
			writeError(w, http.StatusBadRequest, "invalid buckets")
			return
		}
	}
	res, err := a.logs.Histogram(sessionFrom(r.Context()).OrgID, q, buckets)
	if errors.Is(err, logstore.ErrBadQuery) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"start":   float64(res.Start) / 1e9,
		"step":    float64(res.Step) / 1e9,
		"counts":  res.Counts,
		"partial": res.Partial,
	})
}

// logsLabels serves GET /api/v1/logs/labels: values for the filter menus.
func (a *API) logsLabels(w http.ResponseWriter, r *http.Request) {
	services, sources, levels, hosts, err := a.logs.LabelValues(sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	type host struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	hl := make([]host, 0, len(hosts))
	for id, name := range hosts {
		hl = append(hl, host{id, name})
	}
	slices.SortFunc(hl, func(x, y host) int {
		if x.Name < y.Name {
			return -1
		}
		return 1
	})
	writeJSON(w, http.StatusOK, map[string]any{"services": services, "sources": sources, "levels": levels, "hosts": hl})
}

// logsTail serves GET /api/v1/logs/tail as Server-Sent Events: one
// `data: <entry JSON>` event per new matching line, a comment line every
// 15 s to keep proxies from closing the connection, and a `dropped` event
// if this client fell behind and lines were skipped.
func (a *API) logsTail(w http.ResponseWriter, r *http.Request) {
	q, err := a.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The server's WriteTimeout would cut a long-lived stream; lift it for
	// this response only.
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		a.serverError(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // tell nginx-style proxies not to buffer
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(": connected\n\n"))
	rc.Flush()

	org := sessionFrom(r.Context()).OrgID
	sub := a.logs.Hub.Subscribe(org, q)
	defer a.logs.Hub.Unsubscribe(sub)
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()

	var buf []byte
	var reported int64
	for {
		select {
		case <-r.Context().Done(): // client went away
			return
		case <-ping.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			rc.Flush()
		case hit, ok := <-sub.C:
			if !ok {
				return
			}
			buf = buf[:0]
			buf = appendEvent(buf, &hit)
			// Drain whatever else is queued so a burst becomes one write.
			for more := true; more && len(buf) < 256<<10; {
				select {
				case next, ok := <-sub.C:
					if !ok {
						more = false
						break
					}
					buf = appendEvent(buf, &next)
				default:
					more = false
				}
			}
			if d := sub.Dropped.Load(); d > reported {
				buf = append(buf, "event: dropped\ndata: "...)
				buf = strconv.AppendInt(buf, d-reported, 10)
				buf = append(buf, "\n\n"...)
				reported = d
			}
			if _, err := w.Write(buf); err != nil {
				return
			}
			rc.Flush()
		}
	}
}

func appendEvent(b []byte, h *logstore.Hit) []byte {
	b = append(b, "data: "...)
	b = appendHitJSON(b, h) // JSON has no raw newlines, so one data line
	return append(b, "\n\n"...)
}
