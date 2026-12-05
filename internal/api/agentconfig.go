package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/praveshphp/ulmetry/internal/agent/config"
	"github.com/praveshphp/ulmetry/internal/agentconf"
)

func (a *API) registerAgentConfig(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/agent-config", a.requireSession(a.getAgentConfig))
	mux.Handle("PUT /api/v1/agent-config", a.requireWrite(a.putAgentConfig))
}

// hostParam reads ?host_id= (absent or 0 = the org-wide config) and checks
// that a given host belongs to the caller's org.
func (a *API) hostParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	s := r.URL.Query().Get("host_id")
	if s == "" || s == "0" {
		return 0, true
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id < 0 {
		writeError(w, http.StatusBadRequest, "invalid host_id")
		return 0, false
	}
	if ok, err := a.store.HostInOrg(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil || !ok {
		writeError(w, http.StatusNotFound, "host not found")
		return 0, false
	}
	return id, true
}

// getAgentConfig serves GET /api/v1/agent-config[?host_id=N].
func (a *API) getAgentConfig(w http.ResponseWriter, r *http.Request) {
	host, ok := a.hostParam(w, r)
	if !ok {
		return
	}
	cfg, err := a.AgentConf.Get(r.Context(), sessionFrom(r.Context()).OrgID, host)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfg, "allowed_keys": config.RemoteKeys()})
}

// putAgentConfig serves PUT /api/v1/agent-config[?host_id=N] with
// {"yaml": "..."}: the org-wide document, or one host's.
func (a *API) putAgentConfig(w http.ResponseWriter, r *http.Request) {
	host, ok := a.hostParam(w, r)
	if !ok {
		return
	}
	var body struct {
		YAML string `json:"yaml"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if len(body.YAML) > 64<<10 {
		writeError(w, http.StatusBadRequest, "config too large (64 KB max)")
		return
	}
	org := sessionFrom(r.Context()).OrgID
	err := a.AgentConf.Set(r.Context(), org, host, body.YAML)
	var ve *agentconf.ValidationError
	if errors.As(err, &ve) {
		writeError(w, http.StatusBadRequest, ve.Error())
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	cfg, err := a.AgentConf.Get(r.Context(), org, host)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfg})
}
