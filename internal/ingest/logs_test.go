package ingest

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

func newLogsEnv(t *testing.T) (*env, *LogsHandler, *logstore.Manager) {
	e := newEnv(t)
	lm := logstore.NewManager(filepath.Join(t.TempDir(), "data"), logstore.Options{}, e.h.log)
	t.Cleanup(func() { lm.Close() })
	return e, NewLogsHandler(e.h.in.keys, e.reg, lm, e.h.log), lm
}

func postLogs(t *testing.T, h *LogsHandler, key string, b *pb.LogBatch) *httptest.ResponseRecorder {
	raw, _ := b.MarshalVT()
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/logs", bytes.NewReader(testEncoder.EncodeAll(raw, nil)))
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func logBatch(machine string, now time.Time, msgs ...string) *pb.LogBatch {
	b := &pb.LogBatch{Host: &pb.HostInfo{Hostname: "web1", MachineId: machine}}
	for _, m := range msgs {
		b.Entries = append(b.Entries, &pb.LogEntry{TimestampNs: now.UnixNano(), Source: "/var/log/app.log", Service: "app", Level: "ERROR", Message: m,
			Fields: []*pb.Label{{Name: "status", Value: "500"}}})
	}
	return b
}

func search(t *testing.T, lm *logstore.Manager, org int64, text string) []logstore.Hit {
	now := time.Now()
	r, err := lm.Search(org, logstore.Query{Start: now.Add(-time.Hour).UnixNano(), End: now.Add(time.Hour).UnixNano(), Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return r.Hits
}

func TestLogIngest(t *testing.T) {
	e, h, lm := newLogsEnv(t)
	now := time.Now()
	if rec := postLogs(t, h, e.readA, logBatch("m1", now, "x")); rec.Code != http.StatusUnauthorized {
		t.Errorf("read key: %d", rec.Code)
	}
	rec := postLogs(t, h, e.keyA, logBatch("m1", now, "database connection refused", strings.Repeat("y", 100<<10)))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	hits := search(t, lm, e.orgA, "refused")
	if len(hits) != 1 {
		t.Fatalf("found %d", len(hits))
	}
	l := hits[0].Labels
	if l.HostID != 1 || l.Host != "web1" || l.Level != "error" || l.Service != "app" {
		t.Errorf("labels = %+v (level must be normalised, host set by server)", l)
	}
	long := search(t, lm, e.orgA, "")
	for _, hit := range long {
		if len(hit.Entry.Msg) > maxMessageLen {
			t.Errorf("message not truncated: %d bytes", len(hit.Entry.Msg))
		}
	}
	// Org B can't see org A's logs.
	if got := search(t, lm, e.orgB, "refused"); len(got) != 0 {
		t.Errorf("org B sees %d of org A's lines", len(got))
	}
}

func TestLogIngestFutureTimestampClamped(t *testing.T) {
	e, h, lm := newLogsEnv(t)
	b := logBatch("m1", time.Now().Add(48*time.Hour), "from the future")
	if rec := postLogs(t, h, e.keyA, b); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	hits := search(t, lm, e.orgA, "future")
	if len(hits) != 1 || time.Until(time.Unix(0, hits[0].Entry.Ts)) > time.Minute {
		t.Errorf("future timestamp not clamped: %v", hits)
	}
}
