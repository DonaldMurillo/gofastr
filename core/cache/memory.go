package cache

import (
	"container/list"
	"context"
	"encoding"
	"encoding/json"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/internal/expiryheap"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

type memoryEntry struct {
	data      []byte
	raw       any // non-nil for same-type zero-JSON fast path (immutable scalar, cloned []byte, or pure-value struct)
	expiresAt time.Time
	lru       *list.Element
	heapIndex int
	accessed  atomic.Bool
}

func (e *memoryEntry) isExpired() bool {
	return e.expiredAt(time.Now())
}

func (e *memoryEntry) expiredAt(now time.Time) bool {
	return !e.expiresAt.IsZero() && !now.Before(e.expiresAt)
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
	if cfg.maxEntries <= 0 && cfg.defaultTTL == 0 {
		slog.Default().Warn("cache: MemoryCache has no entry cap or default expiration. Request-derived keys can grow memory without limit.",
			"fix", "set WithTTL for a finite lifetime, WithMaxEntries for an LRU bound, or both")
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
	return entry.expiredAt(now)
}

// Len reports the number of live entries currently held.
func (mc *MemoryCache) Len() int {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	now := time.Now()
	live := 0
	for _, entry := range mc.items {
		if !entry.expiredAt(now) {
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

func (mc *MemoryCache) evictOneLRULocked() {
	for oldest := mc.lruList.Back(); oldest != nil; oldest = mc.lruList.Back() {
		key := oldest.Value.(string)
		entry := mc.items[key]
		if entry != nil && entry.accessed.Swap(false) {
			mc.lruList.MoveToFront(oldest)
			continue
		}
		mc.removeLocked(key, entry)
		return
	}
}

// Get retrieves a value from the cache and deserializes it into dest.
func (mc *MemoryCache) Get(_ context.Context, key string, dest any) error {
	k := mc.prefixedKey(key)

	mc.mu.RLock()
	entry, ok := mc.items[k]
	if !ok {
		mc.mu.RUnlock()
		return ErrCacheMiss
	}
	if entry.isExpired() {
		mc.mu.RUnlock()
		mc.mu.Lock()
		if e, still := mc.items[k]; still && e.isExpired() {
			mc.removeLocked(k, e)
		}
		mc.mu.Unlock()
		return ErrCacheMiss
	}
	if mc.lruList != nil && !entry.accessed.Load() {
		entry.accessed.Store(true)
	}
	raw, data := entry.raw, entry.data
	mc.mu.RUnlock()

	if raw != nil {
		if copySameType(raw, dest) {
			return nil
		}
		// Fallback when dest has a different type (e.g. *any or *float64).
		var err error
		data, err = json.Marshal(raw)
		if err != nil {
			return err
		}
	}
	return jsonexact.Unmarshal(data, dest)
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

	var raw any
	var data []byte
	if fast, ok := storeDirectValue(value); ok {
		raw = fast
	} else {
		var err error
		data, err = json.Marshal(value)
		if err != nil {
			return err
		}
	}

	entry := &memoryEntry{
		data:      data,
		raw:       raw,
		heapIndex: -1,
	}
	if effectiveTTL > 0 {
		entry.expiresAt = time.Now().Add(effectiveTTL)
	}

	mc.mu.Lock()
	if mc.lruList != nil {
		mc.insertLRULocked(k, entry)
	}
	mc.items[k] = entry
	mc.mu.Unlock()
	return nil
}

func (mc *MemoryCache) insertLRULocked(k string, entry *memoryEntry) {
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
				mc.evictOneLRULocked()
			}
		}
		entry.lru = mc.lruList.PushFront(k)
	}
	if !entry.expiresAt.IsZero() && entry.heapIndex < 0 {
		mc.expiries.Push(entry)
	}
}

var (
	jsonMarshalerType   = reflect.TypeFor[json.Marshaler]()
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	pureValueTypeCache  sync.Map // reflect.Type -> bool (pure JSON-identical value struct with no float/pointer/slice/map/any)
)

func isPureValueStruct(t reflect.Type) bool {
	if v, ok := pureValueTypeCache.Load(t); ok {
		return v.(bool)
	}
	ok := computePureValueStruct(t)
	pureValueTypeCache.Store(t, ok)
	return ok
}

func hasCustomCodec(t reflect.Type) bool {
	pt := reflect.PointerTo(t)
	return t.Implements(jsonMarshalerType) || t.Implements(textMarshalerType) ||
		pt.Implements(jsonMarshalerType) || pt.Implements(jsonUnmarshalerType) ||
		pt.Implements(textMarshalerType) || pt.Implements(textUnmarshalerType)
}

func isPureStructField(f reflect.StructField) bool {
	if !f.IsExported() {
		return false
	}
	if tag := f.Tag.Get("json"); tag == "-" || strings.Contains(tag, ",string") {
		return false
	}
	ft := f.Type
	switch ft.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return !hasCustomCodec(ft)
	case reflect.Struct:
		return isPureValueStruct(ft)
	default:
		return false
	}
}

func computePureValueStruct(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || hasCustomCodec(t) {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous || !isPureStructField(f) {
			return false
		}
	}
	return true
}

func storeDirectValue(value any) (any, bool) {
	switch v := value.(type) {
	case string, bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return v, true
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case float32:
		f := float64(v)
		return v, !math.IsNaN(f) && !math.IsInf(f, 0)
	case []byte:
		return slices.Clone(v), true
	case nil:
		return nil, false
	}
	t := reflect.TypeOf(value)
	if t != nil && t.Kind() == reflect.Struct && isPureValueStruct(t) {
		return value, true
	}
	return nil, false
}

func copyVal[T any](v T, dest any) bool {
	d, ok := dest.(*T)
	if !ok || d == nil {
		return false
	}
	*d = v
	return true
}

func copySameType(raw, dest any) bool {
	switch v := raw.(type) {
	case string:
		return copyVal(v, dest)
	case bool:
		return copyVal(v, dest)
	case int:
		return copyVal(v, dest)
	case int64:
		return copyVal(v, dest)
	case float64:
		return copyVal(v, dest)
	case []byte:
		d, ok := dest.(*[]byte)
		if !ok || d == nil {
			return false
		}
		*d = slices.Clone(v)
		return true
	}
	return copySameTypeReflect(raw, dest)
}

func copySameTypeReflect(raw, dest any) bool {
	dv := reflect.ValueOf(dest)
	if dv.Kind() != reflect.Pointer || dv.IsNil() {
		return false
	}
	rv := reflect.ValueOf(raw)
	if dv.Elem().Type() != rv.Type() {
		return false
	}
	dv.Elem().Set(rv)
	return true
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
