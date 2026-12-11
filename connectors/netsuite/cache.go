package netsuite

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

const (
	cacheTTL     = 10 * time.Minute
	cacheMaxSize = 256
)

type cacheEntry struct {
	value   any
	expires time.Time
}

// ttlCache is a small bounded cache for per-resource metadata and the probed
// date format. It is a hint only: a miss just repeats the cheap probe.
type ttlCache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

func cacheKey(target credentials, parts ...string) string {
	sum := sha256.New()
	for _, p := range append([]string{target.account, target.tokenID}, parts...) {
		sum.Write([]byte(p))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (c *ttlCache) get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expires) {
		delete(c.entries, key)
		return nil, false
	}
	return entry.value, true
}

func (c *ttlCache) put(key string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	if len(c.entries) >= cacheMaxSize {
		now := time.Now()
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
		for k := range c.entries {
			if len(c.entries) < cacheMaxSize {
				break
			}
			delete(c.entries, k)
		}
	}
	c.entries[key] = cacheEntry{value, time.Now().Add(cacheTTL)}
}
