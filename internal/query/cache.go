package query

import (
	"sync"
	"time"
)

// resultCache keeps recent query results for a few seconds, so many open
// dashboards asking for the same chart cost one query. Results are shared,
// so callers must treat them as read-only.
type resultCache struct {
	ttl time.Duration
	max int

	mu sync.Mutex
	m  map[string]cacheEntry
}

type cacheEntry struct {
	res     *RangeResult
	expires time.Time
}

func newResultCache(ttl time.Duration, max int) *resultCache {
	return &resultCache{ttl: ttl, max: max, m: make(map[string]cacheEntry)}
}

func (c *resultCache) get(key string) (*RangeResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	return e.res, true
}

func (c *resultCache) put(key string, res *RangeResult) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= c.max {
		// Drop expired entries; if still full, start over. Simple and
		// bounded, which is all a 10-second cache needs.
		for k, e := range c.m {
			if now.After(e.expires) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= c.max {
			c.m = make(map[string]cacheEntry)
		}
	}
	c.m[key] = cacheEntry{res: res, expires: now.Add(c.ttl)}
}
