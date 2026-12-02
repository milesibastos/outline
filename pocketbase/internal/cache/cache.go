// Package cache is an in-memory cache with expiry, in place of
// server/utils/CacheHelper.ts and its Redis keys. The Go server runs as one
// process, so memory is shared by every request, and a restart only costs a
// cold cache.
package cache

import (
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// DefaultTTL is the expiry of entries set with a ttl of 0, as CacheHelper's
// default of one day.
const DefaultTTL = 24 * time.Hour

// sweepEvery is how often expired entries are swept out, on a write.
const sweepEvery = time.Minute

// Cache maps keys to values until they expire. Values are shared by every
// caller, so do not change one after setting or getting it.
type Cache struct {
	mu        sync.Mutex
	entries   map[string]entry
	lastSweep time.Time
	group     singleflight.Group
}

type entry struct {
	value   any
	expires time.Time
}

// New returns an empty cache.
func New() *Cache {
	return &Cache{entries: map[string]entry{}}
}

// Default is the server's cache.
var Default = New()

// Get returns the value at key, if it is there and has not expired.
func (c *Cache) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	return e.value, true
}

// Set stores value at key for ttl, or DefaultTTL when ttl is 0.
func (c *Cache) Set(key string, value any, ttl time.Duration) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = entry{value: value, expires: now.Add(ttl)}
	if now.Sub(c.lastSweep) > sweepEvery {
		c.lastSweep = now
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
	}
}

// Remove deletes key.
func (c *Cache) Remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// Clear deletes every key that starts with prefix.
func (c *Cache) Clear(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
}

// GetOrSet returns the value at key, or else computes it with fill and
// stores it for ttl, like CacheHelper.getDataOrSet. Concurrent calls for
// one key run fill once and share its result. fill returns ok false to
// leave the key unset (CacheHelper's undefined); its error is returned and
// nothing is stored.
func GetOrSet[T any](c *Cache, key string, ttl time.Duration, fill func() (value T, ok bool, err error)) (T, bool, error) {
	return GetOrSetTTL(c, key, func() (T, time.Duration, bool, error) {
		value, ok, err := fill()
		return value, ttl, ok, err
	})
}

// GetOrSetTTL is GetOrSet where fill also chooses how long its value is
// kept, as a CacheResult with an expiry does.
func GetOrSetTTL[T any](c *Cache, key string, fill func() (value T, ttl time.Duration, ok bool, err error)) (T, bool, error) {
	if t, ok := lookup[T](c, key); ok {
		return t, true, nil
	}
	type result struct {
		value T
		ok    bool
	}
	r, err, _ := c.group.Do(key, func() (any, error) {
		if t, ok := lookup[T](c, key); ok {
			return result{t, true}, nil
		}
		value, ttl, ok, err := fill()
		if err == nil && ok {
			c.Set(key, value, ttl)
		}
		return result{value, ok}, err
	})
	res, _ := r.(result)
	return res.value, res.ok, err
}

// lookup returns the value at key if it is there and is a T.
func lookup[T any](c *Cache, key string) (T, bool) {
	v, _ := c.Get(key)
	t, ok := v.(T)
	return t, ok
}
