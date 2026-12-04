package api

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/praveshphp/ulmetry/internal/query"
)

// queryRange serves GET /api/v1/metrics/query_range.
//
// Parameters: query (PromQL subset), start and end (Unix seconds or
// RFC 3339; default: the last hour), step (seconds or a Go duration like
// "1m"; default: automatic, ~600 points).
//
// Response (columnar, ready for uPlot):
//
//	{"start":1700000000,"end":1700003600,"step":10,
//	 "series":[{"labels":{"host":"web1"},"values":[1.5,null,2]}]}
func (a *API) queryRange(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := a.now()
	end, err := parseTime(q.Get("end"), now)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid end: "+err.Error())
		return
	}
	start, err := parseTime(q.Get("start"), end.Add(-time.Hour))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid start: "+err.Error())
		return
	}
	step, err := parseStep(q.Get("step"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid step: "+err.Error())
		return
	}

	res, err := a.query.QueryRange(r.Context(), query.RangeRequest{
		OrgID: sessionFrom(r.Context()).OrgID,
		Query: q.Get("query"),
		Start: start, End: end, Step: step,
	})
	if errors.Is(err, query.ErrBadRequest) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}

	bufp := jsonBufPool.Get().(*[]byte)
	defer jsonBufPool.Put(bufp)
	*bufp = appendRangeJSON((*bufp)[:0], res)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(*bufp)
}

func parseTime(s string, def time.Time) (time.Time, error) {
	if s == "" {
		return def, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)), nil
	}
	return time.Parse(time.RFC3339, s)
}

func parseStep(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(f * float64(time.Second)), nil
	}
	return time.ParseDuration(s)
}

// jsonBufPool reuses response buffers between requests.
var jsonBufPool = sync.Pool{New: func() any { b := make([]byte, 0, 32<<10); return &b }}

// appendRangeJSON writes res as JSON by hand. A chart response is
// thousands of numbers; encoding/json would use reflection per value and
// can't write NaN (we need null). strconv.AppendFloat into one reused
// buffer is several times faster and allocation-free.
func appendRangeJSON(b []byte, res *query.RangeResult) []byte {
	b = append(b, `{"start":`...)
	b = strconv.AppendInt(b, res.StartMs/1000, 10)
	b = append(b, `,"end":`...)
	b = strconv.AppendInt(b, res.EndMs/1000, 10)
	b = append(b, `,"step":`...)
	b = strconv.AppendFloat(b, float64(res.StepMs)/1000, 'f', -1, 64)
	b = append(b, `,"series":[`...)
	for i, s := range res.Series {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"labels":{`...)
		// Sorted label names → stable output (maps iterate randomly in Go).
		names := make([]string, 0, len(s.Labels))
		for k := range s.Labels {
			names = append(names, k)
		}
		slices.Sort(names)
		for j, k := range names {
			if j > 0 {
				b = append(b, ',')
			}
			b = appendJSONString(b, k)
			b = append(b, ':')
			b = appendJSONString(b, s.Labels[k])
		}
		b = append(b, `},"values":[`...)
		for j, v := range s.Values {
			if j > 0 {
				b = append(b, ',')
			}
			if math.IsNaN(v) || math.IsInf(v, 0) {
				b = append(b, "null"...)
			} else {
				b = strconv.AppendFloat(b, v, 'g', -1, 64)
			}
		}
		b = append(b, "]}"...)
	}
	return append(b, "]}"...)
}

// appendJSONString appends s as a JSON string literal: quotes, backslashes
// and control characters are escaped, and invalid UTF-8 becomes U+FFFD.
func appendJSONString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	for _, r := range s { // ranging over a string decodes UTF-8 runes
		switch {
		case r == '"' || r == '\\':
			b = append(b, '\\', byte(r))
		case r < 0x20:
			b = append(b, '\\', 'u', '0', '0', hex[r>>4], hex[r&0xf])
		case r == utf8.RuneError:
			b = append(b, `�`...)
		default:
			b = utf8.AppendRune(b, r)
		}
	}
	return append(b, '"')
}
