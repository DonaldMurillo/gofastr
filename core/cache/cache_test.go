package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestMemoryCacheSetGetRoundTrip(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	type user struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}
	original := user{Name: "Alice", Age: 30}
	mustNoErr(t, c.Set(ctx, "user:1", original, 0))
	var got user
	mustNoErr(t, c.Get(ctx, "user:1", &got))
	mustLogIf(t, got != original, "got %v, want %v", got, original)
}

func TestMemoryCacheExpiration(t *testing.T) {
	c, ctx := newMemCache(t, WithCleanupInterval(10*time.Millisecond)), context.Background()
	mustNoErr(t, c.Set(ctx, "short", "value", 50*time.Millisecond))
	var got string
	mustNoErr(t, c.Get(ctx, "short", &got))
	mustLogIf(t, got != "value", "got %q, want %q", got, "value")
	time.Sleep(100 * time.Millisecond)
	mustLogIf(t, c.Get(ctx, "short", &got) != ErrCacheMiss, "expected ErrCacheMiss after expiry")
}

func TestMemoryCacheDelete(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	mustNoErr(t, c.Set(ctx, "delkey", "val", 0))
	mustNoErr(t, c.Delete(ctx, "delkey"))
	var got string
	mustLogIf(t, c.Get(ctx, "delkey", &got) != ErrCacheMiss, "expected ErrCacheMiss after delete")
}

func TestMemoryCacheClear(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	for i, k := range []string{"a", "b", "c"} {
		_ = c.Set(ctx, k, i+1, 0)
	}
	mustNoErr(t, c.Clear(ctx))
	for _, key := range []string{"a", "b", "c"} {
		var got int
		err := c.Get(ctx, key, &got)
		mustLogIf(t, err != ErrCacheMiss, "expected ErrCacheMiss for key %q after clear, got %v", key, err)
	}
}

func TestMemoryCacheConcurrentAccess(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	const goroutines, iterations = 100, 50
	var wg sync.WaitGroup
	wg.Add(goroutines * 3)
	for i := range goroutines {
		go func(id int) {
			defer wg.Done()
			for range iterations {
				_ = c.Set(ctx, "key", id, 0)
			}
		}(i)
		go func() {
			defer wg.Done()
			for range iterations {
				var v int
				_ = c.Get(ctx, "key", &v)
			}
		}()
		go func() {
			defer wg.Done()
			for range iterations {
				_ = c.Delete(ctx, "key")
			}
		}()
	}
	wg.Wait()

	mustNoErr(t, c.Set(ctx, "final", "v", 0))
	var got string
	err := c.Get(ctx, "final", &got)
	mustLogIf(t, err != nil || got != "v", "Get after storm = (%q, %v), want v", got, err)
	mustNoErr(t, c.Delete(ctx, "final"))
	err = c.Get(ctx, "final", &got)
	mustLogIf(t, err != ErrCacheMiss, "Get after Delete = %v, want ErrCacheMiss", err)
}

func TestMemoryCacheMissReturnsError(t *testing.T) {
	c := newMemCache(t)
	var got string
	err := c.Get(context.Background(), "nonexistent", &got)
	mustLogIf(t, err != ErrCacheMiss, "expected ErrCacheMiss, got %v", err)
}

func TestMemoryCacheExists(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	ok, err := c.Exists(ctx, "exists-key")
	mustNoErr(t, err)
	mustLogIf(t, ok, "expected Exists=false for missing key")
	_ = c.Set(ctx, "exists-key", "val", 0)
	ok, err = c.Exists(ctx, "exists-key")
	mustNoErr(t, err)
	mustLogIf(t, !ok, "expected Exists=true for existing key")
}

func TestMemoryCacheDefaultTTL(t *testing.T) {
	c, ctx := newMemCache(t, WithTTL(50*time.Millisecond)), context.Background()
	mustNoErr(t, c.Set(ctx, "ttlkey", "val", 0))
	var got string
	mustNoErr(t, c.Get(ctx, "ttlkey", &got))
	time.Sleep(100 * time.Millisecond)
	err := c.Get(ctx, "ttlkey", &got)
	mustLogIf(t, err != ErrCacheMiss, "expected ErrCacheMiss after default TTL expired, got %v", err)
}

func TestMemoryCacheWithPrefix(t *testing.T) {
	c, ctx := newMemCache(t, WithPrefix("myapp")), context.Background()
	_ = c.Set(ctx, "key", "val", 0)
	var got string
	mustNoErr(t, c.Get(ctx, "key", &got))
	mustLogIf(t, got != "val", "got %q, want %q", got, "val")
}

func TestMemoryCacheBoundedEvicts(t *testing.T) {
	const cap = 100
	c, ctx := newMemCache(t, WithMaxEntries(cap)), context.Background()
	for i := range cap * 10 {
		mustNoErr(t, c.Set(ctx, "k:"+strconv.Itoa(i), i, 0))
	}
	mustIf(t, c.Len() > cap, "cache exceeded cap: have %d, want <= %d", c.Len(), cap)
}

func TestMemoryCacheLRUKeepsRecent(t *testing.T) {
	const cap = 3
	c, ctx := newMemCache(t, WithMaxEntries(cap)), context.Background()
	_ = c.Set(ctx, "a", 1, 0)
	_ = c.Set(ctx, "b", 2, 0)
	_ = c.Set(ctx, "c", 3, 0)

	var v int
	mustNoErr(t, c.Get(ctx, "a", &v))
	_ = c.Set(ctx, "d", 4, 0)
	mustIf(t, c.Len() > cap, "cache exceeded cap after insert: %d > %d", c.Len(), cap)
	mustLogIf(t, c.Get(ctx, "a", &v) != nil, "expected 'a' to survive")
	mustLogIf(t, c.Get(ctx, "b", &v) != ErrCacheMiss, "expected 'b' to be evicted as LRU")
	mustLogIf(t, c.Get(ctx, "d", &v) != nil, "expected 'd' to be present")
}

func TestMemoryCacheReclaimsExpiredBeforeEvictingLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := NewMemoryCache(WithMaxEntries(2), WithCleanupInterval(0))
		defer c.Close()

		mustNoErr(t, c.Set(ctx, "live", 1, time.Hour))
		mustNoErr(t, c.Set(ctx, "brief", 2, time.Second))
		time.Sleep(2 * time.Second)
		mustIf(t, c.Len() != 1, "Len before insertion = %d, want 1", c.Len())

		mustNoErr(t, c.Set(ctx, "new", 3, time.Hour))
		for key, want := range map[string]int{"live": 1, "new": 3} {
			var got int
			err := c.Get(ctx, key, &got)
			mustLogIf(t, err != nil || got != want, "Get(%q) = (%d, %v), want (%d, nil)", key, got, err, want)
		}
		mustLogIf(t, c.Len() != 2, "Len after insertion = %d, want 2", c.Len())
	})
}

func TestMemoryCacheUnboundedByDefault(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	for i := range 5000 {
		_ = c.Set(ctx, "k:"+strconv.Itoa(i), i, 0)
	}
	mustIf(t, c.Len() != 5000, "default cache should be unbounded: have %d, want 5000", c.Len())
}

func TestMemoryCacheRetentionWarning(t *testing.T) {
	buf := captureSlog(t)
	for _, ttl := range []time.Duration{0, time.Minute, -time.Second} {
		for _, cap := range []int{0, 10} {
			buf.Reset()
			NewMemoryCache(WithTTL(ttl), WithMaxEntries(cap)).Close()
			want := ttl == 0 && cap == 0
			out := buf.String()
			mustLogIf(t, strings.Contains(out, "WithTTL") != want || strings.Contains(out, "level=WARN") != want,
				"ttl=%v max=%d warning=%q, want warning=%t", ttl, cap, out, want)
		}
	}
}

func TestCacheOmittedJSONFieldsLeaveDest(t *testing.T) {
	type omitemptyCount struct {
		Count int `json:"count,omitempty"`
	}
	type omitzeroCount struct {
		Count int `json:"count,omitzero"`
	}
	ctx := context.Background()
	backends := map[string]Cache{
		"memory":         newMemCache(t, WithCleanupInterval(0)),
		"memory-bounded": newMemCache(t, WithMaxEntries(10), WithCleanupInterval(0)),
		"redis":          NewRedisCache(newGoRedisLikeClient()),
	}
	for name, c := range backends {
		t.Run(name, func(t *testing.T) {
			mustNoErr(t, c.Set(ctx, "omit", omitemptyCount{}, time.Minute))
			got := omitemptyCount{Count: 10}
			mustNoErr(t, c.Get(ctx, "omit", &got))
			mustIf(t, got.Count != 10, "omitempty Get overwrote dest Count=%d", got.Count)

			mustNoErr(t, c.Set(ctx, "omitzero", omitzeroCount{}, time.Minute))
			zeroGot := omitzeroCount{Count: 10}
			mustNoErr(t, c.Get(ctx, "omitzero", &zeroGot))
			mustIf(t, zeroGot.Count != 10, "omitzero Get overwrote dest Count=%d", zeroGot.Count)

			gos := omitemptyCount{Count: 10}
			mustNoErr(t, GetOrSet(ctx, c, "gos", time.Minute, &gos, func(context.Context) (any, error) {
				return omitemptyCount{}, nil
			}))
			mustIf(t, gos.Count != 10, "GetOrSet omitempty overwrote dest Count=%d", gos.Count)
		})
	}
}

func TestCacheKeepsLargeIntegersExactUnderInterface(t *testing.T) {
	const big = int64(1)<<53 + 1 // 9007199254740993
	ctx := context.Background()
	backends := map[string]Cache{
		"memory":         newMemCache(t, WithCleanupInterval(0)),
		"memory-bounded": newMemCache(t, WithCleanupInterval(0), WithMaxEntries(10)),
		"redis":          NewRedisCache(newGoRedisLikeClient()),
	}
	for name, c := range backends {
		t.Run(name, func(t *testing.T) {
			mustNoErr(t, c.Set(ctx, "m", map[string]any{"id": big, "n": 1.5}, time.Minute))
			var m map[string]any
			mustNoErr(t, c.Get(ctx, "m", &m))
			got, _ := json.Marshal(m["id"])
			mustLogIf(t, string(got) != "9007199254740993", "map[string]any id = %s, want 9007199254740993", got)
			f, ok := m["n"].(float64)
			mustLogIf(t, !ok || f != 1.5, "float64 exact number changed: %T %v", m["n"], m["n"])

			var a any
			mustNoErr(t, c.Get(ctx, "m", &a))
			got, _ = json.Marshal(a)
			mustLogIf(t, string(got) != `{"id":9007199254740993,"n":1.5}`, "*any = %s", got)

			var g map[string]any
			mustNoErr(t, GetOrSet(ctx, c, "g", time.Minute, &g, func(context.Context) (any, error) {
				return map[string]any{"id": big}, nil
			}))
			got, _ = json.Marshal(g["id"])
			mustLogIf(t, string(got) != "9007199254740993", "GetOrSet id = %s, want 9007199254740993", got)
		})
	}
}

func TestCacheNumberTypeBoundaryIsMagnitude(t *testing.T) {
	ctx := context.Background()
	c := newMemCache(t, WithCleanupInterval(0))
	in := map[string]any{"e20": 1e20, "nano": int64(1_700_000_000_000_000_000), "below": int64(1)<<53 - 1, "neg": -1e20}
	mustNoErr(t, c.Set(ctx, "b", in, time.Minute))
	var m map[string]any
	mustNoErr(t, c.Get(ctx, "b", &m))
	for _, k := range []string{"e20", "nano", "neg"} {
		_, ok := m[k].(json.Number)
		mustLogIf(t, !ok, "%s = %T %v, want json.Number (|v| >= 2^53)", k, m[k], m[k])
	}
	f, ok := m["below"].(float64)
	mustLogIf(t, !ok || f != float64(int64(1)<<53-1), "below = %T %v, want float64 2^53-1", m["below"], m["below"])
}

func TestCacheNegativeTTLIgnoresDiscardedValue(t *testing.T) {
	for name, c := range map[string]Cache{"memory": newMemCache(t), "redis": NewRedisCache(newGoRedisLikeClient())} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			mustNoErr(t, c.Set(ctx, "key", "original", time.Hour))
			mustNoErr(t, c.Set(ctx, "key", make(chan int), -time.Second))
			ok, err := c.Exists(ctx, "key")
			mustIf(t, err != nil || ok, "Exists = %t, %v; want false, nil", ok, err)
		})
	}
}

func TestMemoryCacheLenExcludesExpiredEntries(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	mustNoErr(t, c.Set(ctx, "live", 1, time.Hour))
	mustNoErr(t, c.Set(ctx, "expired", 2, time.Hour))
	c.mu.Lock()
	c.items["expired"].expiresAt = time.Now().Add(-time.Second)
	c.mu.Unlock()
	mustIf(t, c.Len() != 1, "Len = %d; want 1", c.Len())
}

func TestMemoryCacheExpiresAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewMemoryCache(WithMaxEntries(2), WithCleanupInterval(0))
		defer c.Close()
		ctx := t.Context()
		mustNoErr(t, c.Set(ctx, "live", "live", 0))
		mustNoErr(t, c.Set(ctx, "expired", "expired", time.Second))
		time.Sleep(time.Second)
		mustLogIf(t, c.Len() != 1, "Len at deadline = %d, want 1", c.Len())
		mustNoErr(t, c.Set(ctx, "new", "new", time.Second))
		ok, err := c.Exists(ctx, "live")
		mustLogIf(t, err != nil || !ok, "live entry evicted at expiry boundary: Exists = %t, %v", ok, err)
		time.Sleep(time.Second)
		var got string
		err = c.Get(ctx, "new", &got)
		mustLogIf(t, err != ErrCacheMiss, "Get at deadline = %q, %v, want ErrCacheMiss", got, err)
	})
}

func TestMemoryCacheSetAtCapacityBoundsExpiryChecks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expired int
		inserts int
	}{
		{name: "live", inserts: 8},
		{name: "with-expired", expired: 3, inserts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) { checkSetAtCapacityExpiryBudget(t, tc.expired, tc.inserts) })
	}
}

func checkSetAtCapacityExpiryBudget(t *testing.T, expired, inserts int) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const capacity = 10_000
		c := NewMemoryCache(WithMaxEntries(capacity), WithTTL(time.Hour), WithCleanupInterval(0))
		defer c.Close()
		for i := range capacity {
			ttl := time.Duration(0)
			if i >= capacity-expired {
				ttl = time.Second
			}
			mustNoErr(t, c.Set(t.Context(), strconv.Itoa(i), i, ttl))
		}
		time.Sleep(2 * time.Second)
		checks := 0
		c.expiryChecks = &checks
		for i := range inserts {
			mustNoErr(t, c.Set(t.Context(), strconv.Itoa(capacity+i), capacity+i, 0))
		}
		limit := expired + inserts
		mustIf(t, checks == 0 || checks > limit, "expiry checks for %d at-capacity Set calls = %d, want 1..%d", inserts, checks, limit)
	})
}

func TestMemoryCachePopsExpiredHeapEntriesAtCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := NewMemoryCache(WithMaxEntries(4), WithCleanupInterval(0))
		defer c.Close()

		for _, entry := range []struct {
			key string
			ttl time.Duration
		}{
			{"oldest", 0}, {"later-expiry", 2 * time.Second},
			{"long-lived", time.Hour}, {"first-expiry", time.Second},
		} {
			mustNoErr(t, c.Set(ctx, entry.key, entry.key, entry.ttl))
		}
		time.Sleep(3 * time.Second)
		mustNoErr(t, c.Set(ctx, "new", "new", time.Hour))

		for _, key := range []string{"oldest", "long-lived", "new"} {
			var got string
			err := c.Get(ctx, key, &got)
			mustLogIf(t, err != nil || got != key, "Get(%q) = (%q, %v), want (%q, nil)", key, got, err, key)
		}
		for _, key := range []string{"first-expiry", "later-expiry"} {
			_, found := c.items[key]
			mustLogIf(t, found, "expired key %q still stored after insertion", key)
		}
		mustLogIf(t, c.lruHeap.Len() != 3, "LRU length = %d, want 3", c.lruHeap.Len())
		checkExpiryHeap(t, c, 2)
	})
}

func TestMemoryCacheExpiryHeapTracksEntryChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := NewMemoryCache(WithMaxEntries(3), WithCleanupInterval(10*time.Second))
		defer c.Close()
		set := func(k string, d time.Duration) { mustNoErr(t, c.Set(ctx, k, k, d)) }

		set("a", time.Second)
		set("b", 2*time.Second)
		set("a", time.Hour)
		checkExpiryHeap(t, c, 2)
		set("a", time.Second)
		checkExpiryHeap(t, c, 2)
		set("b", 0)
		checkExpiryHeap(t, c, 1)
		set("b", time.Hour)
		checkExpiryHeap(t, c, 2)
		set("c", time.Hour)
		set("d", time.Hour)
		exists, err := c.Exists(ctx, "a")
		mustLogIf(t, err != nil || exists, "Exists after LRU eviction = (%v, %v), want (false, nil)", exists, err)
		checkExpiryHeap(t, c, 3)
		mustNoErr(t, c.Delete(ctx, "c"))
		checkExpiryHeap(t, c, 2)
		set("d", -time.Second)
		checkExpiryHeap(t, c, 1)

		checkExpiryHeapReadsAndSweep(t, ctx, c, set)
	})
}

func checkExpiryHeapReadsAndSweep(t *testing.T, ctx context.Context, c *MemoryCache, set func(string, time.Duration)) {
	t.Helper()
	set("get", time.Second)
	set("exists", time.Second)
	time.Sleep(2 * time.Second)
	var got string
	err := c.Get(ctx, "get", &got)
	mustLogIf(t, err != ErrCacheMiss, "Get expired key: %v, want ErrCacheMiss", err)
	checkExpiryHeap(t, c, 2)
	exists, err := c.Exists(ctx, "exists")
	mustLogIf(t, err != nil || exists, "Exists expired key = (%v, %v), want (false, nil)", exists, err)
	checkExpiryHeap(t, c, 1)

	set("sweep", time.Second)
	time.Sleep(10 * time.Second)
	synctest.Wait()
	checkExpiryHeap(t, c, 1)
	c.mu.RLock()
	_, found := c.items["sweep"]
	c.mu.RUnlock()
	mustLogIf(t, found, "periodic sweep did not remove expired key")

	mustNoErr(t, c.Clear(ctx))
	checkExpiryHeap(t, c, 0)
	set("b", time.Hour)
	checkExpiryHeap(t, c, 1)
}

func checkExpiryHeap(t *testing.T, c *MemoryCache, want int) {
	t.Helper()
	c.mu.RLock()
	defer c.mu.RUnlock()
	mustIf(t, c.expiries.Len() != want, "expiry heap length = %d, want %d", c.expiries.Len(), want)
	entries := c.expiries.Entries()
	for i, e := range entries {
		bad := e.heapIndex != i || e.lruIndex < 0 || c.items[e.key] != e || e.expiresAt.IsZero()
		mustIf(t, bad, "expiry heap entry %d is not indexed to the current TTL entry", i)
		mustLogIf(t, i > 0 && e.expiresAt.Before(entries[(i-1)/2].expiresAt), "expiry heap entry %d expires before its parent", i)
	}
}

func TestSetTTLRuleIsShared(t *testing.T) {
	for _, tc := range []struct{ def, ttl, want time.Duration }{
		{0, 0, 0},
		{time.Minute, 0, time.Minute},
		{time.Minute, 30 * time.Second, 30 * time.Second},
		{0, time.Hour, time.Hour},
		{time.Minute, -time.Second, -time.Second},
		{-time.Second, 0, -time.Second},
		{time.Minute, -1, -1},
	} {
		checkSharedTTLRule(t, tc.def, tc.ttl, tc.want)
	}
}

func checkSharedTTLRule(t *testing.T, def, ttl, want time.Duration) {
	t.Helper()
	ctx := context.Background()
	got := applyOptions(WithTTL(def)).ttlFor(ttl)
	mustLogIf(t, got != want, "ttlFor(default %v, ttl %v) = %v, want %v", def, ttl, got, want)
	mc := newMemCache(t, WithTTL(def), WithCleanupInterval(time.Hour))
	cl := newGoRedisLikeClient()
	for _, c := range []Cache{mc, NewRedisCache(cl, WithTTL(def))} {
		mustNoErr(t, c.Set(ctx, "k", 1, time.Hour))
		mustNoErr(t, c.Set(ctx, "k", 2, ttl))
	}
	mc.mu.Lock()
	e, stored := mc.items[mc.prefixedKey("k")]
	var memTTL time.Duration
	if stored && !e.expiresAt.IsZero() {
		memTTL = time.Until(e.expiresAt).Round(time.Second)
	}
	mc.mu.Unlock()
	_, redisStored := cl.vals["k"]
	redisTTL := cl.ttls[len(cl.ttls)-1]
	if want < 0 {
		mustLogIf(t, stored || redisStored, "default %v, ttl %v: memory=%v redis=%v; expired Set must drop key", def, ttl, stored, redisStored)
		return
	}
	mustLogIf(t, !stored || memTTL != want, "default %v, ttl %v: memory stored=%v ttl=%v, want %v", def, ttl, stored, memTTL, want)
	mustLogIf(t, !redisStored || redisTTL != want, "default %v, ttl %v: redis stored=%v ttl=%v, want %v", def, ttl, redisStored, redisTTL, want)
}

func BenchmarkMemoryCacheSetCapacity(b *testing.B) {
	for _, tc := range []struct {
		name                string
		entries, maxEntries int
		newKey              bool
	}{
		{"bounded-1000/new-key", 1_000, 1_000, true},
		{"bounded-100000/new-key", 100_000, 100_000, true},
		{"bounded-100000/existing-key", 100_000, 100_000, false},
		{"uncapped-100000/new-key", 100_000, 0, true},
		{"uncapped-100000/existing-key", 100_000, 0, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.Background()
			c := newMemCache(b, WithMaxEntries(tc.maxEntries), WithTTL(time.Hour), WithCleanupInterval(0))
			for i := range tc.entries {
				mustNoErr(b, c.Set(ctx, strconv.Itoa(i), i, 0))
			}
			keys := make([]string, b.N)
			for i := range keys {
				idx := i % tc.entries
				if tc.newKey {
					idx = tc.entries + i
				}
				keys[i] = strconv.Itoa(idx)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i, key := range keys {
				mustNoErr(b, c.Set(ctx, key, i, 0))
			}
			b.StopTimer()
		})
	}
}

func TestGetOrSetSingleLoaderInvocation(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	const goroutines = 200
	var calls atomic.Int32
	loader := func(context.Context) (any, error) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return "loaded-value", nil
	}
	var wg sync.WaitGroup
	errs, vals := make([]error, goroutines), make([]string, goroutines)
	for i := range goroutines {
		wg.Go(func() {
			var dest string
			errs[i] = GetOrSet(ctx, c, "hot-key", time.Minute, &dest, loader)
			vals[i] = dest
		})
	}
	wg.Wait()

	mustIf(t, calls.Load() != 1, "loader invoked %d times, want 1", calls.Load())
	for i := range goroutines {
		mustNoErrf(t, errs[i], "GetOrSet[%d] error: %v", i, errs[i])
		mustIf(t, vals[i] != "loaded-value", "GetOrSet[%d] = %q, want loaded-value", i, vals[i])
	}
}

func TestGetOrSetHitSkipsLoader(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	mustNoErr(t, c.Set(ctx, "warm", "cached", time.Minute))
	var called bool
	var dest string
	mustNoErr(t, GetOrSet(ctx, c, "warm", time.Minute, &dest, func(context.Context) (any, error) {
		called = true
		return "fresh", nil
	}))
	mustLogIf(t, called, "loader should not be called on cache hit")
	mustLogIf(t, dest != "cached", "got %q, want cached", dest)
}

func TestGetOrSetLoaderErrorNotCached(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	var dest string
	err := GetOrSet(ctx, c, "err-key", time.Minute, &dest, func(context.Context) (any, error) {
		return nil, fmt.Errorf("boom")
	})
	mustIf(t, err == nil, "expected loader error to propagate")
	ok, _ := c.Exists(ctx, "err-key")
	mustLogIf(t, ok, "loader error should not be cached")
}

// gateCache holds the fill's re-check (the second read of the key) until gate closes.
type gateCache struct {
	*MemoryCache
	reads atomic.Int32
	gate  chan struct{}
}

func (g *gateCache) wait() {
	if g.reads.Add(1) == 2 {
		<-g.gate
	}
}

func (g *gateCache) Get(ctx context.Context, key string, dest any) error {
	g.wait()
	return g.MemoryCache.Get(ctx, key, dest)
}

func (g *gateCache) Exists(ctx context.Context, key string) (bool, error) {
	g.wait()
	return g.MemoryCache.Exists(ctx, key)
}

func TestGetOrSetLeaderDestUntouched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := NewMemoryCache(WithMaxEntries(16))
		defer mc.Close()
		gc := &gateCache{MemoryCache: mc, gate: make(chan struct{})}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var v string
		err := GetOrSet(ctx, gc, "k", time.Minute, &v, func(context.Context) (any, error) { return "loaded", nil })
		mustIf(t, !errors.Is(err, context.DeadlineExceeded), "err = %v, want DeadlineExceeded", err)
		mustNoErr(t, mc.Set(context.Background(), "k", "other", time.Minute))
		close(gc.gate)
		synctest.Wait()
		mustIf(t, v != "", "fill wrote %q into dest whose caller had left", v)
	})
}

func TestGetOrSetAbandonedFillStoresNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := NewMemoryCache(WithMaxEntries(16))
		defer mc.Close()
		release := make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var v string
		err := GetOrSet(ctx, mc, "k", time.Minute, &v, func(context.Context) (any, error) {
			<-release
			return "old", nil
		})
		mustIf(t, !errors.Is(err, context.DeadlineExceeded), "err = %v, want DeadlineExceeded", err)
		mustNoErr(t, mc.Set(context.Background(), "k", "new", time.Minute))
		close(release)
		synctest.Wait()
		var got string
		err = mc.Get(context.Background(), "k", &got)
		mustIf(t, err != nil || got != "new", "after abandoned fill: %q, %v; want new", got, err)
	})
}

func TestGetOrSetValueCacheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var v string
		err := GetOrSet(ctx, newValueCache(), "k", time.Minute, &v, func(ctx context.Context) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		mustIf(t, !errors.Is(err, context.DeadlineExceeded), "err = %v, want DeadlineExceeded", err)
	})
}

func runGatedRecheck(t *testing.T, dest any, stored json.RawMessage) {
	t.Helper()
	mc := NewMemoryCache(WithMaxEntries(16))
	defer mc.Close()
	gc := &gateCache{MemoryCache: mc, gate: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- GetOrSet(context.Background(), gc, "k", time.Minute, dest, func(context.Context) (any, error) { return "loaded", nil })
	}()
	synctest.Wait()
	mustNoErr(t, mc.Set(context.Background(), "k", stored, time.Minute))
	close(gc.gate)
	mustNoErr(t, <-done)
}

func TestGetOrSetRecheckUsesDestType(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var raw json.RawMessage
		runGatedRecheck(t, &raw, json.RawMessage("1e400"))
		mustIf(t, string(raw) != "1e400", "GetOrSet = %q, want 1e400", raw)
	})
}

func TestGetOrSetValueCacheStalledLoader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		vc := newValueCache()
		release := make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var v string
		err := GetOrSet(ctx, vc, "k", time.Minute, &v, func(context.Context) (any, error) {
			<-release
			return "late", nil
		})
		mustIf(t, !errors.Is(err, context.DeadlineExceeded), "err = %v, want DeadlineExceeded", err)
		close(release)
		synctest.Wait()
		var got string
		err = vc.Get(context.Background(), "k", &got)
		mustIf(t, !errors.Is(err, ErrCacheMiss), "abandoned fill stored %q (err %v)", got, err)
	})
}

func TestGetOrSetRecheckInterfaceDest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var raw json.RawMessage
		var dst json.Unmarshaler = &raw
		runGatedRecheck(t, &dst, json.RawMessage(`{"n":1}`))
		mustIf(t, string(raw) != `{"n":1}`, "GetOrSet = %q, want stored object", raw)
	})
}

func recvErrTimeout(t *testing.T, ch <-chan error, d time.Duration, msg string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(d):
		t.Fatal(msg)
		return nil
	}
}

func TestGetOrSetCallerLeavesAtDeadline(t *testing.T) {
	mc := newMemCache(t, WithMaxEntries(16))
	release, linger := make(chan struct{}), make(chan struct{})
	defer close(release)
	fillGone := make(chan struct{}, 4)
	var hang atomic.Bool
	hang.Store(true)
	loader := func(ctx context.Context) (any, error) {
		if !hang.Load() {
			return "fresh", nil
		}
		select {
		case <-ctx.Done():
			fillGone <- struct{}{}
			<-linger
			return nil, ctx.Err()
		case <-release:
			return "late", nil
		}
	}

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			var v string
			errs <- GetOrSet(ctx, mc, "hot", time.Minute, &v, loader)
		}()
	}
	for range 2 {
		err := recvErrTimeout(t, errs, 3*time.Second, "a caller stayed in the fill past its deadline")
		mustIf(t, !errors.Is(err, context.DeadlineExceeded), "caller err = %v, want DeadlineExceeded", err)
	}
	select {
	case <-fillGone:
	case <-time.After(3 * time.Second):
		t.Fatal("the fill kept running with no caller left")
	}

	hang.Store(false)
	next := make(chan error, 1)
	var v string
	go func() { next <- GetOrSet(context.Background(), mc, "hot", time.Minute, &v, loader) }()
	err := recvErrTimeout(t, next, 3*time.Second, "the next caller joined the cancelled fill")
	mustIf(t, err != nil || v != "fresh", "next caller: v=%q err=%v, want fresh fill", v, err)
	close(linger)
}

func TestGetOrSetLoaderPanicIsAnError(t *testing.T) {
	logs := captureSlog(t)
	mc := newMemCache(t, WithMaxEntries(16))
	var v string
	err := GetOrSet(context.Background(), mc, "boom", time.Minute, &v, func(context.Context) (any, error) {
		panic("loader blew up")
	})
	mustIf(t, err == nil, "a panicking loader returned no error")
	mustLogIf(t, strings.Contains(err.Error(), "loader blew up"), "SECURITY: returned error leaked panic payload: %q", err.Error())
	mustLogIf(t, !strings.Contains(err.Error(), "(string)"), "returned error %q missing panic type '(string)'", err.Error())
	out := logs.String()
	mustLogIf(t, !strings.Contains(out, "loader blew up") || !strings.Contains(out, "panic_type=string"),
		"operator log missing scrubbed panic value or type:\n%s", out)
}

type scriptedCache struct {
	gets []error
	n    int
}

func (s *scriptedCache) Get(context.Context, string, any) error {
	if s.n >= len(s.gets) {
		return errors.New("scriptedCache: unexpected Get")
	}
	err := s.gets[s.n]
	s.n++
	return err
}
func (s *scriptedCache) Set(context.Context, string, any, time.Duration) error { return nil }
func (s *scriptedCache) Delete(context.Context, string) error                  { return nil }
func (s *scriptedCache) Exists(context.Context, string) (bool, error)          { return false, nil }
func (s *scriptedCache) Clear(context.Context) error                           { return nil }

func TestGetOrSetBackendErrorSkipsLoader(t *testing.T) {
	outage := errors.New("connection refused")
	for _, tc := range []struct {
		name string
		gets []error
	}{
		{"fast-path read fails", []error{outage, ErrCacheMiss}},
		{"miss then recheck fails", []error{ErrCacheMiss, outage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loads := 0
			var got string
			err := GetOrSet(context.Background(), &scriptedCache{gets: tc.gets}, "k", time.Minute, &got,
				func(context.Context) (any, error) { loads++; return "loaded", nil })
			mustIf(t, !errors.Is(err, outage), "GetOrSet err = %v, want outage", err)
			mustIf(t, loads != 0, "loader ran %d time(s) on backend error", loads)
		})
	}
}

type evictOnSetCache struct{ *MemoryCache }

func (c *evictOnSetCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	if err := c.MemoryCache.Set(ctx, key, value, ttl); err != nil {
		return err
	}
	return c.MemoryCache.Delete(ctx, key)
}

type evictedPayload struct {
	N  int64  `json:"n"`
	S  string `json:"s"`
	ID int64  `json:"id"`
}

func TestGetOrSetReturnsLoadedValueWhenEntryIsGone(t *testing.T) {
	want := evictedPayload{N: 7, S: "loaded", ID: 1<<62 + 1}
	ctx := context.Background()
	caches := map[string]struct {
		c   Cache
		ttl time.Duration
	}{
		"evicted": {&evictOnSetCache{newMemCache(t, WithCleanupInterval(0))}, time.Minute},
		"expired": {newMemCache(t, WithCleanupInterval(0)), time.Nanosecond},
	}
	for name, tc := range caches {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			var got evictedPayload
			mustNoErr(t, GetOrSet(ctx, tc.c, "k", tc.ttl, &got, func(context.Context) (any, error) {
				calls.Add(1)
				time.Sleep(time.Millisecond)
				return want, nil
			}))
			mustLogIf(t, got != want, "dest = %+v, want %+v", got, want)
			mustLogIf(t, calls.Load() != 1, "loader ran %d times, want 1", calls.Load())
		})
	}
	t.Run("waiters", func(t *testing.T) { checkEvictedWaiters(t, ctx, want) })
}

func checkEvictedWaiters(t *testing.T, ctx context.Context, want evictedPayload) {
	t.Helper()
	c := &evictOnSetCache{newMemCache(t, WithCleanupInterval(0))}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			<-start
			var got evictedPayload
			err := GetOrSet(ctx, c, "w", time.Minute, &got, func(context.Context) (any, error) {
				time.Sleep(20 * time.Millisecond)
				return want, nil
			})
			if err != nil {
				errs <- err
			} else if got != want {
				errs <- context.Canceled
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("waiter: %v", err)
	}
}

func TestGetOrSetValidatesDestinationBeforeFilling(t *testing.T) {
	c, ctx := newMemCache(t), context.Background()
	for _, dest := range []any{nil, (*int)(nil), 123} {
		err := GetOrSet(ctx, c, "key", 0, dest, func(context.Context) (any, error) {
			t.Error("loader called for invalid destination")
			return 42, nil
		})
		var invalid *json.InvalidUnmarshalError
		mustLogIf(t, !errors.As(err, &invalid), "GetOrSet(%T) = %v; want invalid destination", dest, err)
		exists, err := c.Exists(ctx, "key")
		mustIf(t, err != nil || exists, "Exists = %t, %v; invalid destination must not fill cache", exists, err)
	}
}

func TestGetOrSetHonorsCanceledContextOnMemoryHit(t *testing.T) {
	c := newMemCache(t)
	mustNoErr(t, c.Set(context.Background(), "key", 42, 0))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var dest int
	err := GetOrSet(ctx, c, "key", 0, &dest, nil)
	mustIf(t, !errors.Is(err, context.Canceled) || dest != 0, "GetOrSet = %d, %v; want unchanged dest and context.Canceled", dest, err)
}

func TestGetOrSetDoesNotJoinSeparateValueCacheInstances(t *testing.T) {
	cacheA, cacheB := newValueCache(), newValueCache()
	started, release := make(chan struct{}), make(chan struct{})
	doneA := make(chan error, 1)
	go func() {
		var got string
		doneA <- GetOrSet(context.Background(), cacheA, "shared", time.Minute, &got, func(context.Context) (any, error) {
			close(started)
			<-release
			return "a", nil
		})
	}()
	<-started

	type result struct {
		value string
		err   error
	}
	doneB := make(chan result, 1)
	go func() {
		var got string
		err := GetOrSet(context.Background(), cacheB, "shared", time.Minute, &got, func(context.Context) (any, error) { return "b", nil })
		doneB <- result{got, err}
	}()

	select {
	case got := <-doneB:
		close(release)
		mustIf(t, got.err != nil || got.value != "b", "independent value cache fill = (%q, %v), want (b, nil)", got.value, got.err)
	case <-time.After(2 * time.Second):
		close(release)
		<-doneA
		got := <-doneB
		mustNoErrf(t, got.err, "second cache joined another instance's fill: %v", got.err)
		t.Fatalf("second cache waited for a different cache's fill and got %q", got.value)
	}
	mustNoErr(t, <-doneA)
}

type redCtxCountingCache struct {
	Cache
	gets atomic.Int64
}

func (c *redCtxCountingCache) Get(ctx context.Context, key string, dest any) error {
	c.gets.Add(1)
	return c.Cache.Get(ctx, key, dest)
}

func waitForGets(t *testing.T, c *redCtxCountingCache, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for c.gets.Load() < want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	mustIf(t, c.gets.Load() < want, "setup broken: waiter never reached fast-path miss (gets=%d)", c.gets.Load())
	time.Sleep(100 * time.Millisecond)
}

func redCtxScene(t *testing.T, cancelLeader bool) (leaderErr, waiterErr error, waiterVal string, runs int32) {
	t.Helper()
	c := &redCtxCountingCache{Cache: newMemCache(t, WithMaxEntries(16))}
	started, release, canceledOkay := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var startOnce sync.Once
	var loaderRuns atomic.Int32
	loader := func(ctx context.Context) (any, error) {
		loaderRuns.Add(1)
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
			return "loaded", nil
		case <-ctx.Done():
			<-canceledOkay
			return nil, ctx.Err()
		}
	}

	leaderCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leaderDone, waiterDone := make(chan error, 1), make(chan error, 1)
	go func() {
		var v string
		leaderDone <- GetOrSet(leaderCtx, c, "hot", time.Minute, &v, loader)
	}()
	<-started
	go func() { waiterDone <- GetOrSet(context.Background(), c, "hot", time.Minute, &waiterVal, loader) }()
	waitForGets(t, c, 3)

	leaderGot := false
	if cancelLeader {
		cancel()
		select {
		case leaderErr = <-leaderDone:
			leaderGot = true
		case <-time.After(time.Second):
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(canceledOkay)
	close(release)

	waiterErr = recvErrTimeout(t, waiterDone, 5*time.Second, "setup broken: waiter GetOrSet did not return")
	if !leaderGot {
		leaderErr = recvErrTimeout(t, leaderDone, 5*time.Second, "setup broken: leader GetOrSet did not return")
	}
	return leaderErr, waiterErr, waiterVal, loaderRuns.Load()
}

func TestGetOrSetRedWaiterKeepsOwnCtx(t *testing.T) {
	leaderErr, waiterErr, waiterVal, runs := redCtxScene(t, true)
	mustIf(t, runs != 1, "setup broken: loader ran %d times, want 1", runs)
	mustLogIf(t, errors.Is(waiterErr, context.Canceled), "SECURITY: [cache-leader-ctx] waiter failed with context.Canceled although its own context is live")
	mustLogIf(t, waiterErr == nil && waiterVal != "loaded", "SECURITY: [cache-leader-ctx] waiter decoded %q, want loaded", waiterVal)
	_ = leaderErr

	cLeader, cWaiter, cVal, cRuns := redCtxScene(t, false)
	mustIf(t, cRuns != 1 || cLeader != nil || cWaiter != nil || cVal != "loaded",
		"no-cancel control: leader=%v waiter=%v val=%q runs=%d", cLeader, cWaiter, cVal, cRuns)
}

func TestRedisCache_BackendErrorNotMiss(t *testing.T) {
	for _, o := range []struct {
		name string
		err  error
	}{
		{"connection refused", errors.New("dial tcp 127.0.0.1:6379: connect: connection refused")},
		{"nil connection", errors.New("redis: nil connection")},
		{"timeout", context.DeadlineExceeded},
		{"auth rejected", errors.New("WRONGPASS invalid username-password pair")},
	} {
		t.Run(o.name, func(t *testing.T) {
			var got string
			err := NewRedisCache(&stubRedisClient{getErr: o.err}).Get(context.Background(), "revocation:token-7", &got)
			mustIf(t, err == nil, "backend outage did not surface as error")
			mustIf(t, errors.Is(err, ErrCacheMiss), "SECURITY: [cache] dead Redis reported as ErrCacheMiss (%v)", err)
		})
	}
}

func TestGetOrSet_BackendOutageNotMiss(t *testing.T) {
	var loads int
	var got string
	for _, outage := range []error{errors.New("connection refused"), errors.New("pool: redis: nil connection")} {
		err := GetOrSet(context.Background(), NewRedisCache(&stubRedisClient{getErr: outage}), "hot-key", time.Minute, &got,
			func(context.Context) (any, error) { loads++; return "loaded", nil })
		mustIf(t, !errors.Is(err, outage) || loads != 0, "GetOrSet error = %v, loads = %d, want original outage and no loads", err, loads)
		mustIf(t, errors.Is(err, ErrCacheMiss), "SECURITY: [cache] GetOrSet reported outage as ErrCacheMiss (%v, loads=%d)", err, loads)
	}
}

func TestRedisCache_PrefixNoKeyCollision(t *testing.T) {
	srv := &stubRedisClient{}
	tenantA := NewRedisCache(srv, WithPrefix("u:alice"))
	tenantB := NewRedisCache(srv, WithPrefix("u:alice:admin"))
	mustNoErr(t, tenantA.Set(context.Background(), "admin:x", "tenant-A-secret", time.Minute))
	var got string
	err := tenantB.Get(context.Background(), "x", &got)
	mustIf(t, err == nil || got == "tenant-A-secret", "SECURITY: [cache] prefixes alias: got %q err=%v", got, err)
}

func TestRedisCache_ClearScopedToPrefix(t *testing.T) {
	srv, ctx := &stubRedisClient{}, context.Background()
	tenantA, tenantB := NewRedisCache(srv, WithPrefix("appA")), NewRedisCache(srv, WithPrefix("appB"))
	mustNoErr(t, tenantA.Set(ctx, "session", "a-secret", time.Minute))
	mustNoErr(t, tenantB.Set(ctx, "cart", `{"sku":"X"}`, time.Minute))
	srv.kv["other-service:lock"] = "held"

	mustNoErr(t, tenantA.Clear(ctx))
	var a, b string
	mustIf(t, !errors.Is(tenantA.Get(ctx, "session", &a), ErrCacheMiss), "Clear left own entry")
	mustNoErrf(t, tenantB.Get(ctx, "cart", &b), "SECURITY: [cache] Clear destroyed tenantB entry: %v", tenantB.Get(ctx, "cart", &b))
	v, ok := srv.kv["other-service:lock"]
	mustIf(t, !ok || v != "held", "SECURITY: [cache] Clear destroyed foreign key (present=%v)", ok)
}

func TestMemoryCache_NegativeTTLNotImmortal(t *testing.T) {
	ctx, c := context.Background(), newMemCache(t)
	mustNoErr(t, c.Set(ctx, "pos", "v", 50*time.Millisecond))
	time.Sleep(60 * time.Millisecond)
	mustLogIf(t, c.Get(ctx, "pos", new(string)) == nil, "positive-TTL entry outlived its expiry")

	mustNoErr(t, c.Set(ctx, "neg", "v", -time.Second))
	time.Sleep(20 * time.Millisecond)
	var got string
	mustLogIf(t, c.Get(ctx, "neg", &got) == nil, "SECURITY: [cache-negttl] Set(ttl=-1s) minted immortal entry %q", got)

	mustNoErr(t, c.Set(ctx, "overwrite", "old", time.Hour))
	mustNoErr(t, c.Set(ctx, "overwrite", "new", -time.Second))
	mustLogIf(t, c.Get(ctx, "overwrite", new(string)) == nil, "SECURITY: [cache-negttl] Set(ttl<0) kept previous long-TTL entry")

	err := GetOrSet(ctx, c, "gos", -time.Second, new(string), func(context.Context) (any, error) { return "loaded", nil })
	mustLogIf(t, err == nil, "SECURITY: [cache-negttl] GetOrSet(ttl<0) reported success")
	mustLogIf(t, c.Get(ctx, "gos", new(string)) == nil, "SECURITY: [cache-negttl] GetOrSet(ttl<0) stored live entry")
}

type globScanner struct{ *stubRedisClient }

func (g globScanner) Keys(_ context.Context, pattern string) ([]string, error) {
	var out []string
	for k := range g.kv {
		ok, err := path.Match(pattern, k)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, k)
		}
	}
	return out, nil
}

func TestRedisClearGlobPrefix(t *testing.T) {
	ctx := context.Background()
	for _, prefix := range []string{"a[b]c", "t*", "q?", `back\slash`} {
		c := NewRedisCache(globScanner{&stubRedisClient{}}, WithPrefix(prefix))
		mustNoErr(t, c.Set(ctx, "k", "v", time.Minute))
		mustNoErrf(t, c.Clear(ctx), "%q: Clear failed", prefix)
		var v string
		err := c.Get(ctx, "k", &v)
		mustLogIf(t, !errors.Is(err, ErrCacheMiss), "prefix %q: Clear left entry (%q, %v)", prefix, v, err)
	}
}

type greedyScanner struct{ *stubRedisClient }

func (g greedyScanner) Keys(context.Context, string) ([]string, error) {
	var out []string
	for k := range g.kv {
		out = append(out, k)
	}
	return out, nil
}

func TestRedisClearDeletesOnlyOwnedKeys(t *testing.T) {
	srv, ctx := greedyScanner{&stubRedisClient{}}, context.Background()
	other := NewRedisCache(srv, WithPrefix("other"))
	mustNoErr(t, other.Set(ctx, "k", "v", time.Minute))
	mustNoErr(t, NewRedisCache(srv, WithPrefix("mine")).Clear(ctx))
	var v string
	mustNoErr(t, other.Get(ctx, "k", &v))
}

func checkRedisNegTTL(t *testing.T, ctx context.Context, c Cache, ttl time.Duration) {
	t.Helper()
	mustNoErr(t, c.Set(ctx, "neg", "v", ttl))
	var got string
	mustLogIf(t, !errors.Is(c.Get(ctx, "neg", &got), ErrCacheMiss), "ttl=%v: negative TTL stored live entry %q", ttl, got)

	mustNoErr(t, c.Set(ctx, "over", "old", time.Hour))
	mustNoErr(t, c.Set(ctx, "over", "new", ttl))
	mustLogIf(t, !errors.Is(c.Get(ctx, "over", &got), ErrCacheMiss), "ttl=%v: negative-TTL Set left key live %q", ttl, got)

	err := GetOrSet(ctx, c, "gos", ttl, new(string), func(context.Context) (any, error) { return "loaded", nil })
	mustLogIf(t, !errors.Is(err, ErrCacheMiss), "ttl=%v: GetOrSet = %v, want ErrCacheMiss", ttl, err)
	ok, err := c.Exists(ctx, "gos")
	mustLogIf(t, err != nil || ok, "ttl=%v: Exists after GetOrSet = (%t, %v)", ttl, ok, err)
}

func TestRedisCache_NegativeTTLNotImmortal(t *testing.T) {
	ctx, cl := context.Background(), newGoRedisLikeClient()
	c := NewRedisCache(cl, WithPrefix("app"))
	for _, ttl := range []time.Duration{-time.Second, -1} {
		checkRedisNegTTL(t, ctx, c, ttl)
	}

	cd := NewRedisCache(cl, WithTTL(-time.Minute))
	mustNoErr(t, cd.Set(ctx, "k", "v", 0))
	var got string
	mustLogIf(t, !errors.Is(cd.Get(ctx, "k", &got), ErrCacheMiss), "negative default TTL stored %q", got)
	ok, err := cd.Exists(ctx, "k")
	mustLogIf(t, err != nil || ok, "Exists after negative default TTL = (%t, %v)", ok, err)

	cp := NewRedisCache(cl)
	mustNoErr(t, cp.Set(ctx, "k", "v", time.Minute))
	var ctrl string
	err = cp.Get(ctx, "k", &ctrl)
	mustLogIf(t, err != nil || ctrl != "v", "positive ttl Get = (%q, %v)", ctrl, err)

	cl.mu.Lock()
	defer cl.mu.Unlock()
	for _, ttl := range cl.ttls {
		mustLogIf(t, ttl < 0, "RedisClient.Set received negative ttl %v", ttl)
	}
	for k, imm := range cl.immortal {
		mustLogIf(t, imm, "key %q stored with no expiry", k)
	}
}

func TestRedisPrefixEscapeIsInjective(t *testing.T) {
	ctx, srv := context.Background(), &stubRedisClient{}
	outer, inner := NewRedisCache(srv, WithPrefix("u")), NewRedisCache(srv, WithPrefix("u:alice"))
	mustNoErr(t, inner.Set(ctx, "x", "inner", time.Minute))
	mustNoErr(t, outer.Set(ctx, ":alice:x", "outer", time.Minute))
	var got string
	err := inner.Get(ctx, "x", &got)
	mustIf(t, err != nil || got != "inner", "inner Get = %q, %v", got, err)
	mustNoErr(t, outer.Delete(ctx, ":alice:x"))
	ok, err := inner.Exists(ctx, "x")
	mustIf(t, err != nil || !ok, "inner gone after outer Delete")
	mustNoErr(t, outer.Clear(ctx))
	ok, err = inner.Exists(ctx, "x")
	mustIf(t, err != nil || !ok, "Clear on u deleted u:alice entry")
}

func TestRedisPrefixEscapesPercent(t *testing.T) {
	ctx, srv := context.Background(), &stubRedisClient{}
	a, b := NewRedisCache(srv, WithPrefix("a:b")), NewRedisCache(srv, WithPrefix("a%3Ab"))
	mustNoErr(t, a.Set(ctx, "k", "a", time.Minute))
	ok, _ := b.Exists(ctx, "k")
	mustIf(t, ok, `WithPrefix("a%%3Ab") sees WithPrefix("a:b")'s entry`)
	got := NewRedisCache(srv, WithPrefix("tenant-7")).prefixedKey("k")
	mustIf(t, got != "tenant-7:k", "plain prefix changed shape: %q", got)
}

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustNoErrf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf(format, args...)
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func newMemCache(t testing.TB, opts ...Option) *MemoryCache {
	t.Helper()
	c := NewMemoryCache(opts...)
	t.Cleanup(c.Close)
	return c
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

type stubRedisClient struct {
	kv     map[string]string
	getErr error
}

func (s *stubRedisClient) Get(_ context.Context, k string) (string, error) {
	if s.getErr != nil {
		return "", s.getErr
	}
	v, ok := s.kv[k]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return v, nil
}

func (s *stubRedisClient) Set(_ context.Context, k, v string, _ time.Duration) error {
	if s.kv == nil {
		s.kv = map[string]string{}
	}
	s.kv[k] = v
	return nil
}

func (s *stubRedisClient) Del(_ context.Context, keys ...string) error {
	for _, k := range keys {
		delete(s.kv, k)
	}
	return nil
}

func (s *stubRedisClient) Exists(_ context.Context, k string) (bool, error) {
	_, ok := s.kv[k]
	return ok, nil
}

func (s *stubRedisClient) FlushDB(context.Context) error {
	s.kv = map[string]string{}
	return nil
}

func (s *stubRedisClient) Keys(_ context.Context, pattern string) ([]string, error) {
	prefix := strings.TrimSuffix(pattern, "*")
	var out []string
	for k := range s.kv {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// goRedisLikeClient models go-redis TTL semantics: positive expires, -1 is KEEPTTL, <=0 is immortal.
type goRedisLikeClient struct {
	mu       sync.Mutex
	vals     map[string]string
	immortal map[string]bool
	ttls     []time.Duration
}

func newGoRedisLikeClient() *goRedisLikeClient {
	return &goRedisLikeClient{vals: map[string]string{}, immortal: map[string]bool{}}
}

func (c *goRedisLikeClient) Get(_ context.Context, k string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.vals[k]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return v, nil
}

func (c *goRedisLikeClient) Set(_ context.Context, k, v string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ttls = append(c.ttls, ttl)
	c.vals[k] = v
	c.immortal[k] = ttl <= 0 && ttl != -1
	return nil
}

func (c *goRedisLikeClient) Del(_ context.Context, keys ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		delete(c.vals, k)
		delete(c.immortal, k)
	}
	return nil
}

func (c *goRedisLikeClient) Exists(_ context.Context, k string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.vals[k]
	return ok, nil
}

func (c *goRedisLikeClient) FlushDB(context.Context) error { return nil }

// valueCache is a valid Cache implementation with value receivers and per-instance storage.
type valueCache struct{ values map[string][]byte }

func newValueCache() valueCache { return valueCache{values: map[string][]byte{}} }

func (c valueCache) Get(ctx context.Context, key string, dest any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, ok := c.values[key]
	if !ok {
		return ErrCacheMiss
	}
	return json.Unmarshal(data, dest)
}

func (c valueCache) Set(ctx context.Context, key string, value any, _ time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	c.values[key] = data
	return nil
}

func (c valueCache) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(c.values, key)
	return nil
}

func (c valueCache) Exists(ctx context.Context, key string) (bool, error) {
	var value json.RawMessage
	err := c.Get(ctx, key, &value)
	if err == ErrCacheMiss {
		return false, nil
	}
	return err == nil, err
}

func (c valueCache) Clear(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for key := range c.values {
		delete(c.values, key)
	}
	return nil
}

type unscannable struct{ *stubRedisClient }

func (unscannable) Keys(context.Context, string) ([]string, error) {
	return nil, errors.New("scan refused")
}

func TestRedisCacheClearFlushesOnlyWithoutAPrefix(t *testing.T) {
	ctx := context.Background()
	srv := &stubRedisClient{kv: map[string]string{"theirs": `"x"`}}
	mustNoErr(t, NewRedisCache(srv).Clear(ctx))
	mustIf(t, len(srv.kv) != 0, "Clear with no prefix left %v", srv.kv)
	mustNoErrf(t, NewRedisCache(newGoRedisLikeClient()).Clear(ctx), "Clear with no prefix asked a client with no scanner to scan")

	err := NewRedisCache(newGoRedisLikeClient(), WithPrefix("app")).Clear(ctx)
	mustIf(t, err == nil || !strings.Contains(err.Error(), `"app" namespace needs a RedisClient implementing KeyScanner`), "Clear without a scanner = %v", err)
	srv.kv = map[string]string{"theirs": `"x"`}
	err = NewRedisCache(unscannable{srv}, WithPrefix("app")).Clear(ctx)
	mustIf(t, err == nil || !strings.Contains(err.Error(), "scan refused") || len(srv.kv) != 1, "Clear after a failed scan = %v with %v left", err, srv.kv)

	err = NewRedisCache(srv).Set(ctx, "k", make(chan int), time.Minute)
	_, stored := srv.kv["k"]
	mustIf(t, err == nil || stored, "Set of a value JSON cannot hold = %v, stored %t", err, stored)
	var got string
	for _, signal := range []error{ErrCacheMiss, errors.New("redis: nil")} {
		miss := NewRedisCache(&stubRedisClient{getErr: fmt.Errorf("pool: %w", signal)}).Get(ctx, "k", &got)
		mustIf(t, !errors.Is(miss, ErrCacheMiss) || strings.Contains(miss.Error(), "redis get"), "a client's own miss = %v", miss)
	}
}

type customTextCodec string

func (c customTextCodec) MarshalText() ([]byte, error) { return []byte("t:" + string(c)), nil }

func TestMemoryCacheFastPathIsolation(t *testing.T) {
	type inner struct{ X int }
	type pureUser struct {
		ID   int
		Name string
		Sub  inner
	}
	type skipCases struct {
		A int `json:"-"`
	}
	type omitEmpty struct {
		Count int `json:"count,omitempty"`
	}
	type omitZero struct {
		Count int `json:"count,omitzero"`
	}
	type strTag struct {
		A int `json:"a,string"`
	}
	type unexp struct{ secret int }
	type embedded struct{ inner }
	type withSlice struct{ Items []int }
	type withCodec struct{ C customTextCodec }

	c, ctx := newMemCache(t, WithMaxEntries(32)), context.Background()
	raw := []byte("hello")
	mustNoErr(t, c.Set(ctx, "b", raw, time.Minute))
	raw[0] = 'X'
	var gotBytes, gotBytes2 []byte
	mustNoErr(t, c.Get(ctx, "b", &gotBytes))
	gotBytes[0] = 'Y'
	mustNoErr(t, c.Get(ctx, "b", &gotBytes2))
	mustIf(t, string(gotBytes2) != "hello", "[]byte isolation failed: %q", gotBytes2)

	mustNoErr(t, c.Set(ctx, "u", pureUser{ID: 7, Name: "ada", Sub: inner{X: 3}}, time.Minute))
	var u pureUser
	mustNoErr(t, c.Get(ctx, "u", &u))
	mustIf(t, u != (pureUser{ID: 7, Name: "ada", Sub: inner{X: 3}}), "pureUser = %+v", u)
	var m map[string]any
	mustNoErr(t, c.Get(ctx, "u", &m))
	mustIf(t, m["Name"] != "ada", "fallback JSON decode = %+v", m)

	assertFastPathScalars(t, c, ctx)
	mustNoErr(t, c.Set(ctx, "omit", omitEmpty{}, time.Minute))
	gotOmit := omitEmpty{Count: 10}
	mustNoErr(t, c.Get(ctx, "omit", &gotOmit))
	mustIf(t, gotOmit.Count != 10, "omitempty dest default overwritten: %+v", gotOmit)
	mustNoErr(t, c.Set(ctx, "omitzero", omitZero{}, time.Minute))
	gotZero := omitZero{Count: 10}
	mustNoErr(t, c.Get(ctx, "omitzero", &gotZero))
	mustIf(t, gotZero.Count != 10, "omitzero dest default overwritten: %+v", gotZero)
	for name, v := range map[string]any{
		"skip": skipCases{A: 1}, "str": strTag{A: 2}, "unexp": unexp{secret: 3},
		"embed": embedded{inner{X: 4}}, "slice": withSlice{Items: []int{1}}, "codec": withCodec{C: "ok"},
		"ptr": &pureUser{ID: 9, Name: "grace"}, "nil": nil, "omit2": omitEmpty{Count: 1},
	} {
		mustNoErr(t, c.Set(ctx, name, v, time.Minute))
	}
	var gotAny any
	mustNoErr(t, c.Get(ctx, "embed", &gotAny))
	mustIf(t, c.Set(ctx, "nan", math.NaN(), time.Minute) == nil, "NaN should fail JSON marshal")
	mustIf(t, c.Set(ctx, "f32inf", float32(math.Inf(1)), time.Minute) == nil, "float32 Inf should fail JSON marshal")
	_ = c.CheckDeployShape(deploy.Shape{Replicas: 1})
}

func TestMemoryCacheDirectCopyMatchesJSON(t *testing.T) {
	type number struct{ N json.Number }
	// Built by reflection: go vet refuses the repeated tag in a literal type.
	twoTags := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[int](), Tag: `json:"x"`},
		{Name: "B", Type: reflect.TypeFor[int](), Tag: `json:"x"`},
	})
	oneTwo := reflect.New(twoTags).Elem()
	oneTwo.Field(0).SetInt(1)
	oneTwo.Field(1).SetInt(2)
	type tagAndField struct {
		A int `json:"B"`
		B int
	}
	type text struct{ S string }
	type nested struct{ T text }
	for name, tc := range map[string]struct{ value, dest, want any }{
		"json.Number":         {number{"abc"}, &number{}, nil},
		"empty json.Number":   {number{""}, &number{}, number{"0"}},
		"two tags, one name":  {oneTwo.Interface(), reflect.New(twoTags).Interface(), reflect.Zero(twoTags).Interface()},
		"tag named as field":  {tagAndField{1, 2}, &tagAndField{}, tagAndField{A: 1}},
		"bad UTF-8":           {"a\xffb", new(string), "a\uFFFDb"},
		"bad UTF-8 in struct": {text{"a\xffb"}, &text{}, text{"a\uFFFDb"}},
		"bad UTF-8 nested":    {nested{text{"a\xffb"}}, &nested{}, nested{text{"a\uFFFDb"}}},
	} {
		t.Run(name, func(t *testing.T) {
			for cacheName, c := range map[string]Cache{"memory": newMemCache(t), "redis": NewRedisCache(newGoRedisLikeClient())} {
				err := c.Set(context.Background(), "k", tc.value, time.Minute)
				mustIf(t, (err != nil) != (tc.want == nil), "%s: Set = %v", cacheName, err)
				if tc.want == nil {
					continue
				}
				mustNoErr(t, c.Get(context.Background(), "k", tc.dest))
				got := reflect.ValueOf(tc.dest).Elem().Interface()
				mustIf(t, got != tc.want, "%s: got %#v, want %#v", cacheName, got, tc.want)
			}
		})
	}
}

func assertFastPathScalars(t *testing.T, c *MemoryCache, ctx context.Context) {
	t.Helper()
	var (
		b   bool
		s   string
		i   int
		i64 int64
		u   uint
		u64 uint64
		f32 float32
		f64 float64
	)
	mustNoErr(t, c.Set(ctx, "bool", true, time.Minute))
	mustNoErr(t, c.Get(ctx, "bool", &b))
	mustNoErr(t, c.Set(ctx, "str", "hi", time.Minute))
	mustNoErr(t, c.Get(ctx, "str", &s))
	mustNoErr(t, c.Set(ctx, "i", 42, time.Minute))
	mustNoErr(t, c.Get(ctx, "i", &i))
	mustNoErr(t, c.Set(ctx, "i64", int64(64), time.Minute))
	mustNoErr(t, c.Get(ctx, "i64", &i64))
	mustNoErr(t, c.Set(ctx, "u", uint(7), time.Minute))
	mustNoErr(t, c.Get(ctx, "u", &u))
	mustNoErr(t, c.Set(ctx, "u64", uint64(8), time.Minute))
	mustNoErr(t, c.Get(ctx, "u64", &u64))
	mustNoErr(t, c.Set(ctx, "f32", float32(1.5), time.Minute))
	mustNoErr(t, c.Get(ctx, "f32", &f32))
	mustNoErr(t, c.Set(ctx, "f64", 2.5, time.Minute))
	mustNoErr(t, c.Get(ctx, "f64", &f64))
	mustIf(t, !b || s != "hi" || i != 42 || i64 != 64 || u != 7 || u64 != 8 || f32 != 1.5 || f64 != 2.5,
		"scalars mismatch")
	var cross float64
	mustNoErr(t, c.Get(ctx, "i", &cross))
	mustIf(t, cross != 42, "cross-type int->float64 = %v", cross)
}

func TestMemoryCacheTrueLRUOrder(t *testing.T) {
	ctx := context.Background()
	c := NewMemoryCache(WithMaxEntries(2), WithCleanupInterval(0))
	defer c.Close()

	var v string
	mustNoErr(t, c.Set(ctx, "a", "va", 0))
	mustNoErr(t, c.Set(ctx, "b", "vb", 0))
	// Access b first, then a; b is now least recently used and a is most recent.
	mustNoErr(t, c.Get(ctx, "b", &v))
	mustNoErr(t, c.Get(ctx, "a", &v))
	mustNoErr(t, c.Set(ctx, "c", "vc", 0))

	if err := c.Get(ctx, "b", &v); err != ErrCacheMiss {
		t.Fatalf("Get(b) = (%q, %v), want ErrCacheMiss (b was LRU)", v, err)
	}
	if err := c.Get(ctx, "a", &v); err != nil || v != "va" {
		t.Fatalf("Get(a) = (%q, %v), want (va, nil) (a was MRU)", v, err)
	}
	if err := c.Get(ctx, "c", &v); err != nil || v != "vc" {
		t.Fatalf("Get(c) = (%q, %v), want (vc, nil)", v, err)
	}
}

func BenchmarkMemoryCache_GetParallel(b *testing.B) {
	c := NewMemoryCache(WithMaxEntries(1024), WithTTL(time.Hour), WithCleanupInterval(0))
	defer c.Close()
	ctx := context.Background()
	type item struct {
		ID   int
		Name string
	}
	for i := range 512 {
		_ = c.Set(ctx, strconv.Itoa(i), item{ID: i, Name: "cached"}, time.Hour)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var dst item
		i := 0
		for pb.Next() {
			_ = c.Get(ctx, strconv.Itoa(i&511), &dst)
			i++
		}
	})
}
