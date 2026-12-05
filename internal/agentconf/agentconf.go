// Package agentconf stores remote agent config (YAML edited in the
// dashboard) and answers "which version should this host run?" for every
// ingest request, from a small cache.
package agentconf

import (
	"context"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/config"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Config is a host's remote config: the org-wide document, the host's own
// (applied on top) and their version (0 = none).
type Config struct {
	Org     string `json:"org_yaml"`
	Host    string `json:"host_yaml"`
	Version uint64 `json:"version,string"` // a string in JSON: browsers lose precision above 2^53
}

// Service is safe for concurrent use.
type Service struct {
	store *sqlstore.Store

	mu    sync.Mutex
	cache map[key]cached
}

type key struct{ org, host int64 }

type cached struct {
	cfg Config
	at  time.Time
}

// ttl bounds how stale a cached version can be (each server sees its own
// edits immediately; the TTL only matters for edits made elsewhere).
const ttl = 30 * time.Second

// New creates a Service.
func New(store *sqlstore.Store) *Service {
	return &Service{store: store, cache: map[key]cached{}}
}

// Get returns a host's remote config (hostID 0: the org-wide one only).
func (s *Service) Get(ctx context.Context, orgID, hostID int64) (Config, error) {
	k := key{orgID, hostID}
	s.mu.Lock()
	if c, ok := s.cache[k]; ok && time.Since(c.at) < ttl {
		s.mu.Unlock()
		return c.cfg, nil
	}
	s.mu.Unlock()
	orgY, hostY, err := s.store.AgentConfigs(ctx, orgID, hostID)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Org: orgY, Host: hostY, Version: config.RemoteVersion(orgY, hostY)}
	s.mu.Lock()
	s.cache[k] = cached{cfg, time.Now()}
	s.mu.Unlock()
	return cfg, nil
}

// Set validates and saves one document (hostID 0 = org-wide); an empty
// document removes it. Validation errors are returned for the user.
func (s *Service) Set(ctx context.Context, orgID, hostID int64, yaml string) error {
	if err := config.ValidateRemote(yaml); err != nil {
		return &ValidationError{err}
	}
	if err := s.store.SetAgentConfig(ctx, orgID, hostID, yaml); err != nil {
		return err
	}
	s.mu.Lock()
	for k := range s.cache {
		if k.org == orgID && (hostID == 0 || k.host == hostID) {
			delete(s.cache, k)
		}
	}
	s.mu.Unlock()
	return nil
}

// ValidationError is a problem with the submitted YAML.
type ValidationError struct{ Err error }

func (e *ValidationError) Error() string { return e.Err.Error() }
func (e *ValidationError) Unwrap() error { return e.Err }
