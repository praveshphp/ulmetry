// Package metricstore keeps one embedded Prometheus TSDB per org, under
// <data>/orgs/<org_id>/tsdb. Orgs' data never share files, and deleting an
// org's folder deletes its metrics.
//
// A TSDB is opened the first time an org writes or reads, and closed again
// after it has been idle for a while, so hundreds of quiet orgs don't each
// hold a head block and WAL in memory.
package metricstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/util/compression"
)

// Options configure every org's TSDB.
type Options struct {
	Retention   time.Duration // how long raw samples are kept (default 15 days)
	IdleTimeout time.Duration // close an org's TSDB after this long unused (default 30 min)
}

// Manager owns the per-org TSDB instances.
type Manager struct {
	dataDir string
	opts    Options
	log     *slog.Logger

	// mu guards dbs. Opening a TSDB happens with mu held, so two requests
	// for the same new org can't open it twice.
	mu     sync.Mutex
	dbs    map[int64]*orgDB
	closed bool
}

// orgDB is one open TSDB plus bookkeeping for idle closing.
type orgDB struct {
	db       *tsdb.DB
	refs     int       // callers currently inside Use(); never close while > 0
	lastUsed time.Time // for idle closing
}

// ErrClosed is returned after Close.
var ErrClosed = errors.New("metricstore: closed")

// New creates a Manager storing data below dataDir.
func New(dataDir string, opts Options, log *slog.Logger) *Manager {
	if opts.Retention == 0 {
		opts.Retention = 15 * 24 * time.Hour
	}
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = 30 * time.Minute
	}
	return &Manager{dataDir: dataDir, opts: opts, log: log, dbs: make(map[int64]*orgDB)}
}

// Use runs fn with org's TSDB, opening it if needed. The TSDB stays open
// at least until fn returns. Do not keep db after fn returns.
func (m *Manager) Use(orgID int64, fn func(db *tsdb.DB) error) error {
	o, err := m.acquire(orgID)
	if err != nil {
		return err
	}
	// release runs even if fn panics, so refs never leak.
	defer m.release(o)
	return fn(o.db)
}

func (m *Manager) acquire(orgID int64) (*orgDB, error) {
	if orgID <= 0 {
		return nil, fmt.Errorf("metricstore: invalid org id %d", orgID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	o, ok := m.dbs[orgID]
	if !ok {
		db, err := m.open(orgID)
		if err != nil {
			return nil, err
		}
		o = &orgDB{db: db}
		m.dbs[orgID] = o
	}
	o.refs++
	o.lastUsed = time.Now()
	return o, nil
}

func (m *Manager) release(o *orgDB) {
	m.mu.Lock()
	o.refs--
	o.lastUsed = time.Now()
	m.mu.Unlock()
}

// Dir returns the TSDB directory of an org.
func (m *Manager) Dir(orgID int64) string {
	return filepath.Join(m.dataDir, "orgs", strconv.FormatInt(orgID, 10), "tsdb")
}

func (m *Manager) open(orgID int64) (*tsdb.DB, error) {
	dir := m.Dir(orgID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	opts := tsdb.DefaultOptions()
	opts.RetentionDuration = m.opts.Retention.Milliseconds()
	// Compact 2 h blocks into bigger ones (up to 10% of retention, like the
	// Prometheus server does) so long-range queries open fewer files.
	opts.MaxBlockDuration = max(opts.MinBlockDuration, (m.opts.Retention / 10).Milliseconds())
	opts.WALCompression = compression.Snappy
	// Agents replay buffered batches after an outage; accept samples up to
	// 2 h older than the newest one instead of rejecting them.
	opts.OutOfOrderTimeWindow = (2 * time.Hour).Milliseconds()
	// The defaults suit one big Prometheus. We run one TSDB per org, so
	// shrink the fixed per-instance costs (series map stripes and the head
	// chunk write buffer, 4 MiB by default).
	opts.StripeSize = 1 << 11
	opts.HeadChunksWriteBufferSize = 1 << 20

	db, err := tsdb.Open(dir, m.log.With("org_id", orgID), nil, opts, nil)
	if err != nil {
		return nil, fmt.Errorf("open tsdb for org %d: %w", orgID, err)
	}
	m.log.Info("opened org tsdb", "org_id", orgID, "dir", dir)
	return db, nil
}

// RunIdleCloser closes TSDBs unused for longer than IdleTimeout, checking
// once a minute until ctx is cancelled. Run it in its own goroutine.
func (m *Manager) RunIdleCloser(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.closeIdle(time.Now())
		}
	}
}

func (m *Manager) closeIdle(now time.Time) {
	m.mu.Lock()
	var toClose []*tsdb.DB
	for id, o := range m.dbs {
		if o.refs == 0 && now.Sub(o.lastUsed) > m.opts.IdleTimeout {
			toClose = append(toClose, o.db)
			delete(m.dbs, id)
			m.log.Info("closing idle org tsdb", "org_id", id)
		}
	}
	m.mu.Unlock()
	// Close outside the lock: it can take a moment (WAL flush).
	for _, db := range toClose {
		if err := db.Close(); err != nil {
			m.log.Warn("close tsdb", "err", err)
		}
	}
}

// OpenCount returns how many org TSDBs are open (for tests and metrics).
func (m *Manager) OpenCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.dbs)
}

// Close closes every TSDB. Further Use calls return ErrClosed.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	dbs := m.dbs
	m.dbs = map[int64]*orgDB{}
	m.mu.Unlock()
	var errs []error
	for _, o := range dbs {
		errs = append(errs, o.db.Close())
	}
	return errors.Join(errs...)
}
