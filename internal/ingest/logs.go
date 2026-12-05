package ingest

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/selfstats"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Limits for log ingest. Over-long values are truncated rather than
// rejected: dropping a whole batch for one long line would lose the rest.
const (
	maxEntriesPerReq = 50000
	maxMessageLen    = 64 << 10
	maxLabelLen      = 256
	maxFieldsPerLine = 32
	maxFieldKeyLen   = 64
	maxFieldValueLen = 1024
)

// LogsHandler serves POST /ingest/v1/logs.
type LogsHandler struct {
	in    *payloads
	hosts *hosts.Registry
	logs  *logstore.Manager
	log   *slog.Logger
	now   func() time.Time
}

// NewLogsHandler wires the handler to its dependencies.
func NewLogsHandler(keys *auth.KeyCache, reg *hosts.Registry, logs *logstore.Manager, log *slog.Logger) *LogsHandler {
	return &LogsHandler{in: newPayloads(keys), hosts: reg, logs: logs, log: log, now: time.Now}
}

// WithQuota applies plan limits (log bytes per day, blocked orgs).
func (h *LogsHandler) WithQuota(q *quota.Service) *LogsHandler {
	h.in.quota = q
	return h
}

func (h *LogsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	resp, err := h.handle(r)
	writeResponse(w, h.log, resp, err)
}

func (h *LogsHandler) handle(r *http.Request) (*pb.IngestResponse, error) {
	key, raw, release, err := h.in.read(r)
	defer release()
	if err != nil {
		return nil, err
	}
	batch := pb.LogBatchFromVTPool()
	defer batch.ReturnToVTPool()
	if err := batch.UnmarshalVT(raw); err != nil {
		return nil, fail(http.StatusBadRequest, "bad protobuf payload")
	}
	if err := validateHost(batch.Host); err != nil {
		return nil, err
	}
	if len(batch.Entries) > maxEntriesPerReq {
		return nil, fail(http.StatusRequestEntityTooLarge, "too many log entries in one batch")
	}

	now := h.now()
	// A log batch also counts as a sign of life for the host.
	hostID, err := h.hosts.ObserveLogs(r.Context(), hostRecord(key.OrgID, batch.Host, 0, now))
	if err != nil {
		return nil, err
	}

	// Plan limit on log bytes per day (counted on the message text).
	var size int64
	for _, e := range batch.Entries {
		size += int64(len(e.Message))
	}
	if err := h.in.quota.Take(key.OrgID, quota.LogBytes, size); err != nil {
		return nil, err
	}

	recs := make([]logstore.Record, 0, len(batch.Entries))
	for _, e := range batch.Entries {
		recs = append(recs, h.toRecord(hostID, batch.Host.Hostname, e, now))
	}
	if err := h.logs.Append(key.OrgID, recs); err != nil {
		if errors.Is(err, logstore.ErrBackpressure) {
			return nil, fail(http.StatusServiceUnavailable, "log store busy, retry later")
		}
		return nil, err
	}
	selfstats.LogLines.Add(int64(len(recs)))
	return &pb.IngestResponse{ServerTimeMs: now.UnixMilli(), AcceptedSamples: uint32(len(recs))}, nil
}

// toRecord validates and normalises one entry. Strings decoded by vtproto
// are fresh copies, so keeping them after the batch returns to its pool is
// safe.
func (h *LogsHandler) toRecord(hostID int64, hostname string, e *pb.LogEntry, now time.Time) logstore.Record {
	ts := e.TimestampNs
	if ts <= 0 || time.Unix(0, ts).After(now.Add(maxFutureSkew)) {
		ts = now.UnixNano() // missing or future (bad host clock): use arrival time
	}
	rec := logstore.Record{
		Labels: logstore.Labels{
			HostID:  hostID,
			Host:    hostname,
			Service: truncate(e.Service, maxLabelLen),
			Source:  truncate(e.Source, maxLabelLen),
			Level:   normalizeLevel(e.Level),
		},
		Entry: logstore.Entry{Ts: ts, Msg: truncate(e.Message, maxMessageLen)},
	}
	for i, f := range e.Fields {
		if i == maxFieldsPerLine {
			break
		}
		if f.Name == "" || len(f.Name) > maxFieldKeyLen {
			continue
		}
		rec.Entry.Fields = append(rec.Entry.Fields, logstore.Field{Key: f.Name, Value: truncate(f.Value, maxFieldValueLen)})
	}
	return rec
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// normalizeLevel maps level spellings onto the four stored levels.
func normalizeLevel(l string) string {
	switch l {
	case "error", "err", "fatal", "critical", "crit", "alert", "emerg", "panic", "ERROR", "FATAL", "CRITICAL":
		return "error"
	case "warn", "warning", "WARN", "WARNING":
		return "warn"
	case "info", "notice", "INFO", "NOTICE":
		return "info"
	case "debug", "trace", "DEBUG", "TRACE":
		return "debug"
	}
	return ""
}
