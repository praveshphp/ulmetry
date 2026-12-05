package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/totp"
)

// call makes a JSON request with an optional session cookie or bearer key
// and returns the status, the decoded body and the new session cookie (if
// the response set one).
func (e *testEnv) call(t *testing.T, method, path, session, bearer string, body any) (int, map[string]any, string) {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&out)
	cookie := ""
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookie && c.Value != "" {
			cookie = c.Value
		}
	}
	return resp.StatusCode, out, cookie
}

// lastLink returns the token after "#" in the newest email.
func (e *testEnv) lastLink(t *testing.T) string {
	t.Helper()
	if len(*e.mails) == 0 {
		t.Fatal("no email sent")
	}
	body := (*e.mails)[len(*e.mails)-1].body
	i := strings.Index(body, "#")
	if i < 0 {
		t.Fatalf("no link in %q", body)
	}
	return strings.Fields(body[i+1:])[0]
}

func TestSignupVerifyLogin(t *testing.T) {
	e := newTestEnv(t)
	req := map[string]string{"email": "new@example.com", "password": "new-password", "org_name": "New Co"}
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/signup", "", "", req); code != http.StatusForbidden {
		t.Fatalf("signup while off: %d", code)
	}
	e.api.Signup = SignupOpen
	code, body, cookie := e.call(t, "POST", "/api/v1/auth/signup", "", "", req)
	if code != http.StatusCreated || body["verify"] != true || cookie != "" {
		t.Fatalf("signup = %d %v (cookie %q)", code, body, cookie)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/signup", "", "", req); code != http.StatusConflict {
		t.Errorf("second signup: %d", code)
	}
	// Not verified yet: login is refused with a code the page understands.
	code, body, _ = e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "new@example.com", "password": "new-password"})
	if code != http.StatusForbidden || body["code"] != "unverified" {
		t.Fatalf("unverified login = %d %v", code, body)
	}
	token := e.lastLink(t)
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/verify", "", "", map[string]string{"token": token}); code != 200 {
		t.Fatalf("verify: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/verify", "", "", map[string]string{"token": token}); code != http.StatusBadRequest {
		t.Errorf("verify link worked twice: %d", code)
	}
	sess := e.login(t, "new@example.com", "new-password")
	var me meResponse
	e.get(t, "/api/v1/auth/me", sess, &me)
	if me.Org == nil || me.Org.Name != "New Co" || me.User.Role != sqlstore.RoleOwner || me.User.SuperAdmin {
		t.Fatalf("me = %+v", me)
	}
	// The new org sees none of the other orgs' data.
	var hosts struct {
		Hosts []any `json:"hosts"`
	}
	if code := e.get(t, "/api/v1/hosts", sess, &hosts); code != 200 || len(hosts.Hosts) != 0 {
		t.Errorf("hosts = %d %v", code, hosts)
	}
}

func TestPasswordReset(t *testing.T) {
	e := newTestEnv(t)
	old := e.login(t, "bob@example.com", "bob-password")
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/forgot", "", "", map[string]string{"email": "nobody@example.com"}); code != http.StatusNoContent {
		t.Fatalf("forgot (unknown): %d", code)
	}
	if len(*e.mails) != 0 {
		t.Fatal("mail sent for an unknown address")
	}
	e.call(t, "POST", "/api/v1/auth/forgot", "", "", map[string]string{"email": "bob@example.com"})
	token := e.lastLink(t)
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/reset", "", "", map[string]string{"token": token, "password": "short"}); code != http.StatusBadRequest {
		t.Errorf("short password: %d", code)
	}
	// The token was used up by the failed attempt; ask again.
	e.call(t, "POST", "/api/v1/auth/forgot", "", "", map[string]string{"email": "bob@example.com"})
	token = e.lastLink(t)
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/reset", "", "", map[string]string{"token": token, "password": "bob-new-password"}); code != 200 {
		t.Fatalf("reset: %d", code)
	}
	if code := e.get(t, "/api/v1/hosts", old, nil); code != http.StatusUnauthorized {
		t.Errorf("old session survived the reset: %d", code)
	}
	e.login(t, "bob@example.com", "bob-new-password")
}

func TestLoginRateLimit(t *testing.T) {
	e := newTestEnv(t)
	var last int
	for i := 0; i < 12; i++ {
		last, _, _ = e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "alice@example.com", "password": "wrong"})
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("12th wrong password: %d, want 429", last)
	}
}

func TestInvitesAndRoles(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")

	if code, _, _ := e.call(t, "POST", "/api/v1/invites", viewer, "", map[string]string{"email": "c@example.com", "role": "viewer"}); code != http.StatusForbidden {
		t.Errorf("viewer invited: %d", code)
	}
	code, body, _ := e.call(t, "POST", "/api/v1/invites", alice, "", map[string]string{"email": "carol@example.com", "role": "admin"})
	if code != http.StatusCreated || body["emailed"] != true {
		t.Fatalf("invite = %d %v", code, body)
	}
	token := e.lastLink(t)

	code, body, _ = e.call(t, "GET", "/api/v1/invites/accept/"+token, "", "", nil)
	if code != 200 || body["org"] != "Org A" || body["has_account"] != false {
		t.Fatalf("show invite = %d %v", code, body)
	}
	code, body, carol := e.call(t, "POST", "/api/v1/invites/accept/"+token, "", "", map[string]string{"password": "carol-password"})
	if code != 200 || carol == "" {
		t.Fatalf("accept = %d %v", code, body)
	}
	// Carol (admin) can manage viewers but not owners.
	var members struct {
		Members []memberJSON `json:"members"`
	}
	e.get(t, "/api/v1/members", carol, &members)
	ids := map[string]int64{}
	for _, m := range members.Members {
		ids[m.Email] = m.UserID
	}
	if len(ids) != 3 {
		t.Fatalf("members = %+v", members)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/members/"+itoa(ids["alice@example.com"]), carol, "", map[string]string{"role": "viewer"}); code != http.StatusForbidden {
		t.Errorf("admin demoted an owner: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/members/"+itoa(ids["viewer@example.com"]), carol, "", map[string]string{"role": "owner"}); code != http.StatusForbidden {
		t.Errorf("admin made an owner: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/members/"+itoa(ids["viewer@example.com"]), carol, "", map[string]string{"role": "admin"}); code != http.StatusNoContent {
		t.Errorf("admin promoted a viewer: %d", code)
	}
	// The promotion applies to the next request (no logout needed).
	if code, _, _ := e.call(t, "POST", "/api/v1/dashboards", viewer, "", map[string]any{"name": "x", "spec": map[string]any{"version": 1, "panels": []any{}}}); code != http.StatusCreated {
		t.Errorf("promoted viewer still can't write: %d", code)
	}
	// The only owner can't leave; a removed member loses access at once.
	if code, _, _ := e.call(t, "DELETE", "/api/v1/members/"+itoa(ids["alice@example.com"]), alice, "", nil); code != http.StatusConflict {
		t.Errorf("last owner left: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/members/"+itoa(ids["carol@example.com"]), alice, "", nil); code != http.StatusNoContent {
		t.Fatalf("remove carol: %d", code)
	}
	if code := e.get(t, "/api/v1/hosts", carol, nil); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("removed member still reads: %d", code)
	}
}

func TestInviteForExistingAccountAndSwitch(t *testing.T) {
	e := newTestEnv(t)
	e.api.Mail = nil // no SMTP: the link comes back to the inviter
	bob := e.login(t, "bob@example.com", "bob-password")
	code, body, _ := e.call(t, "POST", "/api/v1/invites", bob, "", map[string]string{"email": "alice@example.com", "role": "viewer"})
	if code != http.StatusCreated {
		t.Fatalf("invite: %d %v", code, body)
	}
	link := body["invite"].(map[string]any)["link"].(string)
	token := link[strings.Index(link, "#")+1:]
	if code, _, _ := e.call(t, "POST", "/api/v1/invites/accept/"+token, "", "", map[string]string{"password": "wrong"}); code != http.StatusForbidden {
		t.Errorf("accepted with a wrong password: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/invites/accept/"+token, "", "", map[string]string{"password": "alice-password"}); code != 200 {
		t.Fatalf("accept: %d", code)
	}
	alice := e.login(t, "alice@example.com", "alice-password")
	var me meResponse
	e.get(t, "/api/v1/auth/me", alice, &me)
	if len(me.Orgs) != 2 {
		t.Fatalf("alice's orgs = %+v", me.Orgs)
	}
	code, body, _ = e.call(t, "POST", "/api/v1/auth/switch", alice, "", map[string]int64{"org_id": e.orgB})
	if code != 200 || body["org"].(map[string]any)["name"] != "Org B" || body["user"].(map[string]any)["role"] != "viewer" {
		t.Fatalf("switch = %d %v", code, body)
	}
	// As a viewer in org B, alice can't change settings there.
	if code, _, _ := e.call(t, "POST", "/api/v1/keys", alice, "", map[string]string{"name": "x", "kind": "ingest"}); code != http.StatusForbidden {
		t.Errorf("viewer created a key: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/switch", bob, "", map[string]int64{"org_id": e.orgA}); code != http.StatusNotFound {
		t.Errorf("switched to a foreign org: %d", code)
	}
}

func TestTwoFactorLogin(t *testing.T) {
	e := newTestEnv(t)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	e.api.now = func() time.Time { return now }
	bob := e.login(t, "bob@example.com", "bob-password")

	code, body, _ := e.call(t, "POST", "/api/v1/account/2fa/setup", bob, "", map[string]string{"password": "bob-password"})
	if code != 200 || !strings.HasPrefix(body["qr"].(string), "data:image/png;base64,") {
		t.Fatalf("setup = %d %v", code, body)
	}
	secret := body["secret"].(string)
	wrong, _ := totp.Code(secret, totp.Counter(now)+5)
	if code, _, _ := e.call(t, "POST", "/api/v1/account/2fa/enable", bob, "", map[string]string{"code": wrong}); code != http.StatusBadRequest {
		t.Errorf("wrong code enabled 2FA: %d", code)
	}
	good, _ := totp.Code(secret, totp.Counter(now))
	code, body, _ = e.call(t, "POST", "/api/v1/account/2fa/enable", bob, "", map[string]string{"code": good})
	if code != 200 {
		t.Fatalf("enable = %d %v", code, body)
	}
	recovery := body["recovery_codes"].([]any)
	if len(recovery) != recoveryCodes {
		t.Fatalf("recovery codes = %v", recovery)
	}

	// Login now needs a second step.
	code, body, cookie := e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "bob@example.com", "password": "bob-password"})
	if code != 200 || body["two_factor"] != true || cookie != "" {
		t.Fatalf("login = %d %v", code, body)
	}
	ticket := body["ticket"].(string)
	// The code already used to enable 2FA can't be replayed.
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/2fa", "", "", map[string]string{"ticket": ticket, "code": good}); code != http.StatusUnauthorized {
		t.Errorf("replayed code accepted: %d", code)
	}
	now = now.Add(30 * time.Second)
	next, _ := totp.Code(secret, totp.Counter(now))
	code, _, cookie = e.call(t, "POST", "/api/v1/auth/2fa", "", "", map[string]string{"ticket": ticket, "code": next})
	if code != 200 || cookie == "" {
		t.Fatalf("second step = %d", code)
	}
	// A recovery code works once.
	_, body, _ = e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "bob@example.com", "password": "bob-password"})
	rc := strings.ToUpper(recovery[0].(string))
	if code, _, c := e.call(t, "POST", "/api/v1/auth/2fa", "", "", map[string]string{"ticket": body["ticket"].(string), "code": rc}); code != 200 || c == "" {
		t.Fatalf("recovery code: %d", code)
	}
	_, body, _ = e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "bob@example.com", "password": "bob-password"})
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/2fa", "", "", map[string]string{"ticket": body["ticket"].(string), "code": rc}); code != http.StatusUnauthorized {
		t.Errorf("recovery code reused: %d", code)
	}
	// Five wrong codes burn the ticket.
	_, body, _ = e.call(t, "POST", "/api/v1/auth/login", "", "", map[string]string{"email": "bob@example.com", "password": "bob-password"})
	tk := body["ticket"].(string)
	for i := 0; i < 5; i++ {
		e.call(t, "POST", "/api/v1/auth/2fa", "", "", map[string]string{"ticket": tk, "code": "000000"})
	}
	now = now.Add(30 * time.Second)
	fresh, _ := totp.Code(secret, totp.Counter(now))
	if code, _, _ := e.call(t, "POST", "/api/v1/auth/2fa", "", "", map[string]string{"ticket": tk, "code": fresh}); code != http.StatusUnauthorized {
		t.Errorf("ticket survived 5 wrong codes: %d", code)
	}
}

func TestOrgRequires2FA(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")
	if code, _, _ := e.call(t, "PUT", "/api/v1/org", alice, "", map[string]bool{"require_2fa": true}); code != http.StatusBadRequest {
		t.Fatalf("owner without 2FA required it: %d", code)
	}
	if code, _, _ := e.call(t, "PUT", "/api/v1/org", viewer, "", map[string]bool{"require_2fa": false}); code != http.StatusForbidden {
		t.Errorf("viewer changed org settings: %d", code)
	}
	// Give alice 2FA directly in the store, then require it.
	u, _ := e.store.UserByEmail(context.Background(), "alice@example.com")
	e.store.EnableTOTP(context.Background(), u.ID, []byte("x"), nil)
	e.api.sessions.Clear()
	if code, _, _ := e.call(t, "PUT", "/api/v1/org", alice, "", map[string]bool{"require_2fa": true}); code != 200 {
		t.Fatalf("require 2FA: %d", code)
	}
	code, body, _ := e.call(t, "GET", "/api/v1/hosts", viewer, "", nil)
	if code != http.StatusForbidden || body["code"] != "2fa_required" {
		t.Errorf("viewer without 2FA read data: %d %v", code, body)
	}
	var me meResponse
	if code := e.get(t, "/api/v1/auth/me", viewer, &me); code != 200 || !me.Needs2FA {
		t.Errorf("me for the viewer = %d %+v", code, me)
	}
}

func TestAPIKeysPage(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	code, body, _ := e.call(t, "POST", "/api/v1/keys", alice, "", map[string]string{"name": "grafana", "kind": "read"})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, body)
	}
	readKey := body["key"].(string)
	id := int64(body["id"].(float64))
	_, ingBody, _ := e.call(t, "POST", "/api/v1/keys", alice, "", map[string]string{"name": "agents", "kind": "ingest"})
	ingestKey := ingBody["key"].(string)

	if code, _, _ := e.call(t, "GET", "/api/v1/hosts", "", readKey, nil); code != 200 {
		t.Errorf("read key on GET: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/dashboards", "", readKey, map[string]any{"name": "x"}); code != http.StatusForbidden {
		t.Errorf("read key wrote: %d", code)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/hosts", "", ingestKey, nil); code != http.StatusUnauthorized {
		t.Errorf("ingest key read the API: %d", code)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/auth/me", "", readKey, nil); code != http.StatusForbidden {
		t.Errorf("read key used an account endpoint: %d", code)
	}
	var list struct {
		Keys []keyJSON `json:"keys"`
	}
	e.get(t, "/api/v1/keys", alice, &list)
	if len(list.Keys) != 2 || list.Keys[0].Key != "" {
		t.Fatalf("list = %+v", list)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/keys/"+itoa(id), alice, "", nil); code != http.StatusNoContent {
		t.Fatalf("revoke: %d", code)
	}
	if code, _, _ := e.call(t, "GET", "/api/v1/hosts", "", readKey, nil); code != http.StatusUnauthorized {
		t.Errorf("revoked key still works: %d", code)
	}
	bob := e.login(t, "bob@example.com", "bob-password")
	if code, _, _ := e.call(t, "DELETE", "/api/v1/keys/"+itoa(int64(ingBody["id"].(float64))), bob, "", nil); code != http.StatusNotFound {
		t.Errorf("bob revoked alice's key: %d", code)
	}
}

func TestSuperAdmin(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password") // super-admin
	bob := e.login(t, "bob@example.com", "bob-password")
	if code, _, _ := e.call(t, "GET", "/api/v1/super/orgs", bob, "", nil); code != http.StatusForbidden {
		t.Fatalf("bob opened the super-admin backend: %d", code)
	}
	code, body, _ := e.call(t, "GET", "/api/v1/super/orgs", alice, "", nil)
	if code != 200 || len(body["orgs"].([]any)) != 2 {
		t.Fatalf("orgs = %d %v", code, body)
	}

	// A plan limiting checks, applied to org B.
	code, body, _ = e.call(t, "POST", "/api/v1/super/plans", alice, "", map[string]any{"name": "Tiny", "max_checks": 1, "min_check_seconds": 120})
	if code != http.StatusCreated {
		t.Fatalf("plan = %d %v", code, body)
	}
	plan := int64(body["id"].(float64))
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/orgs/"+itoa(e.orgB), alice, "", map[string]any{"plan_id": plan}); code != http.StatusNoContent {
		t.Fatalf("set plan: %d", code)
	}
	check := map[string]any{"name": "site", "kind": "tcp", "target": "127.0.0.1:1", "interval_seconds": 60}
	if code, _, _ := e.call(t, "POST", "/api/v1/checks", bob, "", check); code != http.StatusBadRequest {
		t.Errorf("60 s check on a 120 s plan: %d", code)
	}
	check["interval_seconds"] = 120
	if code, _, _ := e.call(t, "POST", "/api/v1/checks", bob, "", check); code != http.StatusCreated {
		t.Fatalf("first check: %d", code)
	}
	if code, _, _ := e.call(t, "POST", "/api/v1/checks", bob, "", check); code != http.StatusBadRequest {
		t.Errorf("second check over the plan's limit: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/super/plans/"+itoa(plan), alice, "", nil); code != http.StatusConflict {
		t.Errorf("deleted a plan in use: %d", code)
	}

	// Suspend: settings become read-only, reads still work, ingest is blocked.
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/orgs/"+itoa(e.orgB), alice, "", map[string]any{"suspend": true, "reason": "unpaid"}); code != http.StatusNoContent {
		t.Fatal("suspend failed")
	}
	if code, body, _ := e.call(t, "POST", "/api/v1/dashboards", bob, "", map[string]any{"name": "x", "spec": map[string]any{"version": 1, "panels": []any{}}}); code != http.StatusForbidden || body["code"] != "suspended" {
		t.Errorf("suspended org wrote: %d %v", code, body)
	}
	if code := e.get(t, "/api/v1/hosts", bob, nil); code != 200 {
		t.Errorf("suspended org can't read: %d", code)
	}
	if e.quota.Blocked(e.orgB) == nil {
		t.Error("ingest not blocked for the suspended org")
	}
	var me meResponse
	e.get(t, "/api/v1/auth/me", bob, &me)
	if me.Org.Suspended != "unpaid" {
		t.Errorf("suspension reason = %q", me.Org.Suspended)
	}

	// Extend a trial.
	if code, _, _ := e.call(t, "PUT", "/api/v1/super/orgs/"+itoa(e.orgB), alice, "", map[string]any{"extend_trial_days": 14}); code != http.StatusNoContent {
		t.Fatal("extend trial failed")
	}
	o, _ := e.store.GetOrg(context.Background(), e.orgB)
	if d := time.Until(o.TrialEndsAt); d < 13*24*time.Hour || d > 15*24*time.Hour {
		t.Errorf("trial ends in %v", d)
	}

	// Reset link for a user, and delete org B (slug confirmation).
	u, _ := e.store.UserByEmail(context.Background(), "bob@example.com")
	code, body, _ = e.call(t, "POST", "/api/v1/super/users/"+itoa(u.ID)+"/reset-link", alice, "", nil)
	if code != 200 || !strings.Contains(body["link"].(string), "/reset#") {
		t.Errorf("reset link = %d %v", code, body)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/super/orgs/"+itoa(e.orgB), alice, "", map[string]string{"confirm": "nope"}); code != http.StatusBadRequest {
		t.Errorf("delete without confirmation: %d", code)
	}
	if code, _, _ := e.call(t, "DELETE", "/api/v1/super/orgs/"+itoa(e.orgB), alice, "", map[string]string{"confirm": "b"}); code != http.StatusNoContent {
		t.Fatalf("delete org: %d", code)
	}
	if _, err := e.store.GetOrg(context.Background(), e.orgB); err == nil {
		t.Error("org B still exists")
	}
	if code := e.get(t, "/api/v1/hosts", bob, nil); code == 200 {
		t.Error("bob still reads a deleted org")
	}
}

