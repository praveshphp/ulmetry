package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// hostJSON is a host as the dashboard sees it: stored details plus live
// state from the registry.
type hostJSON struct {
	ID              int64     `json:"id"`
	Hostname        string    `json:"hostname"`
	OS              string    `json:"os"`
	Kernel          string    `json:"kernel"`
	Arch            string    `json:"arch"`
	AgentVersion    string    `json:"agent_version"`
	CPUCores        int       `json:"cpu_cores"`
	MemTotalBytes   int64     `json:"mem_total_bytes"`
	BootTime        int64     `json:"boot_time"`
	IntervalSeconds int       `json:"interval_seconds"`
	FirstSeenAt     time.Time `json:"first_seen_at"`
	LastSeenAt      time.Time `json:"last_seen_at"`
	Online          bool      `json:"online"`

	CPUPercent  *float64 `json:"cpu_percent"`
	MemPercent  *float64 `json:"mem_percent"`
	DiskPercent *float64 `json:"disk_percent"`
	Load1       *float64 `json:"load1"`
}

type hostDetailJSON struct {
	hostJSON
	Filesystems []hosts.Filesystem `json:"filesystems"`
	Processes   []hosts.Process    `json:"processes"`
	ProcessesAt *time.Time         `json:"processes_at"`
	Docker      bool               `json:"docker"`
	Containers  []hosts.Container  `json:"containers"`
	LocalChecks []hosts.LocalCheck `json:"local_checks"`
	// AgentConfig: the remote config version the host should run and the
	// one its agent reports (strings: they exceed JavaScript's safe integers).
	AgentConfig struct {
		Expected string `json:"expected"`
		Applied  string `json:"applied"`
		InSync   bool   `json:"in_sync"`
	} `json:"agent_config"`
}

func (a *API) toHostJSON(h sqlstore.Host, live hosts.Live, haveLive bool) hostJSON {
	j := hostJSON{
		ID: h.ID, Hostname: h.Hostname, OS: h.OS, Kernel: h.Kernel, Arch: h.Arch,
		AgentVersion: h.AgentVersion, CPUCores: h.CPUCores, MemTotalBytes: h.MemTotalBytes,
		BootTime: h.BootTime, IntervalSeconds: h.IntervalSeconds,
		FirstSeenAt: h.FirstSeenAt, LastSeenAt: h.LastSeenAt,
	}
	if haveLive && live.LastSeen.After(j.LastSeenAt) {
		// The registry is fresher than SQLite (last-seen is flushed lazily).
		j.LastSeenAt = live.LastSeen
	}
	j.Online = hosts.Online(j.LastSeenAt, time.Duration(h.IntervalSeconds)*time.Second, a.now())
	if haveLive && j.Online {
		// Only show headline values while the host is up; stale numbers
		// on an offline tile would mislead.
		j.CPUPercent = live.Latest.CPUPercent
		j.MemPercent = live.Latest.MemPercent
		j.DiskPercent = live.Latest.DiskPercent
		j.Load1 = live.Latest.Load1
	}
	return j
}

func (a *API) listHosts(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	list, err := a.store.ListHosts(r.Context(), org)
	if err != nil {
		a.serverError(w, err)
		return
	}
	live := a.hosts.ForOrg(org)
	out := make([]hostJSON, 0, len(list))
	for _, h := range list {
		l, ok := live[h.ID]
		out = append(out, a.toHostJSON(h, l, ok))
	}
	writeJSON(w, http.StatusOK, map[string]any{"hosts": out})
}

func (a *API) getHost(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid host id")
		return
	}
	// GetHost filters by org, so another org's host ID is simply "not found".
	h, err := a.store.GetHost(r.Context(), org, id)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	live, ok := a.hosts.Get(org, id)
	d := hostDetailJSON{hostJSON: a.toHostJSON(h, live, ok)}
	if ok {
		d.Filesystems = live.Latest.Filesystems
		d.Processes = live.Latest.Processes
		d.Docker, d.Containers, d.LocalChecks = live.Latest.Docker, live.Latest.Containers, live.Latest.LocalChecks
		if !live.Latest.ProcessesAt.IsZero() {
			t := live.Latest.ProcessesAt
			d.ProcessesAt = &t
		}
		d.AgentConfig.Applied = strconv.FormatUint(live.Latest.ConfigVersion, 10)
	}
	if a.AgentConf != nil {
		if c, err := a.AgentConf.Get(r.Context(), org, id); err == nil {
			d.AgentConfig.Expected = strconv.FormatUint(c.Version, 10)
			d.AgentConfig.InSync = ok && c.Version == live.Latest.ConfigVersion
		}
	}
	if d.Filesystems == nil {
		d.Filesystems = []hosts.Filesystem{}
	}
	if d.Processes == nil {
		d.Processes = []hosts.Process{}
	}
	if d.Containers == nil {
		d.Containers = []hosts.Container{}
	}
	if d.LocalChecks == nil {
		d.LocalChecks = []hosts.LocalCheck{}
	}
	writeJSON(w, http.StatusOK, d)
}

// deleteHost removes a host (owners and admins). Its stored data stays
// until retention ends; if its agent still runs, it comes back as a new
// host. Frees its place in the plan's and the licence's host count.
func (a *API) deleteHost(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad host id")
		return
	}
	if err := a.store.DeleteHost(r.Context(), sess.OrgID, id); err != nil {
		a.notFoundOr(w, err, "host")
		return
	}
	a.hosts.Forget(id)
	if a.Guard != nil {
		a.Guard.Refresh(r.Context()) // the licence's host list changed
	}
	a.log.Info("host removed", "org_id", sess.OrgID, "host_id", id, "by", sess.UserID)
	w.WriteHeader(http.StatusNoContent)
}
