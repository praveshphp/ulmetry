package tracestore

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

	"github.com/cockroachdb/pebble/v2"
)

// Limits on queries.
const (
	MaxLimit     = 500
	DefaultLimit = 50
	MaxRange     = 7 * 24 * time.Hour
)

// Manager owns every org's trace store (opened on demand, closed when
// idle). Safe for concurrent use.
type Manager struct {
	dataDir string
	opts    Options
	log     *slog.Logger
	cache   *pebble.Cache

	// BeforeAppend, if set before use, may rewrite spans before they are
	// stored (scrubbing attribute values). It must not keep spans.
	BeforeAppend func(orgID int64, spans []Span)

	// RetentionFor, if set before Run, returns an org's own cap on how long
	// traces are kept (its plan; 0 = no cap, never beyond Options.Retention).
	RetentionFor func(orgID int64) time.Duration

	mu     sync.Mutex
	stores map[int64]*store
	closed bool
}

// NewManager stores traces below dataDir/orgs/<id>/traces.
func NewManager(dataDir string, opts Options, log *slog.Logger) *Manager {
	opts.defaults()
	return &Manager{dataDir: dataDir, opts: opts, log: log, cache: pebble.NewCache(8 << 20), stores: map[int64]*store{}}
}

func (m *Manager) dir(org int64) string {
	return filepath.Join(m.dataDir, "orgs", strconv.FormatInt(org, 10), "traces")
}

func (m *Manager) get(org int64) (*store, error) {
	if org <= 0 {
		return nil, fmt.Errorf("tracestore: invalid org id %d", org)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("tracestore: closed")
	}
	if s, ok := m.stores[org]; ok {
		return s, nil
	}
	s, err := openStore(m.dir(org), m.opts, m.cache, m.log.With("org_id", org))
	if err != nil {
		return nil, err
	}
	m.stores[org] = s
	return s, nil
}

// Append stores (already sampled) spans for org.
func (m *Manager) Append(org int64, spans []Span) error {
	if m.BeforeAppend != nil {
		m.BeforeAppend(org, spans)
	}
	s, err := m.get(org)
	if err != nil {
		return err
	}
	return s.Append(spans)
}

// Get returns one trace of org.
func (m *Manager) Get(org int64, t TraceID) ([]Span, error) {
	s, err := m.get(org)
	if err != nil {
		return nil, err
	}
	return s.Get(t)
}

// Search finds org's traces.
func (m *Manager) Search(org int64, q Query) ([]Summary, bool, error) {
	if q.End < q.Start || q.Start <= 0 || time.Duration(q.End-q.Start) > MaxRange {
		return nil, false, fmt.Errorf("%w: need start ≤ end and a range of at most %s", ErrBadQuery, MaxRange)
	}
	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	q.Limit = min(q.Limit, MaxLimit)
	s, err := m.get(org)
	if err != nil {
		return nil, false, err
	}
	return s.Search(q)
}

// Run fsyncs WALs every second, seals heads when due, applies retention
// hourly and closes idle stores, until ctx is cancelled; then closes all.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	// The first sweep of closed stores runs 10 minutes after start.
	lastSweep := time.Now().Add(-sweepEvery + 10*time.Minute)
	for {
		select {
		case <-ctx.Done():
			if err := m.Close(); err != nil {
				m.log.Warn("close trace stores", "err", err)
			}
			return
		case now := <-t.C:
			m.mu.Lock()
			stores := make(map[int64]*store, len(m.stores))
			for id, s := range m.stores {
				stores[id] = s
			}
			m.mu.Unlock()
			for id, s := range stores {
				if err := s.syncWAL(); err != nil {
					m.log.Error("sync trace wal", "org_id", id, "err", err)
				}
				if s.needsFlush() {
					if err := s.Flush(); err != nil {
						m.log.Error("seal trace head", "org_id", id, "err", err)
					}
				}
				// Retention runs hourly per store, and soon after it opens.
				if now.Sub(s.retainedAt) >= time.Hour {
					s.retainedAt = now
					if err := s.enforceRetention(now, m.retention(id)); err != nil {
						m.log.Warn("trace retention", "org_id", id, "err", err)
					}
				}
				if now.Sub(time.Unix(0, s.lastUsed.Load())) > 30*time.Minute {
					m.mu.Lock()
					delete(m.stores, id)
					m.mu.Unlock()
					s.Close()
				}
			}
			if now.Sub(lastSweep) >= sweepEvery {
				lastSweep = now
				m.sweepClosed(now)
			}
		}
	}
}

// Flush seals every open store (tests, shutdown).
func (m *Manager) Flush() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, s := range m.stores {
		errs = append(errs, s.Flush())
	}
	return errors.Join(errs...)
}

// Close seals and closes every store.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	stores := m.stores
	m.stores = map[int64]*store{}
	m.mu.Unlock()
	var errs []error
	for _, s := range stores {
		errs = append(errs, s.Close())
	}
	m.cache.Unref()
	return errors.Join(errs...)
}

// DropOrg closes an org's store (if open) so its folder can be deleted.
func (m *Manager) DropOrg(orgID int64) error {
	m.mu.Lock()
	s, ok := m.stores[orgID]
	delete(m.stores, orgID)
	m.mu.Unlock()
	if !ok {
		return nil
	}
	return s.Close()
}

// retention is how long org keeps traces: the server value, capped by the
// org's plan.
func (m *Manager) retention(org int64) time.Duration {
	d := m.opts.Retention
	if m.RetentionFor != nil {
		if c := m.RetentionFor(org); c > 0 && c < d {
			d = c
		}
	}
	return d
}

// sweepEvery is how often stores that aren't open get a retention pass.
const sweepEvery = 24 * time.Hour

// sweepClosed applies retention to orgs whose store isn't open (orgs that
// stopped sending), opening each one briefly in turn.
func (m *Manager) sweepClosed(now time.Time) {
	for _, id := range orgDirs(m.dataDir, "traces") {
		m.mu.Lock()
		_, open := m.stores[id]
		closed := m.closed
		m.mu.Unlock()
		if open || closed {
			continue
		}
		// Open through get, so a request arriving meanwhile shares this store.
		s, err := m.get(id)
		if err != nil {
			m.log.Warn("trace retention sweep", "org_id", id, "err", err)
			continue
		}
		before := s.lastUsed.Load()
		s.retainedAt = now
		if err := s.enforceRetention(now, m.retention(id)); err != nil {
			m.log.Warn("trace retention", "org_id", id, "err", err)
		}
		// Close it again unless a request used it in the meantime.
		m.mu.Lock()
		unused := s.lastUsed.Load() == before
		if unused {
			delete(m.stores, id)
		}
		m.mu.Unlock()
		if unused {
			s.Close()
		}
	}
}

// orgDirs returns the ids of orgs that have a <data>/orgs/<id>/<sub> folder.
func orgDirs(dataDir, sub string) []int64 {
	entries, err := os.ReadDir(filepath.Join(dataDir, "orgs"))
	if err != nil {
		return nil
	}
	var out []int64
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if st, err := os.Stat(filepath.Join(dataDir, "orgs", e.Name(), sub)); err == nil && st.IsDir() {
			out = append(out, id)
		}
	}
	return out
}

// Retention returns how long an org keeps data here (server value capped by its plan).
func (m *Manager) Retention(org int64) time.Duration { return m.retention(org) }
