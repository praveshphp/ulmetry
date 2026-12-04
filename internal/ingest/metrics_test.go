package ingest

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

type env struct {
	h       *MetricsHandler
	store   *sqlstore.Store
	reg     *hosts.Registry
	metrics *metricstore.Manager
	keyA    string // ingest key of org A
	keyB    string // ingest key of org B
	readA   string // read key of org A (must be refused for ingest)
	orgA    int64
	orgB    int64
}

func newEnv(t testing.TB) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	store, err := sqlstore.Open(ctx, filepath.Join(dir, "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	a, _ := store.CreateOrg(ctx, "A", "a")
	b, _ := store.CreateOrg(ctx, "B", "b")
	keyA, _, _ := store.CreateAPIKey(ctx, a.ID, "agents", sqlstore.KindIngest)
	keyB, _, _ := store.CreateAPIKey(ctx, b.ID, "agents", sqlstore.KindIngest)
	readA, _, _ := store.CreateAPIKey(ctx, a.ID, "reader", sqlstore.KindRead)

	keys := auth.NewKeyCache(store, log)
	if err := keys.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	reg := hosts.NewRegistry(store, log)
	m := metricstore.New(filepath.Join(dir, "data"), metricstore.Options{}, log)
	t.Cleanup(func() { m.Close() })
	return &env{
		h: NewMetricsHandler(keys, reg, m, log), store: store, reg: reg, metrics: m,
		keyA: keyA, keyB: keyB, readA: readA, orgA: a.ID, orgB: b.ID,
	}
}

func testBatch(machine string, ts time.Time) *pb.MetricBatch {
	return &pb.MetricBatch{
		Host:            &pb.HostInfo{Hostname: "web1", MachineId: machine, Os: "linux", CpuCores: 4},
		TimestampMs:     ts.UnixMilli(),
		IntervalSeconds: 10,
		Samples: []*pb.Sample{
			{Name: "system_cpu_usage_percent", Value: 37.5},
			{Name: "system_memory_used_percent", Value: 61},
			{Name: "system_filesystem_used_percent", Value: 80, Labels: []*pb.Label{
				{Name: "mountpoint", Value: "/"}, {Name: "device", Value: "/dev/sda1"}, {Name: "fstype", Value: "ext4"}}},
			{Name: "system_disk_read_bytes_per_second", Value: 1024, Labels: []*pb.Label{{Name: "device", Value: "sda"}}},
		},
		Processes: []*pb.Process{{Pid: 1, Name: "nginx", CpuPercent: 12}},
	}
}

func encode(t testing.TB, b *pb.MetricBatch) []byte {
	raw, err := b.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return testEncoder.EncodeAll(raw, nil)
}

// One shared encoder: creating one allocates several MB, which would
// swamp the benchmark. EncodeAll is safe for concurrent use.
var testEncoder, _ = zstd.NewWriter(nil)

func (e *env) post(t testing.TB, key string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/metrics", bytes.NewReader(body))
	req.Header.Set("Content-Encoding", "zstd")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// series returns the label sets of all series named name in org's TSDB.
func (e *env) series(t testing.TB, org int64, name string) []labels.Labels {
	var out []labels.Labels
	err := e.metrics.Use(org, func(db *tsdb.DB) error {
		q, err := db.Querier(0, time.Now().Add(time.Hour).UnixMilli())
		if err != nil {
			return err
		}
		defer q.Close()
		ss := q.Select(context.Background(), false, nil, labels.MustNewMatcher(labels.MatchEqual, "__name__", name))
		for ss.Next() {
			out = append(out, ss.At().Labels())
		}
		return ss.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIngestAuth(t *testing.T) {
	e := newEnv(t)
	body := encode(t, testBatch("m1", time.Now()))
	for name, key := range map[string]string{"no key": "", "wrong key": "ulm_nope", "read key": e.readA} {
		if rec := e.post(t, key, body); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
	}
}

func TestIngestStoresSamplesAndLiveState(t *testing.T) {
	e := newEnv(t)
	rec := e.post(t, e.keyA, encode(t, testBatch("m1", time.Now())))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp pb.IngestResponse
	if err := resp.UnmarshalVT(rec.Body.Bytes()); err != nil || resp.AcceptedSamples != 4 {
		t.Fatalf("response %+v, %v", &resp, err)
	}

	ss := e.series(t, e.orgA, "system_disk_read_bytes_per_second")
	if len(ss) != 1 {
		t.Fatalf("got %d series", len(ss))
	}
	want := labels.FromStrings("__name__", "system_disk_read_bytes_per_second", "device", "sda", "host", "web1", "host_id", "1")
	if !labels.Equal(ss[0], want) {
		t.Errorf("labels = %s, want %s", ss[0], want)
	}

	live, ok := e.reg.Get(e.orgA, 1)
	if !ok || live.Latest.CPUPercent == nil || *live.Latest.CPUPercent != 37.5 ||
		*live.Latest.DiskPercent != 80 || len(live.Latest.Processes) != 1 || live.Latest.Filesystems[0].MountPoint != "/" {
		t.Errorf("live state = %+v", live)
	}
}

// The core multi-tenant guarantee: the same machine reporting with two
// orgs' keys produces two separate hosts, and neither org sees the other's
// samples.
func TestIngestOrgIsolation(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	if rec := e.post(t, e.keyA, encode(t, testBatch("same-machine", now))); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	b := testBatch("same-machine", now)
	b.Samples = []*pb.Sample{{Name: "only_in_org_b", Value: 1}}
	if rec := e.post(t, e.keyB, encode(t, b)); rec.Code != 200 {
		t.Fatal(rec.Body)
	}

	if got := e.series(t, e.orgA, "only_in_org_b"); len(got) != 0 {
		t.Errorf("org A can see org B's series: %v", got)
	}
	if got := e.series(t, e.orgB, "only_in_org_b"); len(got) != 1 {
		t.Errorf("org B series = %v", got)
	}
	hostsA, _ := e.store.ListHosts(context.Background(), e.orgA)
	hostsB, _ := e.store.ListHosts(context.Background(), e.orgB)
	if len(hostsA) != 1 || len(hostsB) != 1 || hostsA[0].ID == hostsB[0].ID {
		t.Errorf("hosts A=%+v B=%+v", hostsA, hostsB)
	}
	if _, ok := e.reg.Get(e.orgA, hostsB[0].ID); ok {
		t.Error("org A can read org B's live host state")
	}
}

func TestIngestRejectsSpoofedLabels(t *testing.T) {
	e := newEnv(t)
	b := testBatch("m1", time.Now())
	b.Samples = []*pb.Sample{
		{Name: "spoof", Value: 1, Labels: []*pb.Label{{Name: "host_id", Value: "999"}}},
		{Name: "spoof", Value: 1, Labels: []*pb.Label{{Name: "__name__", Value: "x"}}},
		{Name: "bad-name", Value: 1},
		{Name: "ok_metric", Value: 1},
	}
	rec := e.post(t, e.keyA, encode(t, b))
	var resp pb.IngestResponse
	resp.UnmarshalVT(rec.Body.Bytes())
	if rec.Code != 200 || resp.AcceptedSamples != 1 {
		t.Errorf("status %d accepted %d, want 200 and 1", rec.Code, resp.AcceptedSamples)
	}
	if got := e.series(t, e.orgA, "spoof"); len(got) != 0 {
		t.Errorf("spoofed series stored: %v", got)
	}
}

func TestIngestBadPayloads(t *testing.T) {
	e := newEnv(t)
	cases := map[string][]byte{
		"not zstd":     []byte("hello"),
		"not protobuf": func() []byte { enc, _ := zstd.NewWriter(nil); return enc.EncodeAll([]byte{0xff, 0xff, 0xff}, nil) }(),
		"no host":      encode(t, &pb.MetricBatch{TimestampMs: time.Now().UnixMilli()}),
		"future clock": encode(t, testBatch("m1", time.Now().Add(time.Hour))),
		"no timestamp": encode(t, &pb.MetricBatch{Host: &pb.HostInfo{Hostname: "h", MachineId: "m"}}),
	}
	for name, body := range cases {
		if rec := e.post(t, e.keyA, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400 (%s)", name, rec.Code, rec.Body)
		}
	}
}

// BenchmarkIngest measures one agent-sized batch (100 samples) end to end
// through the handler: auth, zstd, protobuf, host lookup, TSDB append.
func BenchmarkIngest(b *testing.B) {
	e := newEnv(b)
	batch := testBatch("bench", time.Now())
	batch.Samples = nil
	for i := range 100 {
		batch.Samples = append(batch.Samples, &pb.Sample{
			Name: "bench_metric", Value: float64(i),
			Labels: []*pb.Label{{Name: "series", Value: fmt.Sprint(i)}},
		})
	}
	ts := time.Now()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		batch.TimestampMs = ts.Add(time.Duration(i) * time.Millisecond).UnixMilli()
		body := encode(b, batch)
		if rec := e.post(b, e.keyA, body); rec.Code != 200 {
			b.Fatal(rec.Body)
		}
	}
	b.ReportMetric(float64(b.N*100)/b.Elapsed().Seconds(), "samples/s")
}
