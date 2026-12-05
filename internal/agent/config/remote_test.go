package config

import (
	"strings"
	"testing"
	"time"
)

func TestApplyRemote(t *testing.T) {
	cfg := Defaults()
	cfg.Server, cfg.APIKey = "https://s", "k"
	cfg.Logs.Files = nil
	org := "interval: 20s\nlogs:\n  files:\n    - path: /var/log/nginx/access.log\n      service: nginx\n      parser: access\n"
	host := "checks:\n  - name: mysql\n    type: tcp\n    target: 127.0.0.1:3306\n"
	if err := ApplyRemote(&cfg, org, host); err != nil {
		t.Fatal(err)
	}
	if cfg.Interval != 20*time.Second || len(cfg.Logs.Files) != 1 || len(cfg.Checks) != 1 || cfg.Server != "https://s" {
		t.Errorf("cfg = interval %s, files %d, checks %d, server %s", cfg.Interval, len(cfg.Logs.Files), len(cfg.Checks), cfg.Server)
	}
}

func TestValidateRemoteRejects(t *testing.T) {
	for doc, want := range map[string]string{
		"server: https://evil.example\n": "can't be set",
		"api_key: x\n":                   "can't be set",
		"state_dir: /tmp\n":              "can't be set",
		"interval: 20s\nlogz: {}\n":      "can't be set",
		"logs:\n  filez: []\n":           "not found", // typo inside a section
		"interval: [1, 2]\n":             "remote config",
	} {
		if err := ValidateRemote(doc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", doc, err, want)
		}
	}
	if err := ValidateRemote("apm:\n  ignore: [/health]\n"); err != nil {
		t.Errorf("valid doc rejected: %v", err)
	}
}

func TestRemoteVersion(t *testing.T) {
	if RemoteVersion("", " ") != 0 {
		t.Error("empty config should be version 0")
	}
	a, b := RemoteVersion("x: 1", ""), RemoteVersion("", "x: 1")
	if a == 0 || a == b {
		t.Errorf("versions %d %d", a, b)
	}
}

func TestApplyRemoteReplacesLists(t *testing.T) {
	cfg := Defaults()
	cfg.Server, cfg.APIKey = "https://s", "k"
	if err := ApplyRemote(&cfg, "checks:\n  - name: a\n    type: tcp\n    target: 127.0.0.1:1\n  - name: b\n    type: tcp\n    target: 127.0.0.1:2\n"); err != nil {
		t.Fatal(err)
	}
	if err := ApplyRemote(&cfg, "checks:\n  - name: c\n    type: tcp\n    target: 127.0.0.1:3\n"); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Checks) != 1 || cfg.Checks[0].Name != "c" {
		t.Errorf("checks = %+v, want only c", cfg.Checks)
	}
}

func TestApplyRemoteReplacesWholeSection(t *testing.T) {
	cfg := Defaults()
	cfg.Server, cfg.APIKey = "https://s", "k"
	// Local: log files and an APM ignore list.
	if err := ApplyRemote(&cfg, "logs:\n  files:\n    - path: /var/log/a.log\n      service: a\napm:\n  ignore: [/health]\n"); err != nil {
		t.Fatal(err)
	}
	// Remote sets only logs.docker: the local file list must not survive.
	if err := ApplyRemote(&cfg, "logs:\n  docker:\n    enabled: false\n"); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Logs.Files) != 0 {
		t.Errorf("local log files leaked into the remote logs section: %+v", cfg.Logs.Files)
	}
	if len(cfg.APM.Ignore) != 1 {
		t.Errorf("untouched apm section changed: %+v", cfg.APM)
	}
}
