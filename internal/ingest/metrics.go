// Package ingest receives data from agents. For milestone 1 that is
// MetricBatch over HTTP/2: zstd-compressed Protobuf, authenticated with an
// org's ingest key.
package ingest

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Limits protect the server (and other orgs) from oversized or abusive
// batches. A normal agent batch is ~100 samples and a few KB.
const (
	maxBodyBytes      = 4 << 20  // compressed request body
	maxDecodedBytes   = 32 << 20 // after zstd decompression
	maxSamplesPerReq  = 20000
	maxLabelsPerSmpl  = 16
	maxNameLen        = 200
	maxLabelValueLen  = 512
	maxProcesses      = 100
	maxFutureSkew     = 5 * time.Minute
	maxHostnameLength = 255
)

// MetricsHandler serves POST /ingest/v1/metrics.
type MetricsHandler struct {
	keys    *auth.KeyCache
	hosts   *hosts.Registry
	metrics *metricstore.Manager
	log     *slog.Logger
	dec     *zstd.Decoder

	// Pools of reusable buffers. sync.Pool hands out a previously returned
	// object when one is free (or calls New), which saves allocating
	// fresh multi-KB buffers for every request.
	bodyPool    sync.Pool
	decodedPool sync.Pool
	lblPool     sync.Pool

	now func() time.Time // replaced in tests
}

// NewMetricsHandler wires the handler to its dependencies.
func NewMetricsHandler(keys *auth.KeyCache, reg *hosts.Registry, m *metricstore.Manager, log *slog.Logger) *MetricsHandler {
	// One decoder serves all requests: DecodeAll is safe for concurrent use.
	// WithDecoderMaxMemory rejects "zip bombs" that inflate past the limit.
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(0), // one decoder per CPU
		zstd.WithDecoderMaxMemory(maxDecodedBytes),
	)
	if err != nil {
		panic(err) // only fails on invalid options
	}
	h := &MetricsHandler{keys: keys, hosts: reg, metrics: m, log: log, dec: dec, now: time.Now}
	h.bodyPool.New = func() any { return new(bytes.Buffer) }
	h.decodedPool.New = func() any { b := make([]byte, 0, 64<<10); return &b }
	h.lblPool.New = func() any { b := labels.NewScratchBuilder(8); return &b }
	return h
}

// httpError is an error with the HTTP status to answer with.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func fail(status int, msg string) error { return &httpError{status, msg} }

func (h *MetricsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	resp, err := h.handle(r)
	if err != nil {
		var he *httpError
		if errors.As(err, &he) {
			http.Error(w, he.msg, he.status)
			return
		}
		h.log.Error("ingest failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out, _ := resp.MarshalVT()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Write(out)
}

func (h *MetricsHandler) handle(r *http.Request) (*pb.IngestResponse, error) {
	if r.Method != http.MethodPost {
		return nil, fail(http.StatusMethodNotAllowed, "POST only")
	}
	// 1. Who is this? The org comes from the key, never from the payload.
	key, ok := h.keys.Lookup(bearerToken(r))
	if !ok || key.Kind != sqlstore.KindIngest {
		return nil, fail(http.StatusUnauthorized, "invalid or missing ingest key")
	}

	// 2. Read and decompress the body into pooled buffers.
	body := h.bodyPool.Get().(*bytes.Buffer)
	body.Reset()
	defer h.bodyPool.Put(body)
	if _, err := body.ReadFrom(http.MaxBytesReader(nil, r.Body, maxBodyBytes)); err != nil {
		return nil, fail(http.StatusRequestEntityTooLarge, "body too large or unreadable")
	}
	raw := body.Bytes()
	switch r.Header.Get("Content-Encoding") {
	case "zstd":
		bufp := h.decodedPool.Get().(*[]byte)
		defer h.decodedPool.Put(bufp)
		decoded, err := h.dec.DecodeAll(raw, (*bufp)[:0])
		if err != nil {
			return nil, fail(http.StatusBadRequest, "bad zstd payload")
		}
		*bufp = decoded // keep the grown buffer for reuse
		raw = decoded
	case "", "identity":
	default:
		return nil, fail(http.StatusUnsupportedMediaType, "unsupported Content-Encoding")
	}

	// 3. Decode Protobuf into a pooled message (vtprotobuf, no reflection).
	batch := pb.MetricBatchFromVTPool()
	defer batch.ReturnToVTPool()
	if err := batch.UnmarshalVT(raw); err != nil {
		return nil, fail(http.StatusBadRequest, "bad protobuf payload")
	}
	if err := h.validate(batch); err != nil {
		return nil, err
	}

	// 4. Resolve the host (in memory unless it is new or changed).
	hi := batch.Host
	seen := h.now()
	hostID, err := h.hosts.Observe(r.Context(), sqlstore.Host{
		OrgID: key.OrgID, MachineID: hi.MachineId, Hostname: hi.Hostname,
		OS: hi.Os, Kernel: hi.Kernel, Arch: hi.Arch, AgentVersion: hi.AgentVersion,
		CPUCores: int(hi.CpuCores), MemTotalBytes: int64(hi.MemTotalBytes),
		BootTime: hi.BootTimeUnix, IntervalSeconds: int(max(batch.IntervalSeconds, 1)),
		LastSeenAt: seen,
	})
	if err != nil {
		return nil, err
	}

	// 5. Write samples to the org's TSDB in one transaction.
	accepted, err := h.appendSamples(r.Context(), key.OrgID, hostID, batch)
	if err != nil {
		return nil, err
	}

	// 6. Update the live headline values for the Overview page.
	h.hosts.SetLatest(hostID, latestFrom(batch, seen))

	return &pb.IngestResponse{ServerTimeMs: seen.UnixMilli(), AcceptedSamples: uint32(accepted)}, nil
}

func bearerToken(r *http.Request) string {
	v := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(v, "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

func (h *MetricsHandler) validate(b *pb.MetricBatch) error {
	hi := b.Host
	if hi == nil || hi.MachineId == "" || hi.Hostname == "" {
		return fail(http.StatusBadRequest, "host.machine_id and host.hostname are required")
	}
	if len(hi.Hostname) > maxHostnameLength || len(hi.MachineId) > maxHostnameLength {
		return fail(http.StatusBadRequest, "host fields too long")
	}
	if len(b.Samples) > maxSamplesPerReq {
		return fail(http.StatusRequestEntityTooLarge, "too many samples in one batch")
	}
	if b.TimestampMs <= 0 {
		return fail(http.StatusBadRequest, "timestamp_ms is required")
	}
	if time.UnixMilli(b.TimestampMs).After(h.now().Add(maxFutureSkew)) {
		return fail(http.StatusBadRequest, "timestamp is in the future: check the host clock")
	}
	return nil
}

// appendSamples writes the batch to the TSDB and returns how many samples
// were stored. Samples the TSDB refuses individually (too old, duplicate)
// or that fail validation are skipped, not fatal: failing the request would
// make the agent retry the same batch forever.
func (h *MetricsHandler) appendSamples(ctx context.Context, orgID, hostID int64, b *pb.MetricBatch) (int, error) {
	if len(b.Samples) == 0 {
		return 0, nil
	}
	lb := h.lblPool.Get().(*labels.ScratchBuilder)
	defer h.lblPool.Put(lb)
	hostIDStr := strconv.FormatInt(hostID, 10)
	accepted, skipped := 0, 0

	err := h.metrics.Use(orgID, func(db *tsdb.DB) error {
		app := db.AppenderV2(ctx)
		for _, s := range b.Samples {
			ls, ok := buildLabels(lb, s, b.Host.Hostname, hostIDStr)
			if !ok {
				skipped++
				continue
			}
			_, err := app.Append(0, ls, 0, b.TimestampMs, s.Value, nil, nil, storage.AOptions{})
			switch {
			case err == nil:
				accepted++
			case isSampleRejection(err):
				skipped++
			default:
				app.Rollback()
				return err
			}
		}
		return app.Commit()
	})
	if skipped > 0 {
		h.log.Debug("samples skipped", "org_id", orgID, "host_id", hostID, "skipped", skipped)
	}
	return accepted, err
}

// buildLabels makes the series labels for one sample: __name__, the
// server-assigned host / host_id, and the sample's own labels. Clients may
// not set reserved labels, so one host can't write into another's series.
func buildLabels(lb *labels.ScratchBuilder, s *pb.Sample, hostname, hostID string) (labels.Labels, bool) {
	if !validName(s.Name) || len(s.Labels) > maxLabelsPerSmpl {
		return labels.EmptyLabels(), false
	}
	lb.Reset()
	lb.Add(labels.MetricName, s.Name)
	lb.Add("host", hostname)
	lb.Add("host_id", hostID)
	for _, l := range s.Labels {
		if !validName(l.Name) || strings.HasPrefix(l.Name, "__") || l.Name == "host" || l.Name == "host_id" ||
			l.Value == "" || len(l.Value) > maxLabelValueLen {
			return labels.EmptyLabels(), false
		}
		lb.Add(l.Name, l.Value)
	}
	lb.Sort() // TSDB requires labels sorted by name
	ls := lb.Labels()
	if _, dup := ls.HasDuplicateLabelNames(); dup {
		return labels.EmptyLabels(), false
	}
	return ls, true
}

// validName checks a metric or label name: [a-zA-Z_][a-zA-Z0-9_]*.
// (Colons are reserved for recording rules in Prometheus, so we refuse them.)
func validName(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

func isSampleRejection(err error) bool {
	return errors.Is(err, storage.ErrOutOfBounds) ||
		errors.Is(err, storage.ErrOutOfOrderSample) ||
		errors.Is(err, storage.ErrTooOldSample) ||
		errors.Is(err, storage.ErrDuplicateSampleForTimestamp)
}

// latestFrom extracts the headline values the Overview page shows.
// Values are copied into plain structs (no *pb pointers are kept), because
// the batch goes back to the vtprotobuf pool and is reused after the request.
func latestFrom(b *pb.MetricBatch, seen time.Time) hosts.Latest {
	var l hosts.Latest
	fsByMount := map[string]*hosts.Filesystem{}
	var fsOrder []string
	for _, s := range b.Samples {
		v := s.Value
		switch s.Name {
		case "system_cpu_usage_percent":
			l.CPUPercent = &v
		case "system_memory_used_percent":
			l.MemPercent = &v
		case "system_load1":
			l.Load1 = &v
		case "system_filesystem_size_bytes", "system_filesystem_used_bytes", "system_filesystem_used_percent":
			mount := labelValue(s, "mountpoint")
			fs, ok := fsByMount[mount]
			if !ok {
				fs = &hosts.Filesystem{MountPoint: mount, Device: labelValue(s, "device"), FSType: labelValue(s, "fstype")}
				fsByMount[mount] = fs
				fsOrder = append(fsOrder, mount)
			}
			switch s.Name {
			case "system_filesystem_size_bytes":
				fs.SizeBytes = v
			case "system_filesystem_used_bytes":
				fs.UsedBytes = v
			default:
				fs.UsedPercent = v
				if l.DiskPercent == nil || v > *l.DiskPercent {
					l.DiskPercent = &v
				}
			}
		}
	}
	if len(fsOrder) > 0 {
		l.Filesystems = make([]hosts.Filesystem, 0, len(fsOrder))
		for _, m := range fsOrder {
			l.Filesystems = append(l.Filesystems, *fsByMount[m])
		}
	}
	if len(b.Processes) > 0 {
		n := min(len(b.Processes), maxProcesses)
		l.Processes = make([]hosts.Process, 0, n)
		for _, p := range b.Processes[:n] {
			l.Processes = append(l.Processes, hosts.Process{
				PID: p.Pid, Name: p.Name, UID: p.Uid, State: p.State,
				CPUPercent: p.CpuPercent, RSSBytes: p.RssBytes, MemPercent: p.MemPercent,
				Threads: p.Threads, Cmdline: p.Cmdline,
			})
		}
		l.ProcessesAt = seen
	}
	return l
}

func labelValue(s *pb.Sample, name string) string {
	for _, l := range s.Labels {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}
