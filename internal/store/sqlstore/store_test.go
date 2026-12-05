package sqlstore

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrateIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.db")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		s.Close()
	}
}

func TestUsersAndAuth(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	org, err := s.CreateOrg(ctx, "Acme", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, org.ID, "Admin@Example.com", "short", "owner"); err == nil {
		t.Error("short password accepted")
	}
	u, err := s.CreateUser(ctx, org.ID, "Admin@Example.com", "correct horse", "owner")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Authenticate(ctx, "admin@example.com", "correct horse") // email is case-insensitive
	if err != nil || got.ID != u.ID || got.LastOrgID != org.ID {
		t.Fatalf("Authenticate = %+v, %v", got, err)
	}
	if _, err := s.Authenticate(ctx, "admin@example.com", "wrong password"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong password: %v", err)
	}
	if _, err := s.Authenticate(ctx, "nobody@example.com", "correct horse"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("unknown user: %v", err)
	}
}

func TestAPIKeys(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	org, _ := s.CreateOrg(ctx, "Acme", "acme")
	other, _ := s.CreateOrg(ctx, "Other", "other")

	plain, k, err := s.CreateAPIKey(ctx, org.ID, "agents", KindIngest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "ulm_") || len(plain) < 40 || !strings.HasPrefix(plain, k.Prefix) {
		t.Errorf("bad key %q / prefix %q", plain, k.Prefix)
	}
	keys, err := s.ActiveKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].Hash != HashKey(plain) || keys[0].OrgID != org.ID {
		t.Fatalf("ActiveKeys = %+v, %v", keys, err)
	}

	used := time.Unix(1700000000, 0)
	if err := s.TouchKeys(ctx, map[int64]time.Time{k.ID: used}); err != nil {
		t.Fatal(err)
	}
	keys, _ = s.ActiveKeys(ctx)
	if !keys[0].LastUsedAt.Equal(used) {
		t.Errorf("LastUsedAt = %v", keys[0].LastUsedAt)
	}

	// Another org cannot revoke this key.
	if err := s.RevokeAPIKey(ctx, other.ID, k.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-org revoke: %v", err)
	}
	if err := s.RevokeAPIKey(ctx, org.ID, k.ID); err != nil {
		t.Fatal(err)
	}
	if keys, _ := s.ActiveKeys(ctx); len(keys) != 0 {
		t.Errorf("revoked key still active")
	}
}

func TestHostsAreOrgScoped(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	b, _ := s.CreateOrg(ctx, "B", "b")
	now := time.Unix(1700000000, 0)

	id1, err := s.UpsertHost(ctx, Host{OrgID: a.ID, MachineID: "m1", Hostname: "web1", LastSeenAt: now})
	if err != nil {
		t.Fatal(err)
	}
	// Same machine-id again (renamed host): same row, new name.
	id2, err := s.UpsertHost(ctx, Host{OrgID: a.ID, MachineID: "m1", Hostname: "web1-renamed", LastSeenAt: now})
	if err != nil || id2 != id1 {
		t.Fatalf("re-upsert gave id %d (err %v), want %d", id2, err, id1)
	}
	// Same machine-id in another org is a different host.
	idB, _ := s.UpsertHost(ctx, Host{OrgID: b.ID, MachineID: "m1", Hostname: "b-host", LastSeenAt: now})
	if idB == id1 {
		t.Fatal("orgs share a host row")
	}

	hosts, _ := s.ListHosts(ctx, a.ID)
	if len(hosts) != 1 || hosts[0].Hostname != "web1-renamed" {
		t.Errorf("org A hosts = %+v", hosts)
	}
	if _, err := s.GetHost(ctx, b.ID, id1); !errors.Is(err, ErrNotFound) {
		t.Errorf("org B read org A's host: %v", err)
	}

	later := now.Add(time.Minute)
	if err := s.TouchHosts(ctx, []HostSeen{{ID: id1, SeenAt: later}}); err != nil {
		t.Fatal(err)
	}
	h, _ := s.GetHost(ctx, a.ID, id1)
	if !h.LastSeenAt.Equal(later) {
		t.Errorf("LastSeenAt = %v, want %v", h.LastSeenAt, later)
	}
}

func TestSessions(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	org, _ := s.CreateOrg(ctx, "A", "a")
	u, _ := s.CreateUser(ctx, org.ID, "a@example.com", "password1", "owner")

	token, err := s.CreateSession(ctx, u.ID, org.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.LookupSession(ctx, token)
	if err != nil || sess.UserID != u.ID || sess.OrgID != org.ID || sess.Role != RoleOwner || !sess.CanWrite() {
		t.Fatalf("LookupSession = %+v, %v", sess, err)
	}
	if _, err := s.LookupSession(ctx, token+"x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("tampered token: %v", err)
	}
	s.DeleteSession(ctx, token)
	if _, err := s.LookupSession(ctx, token); !errors.Is(err, ErrNotFound) {
		t.Errorf("after logout: %v", err)
	}

	expired, _ := s.CreateSession(ctx, u.ID, org.ID, -time.Minute)
	if _, err := s.LookupSession(ctx, expired); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session accepted: %v", err)
	}
}
