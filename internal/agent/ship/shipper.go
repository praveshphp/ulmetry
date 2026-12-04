// Package ship sends metric batches to ulm-server: Protobuf, compressed with
// zstd, POSTed over HTTP/2. Batches that fail to send wait in a bounded
// in-memory queue and are retried in order on the next flush.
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
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/praveshphp/ulmetry/internal/version"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// MetricsPath is the server's ingest endpoint for MetricBatch.
const MetricsPath = "/ingest/v1/metrics"

// Shipper is not safe for concurrent use; the agent calls it from its one
// main loop goroutine.
type Shipper struct {
	endpoint string
	apiKey   string
	client   *http.Client
	enc      *zstd.Encoder
	log      *slog.Logger

	raw      []byte   // reused marshal buffer
	queue    [][]byte // compressed batches waiting to be sent, oldest first
	queued   int      // total bytes in queue
	maxBytes int
	seq      uint64
	dropped  uint64 // batches dropped because the queue was full
}

// New creates a Shipper for the server at baseURL.
func New(baseURL, apiKey string, maxBytes int, log *slog.Logger) (*Shipper, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + MetricsPath)
	if err != nil {
		return nil, err
	}
	// Small-window, single-threaded encoder: batches are a few KB, and the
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
		endpoint: u.String(),
		apiKey:   apiKey,
		client:   newHTTPClient(u.Scheme),
		enc:      enc,
		log:      log,
		maxBytes: maxBytes,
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

// Enqueue encodes and compresses batch and adds it to the send queue.
// The batch can be reused by the caller once Enqueue returns.
func (s *Shipper) Enqueue(batch *pb.MetricBatch) error {
	s.seq++
	batch.Seq = s.seq

	size := batch.SizeVT()
	if cap(s.raw) < size {
		s.raw = make([]byte, size)
	}
	s.raw = s.raw[:size]
	if _, err := batch.MarshalToSizedBufferVT(s.raw); err != nil {
		return fmt.Errorf("marshal batch: %w", err)
	}
	// EncodeAll appends to dst; a fresh slice because it stays queued.
	payload := s.enc.EncodeAll(s.raw, make([]byte, 0, size/2+64))

	s.queue = append(s.queue, payload)
	s.queued += len(payload)
	for s.queued > s.maxBytes && len(s.queue) > 1 {
		s.queued -= len(s.queue[0])
		s.queue[0] = nil // let the GC free it
		s.queue = s.queue[1:]
		s.dropped++
	}
	return nil
}

// Pending returns the number of batches waiting to be sent.
func (s *Shipper) Pending() int { return len(s.queue) }

// Dropped returns how many batches were discarded since start.
func (s *Shipper) Dropped() uint64 { return s.dropped }

// errPermanent marks a batch the server will never accept (e.g. malformed);
// retrying it would block the queue forever, so it is dropped.
var errPermanent = errors.New("rejected by server")

// Flush sends queued batches in order until the queue is empty or a send
// fails. It returns how many batches were sent.
func (s *Shipper) Flush(ctx context.Context) (int, error) {
	sent := 0
	for len(s.queue) > 0 {
		err := s.send(ctx, s.queue[0])
		if err != nil && !errors.Is(err, errPermanent) {
			return sent, err // keep the batch; retry on the next flush
		}
		if err != nil {
			s.log.Warn("dropping batch", "err", err)
		} else {
			sent++
		}
		s.queued -= len(s.queue[0])
		s.queue[0] = nil
		s.queue = s.queue[1:]
	}
	s.queue = nil // release the backing array once empty
	return sent, nil
}

func (s *Shipper) send(ctx context.Context, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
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

	switch {
	case resp.StatusCode/100 == 2:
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
