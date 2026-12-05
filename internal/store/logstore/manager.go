package logstore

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

// timeNow is replaced in tests.
var timeNow = time.Now

// Manager owns every org's log store (opened on demand, closed when idle)
// and the live-tail hub. All methods are safe for concurrent use.
type Manager struct {
	dataDir string
	opts    Options
	log     *slog.Logger
	cache   *pebble.Cache
	Hub     *Hub

	// OnAppend, if set before use, is called with every stored batch (the
	// alert engine counts log-match rules here). It runs in the ingest
	// request, so it must be fast and must not keep recs.
	OnAppend func(orgID int64, recs []Record)

	// BeforeAppend, if set before use, may rewrite records before they are
	// stored, tailed or counted (log scrubbing). It runs in the ingest
	// request and must not keep recs.
	BeforeAppend func(orgID int64, recs []Record)

	// RetentionFor, if set before Run, returns an org's own cap on how long
	// logs are kept (its plan; 0 = no cap, never beyond Options.Retention).
	RetentionFor func(orgID int64) time.Duration

	mu     sync.Mutex
	stores map[int64]*store
	closed bool

	idleTimeout time.Duration
}

// Limits on queries.
const (
	MaxLimit     = 1000
	DefaultLimit = 100
	MaxRange     = 31 * 24 * time.Hour
)

// NewManager creates a Manager storing logs below dataDir/orgs/<id>/logs.
func NewManager(dataDir string, opts Options, log *slog.Logger) *Manager {
	opts.defaults()
	return &Manager{
		dataDir: dataDir, opts: opts, log: log,
		cache:       pebble.NewCache(16 << 20), // one block cache shared by all orgs
		Hub:         NewHub(),
		stores:      map[int64]*store{},
		idleTimeout: 30 * time.Minute,
	}
}

func (m *Manager) dir(orgID int64) string {
	return filepath.Join(m.dataDir, "orgs", strconv.FormatInt(orgID, 10), "logs")
}

func (m *Manager) get(orgID int64) (*store, error) {
	if orgID <= 0 {
		return nil, fmt.Errorf("logstore: invalid org id %d", orgID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("logstore: closed")
	}
	if s, ok := m.stores[orgID]; ok {
		return s, nil
	}
	s, err := openStore(m.dir(orgID), m.opts, m.cache, m.log.With("org_id", orgID))
	if err != nil {
		return nil, err
	}
	m.stores[orgID] = s
	return s, nil
}

// Append stores records for org and forwards them to live-tail subscribers.
func (m *Manager) Append(orgID int64, recs []Record) error {
	if m.BeforeAppend != nil {
		m.BeforeAppend(orgID, recs)
	}
	s, err := m.get(orgID)
	if err != nil {
		return err
	}
	if err := s.Append(recs); err != nil {
		return err
	}
	m.Hub.Publish(orgID, recs)
	if m.OnAppend != nil {
		m.OnAppend(orgID, recs)
	}
	return nil
}

// Search runs a query for org (see Query for the parameters).
func (m *Manager) Search(orgID int64, q Query) (Result, error) {
	if err := validate(&q); err != nil {
		return Result{}, err
	}
	s, err := m.get(orgID)
	if err != nil {
		return Result{}, err
	}
	return s.Search(q)
}

// Histogram counts org's matching entries per bucket.
func (m *Manager) Histogram(orgID int64, q Query, buckets int) (HistogramResult, error) {
	if err := validate(&q); err != nil {
		return HistogramResult{}, err
	}
	if buckets <= 0 || buckets > 1000 {
		return HistogramResult{}, fmt.Errorf("%w: buckets must be 1–1000", ErrBadQuery)
	}
	s, err := m.get(orgID)
	if err != nil {
		return HistogramResult{}, err
	}
	return s.Histogram(q, buckets)
}

// LabelValues lists the label values present in org's logs.
func (m *Manager) LabelValues(orgID int64) (services, sources, levels []string, hosts map[int64]string, err error) {
	s, err := m.get(orgID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	services, sources, levels, hosts = s.LabelValues()
	return
}

func validate(q *Query) error {
	if q.Start <= 0 || q.End < q.Start {
		return fmt.Errorf("%w: need start ≤ end", ErrBadQuery)
	}
	if time.Duration(q.End-q.Start) > MaxRange {
		return fmt.Errorf("%w: time range longer than %s", ErrBadQuery, MaxRange)
	}
	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	q.Limit = min(q.Limit, MaxLimit)
	if len(q.Text) > 1024 {
		return fmt.Errorf("%w: search text too long", ErrBadQuery)
	}
	return nil
}

// Run does the background work until ctx is cancelled: fsync WALs every
// second, seal heads when due, apply retention hourly and close idle
// stores. Then it closes every store (sealing their heads).
func (m *Manager) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	// The first sweep of closed stores runs 10 minutes after start.
	lastSweep := timeNow().Add(-sweepEvery + 10*time.Minute)
	for {
		select {
		case <-ctx.Done():
			if err := m.Close(); err != nil {
				m.log.Warn("close log stores", "err", err)
			}
			return
		case now := <-tick.C:
			m.tick(now)
			if now.Sub(lastSweep) >= sweepEvery {
				lastSweep = now
				m.sweepClosed(now)
			}
		}
	}
}

func (m *Manager) tick(now time.Time) {
	m.mu.Lock()
	stores := make(map[int64]*store, len(m.stores))
	for id, s := range m.stores {
		stores[id] = s
	}
	m.mu.Unlock()

	for id, s := range stores {
		if err := s.syncWAL(); err != nil {
			m.log.Error("sync log wal", "org_id", id, "err", err)
		}
		if s.needsFlush() {
			start := time.Now()
			if err := s.Flush(); err != nil {
				m.log.Error("seal log head", "org_id", id, "err", err)
			} else {
				m.log.Debug("sealed log head", "org_id", id, "took", time.Since(start))
			}
		}
		// Retention runs hourly per store, and soon after it opens.
		if now.Sub(s.retainedAt) >= time.Hour {
			s.retainedAt = now
			if err := s.enforceRetention(now, m.retention(id)); err != nil {
				m.log.Warn("log retention", "org_id", id, "err", err)
			}
		}
		idle := now.Sub(time.Unix(0, s.lastUsed.Load())) > m.idleTimeout
		if idle && !m.Hub.HasSubscribers(id) {
			m.mu.Lock()
			delete(m.stores, id)
			m.mu.Unlock()
			if err := s.Close(); err != nil {
				m.log.Warn("close idle log store", "org_id", id, "err", err)
			}
		}
	}
}

// Flush seals every open store's head now (used by tests and shutdown).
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

// retention is how long org keeps logs: the server value, capped by the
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
	for _, id := range orgDirs(m.dataDir, "logs") {
		m.mu.Lock()
		_, open := m.stores[id]
		closed := m.closed
		m.mu.Unlock()
		if open || closed {
			continue
		}
		// Open through get, so a request arriving meanwhile shares this store
		// instead of opening the folder a second time.
		s, err := m.get(id)
		if err != nil {
			m.log.Warn("log retention sweep", "org_id", id, "err", err)
			continue
		}
		before := s.lastUsed.Load()
		s.retainedAt = now
		if err := s.enforceRetention(now, m.retention(id)); err != nil {
			m.log.Warn("log retention", "org_id", id, "err", err)
		}
		// Close it again unless a request used it in the meantime.
		m.mu.Lock()
		unused := s.lastUsed.Load() == before && !m.Hub.HasSubscribers(id)
		if unused {
			delete(m.stores, id)
		}
		m.mu.Unlock()
		if unused {
			if err := s.Close(); err != nil {
				m.log.Warn("close log store", "org_id", id, "err", err)
			}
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
