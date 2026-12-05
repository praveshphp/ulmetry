package server

import (
	"github.com/praveshphp/ulmetry/internal/scrub"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

// keepKeys are fields and attributes never scrubbed: IDs that link logs
// and traces, and routes (already normalised, no personal data).
var keepKeys = map[string]bool{
	"trace_id": true, "span_id": true, "traceid": true, "spanid": true,
	"http.route": true, "ulm.route": true, "service.name": true, "host.name": true,
}

// scrubLogs returns a logstore BeforeAppend hook that scrubs each org's
// log messages and field values with the flags flagsFor returns.
func scrubLogs(flagsFor func(orgID int64) int) func(int64, []logstore.Record) {
	return func(orgID int64, recs []logstore.Record) {
		f := flagsFor(orgID)
		if f == 0 {
			return
		}
		for i := range recs {
			e := &recs[i].Entry
			e.Msg = scrub.String(e.Msg, f)
			for j := range e.Fields {
				if !keepKeys[e.Fields[j].Key] {
					e.Fields[j].Value = scrub.String(e.Fields[j].Value, f)
				}
			}
		}
	}
}

// scrubSpans returns a tracestore BeforeAppend hook that scrubs attribute
// values, event attributes and status messages. Span names stay: they
// are route-like ("GET /users/:id") and drive the APM pages.
func scrubSpans(flagsFor func(orgID int64) int) func(int64, []tracestore.Span) {
	attrs := func(as []tracestore.Attr, f int) {
		for i := range as {
			if !keepKeys[as[i].Key] {
				as[i].Value = scrub.String(as[i].Value, f)
			}
		}
	}
	return func(orgID int64, spans []tracestore.Span) {
		f := flagsFor(orgID)
		if f == 0 {
			return
		}
		for i := range spans {
			s := &spans[i]
			s.StatusMsg = scrub.String(s.StatusMsg, f)
			attrs(s.Attrs, f)
			for j := range s.Events {
				attrs(s.Events[j].Attrs, f)
			}
		}
	}
}
