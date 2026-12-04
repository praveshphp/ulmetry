package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadFileAndEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.yaml")
	yaml := "server: http://localhost:8080\napi_key: from-file\ninterval: 5s\ntop_processes: 3\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	// t.Setenv restores the old value when the test ends.
	t.Setenv("ULM_API_KEY", "from-env")
	t.Setenv("ULM_SERVER", "")
	t.Setenv("ULM_HOSTNAME", "")

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "from-env" {
		t.Errorf("APIKey = %q, env should win", cfg.APIKey)
	}
	if cfg.Interval != 5*time.Second || cfg.TopProcesses != 3 {
		t.Errorf("got interval %s top %d", cfg.Interval, cfg.TopProcesses)
	}
	if cfg.ProcessInterval != 30*time.Second || cfg.ProcRoot != "/proc" {
		t.Errorf("defaults not applied: %+v", cfg)
	}
}

func TestLoadValidation(t *testing.T) {
	t.Setenv("ULM_SERVER", "")
	t.Setenv("ULM_API_KEY", "")
	t.Setenv("ULM_HOSTNAME", "")
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("expected error when server and key are missing")
	}
	t.Setenv("ULM_SERVER", "ftp://x")
	t.Setenv("ULM_API_KEY", "k")
	if _, err := Load(""); err == nil {
		t.Error("expected error for ftp URL")
	}
	t.Setenv("ULM_SERVER", "https://ingest.example.com")
	if _, err := Load(""); err != nil {
		t.Errorf("env-only config rejected: %v", err)
	}
}
