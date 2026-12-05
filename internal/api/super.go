package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// The super-admin backend: every org, plan and user on the server.

func (a *API) registerSuper(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/super/orgs", a.requireSuper(a.superOrgs))
	mux.Handle("PUT /api/v1/super/orgs/{id}", a.requireSuper(a.superUpdateOrg))
	mux.Handle("DELETE /api/v1/super/orgs/{id}", a.requireSuper(a.superDeleteOrg))
	mux.Handle("GET /api/v1/super/plans", a.requireSuper(a.superPlans))
	mux.Handle("POST /api/v1/super/plans", a.requireSuper(a.superSavePlan))
	mux.Handle("PUT /api/v1/super/plans/{id}", a.requireSuper(a.superSavePlan))
	mux.Handle("DELETE /api/v1/super/plans/{id}", a.requireSuper(a.superDeletePlan))
	mux.Handle("GET /api/v1/super/users", a.requireSuper(a.superUsers))
	mux.Handle("PUT /api/v1/super/users/{id}", a.requireSuper(a.superUpdateUser))
	mux.Handle("DELETE /api/v1/super/users/{id}", a.requireSuper(a.superDeleteUser))
	mux.Handle("POST /api/v1/super/users/{id}/reset-link", a.requireSuper(a.superResetLink))
}

func listLimit(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 || n > 500 {
		return 200
	}
	return n
}

type superOrgJSON struct {
	ID          int64        `json:"id"`
	Name        string       `json:"name"`
	Slug        string       `json:"slug"`
	CreatedAt   time.Time    `json:"created_at"`
	PlanID      int64        `json:"plan_id"`
	PlanName    string       `json:"plan_name"`
	TrialEndsAt *time.Time   `json:"trial_ends_at"`
	Suspended   string       `json:"suspended"`
	Members     int          `json:"members"`
	Hosts       int          `json:"hosts"`
	Owner       string       `json:"owner"`
	Quota       quota.Status `json:"quota"`
}

func (a *API) superOrgs(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ListOrgsAdmin(r.Context(), r.URL.Query().Get("q"), listLimit(r))
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]superOrgJSON, 0, len(list))
	for _, o := range list {
		j := superOrgJSON{ID: o.ID, Name: o.Name, Slug: o.Slug, CreatedAt: o.CreatedAt, PlanID: o.PlanID, PlanName: o.PlanName,
			Suspended: o.Suspended, Members: o.Members, Hosts: o.Hosts, Owner: o.Owner, Quota: a.Quota.Status(o.ID)}
		if !o.TrialEndsAt.IsZero() {
			t := o.TrialEndsAt
			j.TrialEndsAt = &t
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"orgs": out})
}

type superOrgUpdate struct {
	PlanID      *int64  `json:"plan_id"`       // 0 = default plan
	TrialEndsAt *int64  `json:"trial_ends_at"` // Unix seconds; 0 = no trial
	ExtendDays  *int    `json:"extend_trial_days"`
	Suspend     *bool   `json:"suspend"`
	Reason      *string `json:"reason"`
}

func (a *API) superUpdateOrg(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req superOrgUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	o, err := a.store.GetOrg(ctx, id)
	if err != nil {
		a.notFoundOr(w, err, "organisation")
		return
	}
	if req.PlanID != nil {
		if err := a.store.SetOrgPlan(ctx, id, *req.PlanID); err != nil {
			a.notFoundOr(w, err, "plan")
			return
		}
	}
	if req.TrialEndsAt != nil {
		var t time.Time
		if *req.TrialEndsAt > 0 {
			t = time.Unix(*req.TrialEndsAt, 0)
		}
		err = a.store.SetOrgTrial(ctx, id, t)
	}
	if req.ExtendDays != nil && err == nil {
		if *req.ExtendDays < 1 || *req.ExtendDays > 365 {
			writeError(w, http.StatusBadRequest, "extend the trial by 1–365 days")
			return
		}
		// Extend from the later of now and the current end, so extending
		// an expired trial gives the full number of days.
		from := a.now()
		if o.TrialEndsAt.After(from) {
			from = o.TrialEndsAt
		}
		err = a.store.SetOrgTrial(ctx, id, from.Add(time.Duration(*req.ExtendDays)*24*time.Hour))
	}
	if req.Suspend != nil && err == nil {
		reason := ""
		if req.Reason != nil {
			reason = *req.Reason
		}
		err = a.store.SuspendOrg(ctx, id, *req.Suspend, reason)
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.sessions.Clear()
	if a.Quota != nil {
		a.Quota.Reload(ctx) // ingest sees the change at once
	}
	if a.Uptime != nil && req.Suspend != nil {
		a.Uptime.Reload() // a suspended org's checks stop (and resume) now
	}
	w.WriteHeader(http.StatusNoContent)
}

// superDeleteOrg deletes an org and all its data. The caller must repeat
// the org's slug, so a wrong click can't do it.
func (a *API) superDeleteOrg(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Confirm string `json:"confirm"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	o, err := a.store.GetOrg(r.Context(), id)
	if err != nil {
		a.notFoundOr(w, err, "organisation")
		return
	}
	if req.Confirm != o.Slug {
		writeError(w, http.StatusBadRequest, "type the organisation's slug ("+o.Slug+") to confirm")
		return
	}
	if err := a.store.DeleteOrg(r.Context(), id); err != nil {
		a.serverError(w, err)
		return
	}
	a.sessions.Clear()
	if a.Keys != nil {
		a.Keys.Reload(r.Context()) // its keys stop working now
	}
	if a.Quota != nil {
		a.Quota.Reload(r.Context())
	}
	if a.DeleteOrgData != nil {
		if err := a.DeleteOrgData(id); err != nil {
			a.log.Warn("delete org data", "org_id", id, "err", err)
			writeJSON(w, http.StatusOK, map[string]string{"warning": "deleted, but some data files could not be removed: " + err.Error()})
			return
		}
	}
	a.log.Info("organisation deleted", "org_id", id, "slug", o.Slug, "by", sessionFrom(r.Context()).UserID)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) superPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := a.store.ListPlans(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	if plans == nil {
		plans = []sqlstore.Plan{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
}

func (a *API) superSavePlan(w http.ResponseWriter, r *http.Request) {
	var p sqlstore.Plan
	if !decodeJSON(w, r, &p) {
		return
	}
	p.ID = 0
	if r.PathValue("id") != "" {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		p.ID = id
	}
	p, err := a.store.SavePlan(r.Context(), p)
	switch {
	case errors.Is(err, sqlstore.ErrExists):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, sqlstore.ErrNotFound):
		writeError(w, http.StatusNotFound, "plan not found")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if a.Quota != nil {
		a.Quota.Reload(r.Context())
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	// Paid plans get their Stripe prices now, so a problem (a wrong key, a
	// currency the account can't use) shows up here rather than at checkout.
	out := struct {
		sqlstore.Plan
		Warning string `json:"warning,omitempty"`
	}{Plan: p}
	if a.Billing.Enabled() && p.Paid() {
		saved, err := a.store.GetPlan(r.Context(), p.ID)
		if err == nil {
			err = a.Billing.SyncPlan(r.Context(), saved)
		}
		if err != nil {
			a.log.Warn("sync plan to stripe", "plan_id", p.ID, "err", err)
			out.Warning = "saved, but Stripe prices could not be created: " + err.Error()
		}
	}
	writeJSON(w, status, out)
}

func (a *API) superDeletePlan(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	err := a.store.DeletePlan(r.Context(), id)
	if errors.Is(err, sqlstore.ErrPlanInUse) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		a.notFoundOr(w, err, "plan")
		return
	}
	if a.Quota != nil {
		a.Quota.Reload(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

type superUserJSON struct {
	ID         int64     `json:"id"`
	Email      string    `json:"email"`
	SuperAdmin bool      `json:"super_admin"`
	Verified   bool      `json:"verified"`
	TwoFactor  bool      `json:"two_factor"`
	Orgs       int       `json:"orgs"`
	CreatedAt  time.Time `json:"created_at"`
}

func (a *API) superUsers(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ListUsersAdmin(r.Context(), r.URL.Query().Get("q"), listLimit(r))
	if err != nil {
		a.serverError(w, err)
		return
	}
	out := make([]superUserJSON, 0, len(list))
	for _, u := range list {
		out = append(out, superUserJSON{u.ID, u.Email, u.SuperAdmin, u.EmailVerified, u.TwoFactor, u.Orgs, u.CreatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (a *API) superUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		SuperAdmin *bool `json:"super_admin"`
		Verified   *bool `json:"verified"`
		Disable2FA bool  `json:"disable_2fa"` // for someone who lost their phone and codes
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	if _, err := a.store.GetUser(ctx, id); err != nil {
		a.notFoundOr(w, err, "user")
		return
	}
	if req.SuperAdmin != nil {
		if !*req.SuperAdmin && id == sessionFrom(ctx).UserID {
			writeError(w, http.StatusBadRequest, "you can't remove your own super-admin rights")
			return
		}
		if err := a.store.SetSuperAdmin(ctx, id, *req.SuperAdmin); err != nil {
			a.serverError(w, err)
			return
		}
	}
	if req.Verified != nil && *req.Verified {
		if err := a.store.MarkEmailVerified(ctx, id); err != nil {
			a.serverError(w, err)
			return
		}
	}
	if req.Disable2FA {
		if err := a.store.DisableTOTP(ctx, id); err != nil {
			a.serverError(w, err)
			return
		}
		a.log.Info("2FA disabled by super-admin", "user_id", id, "by", sessionFrom(ctx).UserID)
	}
	a.sessions.Clear()
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) superDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if id == sessionFrom(r.Context()).UserID {
		writeError(w, http.StatusBadRequest, "you can't delete your own account here")
		return
	}
	err := a.store.DeleteUser(r.Context(), id)
	if errors.Is(err, sqlstore.ErrLastOwner) {
		writeError(w, http.StatusConflict, "this user is the only owner of an organisation with other members: make someone else an owner first")
		return
	}
	if err != nil {
		a.notFoundOr(w, err, "user")
		return
	}
	a.sessions.Clear()
	w.WriteHeader(http.StatusNoContent)
}

// superResetLink makes a password reset link for a user, for servers that
// can't email it (the super-admin passes it on).
func (a *API) superResetLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := a.store.GetUser(r.Context(), id); err != nil {
		a.notFoundOr(w, err, "user")
		return
	}
	link, err := a.resetLink(r, id)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"link": link, "expires_in": "1 hour"})
}
