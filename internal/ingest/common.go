package ingest

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// httpError is an error with the HTTP status to answer with.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func fail(status int, msg string) error { return &httpError{status, msg} }

// payloads does the steps every ingest endpoint shares: check the ingest
// key, read the body with a size cap, and undo zstd compression, all into
// pooled buffers.
type payloads struct {
	keys  *auth.KeyCache
	quota *quota.Service // optional: plan limits (nil = none)
	dec   *zstd.Decoder

	// sync.Pool hands out a previously returned object when one is free
	// (or calls New), which saves allocating multi-KB buffers per request.
	bodyPool    sync.Pool
	decodedPool sync.Pool
}

func newPayloads(keys *auth.KeyCache) *payloads {
	// One decoder serves all requests: DecodeAll is safe for concurrent use.
	// WithDecoderMaxMemory rejects "zip bombs" that inflate past the limit.
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(0), // one decoder per CPU
		zstd.WithDecoderMaxMemory(maxDecodedBytes),
	)
	if err != nil {
		panic(err) // only fails on invalid options
	}
	p := &payloads{keys: keys, dec: dec}
	p.bodyPool.New = func() any { return new(bytes.Buffer) }
	p.decodedPool.New = func() any { b := make([]byte, 0, 64<<10); return &b }
	return p
}

// read authenticates r and returns its decompressed body. The org comes
// from the key, never from the payload. Call release when done with raw.
func (p *payloads) read(r *http.Request) (key auth.Key, raw []byte, release func(), err error) {
	release = func() {}
	if r.Method != http.MethodPost {
		return key, nil, release, fail(http.StatusMethodNotAllowed, "POST only")
	}
	key, ok := p.keys.Lookup(bearerToken(r))
	if !ok || key.Kind != sqlstore.KindIngest {
		return key, nil, release, fail(http.StatusUnauthorized, "invalid or missing ingest key")
	}
	if e := p.quota.Blocked(key.OrgID); e != nil { // suspended, or trial over
		return key, nil, release, e
	}

	body := p.bodyPool.Get().(*bytes.Buffer)
	body.Reset()
	if _, err := body.ReadFrom(http.MaxBytesReader(nil, r.Body, maxBodyBytes)); err != nil {
		p.bodyPool.Put(body)
		return key, nil, release, fail(http.StatusRequestEntityTooLarge, "body too large or unreadable")
	}
	raw = body.Bytes()
	release = func() { p.bodyPool.Put(body) }

	switch r.Header.Get("Content-Encoding") {
	case "zstd":
		bufp := p.decodedPool.Get().(*[]byte)
		decoded, err := p.dec.DecodeAll(raw, (*bufp)[:0])
		if err != nil {
			p.decodedPool.Put(bufp)
			release()
			return key, nil, func() {}, fail(http.StatusBadRequest, "bad zstd payload")
		}
		*bufp = decoded // keep the grown buffer for reuse
		bodyRelease := release
		release = func() { p.decodedPool.Put(bufp); bodyRelease() }
		raw = decoded
	case "", "identity":
	default:
		release()
		return key, nil, func() {}, fail(http.StatusUnsupportedMediaType, "unsupported Content-Encoding")
	}
	return key, raw, release, nil
}

func bearerToken(r *http.Request) string {
	v := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(v, "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

// writeResponse sends resp, or maps err to a status code.
func writeResponse(w http.ResponseWriter, log *slog.Logger, resp *pb.IngestResponse, err error) {
	if err != nil {
		// Over a plan limit: the agent must drop the batch, not retry it.
		var qe *quota.Error
		if errors.As(err, &qe) {
			w.Header().Set(quota.DropHeader, "1")
			http.Error(w, qe.Msg, qe.Status)
			return
		}
		var he *httpError
		if errors.As(err, &he) {
			http.Error(w, he.msg, he.status)
			return
		}
		log.Error("ingest failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out, _ := resp.MarshalVT()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Write(out)
}

// validateHost checks the agent-reported host identity.
func validateHost(hi *pb.HostInfo) error {
	if hi == nil || hi.MachineId == "" || hi.Hostname == "" {
		return fail(http.StatusBadRequest, "host.machine_id and host.hostname are required")
	}
	if len(hi.Hostname) > maxHostnameLength || len(hi.MachineId) > maxHostnameLength {
		return fail(http.StatusBadRequest, "host fields too long")
	}
	return nil
}

// hostRecord converts agent host info into the registry's record.
func hostRecord(orgID int64, hi *pb.HostInfo, interval uint32, seen time.Time) sqlstore.Host {
	return sqlstore.Host{
		OrgID: orgID, MachineID: hi.MachineId, Hostname: hi.Hostname,
		OS: hi.Os, Kernel: hi.Kernel, Arch: hi.Arch, AgentVersion: hi.AgentVersion,
		CPUCores: int(hi.CpuCores), MemTotalBytes: int64(hi.MemTotalBytes),
		BootTime: hi.BootTimeUnix, IntervalSeconds: int(max(interval, 1)),
		LastSeenAt: seen,
	}
}
