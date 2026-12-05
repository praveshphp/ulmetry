package otlp

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	otlpv1 "github.com/praveshphp/ulmetry/proto/ulmetry/otlp"
)

// OTLP/JSON follows the protobuf JSON mapping with two OTLP-specific
// rules: trace and span IDs are hex strings (not base64), and enums are
// numbers. 64-bit integers may be strings or numbers. JSON exports are
// rare (browsers, curl), so plain encoding/json is fine here.

type jsonRequest struct {
	ResourceSpans []struct {
		Resource *struct {
			Attributes []jsonKV `json:"attributes"`
		} `json:"resource"`
		ScopeSpans []struct {
			Scope *struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"scope"`
			Spans []jsonSpan `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

type jsonSpan struct {
	TraceID      string      `json:"traceId"`
	SpanID       string      `json:"spanId"`
	ParentSpanID string      `json:"parentSpanId"`
	Name         string      `json:"name"`
	Kind         int32       `json:"kind"`
	Start        json.Number `json:"startTimeUnixNano"`
	End          json.Number `json:"endTimeUnixNano"`
	Attributes   []jsonKV    `json:"attributes"`
	Events       []struct {
		Time       json.Number `json:"timeUnixNano"`
		Name       string      `json:"name"`
		Attributes []jsonKV    `json:"attributes"`
	} `json:"events"`
	Status *struct {
		Message string `json:"message"`
		Code    int32  `json:"code"`
	} `json:"status"`
}

type jsonKV struct {
	Key   string    `json:"key"`
	Value jsonValue `json:"value"`
}

type jsonValue struct {
	StringValue *string     `json:"stringValue"`
	BoolValue   *bool       `json:"boolValue"`
	IntValue    json.Number `json:"intValue"`
	DoubleValue *float64    `json:"doubleValue"`
	BytesValue  *string     `json:"bytesValue"`
	ArrayValue  *struct {
		Values []jsonValue `json:"values"`
	} `json:"arrayValue"`
	KvlistValue *struct {
		Values []jsonKV `json:"values"`
	} `json:"kvlistValue"`
}

// decodeJSON parses an OTLP/JSON export into msg.
func decodeJSON(data []byte, msg *otlpv1.ExportTraceServiceRequest) error {
	var req jsonRequest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return err
	}
	for _, rs := range req.ResourceSpans {
		out := &otlpv1.ResourceSpans{}
		if rs.Resource != nil {
			out.Resource = &otlpv1.Resource{Attributes: kvs(rs.Resource.Attributes)}
		}
		for _, ss := range rs.ScopeSpans {
			oss := &otlpv1.ScopeSpans{}
			if ss.Scope != nil {
				oss.Scope = &otlpv1.InstrumentationScope{Name: ss.Scope.Name, Version: ss.Scope.Version}
			}
			for _, s := range ss.Spans {
				sp, err := jsonToSpan(&s)
				if err != nil {
					return err
				}
				oss.Spans = append(oss.Spans, sp)
			}
			out.ScopeSpans = append(out.ScopeSpans, oss)
		}
		msg.ResourceSpans = append(msg.ResourceSpans, out)
	}
	return nil
}

func jsonToSpan(s *jsonSpan) (*otlpv1.Span, error) {
	traceID, err1 := hex.DecodeString(s.TraceID)
	spanID, err2 := hex.DecodeString(s.SpanID)
	if err1 != nil || err2 != nil {
		return nil, errors.New("traceId/spanId must be hex strings")
	}
	parent, _ := hex.DecodeString(s.ParentSpanID)
	sp := &otlpv1.Span{
		TraceId: traceID, SpanId: spanID, ParentSpanId: parent, Name: s.Name, Kind: otlpv1.Span_SpanKind(s.Kind),
		StartTimeUnixNano: u64(s.Start), EndTimeUnixNano: u64(s.End), Attributes: kvs(s.Attributes),
	}
	for _, e := range s.Events {
		sp.Events = append(sp.Events, &otlpv1.Span_Event{TimeUnixNano: u64(e.Time), Name: e.Name, Attributes: kvs(e.Attributes)})
	}
	if s.Status != nil {
		sp.Status = &otlpv1.Status{Message: s.Status.Message, Code: otlpv1.Status_StatusCode(s.Status.Code)}
	}
	return sp, nil
}

func u64(n json.Number) uint64 {
	v, _ := strconv.ParseUint(string(n), 10, 64)
	return v
}

func kvs(in []jsonKV) []*otlpv1.KeyValue {
	out := make([]*otlpv1.KeyValue, 0, len(in))
	for _, kv := range in {
		out = append(out, &otlpv1.KeyValue{Key: kv.Key, Value: anyValue(kv.Value)})
	}
	return out
}

func anyValue(v jsonValue) *otlpv1.AnyValue {
	switch {
	case v.StringValue != nil:
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_StringValue{StringValue: *v.StringValue}}
	case v.BoolValue != nil:
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_BoolValue{BoolValue: *v.BoolValue}}
	case v.IntValue != "":
		n, _ := strconv.ParseInt(string(v.IntValue), 10, 64)
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_IntValue{IntValue: n}}
	case v.DoubleValue != nil:
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_DoubleValue{DoubleValue: *v.DoubleValue}}
	case v.BytesValue != nil:
		b, _ := base64.StdEncoding.DecodeString(*v.BytesValue)
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_BytesValue{BytesValue: b}}
	case v.ArrayValue != nil:
		arr := &otlpv1.ArrayValue{}
		for _, e := range v.ArrayValue.Values {
			arr.Values = append(arr.Values, anyValue(e))
		}
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_ArrayValue{ArrayValue: arr}}
	case v.KvlistValue != nil:
		return &otlpv1.AnyValue{Value: &otlpv1.AnyValue_KvlistValue{KvlistValue: &otlpv1.KeyValueList{Values: kvs(v.KvlistValue.Values)}}}
	}
	return &otlpv1.AnyValue{}
}
