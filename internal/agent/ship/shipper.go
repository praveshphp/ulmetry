// Package ship sends batches to ulm-server: Protobuf, compressed with zstd,
// POSTed over HTTP/2. Batches wait in a bounded in-memory queue; when it
// overflows (a long outage) or the agent stops, the oldest batches spill to
// an on-disk queue and are replayed first, in order, once the server is
// reachable again.
package ship

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/praveshphp/ulmetry/internal/agent/diskqueue"
	"github.com/praveshphp/ulmetry/internal/version"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Ingest endpoints.
const (
	MetricsPath = "/ingest/v1/metrics"
	LogsPath    = "/ingest/v1/logs"
)

// Message is what the shipper can send: any vtprotobuf-generated message.
type Message interface {
	SizeVT() int
	MarshalToSizedBufferVT([]byte) (int, error)
}

type item struct {
	path string
	data []byte // zstd-compressed protobuf
}

// Shipper is safe for concurrent use: collectors call Enqueue from their
// own goroutines, and Run sends from one goroutine.
type Shipper struct {
	base   string
	apiKey string
	client *http.Client
	log    *slog.Logger

	encMu sync.Mutex // guards enc and raw
	enc   *zstd.Encoder
	raw   []byte

	mu           sync.Mutex // guards queue, queued, dropped
	queue        []item     // newest batches, oldest first
	queued       int
	lastLimitLog time.Time // last "over the plan limit" warning
	maxBytes     int
	dropped      uint64
	spill        *diskqueue.Queue // may be nil (no state dir)
	failing      bool             // the last send failed: new batches go to disk

	wake chan struct{}

	// OnConfig, if set, is called after each accepted metrics batch with the
	// host ID the server filed it under and the remote config version that
	// host should run. It runs on the shipping goroutine: keep it quick.
	OnConfig func(hostID int64, version uint64)
}

// New creates a Shipper for the server at baseURL. spill may be nil, in
// which case batches beyond maxBytes are dropped instead of spilled.
func New(baseURL, apiKey string, maxBytes int, spill *diskqueue.Queue, log *slog.Logger) (*Shipper, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, err
	}
	// Small-window, single-threaded encoder: batches are KB-sized, and the
	// default zstd settings would reserve several MB of RAM we don't need.
	enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(1<<17), // 128 KiB
		zstd.WithLowerEncoderMem(true),
	)
	if err != nil {
		return nil, err
	}
	return &Shipper{
		base:     u.String(),
		apiKey:   apiKey,
		client:   newHTTPClient(u.Scheme),
		enc:      enc,
		log:      log,
		maxBytes: maxBytes,
		spill:    spill,
		wake:     make(chan struct{}, 1),
	}, nil
}

// newHTTPClient returns a client that speaks HTTP/2. For https:// it is
// negotiated through TLS (with HTTP/1.1 as fallback, e.g. behind an old
// proxy). For plain http:// (local dev) we use "prior knowledge" cleartext
// HTTP/2 (h2c): Go only does that when HTTP/1 is switched off.
func newHTTPClient(scheme string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Protocols = new(http.Protocols)
	if scheme == "https" {
		tr.Protocols.SetHTTP2(true)
		tr.Protocols.SetHTTP1(true)
	} else {
		tr.Protocols.SetUnencryptedHTTP2(true)
	}
	tr.MaxIdleConns = 2
	tr.IdleConnTimeout = 2 * time.Minute
	return &http.Client{Transport: tr, Timeout: 15 * time.Second}
}

// Enqueue encodes, compresses and queues msg for path, then wakes the
// sender. msg can be reused by the caller once Enqueue returns.
func (s *Shipper) Enqueue(path string, msg Message) error {
	s.encMu.Lock()
	size := msg.SizeVT()
	if cap(s.raw) < size {
		s.raw = make([]byte, size)
	}
	s.raw = s.raw[:size]
	if _, err := msg.MarshalToSizedBufferVT(s.raw); err != nil {
		s.encMu.Unlock()
		return fmt.Errorf("marshal batch: %w", err)
	}
	// EncodeAll appends to dst; a fresh slice because it stays queued.
	payload := s.enc.EncodeAll(s.raw, make([]byte, 0, size/2+64))
	s.encMu.Unlock()

	s.mu.Lock()
	if s.failing && s.spill != nil {
		// The server is unreachable: write straight to disk, so a hard kill
		// during an outage can't lose batches whose log positions were
		// already saved. Older in-memory batches go first, keeping order.
		for len(s.queue) > 0 {
			s.evictOldestLocked()
		}
		if err := s.spill.Push(path, payload); err != nil {
			s.dropped++
		}
	} else {
		s.queue = append(s.queue, item{path, payload})
		s.queued += len(payload)
		for s.queued > s.maxBytes && len(s.queue) > 1 {
			s.evictOldestLocked()
		}
	}
	s.mu.Unlock()

	// Non-blocking send: if a wake-up is already pending, that's enough.
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// evictOldestLocked moves the oldest in-memory batch to the disk queue (or
// drops it when there is none). Caller holds s.mu.
func (s *Shipper) evictOldestLocked() {
	it := s.queue[0]
	s.queue[0] = item{}
	s.queue = s.queue[1:]
	s.queued -= len(it.data)
	if s.spill != nil {
		if err := s.spill.Push(it.path, it.data); err == nil {
			return
		}
	}
	s.dropped++
}

// Pending returns the number of batches waiting in memory.
func (s *Shipper) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue)
}

// Dropped returns how many batches were discarded since start.
func (s *Shipper) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Run sends batches until ctx is cancelled: on every Enqueue, and every
// few seconds to retry after failures. On exit it spills what is still in
// memory to disk, so a restart doesn't lose it.
func (s *Shipper) Run(ctx context.Context) {
	retry := time.NewTicker(5 * time.Second)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			s.spillAll()
			return
		case <-s.wake:
		case <-retry.C:
		}
		sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := s.Flush(sendCtx); err != nil && ctx.Err() == nil {
			s.log.Warn("send failed, will retry", "err", err, "pending", s.Pending(), "dropped", s.Dropped())
		}
		cancel()
	}
}

func (s *Shipper) spillAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.queue) > 0 {
		s.evictOldestLocked()
	}
}

// errPermanent marks a batch the server will never accept (e.g. malformed);
// retrying it would block the queue forever, so it is dropped.
var errPermanent = errors.New("rejected by server")

// errOverLimit is a batch refused because the org is over its plan limit
// (or suspended): the server drops such data, so the agent does too.
var errOverLimit = fmt.Errorf("%w: over the plan limit", errPermanent)

// dropHeader marks such responses (quota.DropHeader on the server).
const dropHeader = "Ulm-Drop"

// Flush sends spilled batches (oldest) first, then the in-memory queue, in
// order, until everything is sent or a send fails. It returns how many
// batches were sent.
func (s *Shipper) Flush(ctx context.Context) (int, error) {
	sent := 0
	for s.spill != nil {
		path, data, ok, err := s.spill.Peek()
		if err != nil || !ok {
			break
		}
		if err := s.sendOrDrop(ctx, path, data, &sent); err != nil {
			return sent, err
		}
		if err := s.spill.Ack(); err != nil {
			return sent, err
		}
	}
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.queue = nil // release the backing array once empty
			s.mu.Unlock()
			return sent, nil
		}
		it := s.queue[0]
		s.mu.Unlock()

		if err := s.sendOrDrop(ctx, it.path, it.data, &sent); err != nil {
			return sent, err
		}
		s.mu.Lock()
		// The item may have been spilled meanwhile; only pop it if it is
		// still at the front.
		if len(s.queue) > 0 && &s.queue[0].data[0] == &it.data[0] {
			s.queue[0] = item{}
			s.queue = s.queue[1:]
			s.queued -= len(it.data)
		}
		s.mu.Unlock()
	}
}

// sendOrDrop sends one batch. A permanent rejection is logged and treated
// as done; other errors are returned so the batch is retried.
func (s *Shipper) sendOrDrop(ctx context.Context, path string, data []byte, sent *int) error {
	err := s.send(ctx, path, data)
	s.mu.Lock()
	s.failing = err != nil && !errors.Is(err, errPermanent)
	s.mu.Unlock()
	switch {
	case err == nil:
		*sent++
		return nil
	case errors.Is(err, errOverLimit):
		// Logged at most once a minute: it repeats every batch until the
		// limit resets.
		s.mu.Lock()
		noisy := time.Since(s.lastLimitLog) < time.Minute
		if !noisy {
			s.lastLimitLog = time.Now()
		}
		s.mu.Unlock()
		if !noisy {
			s.log.Warn("server refused data over the plan limit; dropping it", "path", path, "err", err)
		}
		return nil
	case errors.Is(err, errPermanent):
		s.log.Warn("dropping batch", "path", path, "err", err)
		return nil
	default:
		return err
	}
}

func (s *Shipper) send(ctx context.Context, path string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("User-Agent", "ulm-agent/"+version.Version)

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	// Drain and close the body so the HTTP/2 stream is released.
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))

	if resp.Header.Get(dropHeader) == "1" {
		return fmt.Errorf("%w (%d): %s", errOverLimit, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	switch {
	case resp.StatusCode/100 == 2:
		if path == MetricsPath && s.OnConfig != nil {
			var ir pb.IngestResponse
			if ir.UnmarshalVT(body) == nil && ir.HostId > 0 {
				s.OnConfig(ir.HostId, ir.ConfigVersion)
			}
		}
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		// A bad key won't fix itself, but the operator may fix it; keep
		// the data queued (bounded) instead of dropping it.
		return fmt.Errorf("server rejected API key (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("server busy (%d)", resp.StatusCode)
	default:
		return fmt.Errorf("%w (%d): %s", errPermanent, resp.StatusCode, strings.TrimSpace(string(body)))
	}
}
