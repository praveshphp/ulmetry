package auth

import (
	"context"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// SessionCache wraps session lookups with a short in-memory cache, so a
// dashboard firing many API calls doesn't hit SQLite on each one.
type SessionCache struct {
	store *sqlstore.Store
	ttl   time.Duration

	mu sync.Mutex
	m  map[string]cachedSession
}

type cachedSession struct {
	sess  sqlstore.Session
	until time.Time
}

// NewSessionCache caches each session for up to ttl.
func NewSessionCache(store *sqlstore.Store, ttl time.Duration) *SessionCache {
	return &SessionCache{store: store, ttl: ttl, m: make(map[string]cachedSession)}
}

// Lookup returns the session for a cookie token.
func (c *SessionCache) Lookup(ctx context.Context, token string) (sqlstore.Session, error) {
	now := time.Now()
	c.mu.Lock()
	cs, ok := c.m[token]
	c.mu.Unlock()
	if ok && now.Before(cs.until) && now.Before(cs.sess.ExpiresAt) {
		return cs.sess, nil
	}

	sess, err := c.store.LookupSession(ctx, token)
	if err != nil {
		return sess, err
	}
	c.mu.Lock()
	if len(c.m) > 10000 { // crude bound: drop everything rather than grow forever
		c.m = make(map[string]cachedSession)
	}
	c.m[token] = cachedSession{sess: sess, until: now.Add(c.ttl)}
	c.mu.Unlock()
	return sess, nil
}

// Clear empties the cache, so changed roles, memberships and org states
// apply to the very next request instead of within the cache TTL.
func (c *SessionCache) Clear() {
	c.mu.Lock()
	c.m = make(map[string]cachedSession)
	c.mu.Unlock()
}

// Forget drops a token from the cache (on logout).
func (c *SessionCache) Forget(token string) {
	c.mu.Lock()
	delete(c.m, token)
	c.mu.Unlock()
}
