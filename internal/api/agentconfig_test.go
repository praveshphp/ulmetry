package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func TestAgentConfigAPI(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	alice := e.login(t, "alice@example.com", "alice-password")
	bob := e.login(t, "bob@example.com", "bob-password")
	viewer := e.login(t, "viewer@example.com", "viewer-password")
	hostA, _ := e.store.UpsertHost(ctx, sqlstore.Host{OrgID: e.orgA, MachineID: "m-a", Hostname: "web1", LastSeenAt: time.Now()})

	type resp struct {
		Config struct {
			Org     string `json:"org_yaml"`
			Host    string `json:"host_yaml"`
			Version string `json:"version"`
		} `json:"config"`
		Error string `json:"error"`
	}
	put := func(session, query, yaml string) (int, resp) {
		var r resp
		code := e.send(t, http.MethodPut, "/api/v1/agent-config"+query, session, map[string]string{"yaml": yaml}, &r)
		return code, r
	}

	if code, _ := put(viewer, "", "interval: 20s\n"); code != http.StatusForbidden {
		t.Errorf("viewer saved config: %d", code)
	}
	if code, r := put(alice, "", "server: https://evil.example\n"); code != http.StatusBadRequest || r.Error == "" {
		t.Errorf("disallowed key: %d %q", code, r.Error)
	}
	code, r := put(alice, "", "interval: 20s\n")
	if code != 200 || r.Config.Version == "" || r.Config.Version == "0" {
		t.Fatalf("org config: %d %+v", code, r)
	}
	orgVersion := r.Config.Version
	code, r = put(alice, "?host_id="+itoa(hostA), "checks:\n  - name: db\n    type: tcp\n    target: 127.0.0.1:5432\n")
	if code != 200 || r.Config.Org == "" || r.Config.Host == "" || r.Config.Version == orgVersion {
		t.Errorf("host config: %d %+v", code, r)
	}
	// Bob (org B) can't read or write org A's host config.
	if code, _ := put(bob, "?host_id="+itoa(hostA), "interval: 30s\n"); code != http.StatusNotFound {
		t.Errorf("bob wrote alice's host config: %d", code)
	}
	var br resp
	e.get(t, "/api/v1/agent-config", bob, &br)
	if br.Config.Org != "" {
		t.Errorf("bob sees org A's config: %+v", br.Config)
	}
	// Host detail shows the expected version (the agent hasn't applied it).
	var host struct {
		AgentConfig struct {
			Expected string `json:"expected"`
			InSync   bool   `json:"in_sync"`
		} `json:"agent_config"`
	}
	e.get(t, "/api/v1/hosts/"+itoa(hostA), alice, &host)
	if host.AgentConfig.Expected == "" || host.AgentConfig.Expected == "0" || host.AgentConfig.InSync {
		t.Errorf("host agent_config = %+v", host.AgentConfig)
	}
	// Clearing removes it.
	if code, r := put(alice, "", ""); code != 200 || r.Config.Org != "" {
		t.Errorf("clear: %d %+v", code, r)
	}
}
