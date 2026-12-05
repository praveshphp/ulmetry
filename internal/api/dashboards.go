package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func (a *API) registerDashboards(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/dashboards", a.requireSession(a.listDashboards))
	mux.Handle("POST /api/v1/dashboards", a.requireWrite(a.createDashboard))
	mux.Handle("GET /api/v1/dashboards/{id}", a.requireSession(a.getDashboard))
	mux.Handle("PUT /api/v1/dashboards/{id}", a.requireWrite(a.updateDashboard))
	mux.Handle("DELETE /api/v1/dashboards/{id}", a.requireWrite(a.deleteDashboard))
	mux.Handle("GET /api/v1/metrics/names", a.requireSession(a.metricNames))
}

// dashSpec is a dashboard's layout: the stored and exported JSON.
type dashSpec struct {
	Version int         `json:"version"`
	Panels  []panelSpec `json:"panels"`
}

type panelSpec struct {
	ID      string      `json:"id"`
	Title   string      `json:"title"`
	Type    string      `json:"type"`  // timeseries | stat | logs | uptime
	Width   int         `json:"width"` // grid columns of 12: 3, 4, 6 or 12
	Unit    string      `json:"unit,omitempty"`
	Queries []querySpec `json:"queries,omitempty"`
	Logs    *logsSpec   `json:"logs,omitempty"`
}

type querySpec struct {
	Query string `json:"query"`
	Label string `json:"label,omitempty"` // e.g. "{{host}}"
}

type logsSpec struct {
	Text    string `json:"text,omitempty"`
	Service string `json:"service,omitempty"`
	Level   string `json:"level,omitempty"`
}

const (
	maxDashboards   = 200
	maxPanels       = 40
	maxSpecBytes    = 256 << 10
	maxPanelQueries = 6
)

var (
	panelTypes  = map[string]bool{"timeseries": true, "stat": true, "logs": true, "uptime": true}
	panelWidths = map[int]bool{3: true, 4: true, 6: true, 12: true}
	panelUnits  = map[string]bool{"": true, "number": true, "percent": true, "bytes": true, "rate": true, "seconds": true}
)

// validateSpec checks structure and limits, and that every metric query
// is in the supported PromQL subset.
func (a *API) validateSpec(raw json.RawMessage) (string, error) {
	if len(raw) > maxSpecBytes {
		return "", fmt.Errorf("dashboard too large (max %d KB)", maxSpecBytes>>10)
	}
	var s dashSpec
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return "", fmt.Errorf("invalid dashboard JSON: %v", err)
	}
	if len(s.Panels) > maxPanels {
		return "", fmt.Errorf("too many panels (max %d)", maxPanels)
	}
	seen := map[string]bool{}
	for i, p := range s.Panels {
		where := fmt.Sprintf("panel %d (%q)", i+1, p.Title)
		switch {
		case p.ID == "" || len(p.ID) > 40 || seen[p.ID]:
			return "", fmt.Errorf("%s: missing or duplicate id", where)
		case len(p.Title) > 120:
			return "", fmt.Errorf("%s: title too long", where)
		case !panelTypes[p.Type]:
			return "", fmt.Errorf("%s: unknown type %q", where, p.Type)
		case !panelWidths[p.Width]:
			return "", fmt.Errorf("%s: width must be 3, 4, 6 or 12", where)
		case !panelUnits[p.Unit]:
			return "", fmt.Errorf("%s: unknown unit %q", where, p.Unit)
		case len(p.Queries) > maxPanelQueries:
			return "", fmt.Errorf("%s: at most %d queries", where, maxPanelQueries)
		}
		seen[p.ID] = true
		if (p.Type == "timeseries" || p.Type == "stat") && len(p.Queries) == 0 {
			return "", fmt.Errorf("%s: needs a query", where)
		}
		for _, q := range p.Queries {
			if len(q.Label) > 120 {
				return "", fmt.Errorf("%s: label too long", where)
			}
			if err := a.query.Validate(q.Query); err != nil {
				return "", fmt.Errorf("%s: %v", where, err)
			}
		}
		if p.Logs != nil && (len(p.Logs.Text) > 500 || len(p.Logs.Service) > 120 || len(p.Logs.Level) > 10) {
			return "", fmt.Errorf("%s: log filter too long", where)
		}
	}
	if s.Version == 0 {
		s.Version = 1
	}
	out, _ := json.Marshal(s) // normalised: unknown fields dropped
	return string(out), nil
}

type dashboardJSON struct {
	ID        int64           `json:"id"`
	Name      string          `json:"name"`
	Spec      json.RawMessage `json:"spec,omitempty"`
	UpdatedAt time.Time       `json:"updated_at"`
}

func (a *API) listDashboards(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ListDashboards(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]dashboardJSON, 0, len(list))
	for _, d := range list {
		out = append(out, dashboardJSON{ID: d.ID, Name: d.Name, UpdatedAt: d.UpdatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboards": out})
}

func dashID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid dashboard id")
		return 0, false
	}
	return id, true
}

func (a *API) getDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := dashID(w, r)
	if !ok {
		return
	}
	d, err := a.store.GetDashboard(r.Context(), sessionFrom(r.Context()).OrgID, id)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "dashboard not found")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, dashboardJSON{ID: d.ID, Name: d.Name, Spec: json.RawMessage(d.Spec), UpdatedAt: d.UpdatedAt})
}

// readDashboard decodes and validates {name, spec} from the body.
func (a *API) readDashboard(w http.ResponseWriter, r *http.Request) (name, spec string, ok bool) {
	var body struct {
		Name string          `json:"name"`
		Spec json.RawMessage `json:"spec"`
	}
	if !decodeJSON(w, r, &body) {
		return "", "", false
	}
	name = strings.TrimSpace(body.Name)
	if name == "" || len(name) > 100 {
		writeError(w, http.StatusBadRequest, "name must be 1–100 characters")
		return "", "", false
	}
	if len(body.Spec) == 0 {
		body.Spec = json.RawMessage(`{"version":1,"panels":[]}`)
	}
	spec, err := a.validateSpec(body.Spec)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return "", "", false
	}
	return name, spec, true
}

func (a *API) createDashboard(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	name, spec, ok := a.readDashboard(w, r)
	if !ok {
		return
	}
	if n, err := a.store.CountDashboards(r.Context(), org); err != nil || n >= maxDashboards {
		writeError(w, http.StatusConflict, fmt.Sprintf("an organisation can have at most %d dashboards", maxDashboards))
		return
	}
	id, err := a.store.CreateDashboard(r.Context(), org, name, spec)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, dashboardJSON{ID: id, Name: name, Spec: json.RawMessage(spec), UpdatedAt: time.Now()})
}

func (a *API) updateDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := dashID(w, r)
	if !ok {
		return
	}
	name, spec, ok := a.readDashboard(w, r)
	if !ok {
		return
	}
	err := a.store.UpdateDashboard(r.Context(), sessionFrom(r.Context()).OrgID, id, name, spec)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "dashboard not found")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, dashboardJSON{ID: id, Name: name, Spec: json.RawMessage(spec), UpdatedAt: time.Now()})
}

func (a *API) deleteDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := dashID(w, r)
	if !ok {
		return
	}
	err := a.store.DeleteDashboard(r.Context(), sessionFrom(r.Context()).OrgID, id)
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "dashboard not found")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) metricNames(w http.ResponseWriter, r *http.Request) {
	names, err := a.query.MetricNames(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"names": names})
}
