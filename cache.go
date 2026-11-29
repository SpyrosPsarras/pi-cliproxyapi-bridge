package main

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// ttlCache stores rendered documents per cache key so repeated Pi polls do not
// reach the providers again inside the TTL window.
type ttlCache struct {
	mu       sync.Mutex
	entries  map[string]cacheEntry
	inflight map[string]*cacheFlight
}

// cacheFlight is one build in progress; waiters read its result once done
// is closed.
type cacheFlight struct {
	done     chan struct{}
	value    []byte
	meta     any
	storedAt time.Time
	err      error
}

type cacheEntry struct {
	value []byte
	// meta is what the same build produced besides value; it is published
	// and replaced together with it.
	meta      any
	storedAt  time.Time
	expiresAt time.Time
}

func newTTLCache() *ttlCache {
	return &ttlCache{entries: map[string]cacheEntry{}, inflight: map[string]*cacheFlight{}}
}

// get returns a fresh entry plus the time it was produced.
func (c *ttlCache) get(key string) ([]byte, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, time.Time{}, false
	}
	return entry.value, entry.storedAt, true
}

// getOrBuild returns the fresh entry for key, or builds it. Concurrent misses
// for one key share a single build, so an upstream read and everything it
// records (such as pace samples) happens once per refresh however many
// clients poll at the same moment. A failed build is not cached; its waiters
// all receive the error. A waiter whose ctx ends stops waiting, the build
// carries on for the others.
func (c *ttlCache) getOrBuild(ctx context.Context, key string, ttl time.Duration, build func() ([]byte, error)) ([]byte, time.Time, error) {
	value, _, storedAt, err := c.getOrBuildWithMeta(ctx, key, ttl, func() ([]byte, any, error) {
		value, err := build()
		return value, nil, err
	})
	return value, storedAt, err
}

// getOrBuildWithMeta is getOrBuild for a build that also produces data the
// readers need alongside the bytes, such as the routing inputs of a quota
// document. Value and meta come from one build and are never mixed across
// builds.
func (c *ttlCache) getOrBuildWithMeta(ctx context.Context, key string, ttl time.Duration, build func() ([]byte, any, error)) ([]byte, any, time.Time, error) {
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && !time.Now().After(entry.expiresAt) {
		c.mu.Unlock()
		return entry.value, entry.meta, entry.storedAt, nil
	}
	if f, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.value, f.meta, f.storedAt, f.err
		case <-ctx.Done():
			return nil, nil, time.Time{}, ctx.Err()
		}
	}
	f := &cacheFlight{done: make(chan struct{})}
	c.inflight[key] = f
	c.mu.Unlock()

	value, meta, err := func() (value []byte, meta any, err error) {
		// A panicking build must still release its waiters.
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("build %s: recovered from panic: %v", key, r)
			}
		}()
		return build()
	}()

	now := time.Now()
	c.mu.Lock()
	if err == nil {
		c.entries[key] = cacheEntry{value: value, meta: meta, storedAt: now, expiresAt: now.Add(ttl)}
		f.value, f.meta, f.storedAt = value, meta, now
	}
	f.err = err
	delete(c.inflight, key)
	c.mu.Unlock()
	close(f.done)
	return f.value, f.meta, f.storedAt, f.err
}

func (c *ttlCache) put(key string, value []byte, ttl time.Duration) time.Time {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cacheEntry{value: value, storedAt: now, expiresAt: now.Add(ttl)}
	return now
}

func (c *ttlCache) invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// rateLimiter bounds how often a caller may force a refresh.
type rateLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{last: map[string]time.Time{}}
}

// allow reports whether key may act now, recording the attempt when permitted.
func (r *rateLimiter) allow(key string, interval time.Duration) bool {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if previous, ok := r.last[key]; ok && now.Sub(previous) < interval {
		return false
	}
	r.last[key] = now
	return true
}
