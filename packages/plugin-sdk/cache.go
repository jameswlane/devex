package sdk

import (
	"sync"
	"sync/atomic"
	"time"
)

// CacheEntry represents a cached item with expiration
type CacheEntry struct {
	Value     interface{}
	ExpiresAt time.Time
}

// MemoryCache implements an in-memory cache with TTL support
type MemoryCache struct {
	mu          sync.RWMutex
	items       map[string]CacheEntry
	ttl         time.Duration
	stopCleanup chan struct{}
	closed      int32     // atomic bool: 0 = open, 1 = closed
	closeOnce   sync.Once // Ensures cleanup happens only once
}

// NewMemoryCache creates a new memory cache with the specified TTL
func NewMemoryCache(ttl time.Duration) *MemoryCache {
	cache := &MemoryCache{
		items:       make(map[string]CacheEntry),
		ttl:         ttl,
		stopCleanup: make(chan struct{}),
		closed:      0, // 0 = open, 1 = closed
	}

	// Start cleanup goroutine
	go cache.cleanupExpired()

	return cache
}

// Get retrieves a value from the cache
func (c *MemoryCache) Get(key string) (interface{}, bool) {
	// Fast atomic check for closed state without lock
	if atomic.LoadInt32(&c.closed) == 1 {
		return nil, false
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	entry, exists := c.items[key]
	if !exists {
		return nil, false
	}

	// Check if expired
	if time.Now().After(entry.ExpiresAt) {
		return nil, false
	}

	return entry.Value, true
}

// Set stores a value in the cache with the configured TTL
func (c *MemoryCache) Set(key string, value interface{}) {
	// Fast atomic check for closed state without lock
	if atomic.LoadInt32(&c.closed) == 1 {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.items[key] = CacheEntry{
		Value:     value,
		ExpiresAt: time.Now().Add(c.ttl),
	}
}

// cleanupExpired periodically removes expired entries
func (c *MemoryCache) cleanupExpired() {
	ticker := time.NewTicker(c.ttl / 2)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// Fast atomic check for closed state without lock
			if atomic.LoadInt32(&c.closed) == 1 {
				return
			}

			// Collect expired keys first with read lock to minimize contention
			expiredKeys := make([]string, 0)
			c.mu.RLock()
			now := time.Now()
			for key, entry := range c.items {
				if now.After(entry.ExpiresAt) {
					expiredKeys = append(expiredKeys, key)
				}
			}
			c.mu.RUnlock()

			// Batch delete expired keys with write lock
			if len(expiredKeys) > 0 {
				c.mu.Lock()
				for _, key := range expiredKeys {
					delete(c.items, key)
				}
				c.mu.Unlock()
			}
		case <-c.stopCleanup:
			return
		}
	}
}

// Close stops the cleanup goroutine and marks the cache as closed
func (c *MemoryCache) Close() {
	c.closeOnce.Do(func() {
		// Atomically mark as closed first to prevent new operations
		atomic.StoreInt32(&c.closed, 1)
		close(c.stopCleanup)
	})
}
