package api

import (
	"context"
	"sync"
	"time"
)

type cacheEntry struct {
	value     any
	expiresAt time.Time
}

type inflightCall struct {
	done chan struct{}
	val  any
	err  error
}

// ttlCache is a lightweight concurrency-safe in-memory TTL cache with singleflight
// deduplication so concurrent requests for the same catalog page only hit upstream once.
type ttlCache struct {
	mu       sync.RWMutex
	items    map[string]cacheEntry
	inflight map[string]*inflightCall
	maxItems int
}

func newTTLCache(maxItems int) *ttlCache {
	if maxItems <= 0 {
		maxItems = 512
	}
	return &ttlCache{
		items:    make(map[string]cacheEntry),
		inflight: make(map[string]*inflightCall),
		maxItems: maxItems,
	}
}

func (c *ttlCache) GetOrLoad(ctx context.Context, key string, ttl time.Duration, force bool, loader func(context.Context) (any, error)) (any, error) {
	now := time.Now()
	if !force {
		c.mu.RLock()
		if e, ok := c.items[key]; ok && now.Before(e.expiresAt) {
			c.mu.RUnlock()
			return e.value, nil
		}
		c.mu.RUnlock()
	}

	c.mu.Lock()
	if !force {
		if e, ok := c.items[key]; ok && time.Now().Before(e.expiresAt) {
			c.mu.Unlock()
			return e.value, nil
		}
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.val, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	val, err := loader(ctx)

	c.mu.Lock()
	if err == nil && val != nil {
		if len(c.items) >= c.maxItems {
			// Evict expired entries first, then clear half if still full.
			t := time.Now()
			for k, v := range c.items {
				if t.After(v.expiresAt) {
					delete(c.items, k)
				}
			}
			if len(c.items) >= c.maxItems {
				n := 0
				for k := range c.items {
					delete(c.items, k)
					n++
					if n >= c.maxItems/2 {
						break
					}
				}
			}
		}
		c.items[key] = cacheEntry{value: val, expiresAt: time.Now().Add(ttl)}
	}
	call.val = val
	call.err = err
	delete(c.inflight, key)
	close(call.done)
	c.mu.Unlock()

	return val, err
}

func (c *ttlCache) Clear() {
	c.mu.Lock()
	c.items = make(map[string]cacheEntry)
	c.mu.Unlock()
}
