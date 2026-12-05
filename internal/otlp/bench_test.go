package otlp

import (
	"testing"

	otlpv1 "github.com/praveshphp/ulmetry/proto/ulmetry/otlp"
)

// benchRequest builds an export of 100 traces × 10 spans with typical
// HTTP/DB attributes.
func benchRequest() []byte {
	str := func(k, v string) *otlpv1.KeyValue {
		return &otlpv1.KeyValue{Key: k, Value: &otlpv1.AnyValue{Value: &otlpv1.AnyValue_StringValue{StringValue: v}}}
	}
	ss := &otlpv1.ScopeSpans{Scope: &otlpv1.InstrumentationScope{Name: "bench"}}
	for t := 0; t < 100; t++ {
		trace := make([]byte, 16)
		trace[0], trace[1] = byte(t), 0xAB
		for s := 0; s < 10; s++ {
			sp := &otlpv1.Span{TraceId: trace, SpanId: []byte{byte(s + 1), 0, 0, 0, 0, 0, 0, byte(t)}, Name: "SELECT orders",
				Kind: otlpv1.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: 1e18, EndTimeUnixNano: 1e18 + 5e6,
				Attributes: []*otlpv1.KeyValue{str("db.system", "mysql"), str("db.query.text", "SELECT * FROM orders WHERE id = ?")}}
			if s == 0 {
				sp.Name, sp.Kind = "GET /orders/{id}", otlpv1.Span_SPAN_KIND_SERVER
				sp.Attributes = []*otlpv1.KeyValue{str("http.route", "/orders/{id}"), str("http.request.method", "GET"), str("url.path", "/orders/42")}
			} else {
				sp.ParentSpanId = []byte{1, 0, 0, 0, 0, 0, 0, byte(t)}
			}
			ss.Spans = append(ss.Spans, sp)
		}
	}
	req := &otlpv1.ExportTraceServiceRequest{ResourceSpans: []*otlpv1.ResourceSpans{{
		Resource: &otlpv1.Resource{Attributes: []*otlpv1.KeyValue{str("service.name", "shop"), str("host.name", "web1")}}, ScopeSpans: []*otlpv1.ScopeSpans{ss}}}}
	b, _ := req.MarshalVT()
	return b
}

// BenchmarkDecodeConvert: protobuf decode + conversion of 1,000 spans.
func BenchmarkDecodeConvert(b *testing.B) {
	raw := benchRequest()
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		req := &otlpv1.ExportTraceServiceRequest{}
		if err := req.UnmarshalVT(raw); err != nil {
			b.Fatal(err)
		}
		if spans, _ := convert(req); len(spans) != 1000 {
			b.Fatal(len(spans))
		}
	}
	b.ReportMetric(float64(b.N*1000)/b.Elapsed().Seconds(), "spans/s")
}
