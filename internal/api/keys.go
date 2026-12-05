package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func (a *API) registerKeys(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/keys", a.requireWrite(a.listKeys))
	mux.Handle("POST /api/v1/keys", a.requireWrite(a.createKey))
	mux.Handle("DELETE /api/v1/keys/{id}", a.requireWrite(a.revokeKey))
}

type keyJSON struct {
	ID       int64      `json:"id"`
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`
	Prefix   string     `json:"prefix"`
	Created  time.Time  `json:"created_at"`
	LastUsed *time.Time `json:"last_used_at"`
	Key      string     `json:"key,omitempty"` // the full key, only in the create response
}

func toKeyJSON(k sqlstore.APIKey) keyJSON {
	out := keyJSON{ID: k.ID, Name: k.Name, Kind: k.Kind, Prefix: k.Prefix, Created: k.CreatedAt}
	if !k.LastUsedAt.IsZero() {
		t := k.LastUsedAt
		out.LastUsed = &t
	}
	return out
}

// listKeys shows the org's keys (not the keys themselves: only hashes are
// stored). Viewers don't see this page: knowing key names and prefixes
// helps nobody who can't change them.
func (a *API) listKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := a.store.ListAPIKeys(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]keyJSON, 0, len(keys))
	for _, k := range keys {
		out = append(out, toKeyJSON(k))
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out})
}

func (a *API) createKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		writeError(w, http.StatusBadRequest, "name must be 1–100 characters")
		return
	}
	if req.Kind != sqlstore.KindIngest && req.Kind != sqlstore.KindRead {
		writeError(w, http.StatusBadRequest, `kind must be "ingest" (agents, OpenTelemetry) or "read" (API)`)
		return
	}
	sess := sessionFrom(r.Context())
	plain, k, err := a.store.CreateAPIKey(r.Context(), sess.OrgID, req.Name, req.Kind)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if a.Keys != nil {
		a.Keys.Reload(r.Context()) // usable immediately
	}
	out := toKeyJSON(k)
	out.Key = plain
	writeJSON(w, http.StatusCreated, out)
}

func (a *API) revokeKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.RevokeAPIKey(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil {
		a.notFoundOr(w, err, "key")
		return
	}
	if a.Keys != nil {
		a.Keys.Reload(r.Context()) // stops working immediately
	}
	w.WriteHeader(http.StatusNoContent)
}
