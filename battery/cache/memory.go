package cache

import (
	"container/list"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/internal/expiryheap"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

type memoryEntry struct {
	data      []byte
	expiresAt time.Time
	lru       *list.Element
	heapIndex int
}

func (e *memoryEntry) isExpired() bool {
	return !e.expiresAt.IsZero() && time.Now().After(e.expiresAt)
}

func (e *memoryEntry) Deadline() time.Time { return e.expiresAt }
func (e *memoryEntry) Slot() *int          { return &e.heapIndex }

// MemoryCache is an in-memory Cache implementation backed by a map with
// read-write mutex for thread safety.
type MemoryCache struct {
	mu       sync.RWMutex
	items    map[string]*memoryEntry
	cfg      config
	stopCh   chan struct{}
	stopOnce sync.Once
	lruList  *list.List
	expiries expiryheap.Heap[*memoryEntry]

	expiryChecks *int
}

// NewMemoryCache creates a new in-memory cache.
func NewMemoryCache(opts ...Option) *MemoryCache {
	cfg := applyOptions(opts...)
	if cfg.maxEntries <= 0 && cfg.defaultTTL <= 0 {
		slog.Default().Warn("cache: MemoryCache is both unbounded (no WithMaxEntries) and never-expiring (no WithDefaultTTL): entries are retained forever, so request-derived keys will grow memory without limit",
			"fix", "set WithDefaultTTL for a finite lifetime, WithMaxEntries for an LRU bound, or both")
	}
	mc := &MemoryCache{
		items:  make(map[string]*memoryEntry),
		cfg:    cfg,
		stopCh: make(chan struct{}),
	}
	if cfg.maxEntries > 0 {
		mc.lruList = list.New()
	}
	if cfg.cleanupInterval > 0 {
		go mc.cleanupLoop()
	}
	return mc
}

// Close stops the background cleanup goroutine.
func (mc *MemoryCache) Close() {
	mc.stopOnce.Do(func() {
		close(mc.stopCh)
	})
}

func (mc *MemoryCache) cleanupLoop() {
	ticker := time.NewTicker(mc.cfg.cleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-mc.stopCh:
			return
		case <-ticker.C:
			mc.evictExpired()
		}
	}
}

func (mc *MemoryCache) evictExpired() {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	mc.evictExpiredLocked()
}

func (mc *MemoryCache) evictExpiredLocked() {
	if mc.lruList != nil {
		if mc.expiries.Len() == 0 {
			return
		}
		now := time.Now()
		mc.expiries.Drain(
			func(entry *memoryEntry) bool { return mc.checkExpiry(entry, now) },
			func(entry *memoryEntry) { mc.removeLocked(entry.lru.Value.(string), entry) },
		)
		return
	}

	now := time.Now()
	for k, v := range mc.items {
		if mc.checkExpiry(v, now) {
			mc.removeLocked(k, v)
		}
	}
}

func (mc *MemoryCache) checkExpiry(entry *memoryEntry, now time.Time) bool {
	if mc.expiryChecks != nil {
		(*mc.expiryChecks)++
	}
	return !entry.expiresAt.IsZero() && now.After(entry.expiresAt)
}

// Len reports the number of live entries currently held.
func (mc *MemoryCache) Len() int {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	now := time.Now()
	live := 0
	for _, entry := range mc.items {
		if entry.expiresAt.IsZero() || !now.After(entry.expiresAt) {
			live++
		}
	}
	return live
}

func (mc *MemoryCache) removeLocked(key string, entry *memoryEntry) {
	delete(mc.items, key)
	if mc.lruList != nil && entry != nil && entry.lru != nil {
		mc.removeExpiryLocked(entry)
		mc.lruList.Remove(entry.lru)
		entry.lru = nil
	}
}

func (mc *MemoryCache) removeExpiryLocked(entry *memoryEntry) {
	mc.expiries.Remove(entry)
}

func (mc *MemoryCache) replaceExpiryLocked(old, entry *memoryEntry) {
	if old.heapIndex >= 0 && !entry.expiresAt.IsZero() {
		mc.expiries.Replace(old, entry)
	} else {
		mc.removeExpiryLocked(old)
	}
}

func (mc *MemoryCache) touchLocked(entry *memoryEntry) {
	if mc.lruList != nil && entry.lru != nil {
		mc.lruList.MoveToFront(entry.lru)
	}
}

// Get retrieves a value from the cache and deserializes it into dest.
func (mc *MemoryCache) Get(_ context.Context, key string, dest any) error {
	k := mc.prefixedKey(key)

	if mc.lruList != nil {
		mc.mu.Lock()
		entry, ok := mc.items[k]
		if !ok || entry.isExpired() {
			if ok {
				mc.removeLocked(k, entry)
			}
			mc.mu.Unlock()
			return ErrCacheMiss
		}
		mc.touchLocked(entry)
		data := entry.data
		mc.mu.Unlock()
		return jsonexact.Unmarshal(data, dest)
	}

	mc.mu.RLock()
	entry, ok := mc.items[k]
	mc.mu.RUnlock()

	if !ok || entry.isExpired() {
		if ok && entry.isExpired() {
			mc.mu.Lock()
			if e, still := mc.items[k]; still && e.isExpired() {
				delete(mc.items, k)
			}
			mc.mu.Unlock()
		}
		return ErrCacheMiss
	}
	return jsonexact.Unmarshal(entry.data, dest)
}

// Set stores a value in the cache with the given TTL.
func (mc *MemoryCache) Set(_ context.Context, key string, value any, ttl time.Duration) error {
	k := mc.prefixedKey(key)
	effectiveTTL := mc.cfg.ttlFor(ttl)

	if effectiveTTL < 0 {
		mc.mu.Lock()
		if existing, ok := mc.items[k]; ok {
			mc.removeLocked(k, existing)
		}
		mc.mu.Unlock()
		return nil
	}

	data, err := json.Marshal(value)
	if err != nil {
		return err
	}

	entry := &memoryEntry{
		data:      data,
		heapIndex: -1,
	}
	if effectiveTTL > 0 {
		entry.expiresAt = time.Now().Add(effectiveTTL)
	}

	mc.mu.Lock()
	if mc.lruList != nil {
		if existing, ok := mc.items[k]; ok {
			entry.lru = existing.lru
			existing.lru = nil
			if entry.lru != nil {
				mc.lruList.MoveToFront(entry.lru)
			} else {
				entry.lru = mc.lruList.PushFront(k)
			}
			mc.replaceExpiryLocked(existing, entry)
		} else {
			if len(mc.items) >= mc.cfg.maxEntries {
				mc.evictExpiredLocked()
				if len(mc.items) >= mc.cfg.maxEntries {
					if oldest := mc.lruList.Back(); oldest != nil {
						key := oldest.Value.(string)
						mc.removeLocked(key, mc.items[key])
					}
				}
			}
			entry.lru = mc.lruList.PushFront(k)
		}
		if !entry.expiresAt.IsZero() && entry.heapIndex < 0 {
			mc.expiries.Push(entry)
		}
	}
	mc.items[k] = entry
	mc.mu.Unlock()
	return nil
}

// Delete removes a key from the cache.
func (mc *MemoryCache) Delete(_ context.Context, key string) error {
	k := mc.prefixedKey(key)
	mc.mu.Lock()
	mc.removeLocked(k, mc.items[k])
	mc.mu.Unlock()
	return nil
}

// Exists checks whether a key exists and has not expired.
func (mc *MemoryCache) Exists(_ context.Context, key string) (bool, error) {
	k := mc.prefixedKey(key)
	mc.mu.RLock()
	entry, ok := mc.items[k]
	mc.mu.RUnlock()

	if !ok {
		return false, nil
	}
	if entry.isExpired() {
		mc.mu.Lock()
		if e, still := mc.items[k]; still && e.isExpired() {
			mc.removeLocked(k, e)
		}
		mc.mu.Unlock()
		return false, nil
	}
	return true, nil
}

// Clear removes all entries from the cache.
func (mc *MemoryCache) Clear(_ context.Context) error {
	mc.mu.Lock()
	mc.items = make(map[string]*memoryEntry)
	if mc.lruList != nil {
		mc.lruList.Init()
		mc.expiries.Reset()
	}
	mc.mu.Unlock()
	return nil
}

func (mc *MemoryCache) prefixedKey(key string) string {
	if mc.cfg.prefix == "" {
		return key
	}
	return mc.cfg.prefix + ":" + key
}

// CheckDeployShape warns on replicas: each holds its own entries, and a
// Delete clears the key on one replica only.
func (mc *MemoryCache) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	if !shape.Replicated() {
		return nil
	}
	return []deploy.Finding{{
		Problem: "MemoryCache keeps entries per replica, so a Delete or a new Set reaches one replica and the others serve the old value until it expires.",
		Fix:     "Use cache.NewRedisCache, or keep TTLs short enough that a stale value is acceptable.",
	}}
}
