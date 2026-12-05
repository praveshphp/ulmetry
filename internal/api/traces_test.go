package api

import (
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

func TestTracesAPI(t *testing.T) {
	e := newTestEnv(t)
	now := time.Now()
	id, _ := tracestore.ParseTraceID("0af7651916cd43dd8448eb211c80319c")
	root := tracestore.Span{TraceID: id, SpanID: tracestore.SpanID{1}, Name: "GET /checkout", Kind: tracestore.KindServer, Service: "shop",
		Start: now.Add(-time.Minute).UnixNano(), End: now.Add(-time.Minute + 1200*time.Millisecond).UnixNano(),
		Attrs: []tracestore.Attr{{Key: "http.route", Value: "/checkout"}, {Key: "http.response.status_code", Value: "500"}}}
	child := tracestore.Span{TraceID: id, SpanID: tracestore.SpanID{2}, ParentID: root.SpanID, Name: "SELECT orders", Kind: tracestore.KindClient,
		Service: "shop", Start: root.Start + int64(100*time.Millisecond), End: root.Start + int64(900*time.Millisecond), StatusCode: tracestore.StatusError,
		Events: []tracestore.Event{{Time: root.Start + int64(800*time.Millisecond), Name: "exception"}}}
	e.traces.Append(e.orgA, []tracestore.Span{root, child})
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")

	var res struct {
		Traces []traceSummaryJSON `json:"traces"`
	}
	if code := e.get(t, "/api/v1/traces/search?service=shop&errors=1", alice, &res); code != 200 || len(res.Traces) != 1 {
		t.Fatalf("search = %d %+v", code, res)
	}
	s := res.Traces[0]
	if s.TraceID != id.String() || s.Route != "/checkout" || !s.Error || s.Spans != 2 || s.DurationMs != 1200 {
		t.Errorf("summary = %+v", s)
	}
	e.get(t, "/api/v1/traces/search?min_ms=5000", alice, &res)
	if len(res.Traces) != 0 {
		t.Errorf("min_ms filter ignored: %+v", res.Traces)
	}

	var tr struct {
		Spans []spanJSON `json:"spans"`
	}
	if code := e.get(t, "/api/v1/traces/"+id.String(), alice, &tr); code != 200 || len(tr.Spans) != 2 {
		t.Fatalf("get = %d %+v", code, tr)
	}
	c := tr.Spans[1]
	if c.ParentID != root.SpanID.String() || c.OffsetMs != 100 || c.DurationMs != 800 || !c.Error || c.Kind != "client" ||
		len(c.Events) != 1 || c.Events[0].OffsetMs != 700 {
		t.Errorf("child span = %+v", c)
	}
	// Bob (org B) can't see Alice's trace, by search or by ID.
	if code := e.get(t, "/api/v1/traces/"+id.String(), bob, nil); code != 404 {
		t.Errorf("bob read alice's trace: %d", code)
	}
	e.get(t, "/api/v1/traces/search", bob, &res)
	if len(res.Traces) != 0 {
		t.Errorf("bob found %d traces", len(res.Traces))
	}
	if code := e.get(t, "/api/v1/traces/not-hex", alice, nil); code != 400 {
		t.Errorf("bad id: %d", code)
	}
}
