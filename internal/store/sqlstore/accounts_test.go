package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// TestMigrateAccountsFromOldSchema builds a milestone-6 database (users
// with org_id and role), upgrades it, and checks the memberships and the
// super-admin flag.
func TestMigrateAccountsFromOldSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "config.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{db: db}
	if err := old.migrateTo(ctx, 5); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for _, q := range []string{
		`INSERT INTO orgs (id, name, slug, created_at) VALUES (1, 'First', 'first', 1), (2, 'Second', 'second', 1)`,
		`INSERT INTO users (id, org_id, email, password_hash, role, created_at) VALUES
			(10, 1, 'boss@example.com', 'x', 'owner', 1), (11, 1, 'view@example.com', 'x', 'viewer', 1),
			(12, 2, 'other@example.com', 'x', 'owner', 1)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, org_id, created_at, expires_at) VALUES (x'01', 10, 1, ?, ?)`, now, now+3600); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	boss, err := s.UserByEmail(ctx, "boss@example.com")
	if err != nil || !boss.SuperAdmin || !boss.EmailVerified || boss.LastOrgID != 1 {
		t.Fatalf("boss = %+v, %v", boss, err)
	}
	other, _ := s.UserByEmail(ctx, "other@example.com")
	if other.SuperAdmin {
		t.Error("owner of the second org became super-admin")
	}
	if role, _ := s.MemberRole(ctx, 1, 11); role != RoleViewer {
		t.Errorf("viewer role = %q", role)
	}
	var sessions int
	s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	if sessions != 1 {
		t.Errorf("sessions lost in the upgrade: %d", sessions)
	}
}

func TestMembershipsAndOwners(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	u, o, err := s.Signup(ctx, NewUser{Email: "a@example.com", Password: "password1"}, "Acme Inc.")
	if err != nil {
		t.Fatal(err)
	}
	if o.Slug != "acme-inc" || u.EmailVerified {
		t.Errorf("org %+v, user %+v", o, u)
	}
	// Same name again gets a numbered slug.
	_, o2, err := s.Signup(ctx, NewUser{Email: "b@example.com", Password: "password1"}, "Acme Inc.")
	if err != nil || o2.Slug != "acme-inc-2" {
		t.Fatalf("second org slug %q, %v", o2.Slug, err)
	}
	if _, _, err := s.Signup(ctx, NewUser{Email: "A@example.com", Password: "password1"}, "X"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate email: %v", err)
	}

	// The only owner can't step down or leave.
	if err := s.SetMemberRole(ctx, o.ID, u.ID, RoleViewer); !errors.Is(err, ErrLastOwner) {
		t.Errorf("demote last owner: %v", err)
	}
	if err := s.RemoveMember(ctx, o.ID, u.ID); !errors.Is(err, ErrLastOwner) {
		t.Errorf("remove last owner: %v", err)
	}
	v, _ := s.CreateLogin(ctx, NewUser{Email: "v@example.com", Password: "password1"})
	if err := s.AddMember(ctx, o.ID, v.ID, RoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMemberRole(ctx, o.ID, u.ID, RoleAdmin); err != nil {
		t.Errorf("demote with another owner: %v", err)
	}
	ms, _ := s.Memberships(ctx, v.ID)
	if len(ms) != 1 || ms[0].Org.ID != o.ID || ms[0].Role != RoleOwner {
		t.Errorf("memberships = %+v", ms)
	}

	// Removing a member keeps them signed in, without that org: their
	// session moves to another org they belong to, or to none.
	other, _ := s.CreateOrg(ctx, "Other", "other")
	s.AddMember(ctx, other.ID, u.ID, RoleViewer)
	tok, _ := s.CreateSession(ctx, u.ID, o.ID, time.Hour)
	if err := s.RemoveMember(ctx, o.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	sess, err := s.LookupSession(ctx, tok)
	if err != nil || sess.OrgID != other.ID || sess.Role != RoleViewer {
		t.Errorf("after removal: %+v, %v (want the other org)", sess, err)
	}
	if err := s.RemoveMember(ctx, other.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	if sess, err := s.LookupSession(ctx, tok); err != nil || sess.OrgID != 0 || sess.Role != "" {
		t.Errorf("after leaving the last org: %+v, %v (want no org)", sess, err)
	}
	// A user without any org can still sign in (a session with no org).
	if _, err := s.CreateSession(ctx, u.ID, 0, time.Hour); err != nil {
		t.Errorf("session without an org: %v", err)
	}
}

// Deleting an org keeps its members signed in, on another of their orgs.
func TestDeleteOrgMovesSessions(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	b, _ := s.CreateOrg(ctx, "B", "b")
	u, _ := s.CreateUser(ctx, a.ID, "u@example.com", "password1", RoleOwner)
	s.AddMember(ctx, b.ID, u.ID, RoleAdmin)
	solo, _ := s.CreateUser(ctx, a.ID, "solo@example.com", "password1", RoleViewer)
	tu, _ := s.CreateSession(ctx, u.ID, a.ID, time.Hour)
	ts, _ := s.CreateSession(ctx, solo.ID, a.ID, time.Hour)
	if err := s.DeleteOrg(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if sess, err := s.LookupSession(ctx, tu); err != nil || sess.OrgID != b.ID || sess.Role != RoleAdmin {
		t.Errorf("member with another org: %+v, %v", sess, err)
	}
	if sess, err := s.LookupSession(ctx, ts); err != nil || sess.OrgID != 0 {
		t.Errorf("member without another org: %+v, %v", sess, err)
	}
}

func TestSessionSwitchAndRoleLoss(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	b, _ := s.CreateOrg(ctx, "B", "b")
	u, _ := s.CreateUser(ctx, a.ID, "u@example.com", "password1", RoleViewer)
	tok, _ := s.CreateSession(ctx, u.ID, a.ID, time.Hour)

	if err := s.SwitchSessionOrg(ctx, tok, u.ID, b.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("switched to a non-member org: %v", err)
	}
	s.AddMember(ctx, b.ID, u.ID, RoleAdmin)
	if err := s.SwitchSessionOrg(ctx, tok, u.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.LookupSession(ctx, tok)
	if sess.OrgID != b.ID || sess.Role != RoleAdmin || !sess.CanWrite() {
		t.Errorf("after switch: %+v", sess)
	}
	got, _ := s.GetUser(ctx, u.ID)
	if got.LastOrgID != b.ID {
		t.Errorf("last org = %d", got.LastOrgID)
	}
	s.SuspendOrg(ctx, b.ID, true, "")
	sess, _ = s.LookupSession(ctx, tok)
	if !sess.OrgSuspended {
		t.Error("suspension not visible in the session")
	}
}

func TestInvites(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	o, _ := s.CreateOrg(ctx, "A", "a")
	owner, _ := s.CreateUser(ctx, o.ID, "owner@example.com", "password1", RoleOwner)

	if _, _, err := s.CreateInvite(ctx, o.ID, "owner@example.com", RoleViewer, owner.ID, time.Hour); !errors.Is(err, ErrExists) {
		t.Errorf("invited an existing member: %v", err)
	}
	first, _, _ := s.CreateInvite(ctx, o.ID, "new@example.com", RoleViewer, owner.ID, time.Hour)
	tok, inv, err := s.CreateInvite(ctx, o.ID, "new@example.com", RoleAdmin, owner.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InviteByToken(ctx, first); !errors.Is(err, ErrNotFound) {
		t.Error("re-invite didn't replace the first invite")
	}
	got, err := s.InviteByToken(ctx, tok)
	if err != nil || got.ID != inv.ID || got.OrgName != "A" || got.InvitedBy != "owner@example.com" || got.Role != RoleAdmin {
		t.Fatalf("InviteByToken = %+v, %v", got, err)
	}
	u, _ := s.CreateLogin(ctx, NewUser{Email: "new@example.com", Password: "password1", Verified: true})
	if err := s.AcceptInvite(ctx, got.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	if role, _ := s.MemberRole(ctx, o.ID, u.ID); role != RoleAdmin {
		t.Errorf("role after accept = %q", role)
	}
	if err := s.AcceptInvite(ctx, got.ID, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("invite used twice: %v", err)
	}
	expired, _, _ := s.CreateInvite(ctx, o.ID, "late@example.com", RoleViewer, owner.ID, -time.Minute)
	if _, err := s.InviteByToken(ctx, expired); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired invite: %v", err)
	}
}

func TestUserTokensAndPassword(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	o, _ := s.CreateOrg(ctx, "A", "a")
	u, _ := s.CreateUser(ctx, o.ID, "u@example.com", "password1", RoleOwner)
	sess, _ := s.CreateSession(ctx, u.ID, o.ID, time.Hour)

	old, _ := s.CreateUserToken(ctx, u.ID, TokenReset, time.Hour)
	tok, _ := s.CreateUserToken(ctx, u.ID, TokenReset, time.Hour)
	if _, err := s.ConsumeUserToken(ctx, old, TokenReset); !errors.Is(err, ErrNotFound) {
		t.Error("older reset token still works")
	}
	if _, err := s.ConsumeUserToken(ctx, tok, TokenVerify); !errors.Is(err, ErrNotFound) {
		t.Error("reset token accepted as a verify token")
	}
	id, err := s.ConsumeUserToken(ctx, tok, TokenReset)
	if err != nil || id != u.ID {
		t.Fatalf("consume = %d, %v", id, err)
	}
	if _, err := s.ConsumeUserToken(ctx, tok, TokenReset); !errors.Is(err, ErrNotFound) {
		t.Error("token worked twice")
	}
	if err := s.SetPassword(ctx, u.ID, "new-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupSession(ctx, sess); !errors.Is(err, ErrNotFound) {
		t.Error("password change kept old sessions")
	}
	if _, err := s.Authenticate(ctx, "u@example.com", "new-password"); err != nil {
		t.Errorf("new password: %v", err)
	}
}

func TestTOTPStorage(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	o, _ := s.CreateOrg(ctx, "A", "a")
	u, _ := s.CreateUser(ctx, o.ID, "u@example.com", "password1", RoleOwner)
	if _, err := s.TOTP(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("2FA on by default")
	}
	s.SetPendingTOTP(ctx, u.ID, []byte("enc"))
	if err := s.EnableTOTP(ctx, u.ID, []byte("enc"), []string{"h1", "h2"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetUser(ctx, u.ID); !got.TwoFactor {
		t.Error("TwoFactor not set")
	}
	ok, left, _ := s.UseRecoveryCode(ctx, u.ID, "h1")
	if !ok || left != 1 {
		t.Errorf("use h1 = %v, %d", ok, left)
	}
	if ok, _, _ := s.UseRecoveryCode(ctx, u.ID, "h1"); ok {
		t.Error("recovery code worked twice")
	}
	if n, _ := s.RecoveryCodesLeft(ctx, u.ID); n != 1 {
		t.Errorf("codes left = %d", n)
	}
	s.DisableTOTP(ctx, u.ID)
	if _, err := s.TOTP(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Error("still on after disable")
	}
}

func TestPlansAndLimits(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	o, _ := s.CreateOrg(ctx, "A", "a")
	l, _ := s.OrgLimitFor(ctx, o.ID)
	if l.Plan.ID != 0 || l.Plan.MaxHosts != 0 {
		t.Errorf("no plans: limits %+v", l)
	}
	free, err := s.SavePlan(ctx, Plan{Name: "Free", MaxHosts: 2, TrialDays: 30, Default: true})
	if err != nil {
		t.Fatal(err)
	}
	paid, _ := s.SavePlan(ctx, Plan{Name: "Paid", MaxHosts: 50, Default: true}) // takes over the default
	if l, _ := s.OrgLimitFor(ctx, o.ID); l.Plan.ID != paid.ID {
		t.Errorf("default plan = %d, want %d", l.Plan.ID, paid.ID)
	}
	if err := s.SetOrgPlan(ctx, o.ID, free.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.OrgLimitFor(ctx, o.ID); l.Plan.MaxHosts != 2 {
		t.Errorf("explicit plan limits %+v", l.Plan)
	}
	if err := s.DeletePlan(ctx, free.ID); !errors.Is(err, ErrPlanInUse) {
		t.Errorf("deleted a plan in use: %v", err)
	}
	if _, err := s.SavePlan(ctx, Plan{Name: "free"}); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate plan name: %v", err)
	}
	plans, _ := s.ListPlans(ctx)
	if len(plans) != 2 {
		t.Fatalf("plans = %+v", plans)
	}

	// A new org starts the default plan's trial (Paid has none; make Free default).
	free.Default = true
	s.SavePlan(ctx, free)
	_, o2, _ := s.Signup(ctx, NewUser{Email: "x@example.com", Password: "password1"}, "Trial Co")
	if o2.TrialEndsAt.IsZero() || o2.TrialEndsAt.Sub(o2.CreatedAt) != 30*24*time.Hour {
		t.Errorf("trial = %v", o2.TrialEndsAt)
	}
}

func TestUsage(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	o, _ := s.CreateOrg(ctx, "A", "a")
	day := DayNumber(time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC))
	if day != 20261205 {
		t.Fatalf("DayNumber = %d", day)
	}
	s.AddUsage(ctx, []Usage{{OrgID: o.ID, Day: day, Samples: 10, LogBytes: 100}})
	s.AddUsage(ctx, []Usage{{OrgID: o.ID, Day: day, Samples: 5, DroppedSpans: 3}})
	got, err := s.OrgUsage(ctx, o.ID, day, day)
	if err != nil || len(got) != 1 || got[0].Samples != 15 || got[0].LogBytes != 100 || got[0].DroppedSpans != 3 {
		t.Fatalf("usage = %+v, %v", got, err)
	}
}

func TestSuspendedOrgsSkipChecksAndRules(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	b, _ := s.CreateOrg(ctx, "B", "b")
	for _, o := range []int64{a.ID, b.ID} {
		if _, err := s.CreateCheck(ctx, Check{OrgID: o, Name: "c", Kind: "tcp", Target: "127.0.0.1:1", IntervalSeconds: 60, TimeoutSeconds: 5, Enabled: true, FailuresToAlert: 2}); err != nil {
			t.Fatal(err)
		}
	}
	s.SuspendOrg(ctx, b.ID, true, "")
	checks, _ := s.EnabledChecks(ctx)
	if len(checks) != 1 || checks[0].OrgID != a.ID {
		t.Fatalf("checks = %+v", checks)
	}
	s.SeedDefaultRules(ctx)
	rules, _ := s.EnabledRules(ctx)
	for _, r := range rules {
		if r.OrgID == b.ID {
			t.Fatal("rule of a suspended org loaded")
		}
	}
}
