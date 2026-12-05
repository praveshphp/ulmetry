package otlp

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

type recorder struct {
	mu    sync.Mutex
	org   int64
	spans []tracestore.Span
}

func (r *recorder) Ingest(org int64, spans []tracestore.Span) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.org = org
	r.spans = append(r.spans, spans...)
	return nil
}

func setup(t *testing.T) (*Receiver, *recorder, string) {
	ctx := context.Background()
	store, err := sqlstore.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	org, _ := store.CreateOrg(ctx, "A", "a")
	key, _, _ := store.CreateAPIKey(ctx, org.ID, "apps", sqlstore.KindIngest)
	keys := auth.NewKeyCache(store, slog.New(slog.DiscardHandler))
	keys.Reload(ctx)
	rec := &recorder{}
	return NewReceiver(keys, rec, slog.New(slog.DiscardHandler)), rec, key
}

// emit produces one trace with the official SDK: a server span with HTTP
// attributes and a failing child database span with an exception event.
func emit(t *testing.T, exp sdktrace.SpanExporter) {
	ctx := context.Background()
	res := resource.NewSchemaless(attribute.String("service.name", "shop-api"), attribute.String("host.name", "web1"),
		attribute.String("deployment.environment", "prod"))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithResource(res))
	tr := tp.Tracer("test")
	ctx, root := tr.Start(ctx, "GET /checkout", trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("http.route", "/checkout"), attribute.String("http.request.method", "GET"), attribute.Int("http.response.status_code", 500)))
	_, child := tr.Start(ctx, "SELECT orders", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("db.system", "mysql"), attribute.StringSlice("tags", []string{"a", "b"})))
	child.RecordError(errors.New("deadlock found"))
	child.SetStatus(codes.Error, "deadlock found")
	child.End()
	root.End()
	if err := tp.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func checkSpans(t *testing.T, rec *recorder) {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.org == 0 || len(rec.spans) != 2 {
		t.Fatalf("org %d, spans %d", rec.org, len(rec.spans))
	}
	var root, child tracestore.Span
	for _, s := range rec.spans {
		if s.ParentID.IsZero() {
			root = s
		} else {
			child = s
		}
	}
	if root.Name != "GET /checkout" || root.Kind != tracestore.KindServer || root.Service != "shop-api" || root.Host != "web1" ||
		root.Attr("http.route") != "/checkout" || root.Attr("http.response.status_code") != "500" || root.Attr("resource.deployment.environment") != "prod" {
		t.Errorf("root = %+v", root)
	}
	if child.ParentID != root.SpanID || child.TraceID != root.TraceID || child.StatusCode != tracestore.StatusError ||
		child.StatusMsg != "deadlock found" || child.Attr("tags") != "[a, b]" || len(child.Events) != 1 || child.Events[0].Name != "exception" {
		t.Errorf("child = %+v", child)
	}
	if root.End <= root.Start {
		t.Errorf("timestamps: %d..%d", root.Start, root.End)
	}
}

func TestOfficialHTTPExporter(t *testing.T) {
	r, rec, key := setup(t)
	srv := httptest.NewServer(r)
	defer srv.Close()
	exp, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpointURL(srv.URL+"/v1/traces"),
		otlptracehttp.WithHeaders(map[string]string{"Authorization": "Bearer " + key}),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
	if err != nil {
		t.Fatal(err)
	}
	emit(t, exp)
	checkSpans(t, rec)
}

func TestOfficialGRPCExporter(t *testing.T) {
	r, rec, key := setup(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := r.GRPCServer()
	go gs.Serve(ln)
	defer gs.Stop()
	exp, err := otlptracegrpc.New(context.Background(),
		otlptracegrpc.WithEndpoint(ln.Addr().String()), otlptracegrpc.WithInsecure(),
		otlptracegrpc.WithHeaders(map[string]string{"authorization": "Bearer " + key}))
	if err != nil {
		t.Fatal(err)
	}
	emit(t, exp)
	checkSpans(t, rec)
}

func TestRejectsBadKey(t *testing.T) {
	r, rec, _ := setup(t)
	srv := httptest.NewServer(r)
	defer srv.Close()
	exp, _ := otlptracehttp.New(context.Background(), otlptracehttp.WithEndpointURL(srv.URL+"/v1/traces"),
		otlptracehttp.WithHeaders(map[string]string{"Authorization": "Bearer ulm_wrong"}),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	_, s := tp.Tracer("t").Start(context.Background(), "x")
	s.End()
	tp.Shutdown(context.Background())
	if len(rec.spans) != 0 {
		t.Error("spans accepted with a wrong key")
	}
}

func TestJSONExport(t *testing.T) {
	r, rec, key := setup(t)
	body := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"curl-app"}}]},
	  "scopeSpans":[{"scope":{"name":"manual"},"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174",
	  "name":"job","kind":1,"startTimeUnixNano":"1733400000000000000","endTimeUnixNano":"1733400000250000000",
	  "attributes":[{"key":"rows","value":{"intValue":"42"}}],"status":{"code":2,"message":"failed"}}]}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/traces", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 || len(rec.spans) != 1 {
		t.Fatalf("status %d spans %d: %s", w.Code, len(rec.spans), w.Body)
	}
	s := rec.spans[0]
	if s.TraceID.String() != "5b8efff798038103d269b633813fc60c" || s.Service != "curl-app" || s.Attr("rows") != "42" ||
		s.End-s.Start != int64(250*time.Millisecond) || s.StatusCode != tracestore.StatusError {
		t.Errorf("span = %+v", s)
	}
}
