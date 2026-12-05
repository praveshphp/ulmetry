package ingest

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/praveshphp/ulmetry/internal/agentconf"
	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// ConfigHandler serves GET /ingest/v1/config?host_id=N to agents: the
// remote config for that host. The host must belong to the key's org.
type ConfigHandler struct {
	keys  *auth.KeyCache
	store *sqlstore.Store
	conf  *agentconf.Service
}

// NewConfigHandler creates the handler.
func NewConfigHandler(keys *auth.KeyCache, store *sqlstore.Store, conf *agentconf.Service) *ConfigHandler {
	return &ConfigHandler{keys: keys, store: store, conf: conf}
}

func (h *ConfigHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, ok := h.keys.Lookup(bearerToken(r))
	if !ok || key.Kind != sqlstore.KindIngest {
		http.Error(w, "invalid or missing ingest key", http.StatusUnauthorized)
		return
	}
	hostID, err := strconv.ParseInt(r.URL.Query().Get("host_id"), 10, 64)
	if err != nil || hostID <= 0 {
		http.Error(w, "host_id is required", http.StatusBadRequest)
		return
	}
	// Never trust the host ID alone: it must be one of this org's hosts.
	if ok, err := h.store.HostInOrg(r.Context(), key.OrgID, hostID); err != nil || !ok {
		http.Error(w, "unknown host", http.StatusNotFound)
		return
	}
	cfg, err := h.conf.Get(r.Context(), key.OrgID, hostID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(cfg)
}
