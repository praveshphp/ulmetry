package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/praveshphp/ulmetry/internal/scrub"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func (a *API) registerMembers(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/orgs", a.requireLogin(a.createOrg))
	mux.Handle("GET /api/v1/org", a.requireSession(a.getOrgSettings))
	mux.Handle("PUT /api/v1/org", a.requireOwner(a.updateOrg))
	mux.Handle("GET /api/v1/members", a.requireSession(a.listMembers))
	mux.Handle("PUT /api/v1/members/{id}", a.requireWrite(a.setMemberRole))
	mux.Handle("DELETE /api/v1/members/{id}", a.requireSession(a.removeMember)) // leaving is allowed to viewers
	mux.Handle("POST /api/v1/invites", a.requireWrite(a.createInvite))
	mux.Handle("DELETE /api/v1/invites/{id}", a.requireWrite(a.deleteInvite))
	mux.HandleFunc("GET /api/v1/invites/accept/{token}", a.showInvite)
	mux.HandleFunc("POST /api/v1/invites/accept/{token}", a.acceptInvite)
}

// createOrg makes another org owned by the caller and opens it.
func (a *API) createOrg(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	if a.Signup != SignupOpen && !sess.SuperAdmin {
		writeError(w, http.StatusForbidden, "only an administrator can create organisations on this server")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	o, err := a.store.NewOrgFor(r.Context(), sess.UserID, req.Name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if a.Quota != nil {
		a.Quota.Reload(r.Context())
	}
	token := sessionToken(r)
	if err := a.store.SwitchSessionOrg(r.Context(), token, sess.UserID, o.ID); err != nil {
		a.serverError(w, err)
		return
	}
	a.sessions.Forget(token)
	sess, err = a.store.LookupSession(r.Context(), token)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.writeMe(w, r.Context(), sess)
}

// getOrgSettings returns the open org, its plan limits and recent usage.
func (a *API) getOrgSettings(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	o, err := a.store.GetOrg(r.Context(), sess.OrgID)
	if err != nil {
		a.notFoundOr(w, err, "organisation")
		return
	}
	now := a.now()
	usage, err := a.store.OrgUsage(r.Context(), o.ID, sqlstore.DayNumber(now.AddDate(0, 0, -29)), sqlstore.DayNumber(now))
	if err != nil {
		a.serverError(w, err)
		return
	}
	if usage == nil {
		usage = []sqlstore.Usage{}
	}
	hostCount, _ := a.store.CountHosts(r.Context(), o.ID)
	checks, _ := a.store.ListChecks(r.Context(), o.ID)
	resp := map[string]any{
		"id": o.ID, "name": o.Name, "slug": o.Slug, "require_2fa": o.Require2FA,
		"suspended": o.Suspended, "created_at": o.CreatedAt,
		"hosts": hostCount, "checks": len(checks), "usage": usage,
	}
	if !o.TrialEndsAt.IsZero() {
		resp["trial_ends_at"] = o.TrialEndsAt
	}
	resp["scrub"] = o.Scrub
	// How long this org's data is kept: server values capped by its plan.
	day := float64(24 * time.Hour)
	ret := map[string]float64{}
	if a.Metrics != nil {
		ret["metrics_raw_days"] = float64(a.Metrics.Retention(o.ID, metricstore.Raw)) / day
		ret["metrics_days"] = float64(a.Metrics.Retention(o.ID, metricstore.Res1h)) / day
	}
	if a.logs != nil {
		ret["logs_days"] = float64(a.logs.Retention(o.ID)) / day
	}
	if a.Traces != nil {
		ret["traces_days"] = float64(a.Traces.Retention(o.ID)) / day
	}
	resp["retention"] = ret
	if a.Quota != nil {
		resp["quota"] = a.Quota.Status(o.ID)
	}
	writeJSON(w, http.StatusOK, resp)
}

type orgUpdate struct {
	Name       *string `json:"name"`
	Require2FA *bool   `json:"require_2fa"`
	Scrub      *int    `json:"scrub"` // internal/scrub flags
}

func (a *API) updateOrg(w http.ResponseWriter, r *http.Request) {
	var req orgUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if req.Name != nil {
		if err := a.store.RenameOrg(r.Context(), sess.OrgID, *req.Name); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.Require2FA != nil {
		// Requiring 2FA without having it would lock the owner out of
		// their own org.
		if *req.Require2FA && !sess.TwoFactor {
			writeError(w, http.StatusBadRequest, "switch on two-factor login for your own account first")
			return
		}
		if err := a.store.SetRequire2FA(r.Context(), sess.OrgID, *req.Require2FA); err != nil {
			a.serverError(w, err)
			return
		}
	}
	if req.Scrub != nil {
		if *req.Scrub < 0 || *req.Scrub > scrub.All {
			writeError(w, http.StatusBadRequest, "invalid scrub flags")
			return
		}
		if err := a.store.SetOrgScrub(r.Context(), sess.OrgID, *req.Scrub); err != nil {
			a.serverError(w, err)
			return
		}
		if a.Quota != nil {
			a.Quota.Reload(r.Context()) // ingest uses the new choice right away
		}
	}
	a.sessions.Clear()
	a.getOrgSettings(w, r)
}

type memberJSON struct {
	UserID    int64     `json:"user_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	TwoFactor bool      `json:"two_factor"`
	Since     time.Time `json:"since"`
}

type inviteJSON struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	InvitedBy string    `json:"invited_by"`
	ExpiresAt time.Time `json:"expires_at"`
	Link      string    `json:"link,omitempty"` // only right after creating it, when no email was sent
}

func (a *API) listMembers(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	ms, err := a.store.ListMembers(r.Context(), sess.OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	members := make([]memberJSON, 0, len(ms))
	for _, m := range ms {
		members = append(members, memberJSON{m.UserID, m.Email, m.Role, m.TwoFactor, m.Since})
	}
	invites := []inviteJSON{}
	if sess.CanWrite() { // viewers don't need pending invites
		list, err := a.store.ListInvites(r.Context(), sess.OrgID)
		if err != nil {
			a.serverError(w, err)
			return
		}
		for _, inv := range list {
			invites = append(invites, inviteJSON{ID: inv.ID, Email: inv.Email, Role: inv.Role, InvitedBy: inv.InvitedBy, ExpiresAt: inv.ExpiresAt})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members, "invites": invites, "email_on": a.Mail != nil})
}

// canManage: owners manage everyone; admins manage admins and viewers but
// can't touch owners or make anyone an owner.
func canManage(actor, targetRole, newRole string) bool {
	if actor == sqlstore.RoleOwner {
		return true
	}
	return actor == sqlstore.RoleAdmin && targetRole != sqlstore.RoleOwner && newRole != sqlstore.RoleOwner
}

func (a *API) setMemberRole(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	current, err := a.store.MemberRole(r.Context(), sess.OrgID, id)
	if err != nil {
		a.notFoundOr(w, err, "member")
		return
	}
	if !sqlstore.ValidRole(req.Role) {
		writeError(w, http.StatusBadRequest, "role must be owner, admin or viewer")
		return
	}
	if !canManage(sess.Role, current, req.Role) {
		writeError(w, http.StatusForbidden, "only owners can change owners or make someone an owner")
		return
	}
	if err := a.store.SetMemberRole(r.Context(), sess.OrgID, id, req.Role); err != nil {
		a.memberError(w, err)
		return
	}
	a.sessions.Clear()
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) removeMember(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	sess := sessionFrom(r.Context())
	current, err := a.store.MemberRole(r.Context(), sess.OrgID, id)
	if err != nil {
		a.notFoundOr(w, err, "member")
		return
	}
	self := id == sess.UserID
	if !self && (!sess.CanWrite() || !canManage(sess.Role, current, "")) {
		writeError(w, http.StatusForbidden, "your role can't remove this member")
		return
	}
	if err := a.store.RemoveMember(r.Context(), sess.OrgID, id); err != nil {
		a.memberError(w, err)
		return
	}
	a.sessions.Clear()
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) memberError(w http.ResponseWriter, err error) {
	if errors.Is(err, sqlstore.ErrLastOwner) {
		writeError(w, http.StatusConflict, err.Error()+": make someone else an owner first")
		return
	}
	a.notFoundOr(w, err, "member")
}

type inviteRequest struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

func (a *API) createInvite(w http.ResponseWriter, r *http.Request) {
	var req inviteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	sess := sessionFrom(r.Context())
	if !canManage(sess.Role, "", req.Role) {
		writeError(w, http.StatusForbidden, "only owners can invite owners")
		return
	}
	if reservedEmail(req.Email) {
		writeError(w, http.StatusBadRequest, "this email address can't be invited")
		return
	}
	token, inv, err := a.store.CreateInvite(r.Context(), sess.OrgID, req.Email, req.Role, sess.UserID, inviteTTL)
	if errors.Is(err, sqlstore.ErrExists) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	link := a.baseURL(r) + "/invite#" + token
	out := inviteJSON{ID: inv.ID, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt}
	sent := false
	if a.Mail != nil {
		o, _ := a.store.GetOrg(r.Context(), sess.OrgID)
		inviter, _ := a.store.GetUser(r.Context(), sess.UserID)
		err := a.Mail(inv.Email, "You're invited to "+o.Name+" on Ulmetry",
			inviter.Email+" invited you to join the organisation \""+o.Name+"\" on Ulmetry as "+inv.Role+".\n\n"+
				"Accept the invitation here:\n\n"+link+"\n\nThe link works for 7 days.\n")
		if err != nil {
			a.log.Warn("send invite email", "err", err)
		} else {
			sent = true
		}
	}
	if !sent {
		out.Link = link // no email: the inviter passes the link on
	}
	writeJSON(w, http.StatusCreated, map[string]any{"invite": out, "emailed": sent})
}

func (a *API) deleteInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteInvite(r.Context(), sessionFrom(r.Context()).OrgID, id); err != nil {
		a.notFoundOr(w, err, "invite")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// showInvite describes an invite for the accept page (no login needed:
// the token is the secret).
func (a *API) showInvite(w http.ResponseWriter, r *http.Request) {
	inv, err := a.store.InviteByToken(r.Context(), r.PathValue("token"))
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "this invitation is invalid, already used or expired")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	_, uerr := a.store.UserByEmail(r.Context(), inv.Email)
	writeJSON(w, http.StatusOK, map[string]any{
		"org": inv.OrgName, "email": inv.Email, "role": inv.Role, "invited_by": inv.InvitedBy,
		"has_account": uerr == nil,
	})
}

// acceptInvite joins the org. With an existing account the password
// proves who is accepting; otherwise the password creates the account.
func (a *API) acceptInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
		Terms    bool   `json:"accept_terms"` // needed for a new login once terms are published
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !a.loginIP.Allow(a.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts: wait a minute")
		return
	}
	inv, err := a.store.InviteByToken(r.Context(), r.PathValue("token"))
	if errors.Is(err, sqlstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "this invitation is invalid, already used or expired")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	u, err := a.store.UserByEmail(r.Context(), inv.Email)
	switch {
	case err == nil:
		if _, err := a.store.Authenticate(r.Context(), inv.Email, req.Password); err != nil {
			writeError(w, http.StatusForbidden, "wrong password for "+inv.Email)
			return
		}
	case errors.Is(err, sqlstore.ErrNotFound):
		terms, ok := a.requireTerms(w, r, req.Terms)
		if !ok {
			return
		}
		// The invitation link was sent to (or given for) this address, so
		// it counts as verified.
		u, err = a.store.CreateLogin(r.Context(), sqlstore.NewUser{Email: inv.Email, Password: req.Password, Verified: true})
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		a.recordTerms(r, u.ID, terms)
	default:
		a.serverError(w, err)
		return
	}
	if err := a.store.AcceptInvite(r.Context(), inv.ID, u.ID); err != nil {
		a.notFoundOr(w, err, "invite")
		return
	}
	a.sessions.Clear()
	if u.TwoFactor { // the code is still needed: log in normally
		writeJSON(w, http.StatusOK, map[string]any{"joined": true, "login": true})
		return
	}
	if !u.EmailVerified {
		a.store.MarkEmailVerified(r.Context(), u.ID)
	}
	if _, ok := a.startSession(w, r, u.ID, inv.OrgID); ok {
		writeJSON(w, http.StatusOK, map[string]any{"joined": true})
	}
}
