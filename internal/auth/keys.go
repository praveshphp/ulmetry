// Package auth resolves API keys and dashboard sessions to an org.
package auth

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Key is what the server knows about a valid API key.
type Key struct {
	ID    int64
	OrgID int64
	Kind  string // sqlstore.KindIngest or KindRead
}

// KeyCache holds every active API key's hash in memory, so checking a key
// on the ingest hot path is one SHA-256 and one map lookup, no disk I/O.
// It reloads from SQLite periodically (to pick up new and revoked keys)
// and records last-used times in memory, flushing them about once a minute.
type KeyCache struct {
	store *sqlstore.Store
	log   *slog.Logger

	mu   sync.RWMutex // guards keys; many readers, rare writer (reload)
	keys map[[32]byte]Key

	usedMu sync.Mutex
	used   map[int64]time.Time

	// reloadNow asks the Run loop for an early reload (e.g. after an
	// unknown key, which may have just been created). Buffered with size 1
	// so a sender never blocks.
	reloadNow  chan struct{}
	lastReload time.Time
}

// NewKeyCache returns an empty cache; call Reload before serving.
func NewKeyCache(store *sqlstore.Store, log *slog.Logger) *KeyCache {
	return &KeyCache{
		store:     store,
		log:       log,
		keys:      make(map[[32]byte]Key),
		used:      make(map[int64]time.Time),
		reloadNow: make(chan struct{}, 1),
	}
}

// Reload replaces the cache with the active keys from SQLite.
func (c *KeyCache) Reload(ctx context.Context) error {
	keys, err := c.store.ActiveKeys(ctx)
	if err != nil {
		return err
	}
	m := make(map[[32]byte]Key, len(keys))
	for _, k := range keys {
		m[k.Hash] = Key{ID: k.ID, OrgID: k.OrgID, Kind: k.Kind}
	}
	c.mu.Lock()
	c.keys = m
	c.lastReload = time.Now()
	c.mu.Unlock()
	return nil
}

// Lookup returns the key matching plaintext, if it is active.
func (c *KeyCache) Lookup(plaintext string) (Key, bool) {
	if plaintext == "" {
		return Key{}, false
	}
	h := sqlstore.HashKey(plaintext)
	c.mu.RLock()
	k, ok := c.keys[h]
	stale := time.Since(c.lastReload) > 5*time.Second
	c.mu.RUnlock()

	if !ok {
		if stale {
			// select with default = non-blocking send: if a reload is
			// already requested, don't wait.
			select {
			case c.reloadNow <- struct{}{}:
			default:
			}
		}
		return Key{}, false
	}
	c.usedMu.Lock()
	c.used[k.ID] = time.Now()
	c.usedMu.Unlock()
	return k, true
}

// Run reloads keys every 30 s (or sooner on request) and flushes last-used
// times every minute, until ctx is cancelled.
func (c *KeyCache) Run(ctx context.Context) {
	reload := time.NewTicker(30 * time.Second)
	flush := time.NewTicker(time.Minute)
	defer reload.Stop()
	defer flush.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			c.flushUsed(final)
			cancel()
			return
		case <-reload.C:
			c.reload(ctx)
		case <-c.reloadNow:
			c.reload(ctx)
		case <-flush.C:
			c.flushUsed(ctx)
		}
	}
}

func (c *KeyCache) reload(ctx context.Context) {
	if err := c.Reload(ctx); err != nil {
		c.log.Warn("reload api keys", "err", err)
	}
}

func (c *KeyCache) flushUsed(ctx context.Context) {
	c.usedMu.Lock()
	used := c.used
	c.used = make(map[int64]time.Time, len(used))
	c.usedMu.Unlock()
	if err := c.store.TouchKeys(ctx, used); err != nil {
		c.log.Warn("flush key last-used", "err", err)
	}
}
