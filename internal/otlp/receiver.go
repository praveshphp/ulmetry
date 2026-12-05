package otlp

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/selfstats"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
	otlpv1 "github.com/praveshphp/ulmetry/proto/ulmetry/otlp"
)

// Sink receives converted spans (the trace pipeline).
type Sink interface {
	Ingest(orgID int64, spans []tracestore.Span) error
}

// Receiver serves OTLP trace exports over HTTP (/v1/traces) and gRPC.
type Receiver struct {
	keys  *auth.KeyCache
	quota *quota.Service // optional plan limits
	logs  LogSink        // optional: OTLP logs (see logs.go)
	sink  Sink
	log   *slog.Logger
}

const maxBody = 16 << 20 // after decompression

// NewReceiver creates a receiver.
func NewReceiver(keys *auth.KeyCache, sink Sink, log *slog.Logger) *Receiver {
	return &Receiver{keys: keys, sink: sink, log: log}
}

// WithQuota applies plan limits (spans per day, blocked orgs).
func (r *Receiver) WithQuota(q *quota.Service) *Receiver {
	r.quota = q
	return r
}

// orgFor resolves the org from an ingest key ("Bearer <key>" or the bare key).
func (r *Receiver) orgFor(header string) (int64, bool) {
	token := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(header), "Bearer "))
	k, ok := r.keys.Lookup(token)
	if !ok || k.Kind != sqlstore.KindIngest {
		return 0, false
	}
	return k.OrgID, true
}

// export converts and ingests one request; it returns the partial-success
// response OTLP expects.
func (r *Receiver) export(orgID int64, req *otlpv1.ExportTraceServiceRequest) (*otlpv1.ExportTraceServiceResponse, error) {
	if e := r.quota.Blocked(orgID); e != nil {
		return nil, e
	}
	spans, rejected := convert(req)
	// Over the daily span limit: OTLP's "partial success" tells the
	// exporter the spans were refused, without making it retry them.
	if err := r.quota.Take(orgID, quota.Spans, int64(len(spans))); err != nil {
		return &otlpv1.ExportTraceServiceResponse{PartialSuccess: &otlpv1.ExportTracePartialSuccess{
			RejectedSpans: int64(len(spans) + rejected), ErrorMessage: err.Error()}}, nil
	}
	if err := r.sink.Ingest(orgID, spans); err != nil {
		return nil, err
	}
	selfstats.Spans.Add(int64(len(spans)))
	resp := &otlpv1.ExportTraceServiceResponse{}
	if rejected > 0 {
		resp.PartialSuccess = &otlpv1.ExportTracePartialSuccess{RejectedSpans: int64(rejected),
			ErrorMessage: "spans with invalid trace/span IDs or over the per-request limit were dropped"}
	}
	return resp, nil
}

// ServeHTTP implements OTLP/HTTP: POST /v1/traces with a protobuf or JSON
// body, optionally gzip-compressed.
func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	orgID, raw, isJSON, ok := r.readExport(w, req)
	if !ok {
		return
	}
	var err error
	msg := &otlpv1.ExportTraceServiceRequest{}
	if isJSON {
		err = decodeJSON(raw, msg)
	} else {
		err = msg.UnmarshalVT(raw)
	}
	if err != nil {
		http.Error(w, "bad OTLP payload: "+err.Error(), http.StatusBadRequest)
		return
	}
	resp, err := r.export(orgID, msg)
	var qe *quota.Error
	if errors.As(err, &qe) { // suspended or trial over: not retryable
		http.Error(w, qe.Msg, http.StatusForbidden)
		return
	}
	if errors.Is(err, tracestore.ErrBackpressure) {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "busy, retry later", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		r.log.Error("otlp ingest", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if isJSON {
		w.Header().Set("Content-Type", "application/json")
		if resp.PartialSuccess != nil {
			fmt.Fprintf(w, `{"partialSuccess":{"rejectedSpans":"%d","errorMessage":%q}}`, resp.PartialSuccess.RejectedSpans, resp.PartialSuccess.ErrorMessage)
		} else {
			w.Write([]byte("{}"))
		}
		return
	}
	out, _ := resp.MarshalVT()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Write(out)
}

// readExport does what every OTLP/HTTP export shares: POST only, the
// ingest key, an optionally gzipped body with a size cap. It writes the
// error itself and reports ok=false.
func (r *Receiver) readExport(w http.ResponseWriter, req *http.Request) (orgID int64, raw []byte, isJSON, ok bool) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return 0, nil, false, false
	}
	orgID, ok = r.orgFor(req.Header.Get("Authorization"))
	if !ok {
		http.Error(w, "invalid or missing ingest key (Authorization: Bearer <key>)", http.StatusUnauthorized)
		return 0, nil, false, false
	}
	var body io.Reader = http.MaxBytesReader(w, req.Body, maxBody)
	if req.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(body)
		if err != nil {
			http.Error(w, "bad gzip body", http.StatusBadRequest)
			return 0, nil, false, false
		}
		defer zr.Close()
		body = io.LimitReader(zr, maxBody+1)
	}
	raw, err := io.ReadAll(body)
	if err != nil || len(raw) > maxBody {
		http.Error(w, "body too large or unreadable", http.StatusRequestEntityTooLarge)
		return 0, nil, false, false
	}
	return orgID, raw, strings.HasPrefix(req.Header.Get("Content-Type"), "application/json"), true
}

// ---- gRPC ----

// vtCodec encodes gRPC messages with vtprotobuf (no reflection) instead of
// the default protobuf codec.
type vtCodec struct{}

type vtMessage interface {
	MarshalVT() ([]byte, error)
	UnmarshalVT([]byte) error
}

func (vtCodec) Name() string { return "proto" }

func (vtCodec) Marshal(v any) (mem.BufferSlice, error) {
	m, ok := v.(vtMessage)
	if !ok {
		return nil, fmt.Errorf("otlp codec: unsupported type %T", v)
	}
	b, err := m.MarshalVT()
	if err != nil {
		return nil, err
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (vtCodec) Unmarshal(data mem.BufferSlice, v any) error {
	m, ok := v.(vtMessage)
	if !ok {
		return fmt.Errorf("otlp codec: unsupported type %T", v)
	}
	// Materialize copies the (possibly chunked) data into one slice we own.
	return m.UnmarshalVT(data.Materialize())
}

// traceServiceDesc registers the OTLP TraceService by hand, with the
// official service name so standard exporters find it.
var traceServiceDesc = grpc.ServiceDesc{
	ServiceName: "opentelemetry.proto.collector.trace.v1.TraceService",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{
		MethodName: "Export",
		Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			in := &otlpv1.ExportTraceServiceRequest{}
			if err := dec(in); err != nil {
				return nil, err
			}
			return srv.(*Receiver).grpcExport(ctx, in)
		},
	}},
	Metadata: "opentelemetry/proto/collector/trace/v1/trace_service.proto",
}

func (r *Receiver) grpcExport(ctx context.Context, in *otlpv1.ExportTraceServiceRequest) (*otlpv1.ExportTraceServiceResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	var token string
	if v := md.Get("authorization"); len(v) > 0 {
		token = v[0]
	}
	orgID, ok := r.orgFor(token)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "invalid or missing ingest key (authorization: Bearer <key>)")
	}
	resp, err := r.export(orgID, in)
	var qe *quota.Error
	if errors.As(err, &qe) {
		return nil, status.Error(codes.PermissionDenied, qe.Msg)
	}
	if errors.Is(err, tracestore.ErrBackpressure) {
		return nil, status.Error(codes.Unavailable, "busy, retry later") // exporters retry Unavailable
	}
	if err != nil {
		r.log.Error("otlp ingest", "err", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return resp, nil
}

// GRPCServer returns a gRPC server with the TraceService registered.
func (r *Receiver) GRPCServer() *grpc.Server {
	s := grpc.NewServer(grpc.ForceServerCodecV2(vtCodec{}), grpc.MaxRecvMsgSize(maxBody))
	s.RegisterService(&traceServiceDesc, r)
	if r.logs != nil {
		s.RegisterService(&logsServiceDesc, r)
	}
	return s
}

// IsGRPC reports whether an HTTP request is a gRPC call, so the main port
// can route it to the gRPC server.
func IsGRPC(req *http.Request) bool {
	return req.ProtoMajor == 2 && strings.HasPrefix(req.Header.Get("Content-Type"), "application/grpc")
}
