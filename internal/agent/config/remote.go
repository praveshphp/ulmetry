package config

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Remote config: the server can send YAML that overrides parts of the
// local file (see ApplyRemote). Only these top-level settings may come
// from the server; the server URL, the key and local paths never do, so a
// remote change can't redirect an agent or make it read arbitrary places
// outside what it is told to tail.
var remoteKeys = map[string]bool{
	"interval": true, "process_interval": true, "top_processes": true,
	"logs": true, "apm": true, "checks": true,
}

// RemoteKeys lists the settings remote config may set (for messages).
func RemoteKeys() []string {
	out := make([]string, 0, len(remoteKeys))
	for k := range remoteKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ApplyRemote overlays remote YAML documents (org-wide first, then the
// host's own) on cfg. A section present in a document replaces the local
// one; lists (log files, checks) are replaced, not merged.
func ApplyRemote(cfg *Config, docs ...string) error {
	for _, doc := range docs {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var top map[string]yaml.Node
		if err := yaml.Unmarshal([]byte(doc), &top); err != nil {
			return fmt.Errorf("remote config: %w", err)
		}
		def := Defaults()
		for k := range top {
			if !remoteKeys[k] {
				return fmt.Errorf("remote config: %q can't be set from the server (allowed: %s)", k, strings.Join(RemoteKeys(), ", "))
			}
			// A section given replaces the local one entirely: reset it to
			// its default first, so no local field leaks into it.
			switch k {
			case "logs":
				cfg.Logs = def.Logs
			case "apm":
				cfg.APM = def.APM
			case "checks":
				cfg.Checks = def.Checks
			}
		}
		dec := yaml.NewDecoder(strings.NewReader(doc))
		dec.KnownFields(true) // a typo is an error, not silently ignored
		if err := dec.Decode(cfg); err != nil {
			return fmt.Errorf("remote config: %w", err)
		}
	}
	return cfg.validate()
}

// ValidateRemote checks one remote document the way an agent would apply
// it (the server calls this before saving).
func ValidateRemote(doc string) error {
	cfg := Defaults()
	cfg.Server, cfg.APIKey = "https://server.example", "key" // required locally, irrelevant here
	return ApplyRemote(&cfg, doc)
}

// RemoteVersion identifies a pair of remote documents; 0 means "no remote
// config". The server sends it with every ingest response and the agent
// refetches when it differs from what it applied.
func RemoteVersion(orgYAML, hostYAML string) uint64 {
	if strings.TrimSpace(orgYAML) == "" && strings.TrimSpace(hostYAML) == "" {
		return 0
	}
	h := fnv.New64a()
	h.Write([]byte(orgYAML))
	h.Write([]byte{0})
	h.Write([]byte(hostYAML))
	return h.Sum64() | 1 // never 0
}
