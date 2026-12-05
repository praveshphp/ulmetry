// Package config loads the agent's YAML config file and env overrides.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/praveshphp/ulmetry/internal/agent/apm"
	"github.com/praveshphp/ulmetry/internal/agent/localcheck"
	"github.com/praveshphp/ulmetry/internal/agent/logs"
)

// Config is the agent configuration. Example file: deploy/dev/agent.yaml.
type Config struct {
	// Server is the base URL of ulm-server, e.g. https://ingest.aivapour.com.
	Server string `yaml:"server"`
	// APIKey is the org's ingest key. Prefer the ULM_API_KEY env var so the
	// key does not sit in a file.
	APIKey string `yaml:"api_key"`
	// Hostname overrides os.Hostname() as the display name.
	Hostname string `yaml:"hostname"`

	Interval        time.Duration `yaml:"interval"`         // host metrics, default 10s
	ProcessInterval time.Duration `yaml:"process_interval"` // top processes, default 30s
	TopProcesses    int           `yaml:"top_processes"`    // per ranking, default 15

	// ProcRoot / SysRoot let the agent read a host's /proc from inside a
	// container (e.g. /host/proc). Defaults: /proc and /sys.
	ProcRoot string `yaml:"proc_root"`
	SysRoot  string `yaml:"sys_root"`

	// BufferMaxBytes caps the in-memory queue of unsent batches. Beyond it
	// the oldest batches spill to disk (see SpillMaxBytes).
	BufferMaxBytes int `yaml:"buffer_max_bytes"`

	// StateDir holds log read positions and the spill queue.
	StateDir string `yaml:"state_dir"`
	// SpillMaxBytes caps the on-disk queue used while the server is down
	// (default 200 MB); past it, the oldest data is dropped.
	SpillMaxBytes int64 `yaml:"spill_max_bytes"`

	Logs LogsConfig `yaml:"logs"`

	// APM turns access-log lines into per-route request metrics.
	APM apm.Config `yaml:"apm"`
	// Checks run from this host (TCP/HTTP).
	Checks []localcheck.Check `yaml:"checks"`
}

// LogsConfig selects the logs to ship.
type LogsConfig struct {
	Files  []logs.FileConfig `yaml:"files"`
	Docker DockerConfig      `yaml:"docker"`
}

// DockerConfig controls container log shipping. Enabled unset means
// "auto": on when the socket exists.
type DockerConfig struct {
	Enabled *bool  `yaml:"enabled"`
	Socket  string `yaml:"socket"`
}

// Defaults returns a Config with every optional field filled in.
func Defaults() Config {
	return Config{
		Interval:        10 * time.Second,
		ProcessInterval: 30 * time.Second,
		TopProcesses:    15,
		ProcRoot:        "/proc",
		SysRoot:         "/sys",
		BufferMaxBytes:  4 << 20, // 4 MiB in memory, then spill to disk
		StateDir:        "/var/lib/ulmetry-agent",
		SpillMaxBytes:   200 << 20,
		Logs:            LogsConfig{Docker: DockerConfig{Socket: "/var/run/docker.sock"}},
	}
}

// Load reads the YAML file at path (if it exists) on top of the defaults,
// then applies env overrides: ULM_SERVER, ULM_API_KEY, ULM_HOSTNAME,
// ULM_STATE_DIR, ULM_PROC_ROOT, ULM_SYS_ROOT.
// A missing file is fine when the env vars supply the required fields.
func Load(path string) (Config, error) {
	cfg := Defaults()
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// no file: rely on env vars
		case err != nil:
			return cfg, err
		default:
			if err := yaml.Unmarshal(data, &cfg); err != nil {
				return cfg, fmt.Errorf("parse %s: %w", path, err)
			}
		}
	}
	if v := os.Getenv("ULM_SERVER"); v != "" {
		cfg.Server = v
	}
	if v := os.Getenv("ULM_API_KEY"); v != "" {
		cfg.APIKey = v
	}
	if v := os.Getenv("ULM_HOSTNAME"); v != "" {
		cfg.Hostname = v
	}
	if v := os.Getenv("ULM_STATE_DIR"); v != "" {
		cfg.StateDir = v
	}
	// In a container, the host's /proc and /sys are mounted elsewhere.
	if v := os.Getenv("ULM_PROC_ROOT"); v != "" {
		cfg.ProcRoot = v
	}
	if v := os.Getenv("ULM_SYS_ROOT"); v != "" {
		cfg.SysRoot = v
	}
	return cfg, cfg.validate()
}

// DockerEnabled resolves the docker "auto" setting.
func (c *Config) DockerEnabled() bool {
	if c.Logs.Docker.Enabled != nil {
		return *c.Logs.Docker.Enabled
	}
	_, err := os.Stat(c.Logs.Docker.Socket)
	return err == nil
}

func (c *Config) validate() error {
	if c.Server == "" {
		return errors.New("server URL is required (config 'server' or ULM_SERVER)")
	}
	u, err := url.Parse(c.Server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("server %q must be an http:// or https:// URL", c.Server)
	}
	if c.APIKey == "" {
		return errors.New("API key is required (config 'api_key' or ULM_API_KEY)")
	}
	if c.Interval < time.Second {
		return fmt.Errorf("interval %s is too short (minimum 1s)", c.Interval)
	}
	if c.ProcessInterval < c.Interval {
		c.ProcessInterval = c.Interval
	}
	if c.TopProcesses < 0 {
		c.TopProcesses = 0
	}
	if s := c.APM.StaticAssets; s != "" && s != "group" && s != "ignore" {
		return fmt.Errorf("apm.static_assets must be group or ignore")
	}
	names := map[string]bool{}
	for i := range c.Checks {
		if err := c.Checks[i].Validate(); err != nil {
			return err
		}
		if names[c.Checks[i].Name] {
			return fmt.Errorf("check name %q is used twice", c.Checks[i].Name)
		}
		names[c.Checks[i].Name] = true
	}
	for i, f := range c.Logs.Files {
		if f.Path == "" {
			return fmt.Errorf("logs.files[%d]: path is required", i)
		}
		if !logs.ValidParser(f.Parser) {
			return fmt.Errorf("logs.files[%d]: unknown parser %q (use auto, access, php, json or plain)", i, f.Parser)
		}
	}
	return nil
}
