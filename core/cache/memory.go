package cache

import (
	"container/heap"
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
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/internal/expiryheap"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

type memoryEntry struct {
	key        string
	data       []byte
	raw        any // non-nil for same-type zero-JSON fast path (immutable scalar, cloned []byte, or pure-value struct)
	expiresAt  time.Time
	heapIndex  int
	lruIndex   int
	heapSeq    uint64
	lastAccess atomic.Uint64
}

type lruMinHeap []*memoryEntry

func (h lruMinHeap) Len() int           { return len(h) }
func (h lruMinHeap) Less(i, j int) bool { return h[i].heapSeq < h[j].heapSeq }
func (h lruMinHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].lruIndex = i
	h[j].lruIndex = j
}
func (h *lruMinHeap) Push(x any) {
	e := x.(*memoryEntry)
	e.lruIndex = len(*h)
	*h = append(*h, e)
}
func (h *lruMinHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	e.lruIndex = -1
	*h = old[:n-1]
	return e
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
	mu        sync.RWMutex
	items     map[string]*memoryEntry
	cfg       config
	stopCh    chan struct{}
	stopOnce  sync.Once
	accessSeq atomic.Uint64
	lruHeap   lruMinHeap
	expiries  expiryheap.Heap[*memoryEntry]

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
	if mc.cfg.maxEntries > 0 {
		if mc.expiries.Len() == 0 {
			return
		}
		now := time.Now()
		mc.expiries.Drain(
			func(entry *memoryEntry) bool { return mc.checkExpiry(entry, now) },
			func(entry *memoryEntry) { mc.removeLocked(entry.key, entry) },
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
	if mc.cfg.maxEntries > 0 && entry != nil {
		mc.removeExpiryLocked(entry)
		if entry.lruIndex >= 0 {
			heap.Remove(&mc.lruHeap, entry.lruIndex)
		}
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

func (mc *MemoryCache) touchEntry(entry *memoryEntry) {
	seq := mc.accessSeq.Add(1)
	for {
		cur := entry.lastAccess.Load()
		if cur >= seq || entry.lastAccess.CompareAndSwap(cur, seq) {
			return
		}
	}
}

func (mc *MemoryCache) evictOneLRULocked() {
	for len(mc.lruHeap) > 0 {
		oldest := mc.lruHeap[0]
		actual := oldest.lastAccess.Load()
		if actual > oldest.heapSeq {
			oldest.heapSeq = actual
			heap.Fix(&mc.lruHeap, 0)
			continue
		}
		mc.removeLocked(oldest.key, oldest)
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
	if mc.cfg.maxEntries > 0 {
		mc.touchEntry(entry)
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
		key:       k,
		data:      data,
		raw:       raw,
		heapIndex: -1,
		lruIndex:  -1,
	}
	if effectiveTTL > 0 {
		entry.expiresAt = time.Now().Add(effectiveTTL)
	}

	mc.mu.Lock()
	if mc.cfg.maxEntries > 0 {
		mc.insertLRULocked(k, entry)
	}
	mc.items[k] = entry
	mc.mu.Unlock()
	return nil
}

func (mc *MemoryCache) insertLRULocked(k string, entry *memoryEntry) {
	seq := mc.accessSeq.Add(1)
	entry.heapSeq = seq
	entry.lastAccess.Store(seq)
	if existing, ok := mc.items[k]; ok {
		if existing.lruIndex >= 0 {
			idx := existing.lruIndex
			mc.lruHeap[idx] = entry
			entry.lruIndex = idx
			existing.lruIndex = -1
			heap.Fix(&mc.lruHeap, idx)
		} else {
			heap.Push(&mc.lruHeap, entry)
		}
		mc.replaceExpiryLocked(existing, entry)
	} else {
		if len(mc.items) >= mc.cfg.maxEntries {
			mc.evictExpiredLocked()
			if len(mc.items) >= mc.cfg.maxEntries {
				mc.evictOneLRULocked()
			}
		}
		heap.Push(&mc.lruHeap, entry)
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
	jsonNumberType      = reflect.TypeFor[json.Number]()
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

func jsonTagSkipsDirectCopy(tag string) bool {
	_, opts, _ := strings.Cut(tag, ",")
	for opt := range strings.SplitSeq(opts, ",") {
		if opt == "string" || opt == "omitempty" || opt == "omitzero" {
			return true
		}
	}
	return false
}

func isPureStructField(f reflect.StructField) bool {
	if !f.IsExported() {
		return false
	}
	if tag := f.Tag.Get("json"); tag == "-" || jsonTagSkipsDirectCopy(tag) {
		return false
	}
	ft := f.Type
	switch ft.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return ft != jsonNumberType && !hasCustomCodec(ft)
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
	names := make(map[string]bool)
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous || !isPureStructField(f) || !claimJSONNames(names, f) {
			return false
		}
	}
	return true
}

// claimJSONNames reports whether no earlier field took f's Go name or JSON
// tag name. encoding/json drops fields that share a name.
func claimJSONNames(names map[string]bool, f reflect.StructField) bool {
	tagName, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if names[f.Name] || names[tagName] {
		return false
	}
	names[f.Name] = true
	if tagName != "" {
		names[tagName] = true
	}
	return true
}

func hasInvalidUTF8(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return !utf8.ValidString(v.String())
	case reflect.Struct:
		for i := range v.NumField() {
			if hasInvalidUTF8(v.Field(i)) {
				return true
			}
		}
	}
	return false
}

func storeDirectValue(value any) (any, bool) {
	switch v := value.(type) {
	case string:
		return v, utf8.ValidString(v)
	case bool,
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
	if t != nil && t.Kind() == reflect.Struct && isPureValueStruct(t) && !hasInvalidUTF8(reflect.ValueOf(value)) {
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
	if mc.cfg.maxEntries > 0 {
		mc.lruHeap = nil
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
