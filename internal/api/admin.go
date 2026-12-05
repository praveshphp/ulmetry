package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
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
