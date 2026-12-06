// Package hosts keeps an in-memory view of every reporting host: its ID,
// when it was last seen, and its latest headline values (CPU, memory, disk,
// load, top processes, filesystems).
//
// Ingest updates it on every batch without touching disk; the Overview
// page reads it to draw host tiles without querying the TSDB. Last-seen
// times are written to SQLite in batches by RunFlusher.
package hosts

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Process is one row of a host's top-processes table.
type Process struct {
	PID        int32   `json:"pid"`
	Name       string  `json:"name"`
	UID        uint32  `json:"uid"`
	State      string  `json:"state"`
	CPUPercent float64 `json:"cpu_percent"`
	RSSBytes   uint64  `json:"rss_bytes"`
	MemPercent float64 `json:"mem_percent"`
	Threads    uint32  `json:"threads"`
	Cmdline    string  `json:"cmdline"`
}

// Filesystem is one mounted filesystem's latest usage.
type Filesystem struct {
	MountPoint  string  `json:"mountpoint"`
	Device      string  `json:"device"`
	FSType      string  `json:"fstype"`
	SizeBytes   float64 `json:"size_bytes"`
	UsedBytes   float64 `json:"used_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

// Container is one Docker container's latest snapshot.
type Container struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Image         string    `json:"image"`
	Service       string    `json:"service"`
	State         string    `json:"state"`
	Health        string    `json:"health"`
	StartedAt     time.Time `json:"started_at"`
	RestartCount  uint32    `json:"restart_count"`
	CPUPercent    float64   `json:"cpu_percent"`
	MemBytes      uint64    `json:"mem_bytes"`
	MemLimitBytes uint64    `json:"mem_limit_bytes"`
}

// LocalCheck is the latest result of a check run by the agent.
// staleCheckAfter: a local check result not refreshed for this long is
// dropped from the host page (its check was removed from the config).
const staleCheckAfter = 10 * time.Minute

type LocalCheck struct {
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Target     string    `json:"target"`
	OK         bool      `json:"ok"`
	DurationMs float64   `json:"duration_ms"`
	Error      string    `json:"error"`
	At         time.Time `json:"at"`
}

// Latest holds a host's most recent headline values. A nil pointer means
// "not reported yet" (e.g. CPU % needs two agent rounds).
type Latest struct {
	CPUPercent  *float64     `json:"cpu_percent"`
	MemPercent  *float64     `json:"mem_percent"`
	DiskPercent *float64     `json:"disk_percent"` // fullest filesystem
	Load1       *float64     `json:"load1"`
	Filesystems []Filesystem `json:"filesystems"`
	Processes   []Process    `json:"processes"`
	ProcessesAt time.Time    `json:"processes_at"`

	Docker      bool         `json:"docker"`     // the agent has Docker enabled
	Containers  []Container  `json:"containers"` // replaced on every batch with Docker
	LocalChecks []LocalCheck `json:"local_checks"`

	// ConfigVersion is the remote config version the agent reports running.
	ConfigVersion uint64 `json:"-"`
}

// Live is what the registry knows about one host right now.
type Live struct {
	HostID   int64
	OrgID    int64
	LastSeen time.Time
	Interval time.Duration
	Latest   Latest
}

type machineKey struct {
	orgID     int64
	machineID string
}

type entry struct {
	host sqlstore.Host // descriptive fields as last written to SQLite
	live Live
}

// Registry is safe for concurrent use.
type Registry struct {
	store *sqlstore.Store
	log   *slog.Logger

	mu        sync.Mutex
	byMachine map[machineKey]*entry
	byID      map[int64]*entry
	dirty     map[int64]time.Time // last-seen times not yet in SQLite

	// AllowNew, when set, is asked before a host that SQLite doesn't know
	// yet is registered (the plan's host limit); count returns how many
	// hosts the org has.
	AllowNew func(orgID int64, count func() int) error
	// Allowed, when set, is asked for every batch of a known host (the
	// self-hosted licence: hosts beyond its count are refused). It must be
	// cheap: it runs on the hot path.
	Allowed func(ctx context.Context, hostID int64) error
	newMu   sync.Mutex // serialises new-host checks with their insert
}

// NewRegistry returns an empty registry backed by store.
func NewRegistry(store *sqlstore.Store, log *slog.Logger) *Registry {
	return &Registry{
		store:     store,
		log:       log,
		byMachine: make(map[machineKey]*entry),
		byID:      make(map[int64]*entry),
		dirty:     make(map[int64]time.Time),
	}
}

// observe records that a host of org reported at seen, and returns its ID.
// The common case (known host, unchanged details) is a map lookup. Only a
// new host, or one whose details changed (hostname, kernel, agent version
// ...), costs a SQLite write.
func (r *Registry) observe(ctx context.Context, h sqlstore.Host) (int64, error) {
	key := machineKey{h.OrgID, h.MachineID}

	r.mu.Lock()
	e, ok := r.byMachine[key]
	if ok && sameDetails(e.host, h) {
		e.live.LastSeen = h.LastSeenAt
		r.dirty[e.live.HostID] = h.LastSeenAt
		id := e.live.HostID
		r.mu.Unlock()
		return id, nil
	}
	r.mu.Unlock()

	// Slow path, outside the lock so other hosts aren't blocked by disk I/O.
	if !ok && r.AllowNew != nil {
		// Check and insert under one lock: hosts arriving together must not
		// all see the count from before any of them was added.
		r.newMu.Lock()
		defer r.newMu.Unlock()
		if err := r.checkNew(ctx, h); err != nil {
			return 0, err
		}
	}
	id, err := r.store.UpsertHost(ctx, h)
	if err != nil {
		return 0, err
	}
	h.ID = id

	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok = r.byMachine[key]; !ok {
		e = &entry{live: Live{HostID: id, OrgID: h.OrgID}}
		r.byMachine[key] = e
		r.byID[id] = e
		r.log.Info("host registered", "org_id", h.OrgID, "host_id", id, "hostname", h.Hostname)
	}
	e.host = h
	e.live.LastSeen = h.LastSeenAt
	e.live.Interval = time.Duration(h.IntervalSeconds) * time.Second
	return id, nil
}

// observeLogs is observe for log batches, which don't carry the metrics
// interval: a known host only gets its last-seen time bumped, and a host
// seen for the first time is registered with the default 10 s interval
// (its first metrics batch then fills in the real details).
func (r *Registry) observeLogs(ctx context.Context, h sqlstore.Host) (int64, error) {
	key := machineKey{h.OrgID, h.MachineID}
	r.mu.Lock()
	if e, ok := r.byMachine[key]; ok {
		if h.LastSeenAt.After(e.live.LastSeen) {
			e.live.LastSeen = h.LastSeenAt
			r.dirty[e.live.HostID] = h.LastSeenAt
		}
		id := e.live.HostID
		r.mu.Unlock()
		return id, nil
	}
	r.mu.Unlock()
	if h.IntervalSeconds <= 1 {
		h.IntervalSeconds = 10
	}
	return r.observe(ctx, h)
}

// sameDetails reports whether the descriptive fields match, i.e. whether
// SQLite already has the current values.
func sameDetails(a, b sqlstore.Host) bool {
	return a.Hostname == b.Hostname && a.OS == b.OS && a.Kernel == b.Kernel &&
		a.Arch == b.Arch && a.AgentVersion == b.AgentVersion && a.CPUCores == b.CPUCores &&
		a.MemTotalBytes == b.MemTotalBytes && a.BootTime == b.BootTime &&
		a.IntervalSeconds == b.IntervalSeconds
}

// SetLatest replaces a host's headline values. Processes and filesystems
// are only replaced when the update carries them, because the agent sends
// processes on a slower interval than metrics.
func (r *Registry) SetLatest(hostID int64, l Latest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[hostID]
	if !ok {
		return
	}
	if l.Processes == nil {
		l.Processes, l.ProcessesAt = e.live.Latest.Processes, e.live.Latest.ProcessesAt
	}
	if l.Filesystems == nil {
		l.Filesystems = e.live.Latest.Filesystems
	}
	// Check results arrive only when a check ran: merge by name, keeping
	// the newest result of each.
	merged := map[string]LocalCheck{}
	for _, c := range e.live.Latest.LocalChecks {
		merged[c.Name] = c
	}
	for _, c := range l.LocalChecks {
		merged[c.Name] = c
	}
	l.LocalChecks = l.LocalChecks[:0:0]
	for _, c := range merged {
		// A check that stopped reporting was removed from the agent config.
		if !c.At.IsZero() && time.Since(c.At) > staleCheckAfter {
			continue
		}
		l.LocalChecks = append(l.LocalChecks, c)
	}
	slices.SortFunc(l.LocalChecks, func(a, b LocalCheck) int { return strings.Compare(a.Name, b.Name) })
	e.live.Latest = l
}

// Get returns the live state of one host of org. ok is false if the host
// hasn't reported since the server started, or belongs to another org.
func (r *Registry) Get(orgID, hostID int64) (Live, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[hostID]
	if !ok || e.live.OrgID != orgID {
		return Live{}, false
	}
	return e.live, true
}

// ForOrg returns the live state of all reporting hosts of org, by host ID.
func (r *Registry) ForOrg(orgID int64) map[int64]Live {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]Live)
	for id, e := range r.byID {
		if e.live.OrgID == orgID {
			out[id] = e.live
		}
	}
	return out
}

// RunFlusher writes pending last-seen times to SQLite every interval until
// ctx is cancelled, then once more. Run it in its own goroutine.
func (r *Registry) RunFlusher(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// ctx is already cancelled; use a fresh short one for the final write.
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			r.Flush(final)
			cancel()
			return
		case <-t.C:
			r.Flush(ctx)
		}
	}
}

// Flush writes pending last-seen times now.
func (r *Registry) Flush(ctx context.Context) {
	r.mu.Lock()
	if len(r.dirty) == 0 {
		r.mu.Unlock()
		return
	}
	batch := make([]sqlstore.HostSeen, 0, len(r.dirty))
	for id, t := range r.dirty {
		batch = append(batch, sqlstore.HostSeen{ID: id, SeenAt: t})
	}
	r.dirty = make(map[int64]time.Time, len(batch))
	r.mu.Unlock()

	if err := r.store.TouchHosts(ctx, batch); err != nil {
		r.log.Warn("flush host last-seen", "err", err)
	}
}

// Online reports whether a host last seen at lastSeen, reporting every
// interval, counts as up at now: it may miss up to two rounds.
func Online(lastSeen time.Time, interval time.Duration, now time.Time) bool {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	return now.Sub(lastSeen) <= 3*interval+5*time.Second
}

// checkNew applies AllowNew to a host that isn't in memory: it may still
// be in SQLite (the server restarted), which doesn't count as new.
func (r *Registry) checkNew(ctx context.Context, h sqlstore.Host) error {
	exists, err := r.store.HostExists(ctx, h.OrgID, h.MachineID)
	if err != nil || exists {
		return err
	}
	return r.AllowNew(h.OrgID, func() int {
		n, _ := r.store.CountHosts(ctx, h.OrgID)
		return n
	})
}

// Observe records that a host of org reported at seen, and returns its ID.
// The common case (known host, unchanged details) is a map lookup. Only a
// new host, or one whose details changed (hostname, kernel, agent version
// ...), costs a SQLite write. A host the licence doesn't cover is
// recorded (it shows as online) but its data is refused.
func (r *Registry) Observe(ctx context.Context, h sqlstore.Host) (int64, error) {
	id, err := r.observe(ctx, h)
	return r.check(ctx, id, err)
}

// ObserveLogs is Observe for log batches (see observeLogs).
func (r *Registry) ObserveLogs(ctx context.Context, h sqlstore.Host) (int64, error) {
	id, err := r.observeLogs(ctx, h)
	return r.check(ctx, id, err)
}

// check applies Allowed to an observe result.
func (r *Registry) check(ctx context.Context, id int64, err error) (int64, error) {
	if err != nil || r.Allowed == nil {
		return id, err
	}
	if err := r.Allowed(ctx, id); err != nil {
		return 0, err
	}
	return id, nil
}

// Forget drops a host from memory after it was deleted, so its next batch
// (if its agent still runs) registers it again as a new host.
func (r *Registry) Forget(hostID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.byID[hostID]; ok {
		delete(r.byMachine, machineKey{e.host.OrgID, e.host.MachineID})
		delete(r.byID, hostID)
	}
	delete(r.dirty, hostID)
}
