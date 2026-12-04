package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/alert"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func (a *API) registerAlerts(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/alerts/active", a.requireSession(a.activeAlerts))
	mux.Handle("GET /api/v1/alerts/history", a.requireSession(a.alertHistory))
	mux.Handle("GET /api/v1/alerts/rules", a.requireSession(a.listRules))
	mux.Handle("POST /api/v1/alerts/rules", a.requireWrite(a.createRule))
	mux.Handle("PUT /api/v1/alerts/rules/{id}", a.requireWrite(a.updateRule))
	mux.Handle("DELETE /api/v1/alerts/rules/{id}", a.requireWrite(a.deleteRule))
	mux.Handle("GET /api/v1/alerts/channels", a.requireSession(a.listChannels))
	mux.Handle("POST /api/v1/alerts/channels", a.requireWrite(a.createChannel))
	mux.Handle("PUT /api/v1/alerts/channels/{id}", a.requireWrite(a.updateChannel))
	mux.Handle("DELETE /api/v1/alerts/channels/{id}", a.requireWrite(a.deleteChannel))
	mux.Handle("POST /api/v1/alerts/channels/{id}/test", a.requireWrite(a.testChannel))
	mux.Handle("GET /api/v1/alerts/silences", a.requireSession(a.listSilences))
	mux.Handle("POST /api/v1/alerts/silences", a.requireWrite(a.createSilence))
	mux.Handle("DELETE /api/v1/alerts/silences/{id}", a.requireWrite(a.deleteSilence))
}

// ---- active alerts and history ----

func (a *API) activeAlerts(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	rules, err := a.store.ListRules(r.Context(), org)
	if err != nil {
		a.serverError(w, err)
		return
	}
	byID := map[int64]sqlstore.Rule{}
	for _, rl := range rules {
		byID[rl.ID] = rl
	}
	type activeJSON struct {
		RuleID   int64      `json:"rule_id"`
		Rule     string     `json:"rule"`
		Severity string     `json:"severity"`
		Instance string     `json:"instance"`
		State    string     `json:"state"`
		Since    time.Time  `json:"since"`
		FiredAt  *time.Time `json:"fired_at"`
		Value    float64    `json:"value"`
		Summary  string     `json:"summary"`
	}
	out := []activeJSON{}
	for _, s := range a.Alerts.Active(org) {
		rl := byID[s.RuleID]
		out = append(out, activeJSON{s.RuleID, rl.Name, rl.Severity, s.Instance, s.State, s.Since, timePtr(s.FiredAt), s.Value, s.Summary})
	}
	// Firing first, critical before warning, then newest.
	slices.SortFunc(out, func(x, y activeJSON) int {
		rank := func(v activeJSON) int {
			n := 0
			if v.State == "firing" {
				n += 2
			}
			if v.Severity == "critical" {
				n++
			}
			return n
		}
		if d := rank(y) - rank(x); d != 0 {
			return d
		}
		return y.Since.Compare(x.Since)
	})
	writeJSON(w, http.StatusOK, map[string]any{"alerts": out})
}

func (a *API) alertHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	evs, err := a.store.ListAlertEvents(r.Context(), sessionFrom(r.Context()).OrgID, before, limit)
	if err != nil {
		a.serverError(w, err)
		return
	}
	type eventJSON struct {
		ID       int64     `json:"id"`
		RuleID   int64     `json:"rule_id"`
		Rule     string    `json:"rule"`
		Severity string    `json:"severity"`
		Instance string    `json:"instance"`
		Event    string    `json:"event"`
		At       time.Time `json:"at"`
		Value    float64   `json:"value"`
		Summary  string    `json:"summary"`
		Silenced bool      `json:"silenced"`
	}
	out := make([]eventJSON, 0, len(evs))
	for _, e := range evs {
		out = append(out, eventJSON{e.ID, e.RuleID, e.RuleName, e.Severity, e.Instance, e.Event, e.At, e.Value, e.Summary, e.Silenced})
	}
	next := int64(0)
	if len(evs) == limit {
		next = evs[len(evs)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out, "next_before": next})
}

// ---- rules ----

type ruleInput struct {
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	Config        json.RawMessage `json:"config"`
	ForSeconds    int             `json:"for_seconds"`
	RepeatSeconds int             `json:"repeat_seconds"`
	Severity      string          `json:"severity"`
	Enabled       bool            `json:"enabled"`
	ChannelIDs    []int64         `json:"channel_ids"`
}

type ruleJSON struct {
	ID            int64           `json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	Config        json.RawMessage `json:"config"`
	ForSeconds    int             `json:"for_seconds"`
	RepeatSeconds int             `json:"repeat_seconds"`
	Severity      string          `json:"severity"`
	Enabled       bool            `json:"enabled"`
	ChannelIDs    []int64         `json:"channel_ids"`
}

func toRuleJSON(r sqlstore.Rule) ruleJSON {
	ids := r.ChannelIDs
	if ids == nil {
		ids = []int64{}
	}
	return ruleJSON{r.ID, r.Name, r.Kind, json.RawMessage(r.Config), r.ForSeconds, r.RepeatSeconds, r.Severity, r.Enabled, ids}
}

func (in ruleInput) toRule(org int64) (sqlstore.Rule, error) {
	cfg := strings.TrimSpace(string(in.Config))
	if cfg == "" || cfg == "null" {
		cfg = "{}"
	}
	r := sqlstore.Rule{OrgID: org, Name: strings.TrimSpace(in.Name), Kind: in.Kind, Config: cfg, ForSeconds: in.ForSeconds,
		RepeatSeconds: in.RepeatSeconds, Severity: in.Severity, Enabled: in.Enabled, ChannelIDs: in.ChannelIDs}
	if r.Severity == "" {
		r.Severity = "critical"
	}
	return r, alert.ValidateRule(r)
}

func (a *API) listRules(w http.ResponseWriter, r *http.Request) {
	rules, err := a.store.ListRules(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]ruleJSON, 0, len(rules))
	for _, rl := range rules {
		out = append(out, toRuleJSON(rl))
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": out})
}

func (a *API) createRule(w http.ResponseWriter, r *http.Request) {
	in := ruleInput{Enabled: true}
	if !decodeJSON(w, r, &in) {
		return
	}
	rule, err := in.toRule(sessionFrom(r.Context()).OrgID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if rule, err = a.store.CreateRule(r.Context(), rule); err != nil {
		a.serverError(w, err)
		return
	}
	rule, _ = a.store.GetRule(r.Context(), rule.OrgID, rule.ID)
	writeJSON(w, http.StatusCreated, toRuleJSON(rule))
}

func (a *API) updateRule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in ruleInput
	if !decodeJSON(w, r, &in) {
		return
	}
	rule, err := in.toRule(sessionFrom(r.Context()).OrgID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rule.ID = id
	if err := a.store.UpdateRule(r.Context(), rule); err != nil {
		a.notFoundOr(w, err, "rule")
		return
	}
	rule, _ = a.store.GetRule(r.Context(), rule.OrgID, id)
	writeJSON(w, http.StatusOK, toRuleJSON(rule))
}

func (a *API) deleteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteRule(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil {
		a.notFoundOr(w, err, "rule")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- channels ----

type channelInput struct {
	Name   string              `json:"name"`
	Kind   string              `json:"kind"`
	Config alert.ChannelConfig `json:"config"`
}

type channelJSON struct {
	ID        int64               `json:"id"`
	Name      string              `json:"name"`
	Kind      string              `json:"kind"`
	Config    alert.ChannelConfig `json:"config"` // secrets redacted
	CreatedAt time.Time           `json:"created_at"`
}

func (a *API) toChannelJSON(c sqlstore.Channel) channelJSON {
	cfg, err := alert.OpenConfig(a.Secrets, c.Config)
	if err != nil {
		a.log.Warn("decrypt channel config", "channel_id", c.ID, "err", err)
	}
	return channelJSON{c.ID, c.Name, c.Kind, cfg.Redacted(), c.CreatedAt}
}

func (a *API) listChannels(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ListChannels(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]channelJSON, 0, len(list))
	for _, c := range list {
		out = append(out, a.toChannelJSON(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out, "email_enabled": a.EmailOn})
}

func (a *API) createChannel(w http.ResponseWriter, r *http.Request) {
	var in channelInput
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 {
		writeError(w, http.StatusBadRequest, "name must be 1–100 characters")
		return
	}
	if err := in.Config.Validate(in.Kind); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sealed, err := in.Config.Seal(a.Secrets)
	if err != nil {
		a.serverError(w, err)
		return
	}
	c, err := a.store.CreateChannel(r.Context(), sqlstore.Channel{OrgID: sessionFrom(r.Context()).OrgID, Name: in.Name, Kind: in.Kind, Config: sealed})
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.toChannelJSON(c))
}

func (a *API) updateChannel(w http.ResponseWriter, r *http.Request) {
	org := sessionFrom(r.Context()).OrgID
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in channelInput
	if !decodeJSON(w, r, &in) {
		return
	}
	old, err := a.store.GetChannel(r.Context(), org, id)
	if err != nil {
		a.notFoundOr(w, err, "channel")
		return
	}
	oldCfg, err := alert.OpenConfig(a.Secrets, old.Config)
	if err != nil {
		a.serverError(w, err)
		return
	}
	in.Config.MergeSecrets(oldCfg) // unchanged "…abcd" hints keep the stored secret
	if err := in.Config.Validate(old.Kind); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sealed, err := in.Config.Seal(a.Secrets)
	if err != nil {
		a.serverError(w, err)
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = old.Name
	}
	ch := sqlstore.Channel{ID: id, OrgID: org, Name: name, Kind: old.Kind, Config: sealed, CreatedAt: old.CreatedAt}
	if err := a.store.UpdateChannel(r.Context(), ch); err != nil {
		a.notFoundOr(w, err, "channel")
		return
	}
	writeJSON(w, http.StatusOK, a.toChannelJSON(ch))
}

func (a *API) deleteChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteChannel(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil {
		a.notFoundOr(w, err, "channel")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) testChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ch, err := a.store.GetChannel(r.Context(), sessionFrom(r.Context()).OrgID, id)
	if err != nil {
		a.notFoundOr(w, err, "channel")
		return
	}
	if err := a.Notify.Test(r.Context(), ch); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- silences ----

type silenceJSON struct {
	ID        int64     `json:"id"`
	RuleID    int64     `json:"rule_id"`
	HostID    int64     `json:"host_id"`
	Reason    string    `json:"reason"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	CreatedBy string    `json:"created_by"`
}

func (a *API) listSilences(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.Silences(r.Context(), sessionFrom(r.Context()).OrgID, a.now())
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]silenceJSON, 0, len(list))
	for _, s := range list {
		out = append(out, silenceJSON{s.ID, s.RuleID, s.HostID, s.Reason, s.StartsAt, s.EndsAt, s.CreatedBy})
	}
	writeJSON(w, http.StatusOK, map[string]any{"silences": out})
}

func (a *API) createSilence(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RuleID   int64      `json:"rule_id"`
		HostID   int64      `json:"host_id"`
		Reason   string     `json:"reason"`
		StartsAt *time.Time `json:"starts_at"`
		Minutes  int        `json:"minutes"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Minutes < 1 || in.Minutes > 60*24*30 {
		writeError(w, http.StatusBadRequest, "minutes must be between 1 and 43200 (30 days)")
		return
	}
	sess := sessionFrom(r.Context())
	if in.RuleID > 0 {
		if _, err := a.store.GetRule(r.Context(), sess.OrgID, in.RuleID); err != nil {
			a.notFoundOr(w, err, "rule")
			return
		}
	}
	if in.HostID > 0 {
		if _, err := a.store.GetHost(r.Context(), sess.OrgID, in.HostID); err != nil {
			a.notFoundOr(w, err, "host")
			return
		}
	}
	start := a.now()
	if in.StartsAt != nil {
		start = *in.StartsAt
	}
	u, _ := a.store.GetUser(r.Context(), sess.OrgID, sess.UserID)
	s, err := a.store.CreateSilence(r.Context(), sqlstore.Silence{OrgID: sess.OrgID, RuleID: in.RuleID, HostID: in.HostID,
		Reason: strings.TrimSpace(in.Reason), StartsAt: start, EndsAt: start.Add(time.Duration(in.Minutes) * time.Minute), CreatedBy: u.Email})
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, silenceJSON{s.ID, s.RuleID, s.HostID, s.Reason, s.StartsAt, s.EndsAt, s.CreatedBy})
}

func (a *API) deleteSilence(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteSilence(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil {
		a.notFoundOr(w, err, "silence")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
