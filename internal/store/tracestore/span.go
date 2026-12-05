// Package tracestore stores trace spans per org under
// <data>/orgs/<org_id>/traces/, with the same layout as the log store:
// a WAL-protected in-memory head, sealed every few minutes into zstd blocks
// in hourly segment files, indexed in Pebble.
//
// Two index families serve the two questions people ask:
//
//	't' traceID seq      → block holding (part of) that trace   — "show me trace X"
//	's' start traceID seq → summary of that trace (part)        — "find slow/error traces"
package tracestore

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
)

// TraceID and SpanID are OpenTelemetry's 16- and 8-byte identifiers.
type (
	TraceID [16]byte
	SpanID  [8]byte
)

func (t TraceID) String() string { return hex.EncodeToString(t[:]) }
func (s SpanID) String() string  { return hex.EncodeToString(s[:]) }
func (s SpanID) IsZero() bool    { return s == SpanID{} }

// ParseTraceID parses 32 hex characters.
func ParseTraceID(s string) (TraceID, error) {
	var t TraceID
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return t, errors.New("trace id must be 32 hex characters")
	}
	copy(t[:], b)
	return t, nil
}

// Span kinds (OTLP values).
const (
	KindUnspecified uint8 = iota
	KindInternal
	KindServer
	KindClient
	KindProducer
	KindConsumer
)

// Status codes (OTLP values).
const (
	StatusUnset uint8 = 0
	StatusOK    uint8 = 1
	StatusError uint8 = 2
)

// Attr is one span attribute, flattened to strings.
type Attr struct {
	Key   string
	Value string
}

// Event is a timestamped annotation on a span (e.g. an exception).
type Event struct {
	Time  int64 // Unix ns
	Name  string
	Attrs []Attr
}

// Span is one unit of work in a trace.
type Span struct {
	TraceID    TraceID
	SpanID     SpanID
	ParentID   SpanID
	Name       string
	Kind       uint8
	Start, End int64 // Unix ns
	Service    string
	Host       string
	Scope      string // instrumentation library
	StatusCode uint8
	StatusMsg  string
	Attrs      []Attr
	Events     []Event
}

// Attr returns the value of attribute key ("" if absent).
func (s *Span) Attr(key string) string {
	for _, a := range s.Attrs {
		if a.Key == key {
			return a.Value
		}
	}
	return ""
}

func (s *Span) size() int {
	n := 96 + len(s.Name) + len(s.Service) + len(s.Host) + len(s.Scope) + len(s.StatusMsg)
	for _, a := range s.Attrs {
		n += 8 + len(a.Key) + len(a.Value)
	}
	for _, e := range s.Events {
		n += 16 + len(e.Name)
		for _, a := range e.Attrs {
			n += 8 + len(a.Key) + len(a.Value)
		}
	}
	return n
}

// ---- binary encoding (WAL records and blocks) ----

func appendStr(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendAttrs(b []byte, attrs []Attr) []byte {
	b = binary.AppendUvarint(b, uint64(len(attrs)))
	for _, a := range attrs {
		b = appendStr(b, a.Key)
		b = appendStr(b, a.Value)
	}
	return b
}

func appendSpan(b []byte, s *Span) []byte {
	b = append(b, s.TraceID[:]...)
	b = append(b, s.SpanID[:]...)
	b = append(b, s.ParentID[:]...)
	b = append(b, s.Kind, s.StatusCode)
	b = binary.AppendVarint(b, s.Start)
	b = binary.AppendVarint(b, s.End-s.Start)
	for _, str := range [...]string{s.Name, s.Service, s.Host, s.Scope, s.StatusMsg} {
		b = appendStr(b, str)
	}
	b = appendAttrs(b, s.Attrs)
	b = binary.AppendUvarint(b, uint64(len(s.Events)))
	for _, e := range s.Events {
		b = binary.AppendVarint(b, e.Time-s.Start)
		b = appendStr(b, e.Name)
		b = appendAttrs(b, e.Attrs)
	}
	return b
}

var errCorrupt = errors.New("tracestore: corrupt data")

type reader struct {
	b   []byte
	err error
}

func (r *reader) bytes(n int) []byte {
	if r.err != nil || len(r.b) < n {
		r.err = errCorrupt
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errCorrupt
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) varint() int64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Varint(r.b)
	if n <= 0 {
		r.err = errCorrupt
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) str() string {
	n := r.uvarint()
	if n > 1<<20 {
		r.err = errCorrupt
		return ""
	}
	return string(r.bytes(int(n)))
}

func (r *reader) attrs() []Attr {
	n := r.uvarint()
	if n > 4096 {
		r.err = errCorrupt
		return nil
	}
	var out []Attr
	if n > 0 {
		out = make([]Attr, 0, n)
	}
	for i := uint64(0); i < n && r.err == nil; i++ {
		out = append(out, Attr{Key: r.str(), Value: r.str()})
	}
	return out
}

func (r *reader) span() Span {
	var s Span
	copy(s.TraceID[:], r.bytes(16))
	copy(s.SpanID[:], r.bytes(8))
	copy(s.ParentID[:], r.bytes(8))
	k := r.bytes(2)
	if len(k) == 2 {
		s.Kind, s.StatusCode = k[0], k[1]
	}
	s.Start = r.varint()
	s.End = s.Start + r.varint()
	s.Name, s.Service, s.Host, s.Scope, s.StatusMsg = r.str(), r.str(), r.str(), r.str(), r.str()
	s.Attrs = r.attrs()
	n := r.uvarint()
	if n > 4096 {
		r.err = errCorrupt
		return s
	}
	for i := uint64(0); i < n && r.err == nil; i++ {
		e := Event{Time: s.Start + r.varint(), Name: r.str()}
		e.Attrs = r.attrs()
		s.Events = append(s.Events, e)
	}
	return s
}

func encodeSpans(b []byte, spans []Span) []byte {
	b = binary.AppendUvarint(b, uint64(len(spans)))
	for i := range spans {
		b = appendSpan(b, &spans[i])
	}
	return b
}

func decodeSpans(data []byte) ([]Span, error) {
	r := &reader{b: data}
	n := r.uvarint()
	if n > 1<<24 {
		return nil, errCorrupt
	}
	out := make([]Span, 0, n)
	for i := uint64(0); i < n && r.err == nil; i++ {
		out = append(out, r.span())
	}
	return out, r.err
}

// ---- summaries ----

// RouteAttr holds the normalised route the trace pipeline adds to request
// spans that have a URL path but no http.route.
const RouteAttr = "ulm.route"

// Summary describes one trace for search results.
type Summary struct {
	TraceID    TraceID
	Start      int64 // Unix ns of the earliest span
	Duration   int64 // ns, earliest start to latest end
	Service    string
	Name       string // root span name
	Route      string
	Method     string
	HTTPStatus int
	Error      bool
	Spans      int
	// Endpoints lists the (service, route) of every request span in the
	// trace, so a search for a downstream service or its endpoint finds
	// traces that started elsewhere. At most maxEndpoints.
	Endpoints []Endpoint
	hasRoot   bool
}

// Endpoint is a service and route that handled part of a trace.
type Endpoint struct{ Service, Route string }

const maxEndpoints = 16

// routeAttr returns a span's route: http.route, the pipeline's normalised
// route, the raw URL path, or "".
func routeAttr(sp *Span) string {
	return firstNonEmpty(sp.Attr("http.route"), sp.Attr(RouteAttr), sp.Attr("url.path"), sp.Attr("http.target"))
}

// addEndpoint adds e to list unless it is there already or the list is full.
func addEndpoint(list []Endpoint, e Endpoint) []Endpoint {
	for _, x := range list {
		if x == e {
			return list
		}
	}
	if len(list) >= maxEndpoints {
		return list
	}
	return append(list, e)
}

// summarize builds the summary of a set of spans of one trace.
func summarize(spans []Span) Summary {
	var s Summary
	if len(spans) == 0 {
		return s
	}
	s.TraceID = spans[0].TraceID
	s.Start, s.Spans = spans[0].Start, len(spans)
	end := spans[0].End
	var root *Span
	for i := range spans {
		sp := &spans[i]
		s.Start = min(s.Start, sp.Start)
		end = max(end, sp.End)
		if sp.StatusCode == StatusError {
			s.Error = true
		}
		if sp.ParentID.IsZero() && (root == nil || sp.Start < root.Start) {
			root = sp
		}
		if sp.Kind == KindServer || sp.ParentID.IsZero() {
			s.Endpoints = addEndpoint(s.Endpoints, Endpoint{sp.Service, firstNonEmpty(routeAttr(sp), sp.Name)})
		}
	}
	s.Duration = end - s.Start
	if root == nil { // root not (yet) received: describe the earliest span
		for i := range spans {
			if root == nil || spans[i].Start < root.Start {
				root = &spans[i]
			}
		}
	} else {
		s.hasRoot = true
	}
	s.Service, s.Name = root.Service, root.Name
	s.Route = routeAttr(root)
	s.Method = firstNonEmpty(root.Attr("http.request.method"), root.Attr("http.method"))
	s.HTTPStatus = atoi(firstNonEmpty(root.Attr("http.response.status_code"), root.Attr("http.status_code")))
	if s.HTTPStatus >= 500 {
		s.Error = true
	}
	return s
}

// merge combines summaries of two parts of the same trace (spans that
// arrived in different seal periods).
func merge(a, b Summary) Summary {
	out := a
	if !a.hasRoot && b.hasRoot {
		out = b
	}
	start := min(a.Start, b.Start)
	end := max(a.Start+a.Duration, b.Start+b.Duration)
	out.Start, out.Duration = start, end-start
	out.Spans = a.Spans + b.Spans
	out.Error = a.Error || b.Error
	out.Endpoints = nil
	for _, e := range append(append([]Endpoint{}, a.Endpoints...), b.Endpoints...) {
		out.Endpoints = addEndpoint(out.Endpoints, e)
	}
	return out
}

func encodeSummary(s Summary) []byte {
	b := binary.AppendVarint(nil, s.Duration)
	b = binary.AppendUvarint(b, uint64(s.Spans))
	b = binary.AppendUvarint(b, uint64(s.HTTPStatus))
	flags := byte(0)
	if s.Error {
		flags |= 1
	}
	if s.hasRoot {
		flags |= 2
	}
	b = append(b, flags)
	for _, str := range [...]string{s.Service, s.Name, s.Route, s.Method} {
		b = appendStr(b, str)
	}
	// Added after the first format: decoders treat a missing list as empty.
	b = binary.AppendUvarint(b, uint64(len(s.Endpoints)))
	for _, e := range s.Endpoints {
		b = appendStr(appendStr(b, e.Service), e.Route)
	}
	return b
}

func decodeSummary(t TraceID, start int64, v []byte) (Summary, error) {
	r := &reader{b: v}
	s := Summary{TraceID: t, Start: start}
	s.Duration = r.varint()
	s.Spans = int(r.uvarint())
	s.HTTPStatus = int(r.uvarint())
	if f := r.bytes(1); len(f) == 1 {
		s.Error, s.hasRoot = f[0]&1 != 0, f[0]&2 != 0
	}
	s.Service, s.Name, s.Route, s.Method = r.str(), r.str(), r.str(), r.str()
	if r.err == nil && len(r.b) > 0 {
		n := min(int(r.uvarint()), maxEndpoints)
		for i := 0; i < n && r.err == nil; i++ {
			s.Endpoints = append(s.Endpoints, Endpoint{r.str(), r.str()})
		}
	}
	return s, r.err
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}
