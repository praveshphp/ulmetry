// Package otlp receives OpenTelemetry traces (OTLP over gRPC and HTTP)
// and hands the spans to the trace pipeline.
package otlp

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/praveshphp/ulmetry/internal/store/tracestore"
	otlpv1 "github.com/praveshphp/ulmetry/proto/ulmetry/otlp"
)

// Limits keep one bad client from bloating storage. Over-long values are
// cut, extra attributes dropped; the spans themselves are kept.
const (
	maxSpansPerRequest = 50_000
	maxAttrsPerSpan    = 64
	maxEventsPerSpan   = 32
	maxKeyLen          = 128
	maxValueLen        = 2048
	maxNameLen         = 256
	maxResourceAttrs   = 16
)

// convert turns an export request into stored spans. It returns how many
// spans were rejected (invalid IDs or over the request limit).
func convert(req *otlpv1.ExportTraceServiceRequest) (spans []tracestore.Span, rejected int) {
	for _, rs := range req.ResourceSpans {
		service, host := "unknown_service", ""
		var resAttrs []tracestore.Attr
		if rs.Resource != nil {
			for _, kv := range rs.Resource.Attributes {
				switch kv.Key {
				case "service.name":
					service = truncate(anyString(kv.Value, 0), maxNameLen)
				case "host.name":
					host = truncate(anyString(kv.Value, 0), maxNameLen)
				default:
					if len(resAttrs) < maxResourceAttrs {
						resAttrs = append(resAttrs, attr("resource."+kv.Key, kv.Value))
					}
				}
			}
		}
		for _, ss := range rs.ScopeSpans {
			scope := ""
			if ss.Scope != nil {
				scope = truncate(ss.Scope.Name, maxNameLen)
			}
			for _, sp := range ss.Spans {
				if len(spans) >= maxSpansPerRequest || len(sp.TraceId) != 16 || len(sp.SpanId) != 8 {
					rejected++
					continue
				}
				s := tracestore.Span{
					Name: truncate(sp.Name, maxNameLen), Kind: uint8(sp.Kind),
					Start: int64(sp.StartTimeUnixNano), End: int64(sp.EndTimeUnixNano),
					Service: service, Host: host, Scope: scope,
				}
				copy(s.TraceID[:], sp.TraceId)
				copy(s.SpanID[:], sp.SpanId)
				if len(sp.ParentSpanId) == 8 {
					copy(s.ParentID[:], sp.ParentSpanId)
				}
				if s.End < s.Start {
					s.End = s.Start
				}
				if sp.Status != nil {
					s.StatusCode = uint8(sp.Status.Code)
					s.StatusMsg = truncate(sp.Status.Message, maxValueLen)
				}
				s.Attrs = attrs(sp.Attributes, maxAttrsPerSpan)
				// Resource details (version, environment…) on request spans only,
				// where the waterfall shows them, to keep storage small.
				if (s.Kind == tracestore.KindServer || s.ParentID.IsZero()) && len(resAttrs) > 0 {
					s.Attrs = append(s.Attrs, resAttrs...)
				}
				for i, e := range sp.Events {
					if i == maxEventsPerSpan {
						break
					}
					s.Events = append(s.Events, tracestore.Event{Time: int64(e.TimeUnixNano), Name: truncate(e.Name, maxNameLen),
						Attrs: attrs(e.Attributes, maxAttrsPerSpan)})
				}
				spans = append(spans, s)
			}
		}
	}
	return spans, rejected
}

func attrs(kvs []*otlpv1.KeyValue, limit int) []tracestore.Attr {
	if len(kvs) == 0 {
		return nil
	}
	out := make([]tracestore.Attr, 0, min(len(kvs), limit))
	for i, kv := range kvs {
		if i == limit {
			break
		}
		out = append(out, attr(kv.Key, kv.Value))
	}
	return out
}

func attr(key string, v *otlpv1.AnyValue) tracestore.Attr {
	return tracestore.Attr{Key: truncate(key, maxKeyLen), Value: truncate(anyString(v, 0), maxValueLen)}
}

// anyString flattens an OTLP AnyValue to text.
func anyString(v *otlpv1.AnyValue, depth int) string {
	if v == nil || depth > 4 {
		return ""
	}
	// GetValue returns the oneof wrapper; the type switch picks the case.
	switch x := v.Value.(type) {
	case *otlpv1.AnyValue_StringValue:
		return x.StringValue
	case *otlpv1.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	case *otlpv1.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *otlpv1.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64)
	case *otlpv1.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(x.BytesValue)
	case *otlpv1.AnyValue_ArrayValue:
		parts := make([]string, 0, len(x.ArrayValue.GetValues()))
		for _, e := range x.ArrayValue.GetValues() {
			parts = append(parts, anyString(e, depth+1))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *otlpv1.AnyValue_KvlistValue:
		parts := make([]string, 0, len(x.KvlistValue.GetValues()))
		for _, kv := range x.KvlistValue.GetValues() {
			parts = append(parts, kv.Key+"="+anyString(kv.Value, depth+1))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
