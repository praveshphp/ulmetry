package otlp

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	respb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
)

type logRecorder struct {
	mu   sync.Mutex
	org  int64
	recs []logstore.Record
}

func (l *logRecorder) Append(org int64, recs []logstore.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.org = org
	l.recs = append(l.recs, recs...)
	return nil
}

func str(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

// officialLogs builds an export with the official OTLP Go types, so the
// test checks wire compatibility rather than our own encoding.
func officialLogs() *collogs.ExportLogsServiceRequest {
	return &collogs.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &respb.Resource{Attributes: []*commonpb.KeyValue{
			{Key: "service.name", Value: str("wp-shop")}, {Key: "host.name", Value: str("shared-17")}}},
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope: &commonpb.InstrumentationScope{Name: "ulmetry-wordpress"},
			LogRecords: []*logspb.LogRecord{
				{TimeUnixNano: 1_796_000_000_000_000_000, SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
					Body:       str("PHP Fatal error: Uncaught Error in shop.php:12"),
					Attributes: []*commonpb.KeyValue{{Key: "code.filepath", Value: str("shop.php")}},
					TraceId:    bytes.Repeat([]byte{0xab}, 16), SpanId: bytes.Repeat([]byte{1}, 8)},
				{SeverityText: "WARNING", Body: str("deprecated call")},
			},
		}},
	}}}
}

func checkLogs(t *testing.T, got []logstore.Record) {
	t.Helper()
	if len(got) != 2 {
		t.Fatalf("records = %d", len(got))
	}
	a := got[0]
	if a.Labels.Service != "wp-shop" || a.Labels.Host != "shared-17" || a.Labels.Source != "ulmetry-wordpress" || a.Labels.Level != "error" {
		t.Errorf("labels = %+v", a.Labels)
	}
	if a.Entry.Ts != 1_796_000_000_000_000_000 || !strings.HasPrefix(a.Entry.Msg, "PHP Fatal error") {
		t.Errorf("entry = %+v", a.Entry)
	}
	if len(a.Entry.Fields) != 2 || a.Entry.Fields[0].Key != "trace_id" || a.Entry.Fields[0].Value != strings.Repeat("ab", 16) {
		t.Errorf("fields = %+v", a.Entry.Fields)
	}
	if got[1].Labels.Level != "warn" || got[1].Entry.Ts == 0 {
		t.Errorf("second = %+v", got[1])
	}
}

func TestLogsHTTPProtobuf(t *testing.T) {
	r, _, key := setup(t)
	lr := &logRecorder{}
	r.WithLogs(lr)
	body, _ := proto.Marshal(officialLogs())
	req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	r.ServeLogs(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp collogs.ExportLogsServiceResponse
	if err := proto.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response not OTLP: %v", err)
	}
	checkLogs(t, lr.recs)

	req = httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(body))
	rec = httptest.NewRecorder()
	r.ServeLogs(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no key: %d", rec.Code)
	}
}

func TestLogsHTTPJSON(t *testing.T) {
	r, _, key := setup(t)
	lr := &logRecorder{}
	r.WithLogs(lr)
	js := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"wp-shop"}},{"key":"host.name","value":{"stringValue":"shared-17"}}]},
	"scopeLogs":[{"scope":{"name":"ulmetry-wordpress"},"logRecords":[
	{"timeUnixNano":"1796000000000000000","severityNumber":17,"body":{"stringValue":"PHP Fatal error: Uncaught Error in shop.php:12"},
	 "attributes":[{"key":"code.filepath","value":{"stringValue":"shop.php"}}],"traceId":"abababababababababababababababab","spanId":"0101010101010101"},
	{"severityText":"WARNING","body":{"stringValue":"deprecated call"}}]}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/logs", strings.NewReader(js))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	r.ServeLogs(rec, req)
	if rec.Code != 200 || rec.Body.String() != "{}" {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	checkLogs(t, lr.recs)
}

func TestLogsGRPC(t *testing.T) {
	r, _, key := setup(t)
	lr := &logRecorder{}
	r.WithLogs(lr)
	srv := r.GRPCServer()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go srv.Serve(ln)
	defer srv.Stop()
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+key)
	if _, err := collogs.NewLogsServiceClient(conn).Export(ctx, officialLogs()); err != nil {
		t.Fatalf("export: %v", err)
	}
	checkLogs(t, lr.recs)
}

func TestSeverityLevel(t *testing.T) {
	cases := map[string]string{"1/": "debug", "9/": "info", "13/": "warn", "21/": "error", "0/Notice": "info", "0/CRITICAL": "error", "0/whatever": ""}
	for in, want := range cases {
		var n int32
		parts := strings.SplitN(in, "/", 2)
		for _, c := range parts[0] {
			n = n*10 + int32(c-'0')
		}
		if got := severityLevel(n, parts[1]); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}
