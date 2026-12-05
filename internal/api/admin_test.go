package api

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/backup"
)

func TestAdminBackups(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")    // owner of org 1: server admin
	bob := e.login(t, "bob@example.com", "bob-password")          // owner of org 2
	viewer := e.login(t, "viewer@example.com", "viewer-password") // org 1, not an owner

	var me struct {
		User struct{ Admin bool } `json:"user"`
	}
	e.get(t, "/api/v1/auth/me", alice, &me)
	if !me.User.Admin {
		t.Error("alice should be the server admin")
	}
	for name, s := range map[string]string{"bob": bob, "viewer": viewer} {
		if code := e.get(t, "/api/v1/admin/backups", s, nil); code != http.StatusForbidden {
			t.Errorf("%s listed backups: %d", name, code)
		}
		if code := e.send(t, http.MethodPost, "/api/v1/admin/backups", s, nil, nil); code != http.StatusForbidden {
			t.Errorf("%s started a backup: %d", name, code)
		}
	}

	if code := e.send(t, http.MethodPost, "/api/v1/admin/backups", alice, nil, nil); code != http.StatusAccepted {
		t.Fatalf("start backup: %d", code)
	}
	var res struct {
		Status  backup.Status `json:"status"`
		Backups []backup.Info `json:"backups"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.get(t, "/api/v1/admin/backups", alice, &res)
		if len(res.Backups) == 1 && !res.Status.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("backup didn't finish: %+v", res)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if res.Status.Error != "" {
		t.Fatalf("backup error: %s", res.Status.Error)
	}

	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/api/v1/admin/backups/"+res.Backups[0].Name, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: alice})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || int64(len(body)) != res.Backups[0].Size {
		t.Errorf("download: %d, %d bytes (want %d)", resp.StatusCode, len(body), res.Backups[0].Size)
	}
	if code := e.get(t, "/api/v1/admin/backups/..%2Fconfig.db", alice, nil); code != http.StatusNotFound {
		t.Errorf("path trick: %d", code)
	}
}

func TestServerInfoAndPprofAreAdminOnly(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")
	var info struct {
		Version string         `json:"version"`
		Memory  map[string]int `json:"memory"`
		Orgs    []orgUsage     `json:"orgs"`
	}
	if code := e.get(t, "/api/v1/admin/server", alice, &info); code != 200 || info.Version == "" || info.Memory["heap_bytes"] == 0 {
		t.Errorf("server info = %d %+v", code, info)
	}
	for path, want := range map[string]int{"/api/v1/admin/server": 403, "/debug/pprof/": 403} {
		if code := e.get(t, path, bob, nil); code != want {
			t.Errorf("bob %s = %d, want %d", path, code, want)
		}
	}
	if code := e.get(t, "/debug/pprof/", "", nil); code != 401 {
		t.Errorf("anonymous pprof = %d", code)
	}
	if code := e.get(t, "/debug/pprof/", alice, nil); code != 200 {
		t.Errorf("admin pprof = %d", code)
	}
}
