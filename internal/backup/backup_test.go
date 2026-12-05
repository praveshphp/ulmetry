package backup

import (
	"archive/tar"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/chunkenc"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

var quiet = slog.New(slog.DiscardHandler)

type stores struct {
	sql     *sqlstore.Store
	metrics *metricstore.Manager
	logs    *logstore.Manager
	traces  *tracestore.Manager
}

func openAll(t *testing.T, dir string) *stores {
	t.Helper()
	sql, err := sqlstore.Open(context.Background(), filepath.Join(dir, "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := &stores{sql: sql, metrics: metricstore.New(dir, metricstore.Options{}, quiet),
		logs: logstore.NewManager(dir, logstore.Options{}, quiet), traces: tracestore.NewManager(dir, tracestore.Options{}, quiet)}
	t.Cleanup(s.close)
	return s
}

func (s *stores) close() { s.traces.Close(); s.logs.Close(); s.metrics.Close(); s.sql.Close() }

func (s *stores) sources(dir string) Sources {
	return Sources{DataDir: dir, SQL: s.sql, Metrics: s.metrics, Logs: s.logs, Traces: s.traces}
}

func TestBackupRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := openAll(t, dataDir)
	org, err := st.sql.CreateOrg(ctx, "Acme", "acme")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dataDir, "secret.key"), []byte("k3y"), 0o600)
	now := time.Now()

	// Metrics: 100 samples, all still in the TSDB head (not yet a block).
	st.metrics.Use(org.ID, func(db *tsdb.DB) error {
		app := db.AppenderV2(ctx)
		for i := 0; i < 100; i++ {
			app.Append(0, labels.FromStrings("__name__", "system_load1"), 0, now.Add(time.Duration(i-100)*10*time.Second).UnixMilli(), float64(i), nil, nil, storage.AOptions{})
		}
		return app.Commit()
	})
	// Logs: one sealed batch and one still in the WAL head.
	logRec := func(msg string, ts time.Time) logstore.Record {
		return logstore.Record{Labels: logstore.Labels{HostID: 1, Host: "web1", Service: "app", Source: "x.log", Level: "info"},
			Entry: logstore.Entry{Ts: ts.UnixNano(), Msg: msg}}
	}
	st.logs.Append(org.ID, []logstore.Record{logRec("sealed line", now.Add(-time.Minute))})
	st.logs.Flush()
	st.logs.Append(org.ID, []logstore.Record{logRec("unsealed line", now)})
	// Traces: one span in the head.
	tid := tracestore.TraceID{1, 2, 3}
	st.traces.Append(org.ID, []tracestore.Span{{TraceID: tid, SpanID: tracestore.SpanID{1}, Name: "GET /", Service: "shop",
		Start: now.UnixNano(), End: now.Add(time.Millisecond).UnixNano()}})

	backupDir := t.TempDir()
	info, err := Create(ctx, st.sources(dataDir), backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size == 0 || !strings.HasPrefix(info.Name, filePrefix) {
		t.Fatalf("info = %+v", info)
	}
	if ents, _ := filepath.Glob(filepath.Join(dataDir, ".backup-staging-*")); len(ents) != 0 {
		t.Errorf("staging folder left behind: %v", ents)
	}
	// The live stores keep working after the backup.
	if err := st.logs.Append(org.ID, []logstore.Record{logRec("after backup", now)}); err != nil {
		t.Fatal(err)
	}

	restored := filepath.Join(t.TempDir(), "restored")
	man, err := Restore(filepath.Join(backupDir, info.Name), restored)
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Orgs) != 1 || man.Orgs[0] != org.ID {
		t.Errorf("manifest = %+v", man)
	}
	if b, _ := os.ReadFile(filepath.Join(restored, "secret.key")); string(b) != "k3y" {
		t.Error("secret key missing")
	}

	rs := openAll(t, restored)
	var n int
	rs.metrics.Use(org.ID, func(db *tsdb.DB) error {
		q, _ := db.Querier(0, now.Add(time.Hour).UnixMilli())
		defer q.Close()
		ss := q.Select(ctx, false, nil, labels.MustNewMatcher(labels.MatchEqual, "__name__", "system_load1"))
		for ss.Next() {
			it := ss.At().Iterator(nil)
			for it.Next() == chunkenc.ValFloat {
				n++
			}
		}
		return nil
	})
	if n != 100 {
		t.Errorf("restored metric samples = %d, want 100", n)
	}
	res, err := rs.logs.Search(org.ID, logstore.Query{Start: now.Add(-time.Hour).UnixNano(), End: now.Add(time.Hour).UnixNano(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for _, h := range res.Hits {
		msgs = append(msgs, h.Entry.Msg)
	}
	if len(msgs) != 2 || msgs[0] != "unsealed line" || msgs[1] != "sealed line" {
		t.Errorf("restored logs = %q", msgs)
	}
	if spans, _ := rs.traces.Get(org.ID, tid); len(spans) != 1 {
		t.Errorf("restored trace spans = %d", len(spans))
	}
	if o, err := rs.sql.GetOrg(ctx, org.ID); err != nil || o.Slug != "acme" {
		t.Errorf("restored org: %v", err)
	}

	// Restoring over existing data is refused.
	if _, err := Restore(filepath.Join(backupDir, info.Name), restored); err == nil {
		t.Error("restore into a non-empty folder was allowed")
	}
}

func TestRestoreRejectsUnsafePaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evil.tar.zst")
	f, _ := os.Create(path)
	zw, _ := zstd.NewWriter(f)
	tw := tar.NewWriter(zw)
	// A valid manifest first, so the restore really reaches the bad entry.
	for _, e := range [][2]string{{manifestName, `{"format":1}`}, {"../escape.txt", "x"}} {
		tw.WriteHeader(&tar.Header{Name: e[0], Mode: 0o600, Size: int64(len(e[1])), Typeflag: tar.TypeReg})
		tw.Write([]byte(e[1]))
	}
	tw.Close()
	zw.Close()
	f.Close()
	dir := filepath.Join(t.TempDir(), "data")
	if _, err := Restore(path, dir); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("archive with ../ path: err = %v, want unsafe path", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.txt")); err == nil {
		t.Fatal("file written outside the data folder")
	}
}

func TestPrune(t *testing.T) {
	dir := t.TempDir()
	for _, ts := range []string{"20261201-010000", "20261202-010000", "20261203-010000", "20261204-010000"} {
		os.WriteFile(filepath.Join(dir, filePrefix+ts+fileSuffix), []byte("x"), 0o600)
	}
	if err := Prune(dir, 2); err != nil {
		t.Fatal(err)
	}
	list, _ := List(dir)
	if len(list) != 2 || !strings.Contains(list[0].Name, "20261204") || !strings.Contains(list[1].Name, "20261203") {
		t.Errorf("kept = %+v", list)
	}
}
