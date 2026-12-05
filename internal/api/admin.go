package api

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/selfstats"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/version"
)

// isServerAdmin: until SaaS accounts (milestone 7) add a super-admin, the
// server admin is an owner of the first organisation, the one `ulm-server
// init` creates. Admins manage the whole server: backups and profiling.
func isServerAdmin(u sqlstore.User) bool {
	return u.OrgID == 1 && u.Role == "owner"
}

// requireAdmin is requireSession plus the server-admin check.
func (a *API) requireAdmin(next http.HandlerFunc) http.Handler {
	return a.requireSession(func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r.Context())
		u, err := a.store.GetUser(r.Context(), sess.OrgID, sess.UserID)
		if err != nil || !isServerAdmin(u) {
			writeError(w, http.StatusForbidden, "only the server admin can do this")
			return
		}
		next(w, r)
	})
}

func (a *API) registerAdmin(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/admin/backups", a.requireAdmin(a.listBackups))
	mux.Handle("POST /api/v1/admin/backups", a.requireAdmin(a.startBackup))
	mux.Handle("GET /api/v1/admin/backups/{name}", a.requireAdmin(a.downloadBackup))
	mux.Handle("GET /api/v1/admin/server", a.requireAdmin(a.serverInfo))
	a.registerPprof(mux)
}

func (a *API) listBackups(w http.ResponseWriter, r *http.Request) {
	list, err := backup.List(a.Backups.Dir)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if list == nil {
		list = []backup.Info{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": a.Backups.Status(), "backups": list, "dir": a.Backups.Dir})
}

// startBackup begins a backup in the background (it can take longer than
// an HTTP request may) and returns 202; the page polls the status.
func (a *API) startBackup(w http.ResponseWriter, r *http.Request) {
	if a.Backups.Dir == "" {
		writeError(w, http.StatusConflict, backup.ErrDisabled.Error())
		return
	}
	if a.Backups.Status().Running {
		writeError(w, http.StatusConflict, backup.ErrBusy.Error())
		return
	}
	go func() { // the outcome is recorded in Status and the server log
		if _, err := a.Backups.Now(context.Background()); err != nil && !errors.Is(err, backup.ErrBusy) {
			a.log.Warn("backup on request", "err", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
}

// downloadBackup streams one backup file. Backups hold every org's data
// and the secret key, so this is admin-only and never cached.
func (a *API) downloadBackup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	list, err := backup.List(a.Backups.Dir)
	if err != nil {
		a.serverError(w, err)
		return
	}
	for _, b := range list { // only names from the listing: no path tricks
		if b.Name != name {
			continue
		}
		f, err := os.Open(filepath.Join(a.Backups.Dir, b.Name))
		if err != nil {
			a.serverError(w, err)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/zstd")
		w.Header().Set("Content-Disposition", `attachment; filename="`+b.Name+`"`)
		w.Header().Set("Content-Length", strconv.FormatInt(b.Size, 10))
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, b.Name, b.Created, f)
		return
	}
	writeError(w, http.StatusNotFound, "no such backup")
}

// ---- Server page ----

type orgUsage struct {
	OrgID   int64            `json:"org_id"`
	Name    string           `json:"name"`
	Bytes   map[string]int64 `json:"bytes"` // metrics, rollups, logs, traces
	Rollup  string           `json:"rollup_1m_until,omitempty"`
	Rollup1 string           `json:"rollup_1h_until,omitempty"`
}

// usageCache: walking every org folder is slow on big servers, so the
// result is reused for 5 minutes.
type usageCache struct {
	mu   sync.Mutex
	at   time.Time
	data []orgUsage
}

func (a *API) serverInfo(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms) // a brief stop-the-world; fine for an admin page
	resp := map[string]any{
		"version":    version.Version,
		"go":         runtime.Version(),
		"started":    a.Started,
		"uptime_s":   time.Since(a.Started).Seconds(),
		"goroutines": runtime.NumGoroutine(),
		"memory": map[string]uint64{
			"heap_bytes":  ms.HeapAlloc,
			"total_bytes": ms.Sys, // obtained from the OS: closest to RSS
		},
		"open_tsdbs": a.Metrics.OpenCount(),
		"totals":     selfstats.TotalsNow(),
		"backup":     a.Backups.Status(),
	}
	if a.Stats != nil {
		resp["rates"] = a.Stats.Rates()
	}
	usage, err := a.orgUsage(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	resp["orgs"] = usage
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) orgUsage(ctx context.Context) ([]orgUsage, error) {
	a.usage.mu.Lock()
	defer a.usage.mu.Unlock()
	if a.usage.data != nil && time.Since(a.usage.at) < 5*time.Minute {
		return a.usage.data, nil
	}
	ents, err := os.ReadDir(filepath.Join(a.DataDir, "orgs"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	out := []orgUsage{}
	for _, e := range ents {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || !e.IsDir() {
			continue
		}
		u := orgUsage{OrgID: id, Bytes: map[string]int64{}}
		if o, err := a.store.GetOrg(ctx, id); err == nil {
			u.Name = o.Name
		}
		base := filepath.Join(a.DataDir, "orgs", e.Name())
		for key, dirs := range map[string][]string{"metrics": {"tsdb"}, "rollups": {"tsdb-1m", "tsdb-1h"}, "logs": {"logs"}, "traces": {"traces"}} {
			for _, d := range dirs {
				u.Bytes[key] += dirSize(filepath.Join(base, d))
			}
		}
		if t := a.Metrics.Watermark(id, metricstore.Res1m); !t.IsZero() {
			u.Rollup = t.UTC().Format(time.RFC3339)
		}
		if t := a.Metrics.Watermark(id, metricstore.Res1h); !t.IsZero() {
			u.Rollup1 = t.UTC().Format(time.RFC3339)
		}
		out = append(out, u)
	}
	a.usage.data, a.usage.at = out, time.Now()
	return out, nil
}

func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil // skip unreadable entries
	})
	return n
}

// registerPprof serves Go's profiler at /debug/pprof/ for the server admin
// only: profiles reveal internals and cost CPU.
func (a *API) registerPprof(mux *http.ServeMux) {
	mux.Handle("GET /debug/pprof/", a.requireAdmin(pprof.Index))
	mux.Handle("GET /debug/pprof/cmdline", a.requireAdmin(pprof.Cmdline))
	mux.Handle("GET /debug/pprof/profile", a.requireAdmin(pprof.Profile))
	mux.Handle("GET /debug/pprof/symbol", a.requireAdmin(pprof.Symbol))
	mux.Handle("GET /debug/pprof/trace", a.requireAdmin(pprof.Trace))
}
