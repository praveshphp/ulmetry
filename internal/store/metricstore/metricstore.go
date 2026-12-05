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

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/util/compression"
)

// Options configure every org's TSDBs.
type Options struct {
	Retention   time.Duration // how long raw samples are kept (default 15 days)
	Retention1m time.Duration // 1-minute rollups (default 90 days)
	Retention1h time.Duration // 1-hour rollups (default 1 year)
	IdleTimeout time.Duration // close an org's TSDB after this long unused (default 30 min)
	// OrgRetention, if set, returns an org's own cap on how long metrics
	// are kept (its plan; 0 = no cap). It applies to raw data and rollups,
	// never beyond the server-wide values above. Changes are applied to
	// open TSDBs within a minute.
	OrgRetention func(orgID int64) time.Duration
}

// Manager owns the per-org TSDB instances.
type Manager struct {
	dataDir string
	opts    Options
	log     *slog.Logger

	// mu guards dbs. Opening a TSDB happens with mu held, so two requests
	// for the same new org can't open it twice.
	mu     sync.Mutex
	dbs    map[dbKey]*orgDB
	closed bool

	stateMu sync.Mutex // guards rollup watermarks (see rollup.go)
	states  map[int64]*rollupState
}

// dbKey names one TSDB: an org's raw data or one of its rollups.
type dbKey struct {
	org int64
	res Resolution
}

// orgDB is one open TSDB plus bookkeeping for idle closing.
type orgDB struct {
	db        *tsdb.DB
	refs      int           // callers currently inside Use(); never close while > 0
	lastUsed  time.Time     // for idle closing
	retention time.Duration // retention it runs with (see applyRetention)
}

// ErrClosed is returned after Close.
var ErrClosed = errors.New("metricstore: closed")

// New creates a Manager storing data below dataDir.
func New(dataDir string, opts Options, log *slog.Logger) *Manager {
	if opts.Retention == 0 {
		opts.Retention = 15 * 24 * time.Hour
	}
	if opts.Retention1m == 0 {
		opts.Retention1m = 90 * 24 * time.Hour
	}
	if opts.Retention1h == 0 {
		opts.Retention1h = 365 * 24 * time.Hour
	}
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = 30 * time.Minute
	}
	return &Manager{dataDir: dataDir, opts: opts, log: log, dbs: make(map[dbKey]*orgDB), states: map[int64]*rollupState{}}
}

// Use runs fn with org's raw TSDB, opening it if needed. The TSDB stays
// open at least until fn returns. Do not keep db after fn returns.
func (m *Manager) Use(orgID int64, fn func(db *tsdb.DB) error) error {
	return m.UseRes(orgID, Raw, fn)
}

// UseRes is Use for one resolution: Raw or a rollup.
func (m *Manager) UseRes(orgID int64, res Resolution, fn func(db *tsdb.DB) error) error {
	o, err := m.acquire(dbKey{orgID, res})
	if err != nil {
		return err
	}
	// release runs even if fn panics, so refs never leak.
	defer m.release(o)
	return fn(o.db)
}

func (m *Manager) acquire(key dbKey) (*orgDB, error) {
	if key.org <= 0 {
		return nil, fmt.Errorf("metricstore: invalid org id %d", key.org)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	o, ok := m.dbs[key]
	if !ok {
		retention := m.retention(key.org, key.res)
		db, err := m.open(key, retention)
		if err != nil {
			return nil, err
		}
		o = &orgDB{db: db, retention: retention}
		m.dbs[key] = o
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

// Dir returns the raw TSDB directory of an org.
func (m *Manager) Dir(orgID int64) string { return m.dir(dbKey{orgID, Raw}) }

// OrgDir returns an org's folder.
func (m *Manager) OrgDir(orgID int64) string {
	return filepath.Join(m.dataDir, "orgs", strconv.FormatInt(orgID, 10))
}

func (m *Manager) dir(key dbKey) string {
	return filepath.Join(m.OrgDir(key.org), key.res.dirName())
}

func (m *Manager) open(key dbKey, retention time.Duration) (*tsdb.DB, error) {
	orgID := key.org
	dir := m.dir(key)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	opts := tsdb.DefaultOptions()
	opts.RetentionDuration = retention.Milliseconds()
	if key.res != Raw {
		// Rollups hold few samples per series: bigger blocks mean fewer files.
		opts.MinBlockDuration = (24 * time.Hour).Milliseconds()
	}
	// Compact blocks into bigger ones (up to 10% of retention, like the
	// Prometheus server does) so long-range queries open fewer files.
	opts.MaxBlockDuration = max(opts.MinBlockDuration, (retention / 10).Milliseconds())
	opts.WALCompression = compression.Snappy
	opts.OutOfOrderTimeWindow = oooWindow(key.res).Milliseconds()
	// The defaults suit one big Prometheus. We run one TSDB per org, so
	// shrink the fixed per-instance costs (series map stripes and the head
	// chunk write buffer, 4 MiB by default).
	opts.StripeSize = 1 << 11
	opts.HeadChunksWriteBufferSize = 1 << 20

	db, err := tsdb.Open(dir, m.log.With("org_id", orgID), nil, opts, nil)
	if err != nil {
		return nil, fmt.Errorf("open tsdb for org %d (%s): %w", orgID, key.res, err)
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
			m.applyRetention()
		}
	}
}

func (m *Manager) closeIdle(now time.Time) {
	m.mu.Lock()
	var toClose []*tsdb.DB
	for key, o := range m.dbs {
		if o.refs == 0 && now.Sub(o.lastUsed) > m.opts.IdleTimeout {
			toClose = append(toClose, o.db)
			delete(m.dbs, key)
			m.log.Info("closing idle org tsdb", "org_id", key.org, "resolution", key.res.String())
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

// OpenCount returns how many TSDBs (raw and rollup) are open.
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
	m.dbs = map[dbKey]*orgDB{}
	m.mu.Unlock()
	var errs []error
	for _, o := range dbs {
		errs = append(errs, o.db.Close())
	}
	return errors.Join(errs...)
}

// DropOrg closes an org's TSDBs (raw and rollups) so its folder can be
// deleted. It fails if one is in use right now; try again a moment later.
func (m *Manager) DropOrg(orgID int64) error {
	m.mu.Lock()
	var toClose []*tsdb.DB
	for key, o := range m.dbs {
		if key.org != orgID {
			continue
		}
		if o.refs > 0 {
			m.mu.Unlock()
			return fmt.Errorf("metricstore: org %d is in use", orgID)
		}
		toClose = append(toClose, o.db)
		delete(m.dbs, key)
	}
	m.mu.Unlock()
	m.stateMu.Lock()
	delete(m.states, orgID)
	m.stateMu.Unlock()
	var errs []error
	for _, db := range toClose {
		errs = append(errs, db.Close())
	}
	return errors.Join(errs...)
}

// oooWindow is how far back out-of-order samples are accepted. Agents
// replay buffered batches after an outage, so raw data accepts samples up
// to 2 h older than the newest one; a rollup run repeated after a crash
// rewrites the same (old) buckets.
func oooWindow(res Resolution) time.Duration {
	if res != Raw {
		return 48 * time.Hour
	}
	return 2 * time.Hour
}

// applyRetention updates open TSDBs whose org's retention changed (a plan
// change). The TSDB drops blocks past the new retention at its next
// compaction check (about once a minute).
func (m *Manager) applyRetention() {
	type change struct {
		key dbKey
		db  *tsdb.DB
		ret time.Duration
	}
	var changes []change
	m.mu.Lock()
	for key, o := range m.dbs {
		if want := m.retention(key.org, key.res); want != o.retention {
			o.retention = want
			changes = append(changes, change{key, o.db, want})
		}
	}
	m.mu.Unlock()
	for _, c := range changes {
		// ApplyConfig replaces the whole TSDB section, so the out-of-order
		// window is passed again with the new retention.
		cfg := &config.Config{StorageConfig: config.StorageConfig{TSDBConfig: &config.TSDBConfig{
			OutOfOrderTimeWindow: oooWindow(c.key.res).Milliseconds(),
			Retention:            &config.TSDBRetentionConfig{Time: model.Duration(c.ret)},
		}}}
		if err := c.db.ApplyConfig(cfg); err != nil {
			m.log.Warn("apply metric retention", "org_id", c.key.org, "err", err)
			continue
		}
		m.log.Info("metric retention changed", "org_id", c.key.org, "resolution", c.key.res.String(), "retention", c.ret)
	}
}
