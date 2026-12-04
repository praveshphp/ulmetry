package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/uptime"
)

func (a *API) registerStatus(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/status-page", a.requireSession(a.getStatusPage))
	mux.Handle("PUT /api/v1/status-page", a.requireWrite(a.putStatusPage))
	// Public, no login: only checks marked public, only name + status.
	mux.HandleFunc("GET /api/v1/public/status/{slug}", a.publicStatus)
}

func (a *API) getStatusPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.store.GetStatusPage(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": p.Enabled, "title": p.Title, "slug": p.Slug, "path": "/status/" + p.Slug})
}

func (a *API) putStatusPage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool   `json:"enabled"`
		Title   string `json:"title"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if len(in.Title) > 100 {
		writeError(w, http.StatusBadRequest, "title is too long")
		return
	}
	if err := a.store.SetStatusPage(r.Context(), sessionFrom(r.Context()).OrgID, in.Enabled, strings.TrimSpace(in.Title)); err != nil {
		a.serverError(w, err)
		return
	}
	a.getStatusPage(w, r)
}

func (a *API) publicStatus(w http.ResponseWriter, r *http.Request) {
	p, err := a.store.StatusPageBySlug(r.Context(), r.PathValue("slug"))
	if err != nil {
		a.notFoundOr(w, err, "status page")
		return
	}
	checks, err := a.store.ListChecks(r.Context(), p.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	states := a.Uptime.States(p.OrgID)
	type item struct {
		Name      string  `json:"name"`
		Status    string  `json:"status"`
		Uptime24h float64 `json:"uptime_24h"`
		Uptime30d float64 `json:"uptime_30d"`
	}
	items := []item{}
	allUp := true
	for _, c := range checks {
		if !c.Public || !c.Enabled {
			continue
		}
		st, ok := states[c.ID]
		j := a.toCheckJSON(r.Context(), c, st, ok)
		if j.Status == uptime.StatusDown {
			allUp = false
		}
		items = append(items, item{c.Name, j.Status, j.Uptime24h, j.Uptime30d})
	}
	title := p.Title
	if title == "" {
		title = "Service status"
	}
	writeJSON(w, http.StatusOK, map[string]any{"title": title, "all_up": allUp, "checks": items, "updated_at": a.now().UTC().Format(time.RFC3339)})
}
