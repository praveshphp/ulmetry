package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/praveshphp/ulmetry/internal/billing"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func (a *API) registerBilling(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/billing", a.requireSession(a.getBilling))
	// Owners may fix billing even while suspended for non-payment, so these
	// skip requireWrite's read-only rule.
	mux.Handle("POST /api/v1/billing/checkout", a.requireSession(a.billingOwner(a.checkout)))
	mux.Handle("POST /api/v1/billing/portal", a.requireSession(a.billingOwner(a.portal)))
	mux.HandleFunc("POST /api/v1/billing/webhook", a.stripeWebhook) // signed by Stripe, no session
}

func (a *API) billingOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r.Context())
		if sess.ReadKey || sess.Role != sqlstore.RoleOwner {
			writeError(w, http.StatusForbidden, "only owners can manage billing")
			return
		}
		next(w, r)
	}
}

type billingPlan struct {
	sqlstore.Plan
	Current bool `json:"current"`
}

// getBilling: the org's plan, billing state, the plans it can buy and an
// estimate of this month's bill so far.
func (a *API) getBilling(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := sessionFrom(ctx)
	b, err := a.store.GetBilling(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	lim, err := a.store.OrgLimitFor(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	plans, err := a.store.ListPlans(ctx)
	if err != nil {
		a.serverError(w, err)
		return
	}
	offer := []billingPlan{}
	for _, p := range plans {
		if p.Paid() || p.Default || p.ID == lim.Plan.ID {
			offer = append(offer, billingPlan{Plan: p, Current: p.ID == lim.Plan.ID})
		}
	}
	// This month so far: log bytes and spans from the daily usage, hosts
	// active in the last day.
	now := a.now().UTC()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	usage, err := a.store.OrgUsage(ctx, sess.OrgID, sqlstore.DayNumber(first), sqlstore.DayNumber(now))
	if err != nil {
		a.serverError(w, err)
		return
	}
	var logBytes, spans int64
	for _, u := range usage {
		logBytes += u.LogBytes
		spans += u.Spans
	}
	hosts, _ := a.store.HostsSeenSince(ctx, sess.OrgID, now.Add(-24*time.Hour))
	resp := map[string]any{
		"enabled":          a.Billing.Enabled(),
		"status":           b.Status,
		"has_subscription": b.Subscription != "",
		"has_customer":     b.Customer != "",
		"plan":             lim.Plan,
		"plans":            offer,
		"month":            now.Format("2006-01"),
		"usage":            map[string]any{"hosts": hosts, "log_bytes": logBytes, "spans": spans},
		"estimate":         billing.EstimateBill(lim.Plan, hosts, logBytes, spans),
		"can_manage":       sess.Role == sqlstore.RoleOwner && !sess.ReadKey,
	}
	if !b.PastDueSince.IsZero() {
		resp["past_due_since"] = b.PastDueSince
		resp["grace_ends"] = b.PastDueSince.Add(billing.GracePeriod)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) checkout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PlanID int64 `json:"plan_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	sess := sessionFrom(ctx)
	b, err := a.store.GetBilling(ctx, sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if b.Subscription != "" && b.Status != sqlstore.BillingCanceled {
		writeError(w, http.StatusConflict, "this organisation already has a subscription: change or cancel it under Manage billing")
		return
	}
	u, err := a.store.GetUser(ctx, sess.UserID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	base := a.baseURL(r)
	url, err := a.Billing.Checkout(ctx, sess.OrgID, req.PlanID, u.Email, base+"/settings/billing?checkout=done", base+"/settings/billing")
	if err != nil {
		a.billingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}

func (a *API) portal(w http.ResponseWriter, r *http.Request) {
	url, err := a.Billing.Portal(r.Context(), sessionFrom(r.Context()).OrgID, a.baseURL(r)+"/settings/billing")
	if err != nil {
		a.billingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}

func (a *API) billingError(w http.ResponseWriter, err error) {
	var se *billing.APIError
	switch {
	case errors.Is(err, billing.ErrDisabled):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, sqlstore.ErrNotFound):
		writeError(w, http.StatusNotFound, "plan not found")
	case errors.As(err, &se):
		a.log.Warn("stripe call failed", "err", err)
		writeError(w, http.StatusBadGateway, "the payment provider refused the request: "+se.Message)
	default:
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

// stripeWebhook receives Stripe events. A 2xx tells Stripe the event was
// handled; other answers make it retry (for up to 3 days).
func (a *API) stripeWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.Billing.Enabled() {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	err = a.Billing.HandleWebhook(r.Context(), body, r.Header.Get("Stripe-Signature"))
	switch {
	case errors.Is(err, billing.ErrBadSignature):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		a.log.Error("stripe webhook", "err", err)
		writeError(w, http.StatusInternalServerError, "could not handle the event")
	default:
		a.sessions.Clear()
		if a.Quota != nil {
			a.Quota.Reload(r.Context())
		}
		writeJSON(w, http.StatusOK, map[string]bool{"received": true})
	}
}
