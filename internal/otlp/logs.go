package otlp

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/selfstats"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	otlpv1 "github.com/praveshphp/ulmetry/proto/ulmetry/otlp"
)

// OTLP logs (milestone 8): apps and the WordPress plugin send log records
// over OTLP/HTTP (/v1/logs, protobuf or JSON) or gRPC (LogsService/Export).
// Each record becomes one stored log line: service from the resource's
// service.name, host from host.name, level from the severity, attributes
// as fields, and the trace ID as a trace_id field (so logs and traces link
// to each other like the agent's logs do).

// LogSink stores converted log lines (the log store manager).
type LogSink interface {
	Append(orgID int64, recs []logstore.Record) error
}

// Limits for OTLP log records (the same as agent log lines).
const (
	maxLogRecords    = 10000
	maxLogMessage    = 16 << 10
	maxLogLabel      = 128
	maxLogFields     = 32
	maxLogFieldKey   = 64
	maxLogFieldValue = 1024
	maxLogFutureSkew = 5 * time.Minute
)

// WithLogs enables /v1/logs and the gRPC LogsService, storing into sink.
func (r *Receiver) WithLogs(sink LogSink) *Receiver {
	r.logs = sink
	return r
}

// ServeLogs implements OTLP/HTTP for logs: POST /v1/logs.
func (r *Receiver) ServeLogs(w http.ResponseWriter, req *http.Request) {
	orgID, raw, isJSON, ok := r.readExport(w, req)
	if !ok {
		return
	}
	msg := &otlpv1.ExportLogsServiceRequest{}
	var err error
	if isJSON {
		err = decodeLogsJSON(raw, msg)
	} else {
		err = msg.UnmarshalVT(raw)
	}
	if err != nil {
		http.Error(w, "bad OTLP payload: "+err.Error(), http.StatusBadRequest)
		return
	}
	resp, err := r.exportLogs(orgID, msg)
	var qe *quota.Error
	switch {
	case errors.As(err, &qe):
		http.Error(w, qe.Msg, http.StatusForbidden)
		return
	case errors.Is(err, logstore.ErrBackpressure):
		w.Header().Set("Retry-After", "5")
		http.Error(w, "busy, retry later", http.StatusServiceUnavailable)
		return
	case err != nil:
		r.log.Error("otlp logs ingest", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if isJSON {
		w.Header().Set("Content-Type", "application/json")
		if ps := resp.PartialSuccess; ps != nil {
			b, _ := json.Marshal(map[string]any{"partialSuccess": map[string]any{
				"rejectedLogRecords": ps.RejectedLogRecords, "errorMessage": ps.ErrorMessage}})
			w.Write(b)
		} else {
			w.Write([]byte("{}"))
		}
		return
	}
	out, _ := resp.MarshalVT()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Write(out)
}

// exportLogs converts, checks the plan limit and stores one request.
func (r *Receiver) exportLogs(orgID int64, req *otlpv1.ExportLogsServiceRequest) (*otlpv1.ExportLogsServiceResponse, error) {
	if e := r.quota.Blocked(orgID); e != nil {
		return nil, e
	}
	recs, rejected := convertLogs(req, time.Now())
	var size int64
	for _, rec := range recs {
		size += int64(len(rec.Entry.Msg))
	}
	if err := r.quota.Take(orgID, quota.LogBytes, size); err != nil {
		return &otlpv1.ExportLogsServiceResponse{PartialSuccess: &otlpv1.ExportLogsPartialSuccess{
			RejectedLogRecords: int64(len(recs) + rejected), ErrorMessage: err.Error()}}, nil
	}
	if len(recs) > 0 {
		if err := r.logs.Append(orgID, recs); err != nil {
			return nil, err
		}
		selfstats.LogLines.Add(int64(len(recs)))
	}
	resp := &otlpv1.ExportLogsServiceResponse{}
	if rejected > 0 {
		resp.PartialSuccess = &otlpv1.ExportLogsPartialSuccess{RejectedLogRecords: int64(rejected),
			ErrorMessage: "log records over the per-request limit were dropped"}
	}
	return resp, nil
}

// convertLogs turns an export into log lines; it returns how many records
// were dropped (over the per-request limit).
func convertLogs(req *otlpv1.ExportLogsServiceRequest, now time.Time) ([]logstore.Record, int) {
	var out []logstore.Record
	rejected := 0
	for _, rl := range req.ResourceLogs {
		var service, host string
		if rl.Resource != nil {
			for _, kv := range rl.Resource.Attributes {
				switch kv.Key {
				case "service.name":
					service = anyString(kv.Value, 0)
				case "host.name":
					host = anyString(kv.Value, 0)
				}
			}
		}
		for _, sl := range rl.ScopeLogs {
			source := "otlp"
			if sl.Scope != nil && sl.Scope.Name != "" {
				source = sl.Scope.Name
			}
			for _, lr := range sl.LogRecords {
				if len(out) >= maxLogRecords {
					rejected++
					continue
				}
				out = append(out, logRecord(lr, service, host, source, now))
			}
		}
	}
	return out, rejected
}

func logRecord(lr *otlpv1.LogRecord, service, host, source string, now time.Time) logstore.Record {
	ts := int64(lr.TimeUnixNano)
	if ts == 0 {
		ts = int64(lr.ObservedTimeUnixNano)
	}
	if ts <= 0 || time.Unix(0, ts).After(now.Add(maxLogFutureSkew)) {
		ts = now.UnixNano()
	}
	rec := logstore.Record{
		Labels: logstore.Labels{
			Host:    cut(host, maxLogLabel),
			Service: cut(service, maxLogLabel),
			Source:  cut(source, maxLogLabel),
			Level:   severityLevel(lr.SeverityNumber, lr.SeverityText),
		},
		Entry: logstore.Entry{Ts: ts, Msg: cut(anyString(lr.Body, 0), maxLogMessage)},
	}
	if len(lr.TraceId) == 16 {
		rec.Entry.Fields = append(rec.Entry.Fields, logstore.Field{Key: "trace_id", Value: hex.EncodeToString(lr.TraceId)})
	}
	for _, kv := range lr.Attributes {
		if len(rec.Entry.Fields) >= maxLogFields {
			break
		}
		if kv.Key == "" || len(kv.Key) > maxLogFieldKey {
			continue
		}
		rec.Entry.Fields = append(rec.Entry.Fields, logstore.Field{Key: kv.Key, Value: cut(anyString(kv.Value, 0), maxLogFieldValue)})
	}
	return rec
}

// severityLevel maps OTLP severity onto the stored levels: numbers 1–8
// are trace/debug, 9–12 info, 13–16 warn, 17–24 error/fatal; without a
// number the text is used.
func severityLevel(num int32, text string) string {
	switch {
	case num >= 17:
		return "error"
	case num >= 13:
		return "warn"
	case num >= 9:
		return "info"
	case num >= 1:
		return "debug"
	}
	switch t := strings.ToLower(text); {
	case strings.HasPrefix(t, "err"), strings.HasPrefix(t, "fatal"), strings.HasPrefix(t, "crit"), t == "alert", t == "emergency":
		return "error"
	case strings.HasPrefix(t, "warn"):
		return "warn"
	case t == "info", t == "notice":
		return "info"
	case t == "debug", t == "trace":
		return "debug"
	}
	return ""
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ---- gRPC LogsService ----

var logsServiceDesc = grpc.ServiceDesc{
	ServiceName: "opentelemetry.proto.collector.logs.v1.LogsService",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{
		MethodName: "Export",
		Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			in := &otlpv1.ExportLogsServiceRequest{}
			if err := dec(in); err != nil {
				return nil, err
			}
			return srv.(*Receiver).grpcExportLogs(ctx, in)
		},
	}},
	Metadata: "opentelemetry/proto/collector/logs/v1/logs_service.proto",
}

func (r *Receiver) grpcExportLogs(ctx context.Context, in *otlpv1.ExportLogsServiceRequest) (*otlpv1.ExportLogsServiceResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	var token string
	if v := md.Get("authorization"); len(v) > 0 {
		token = v[0]
	}
	orgID, ok := r.orgFor(token)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "invalid or missing ingest key (authorization: Bearer <key>)")
	}
	resp, err := r.exportLogs(orgID, in)
	var qe *quota.Error
	switch {
	case errors.As(err, &qe):
		return nil, status.Error(codes.PermissionDenied, qe.Msg)
	case errors.Is(err, logstore.ErrBackpressure):
		return nil, status.Error(codes.Unavailable, "busy, retry later")
	case err != nil:
		r.log.Error("otlp logs ingest", "err", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return resp, nil
}

// ---- OTLP/JSON for logs ----

type jsonLogsRequest struct {
	ResourceLogs []struct {
		Resource *struct {
			Attributes []jsonKV `json:"attributes"`
		} `json:"resource"`
		ScopeLogs []struct {
			Scope *struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"scope"`
			LogRecords []struct {
				Time           json.Number `json:"timeUnixNano"`
				ObservedTime   json.Number `json:"observedTimeUnixNano"`
				SeverityNumber int32       `json:"severityNumber"`
				SeverityText   string      `json:"severityText"`
				Body           *jsonValue  `json:"body"`
				Attributes     []jsonKV    `json:"attributes"`
				TraceID        string      `json:"traceId"`
				SpanID         string      `json:"spanId"`
				EventName      string      `json:"eventName"`
			} `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

// decodeLogsJSON parses an OTLP/JSON logs export into msg (IDs are hex).
func decodeLogsJSON(data []byte, msg *otlpv1.ExportLogsServiceRequest) error {
	var req jsonLogsRequest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return err
	}
	for _, rl := range req.ResourceLogs {
		out := &otlpv1.ResourceLogs{}
		if rl.Resource != nil {
			out.Resource = &otlpv1.Resource{Attributes: kvs(rl.Resource.Attributes)}
		}
		for _, sl := range rl.ScopeLogs {
			s := &otlpv1.ScopeLogs{}
			if sl.Scope != nil {
				s.Scope = &otlpv1.InstrumentationScope{Name: sl.Scope.Name, Version: sl.Scope.Version}
			}
			for _, lr := range sl.LogRecords {
				rec := &otlpv1.LogRecord{
					TimeUnixNano: u64(lr.Time), ObservedTimeUnixNano: u64(lr.ObservedTime),
					SeverityNumber: lr.SeverityNumber, SeverityText: lr.SeverityText,
					Attributes: kvs(lr.Attributes), EventName: lr.EventName,
				}
				if lr.Body != nil {
					rec.Body = anyValue(*lr.Body)
				}
				if lr.TraceID != "" {
					id, err := hex.DecodeString(lr.TraceID)
					if err != nil || len(id) != 16 {
						return errors.New("traceId must be 32 hex characters")
					}
					rec.TraceId = id
				}
				if lr.SpanID != "" {
					id, err := hex.DecodeString(lr.SpanID)
					if err != nil || len(id) != 8 {
						return errors.New("spanId must be 16 hex characters")
					}
					rec.SpanId = id
				}
				s.LogRecords = append(s.LogRecords, rec)
			}
			out.ScopeLogs = append(out.ScopeLogs, s)
		}
		msg.ResourceLogs = append(msg.ResourceLogs, out)
	}
	return nil
}
