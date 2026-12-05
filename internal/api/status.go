package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
)

func (a *API) registerStatus(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/status-page", a.requireSession(a.getStatusPage))
	mux.Handle("PUT /api/v1/status-page", a.requireWrite(a.putStatusPage))
	mux.Handle("PUT /api/v1/status-page/domain", a.requireWrite(a.putStatusDomain))
	mux.Handle("POST /api/v1/status-page/domain/verify", a.requireWrite(a.verifyStatusDomain))
	// Public, no login: only checks marked public, only name + status.
	mux.HandleFunc("GET /api/v1/public/status/{slug}", a.publicStatus)
}

func (a *API) getStatusPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.store.GetStatusPage(r.Context(), sessionFrom(r.Context()).OrgID)
	if err != nil {
		a.serverError(w, err)
		return
	}
	resp := map[string]any{"enabled": p.Enabled, "title": p.Title, "slug": p.Slug, "path": "/status/" + p.Slug}
	if a.StatusShared != "" {
		resp["shared_url"] = "https://" + a.StatusShared + "/" + p.Slug
	}
	if info, err := a.statusDomainInfo(r, p.OrgID); err == nil {
		resp["custom"] = info
	}
	writeJSON(w, http.StatusOK, resp)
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

// ---- Status page on the org's own domain ----

// statusDomainInfo describes the custom domain and the DNS records that
// verify it.
func (a *API) statusDomainInfo(r *http.Request, orgID int64) (map[string]any, error) {
	d, err := a.store.GetStatusDomain(r.Context(), orgID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"domain": d.Domain, "verified": !d.Verified.IsZero(), "cname_target": a.StatusTarget}
	if d.Domain != "" {
		out["txt_name"] = "_ulmetry." + d.Domain
		out["txt_value"] = statusDomainToken(orgID, d.Domain)
		out["url"] = "https://" + d.Domain + "/"
	}
	return out, nil
}

// statusDomainToken is the TXT value proving an org asked for a domain.
func statusDomainToken(orgID int64, domain string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("ulmetry-status:%d:%s", orgID, domain)))
	return "ulmetry-verify=" + hex.EncodeToString(sum[:10])
}

func (a *API) putStatusDomain(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Domain string `json:"domain"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	org := sessionFrom(r.Context()).OrgID
	domain := ""
	if strings.TrimSpace(in.Domain) != "" {
		var err error
		if domain, err = sqlstore.NormalizeDomain(in.Domain); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if a.isServerName(domain) {
			writeError(w, http.StatusBadRequest, "use your own domain, not this server's")
			return
		}
	}
	if err := a.store.SetStatusDomain(r.Context(), org, domain); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if a.StatusDomainsChanged != nil {
		a.StatusDomainsChanged()
	}
	info, err := a.statusDomainInfo(r, org)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// isServerName refuses this server's own names as a customer domain.
func (a *API) isServerName(d string) bool {
	for _, own := range a.ServerNames {
		if strings.EqualFold(d, own) {
			return true
		}
	}
	return false
}

// verifyStatusDomain checks DNS: a CNAME to the status target, or the TXT
// record _ulmetry.<domain> with the org's token.
func (a *API) verifyStatusDomain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	org := sessionFrom(ctx).OrgID
	d, err := a.store.GetStatusDomain(ctx, org)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if d.Domain == "" {
		writeError(w, http.StatusBadRequest, "set a domain first")
		return
	}
	lookupCNAME, lookupTXT := a.LookupCNAME, a.LookupTXT
	if lookupCNAME == nil {
		lookupCNAME = net.DefaultResolver.LookupCNAME
	}
	if lookupTXT == nil {
		lookupTXT = net.DefaultResolver.LookupTXT
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ok := false
	if a.StatusTarget != "" {
		if cname, err := lookupCNAME(dnsCtx, d.Domain); err == nil &&
			strings.EqualFold(strings.TrimSuffix(cname, "."), a.StatusTarget) {
			ok = true
		}
	}
	if !ok {
		want := statusDomainToken(org, d.Domain)
		if txts, err := lookupTXT(dnsCtx, "_ulmetry."+d.Domain); err == nil {
			for _, t := range txts {
				if strings.TrimSpace(t) == want {
					ok = true
				}
			}
		}
	}
	if !ok {
		msg := "DNS record not found yet (changes can take a few minutes to an hour to show up)"
		if a.StatusTarget != "" {
			msg = fmt.Sprintf("%s: add a CNAME from %s to %s", msg, d.Domain, a.StatusTarget)
		}
		writeError(w, http.StatusConflict, msg)
		return
	}
	if err := a.store.MarkStatusDomainVerified(ctx, org, a.now()); err != nil {
		a.serverError(w, err)
		return
	}
	if a.StatusDomainsChanged != nil {
		a.StatusDomainsChanged()
	}
	info, _ := a.statusDomainInfo(r, org)
	writeJSON(w, http.StatusOK, info)
}
