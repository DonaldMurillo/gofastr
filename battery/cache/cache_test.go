package cache

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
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

func TestBatteryStopEndsMemoryCleanup(t *testing.T) {
	ctx := context.Background()
	mc := NewMemoryCache(WithCleanupInterval(5 * time.Millisecond))
	mustNoErr(t, NewBattery(mc).OnStop(ctx))
	select {
	case <-mc.stopCh:
	default:
		t.Fatal("OnStop left the MemoryCache cleanup goroutine running")
	}
	mustNoErr(t, mc.Set(ctx, "k", "v", 0))
	var got string
	err := mc.Get(ctx, "k", &got)
	mustLogIf(t, err != nil || got != "v", "Get after OnStop = (%q, %v), want v, nil", got, err)
}

func TestMemoryCacheDeployShape(t *testing.T) {
	deploytest.Run(t, NewBattery(newMemCache(t)), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Warn}},
	})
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
		mustLogIf(t, c.lruList.Len() != 3, "LRU length = %d, want 3", c.lruList.Len())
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
		bad := e.heapIndex != i || e.lru == nil || c.items[e.lru.Value.(string)] != e || e.expiresAt.IsZero()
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

func TestCacheMiddleware_PreservesHeaders(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	for _, wantCache := range []string{"MISS", "HIT"} {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/api/data", nil))
		mustLogIf(t, rec.Header().Get("X-Cache") != wantCache, "X-Cache = %q, want %s", rec.Header().Get("X-Cache"), wantCache)
		mustLogIf(t, rec.Header().Get("Content-Type") != "application/json", "Content-Type = %q", rec.Header().Get("Content-Type"))
		mustLogIf(t, rec.Code != http.StatusCreated, "status = %d, want 201", rec.Code)
	}
}

func TestDefaultMiddlewareCaches8MiB(t *testing.T) {
	const most = 8 << 20
	for size, want := range map[int]int{most: 1, most + 1: 2} {
		runs := 0
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			runs++
			_, _ = w.Write(make([]byte, size))
		}))
		for range 2 {
			w := serveReq(h, httptest.NewRequest(http.MethodGet, "/x", nil))
			mustLogIf(t, w.Body.Len() != size, "a %d-byte response came back with %d bytes", size, w.Body.Len())
		}
		mustLogIf(t, runs != want, "two requests for %d bytes ran handler %d times, want %d", size, runs, want)
	}
}

func TestBypassesAdvertiseCacheStatus(t *testing.T) {
	calls := 0
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusAccepted)
	}))
	for _, method := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions, http.MethodTrace, http.MethodGet} {
		req := httptest.NewRequest(method, "http://example.com/resource", nil)
		if method == http.MethodGet {
			req.Header.Set("Range", "bytes=0-1")
		}
		rec := serveReq(h, req)
		mustLogIf(t, rec.Header().Get("X-Cache") != "BYPASS" || rec.Code != http.StatusAccepted,
			"%s got %d X-Cache=%q", method, rec.Code, rec.Header().Get("X-Cache"))
	}
	mustLogIf(t, calls != 7, "origin called %d times, want 7", calls)
}

func TestCacheKeepsStatusAfterHints(t *testing.T) {
	srv := httptest.NewServer(CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "made")
	})))
	t.Cleanup(srv.Close)
	for i, want := range []string{"MISS", "HIT"} {
		resp, err := srv.Client().Get(srv.URL + "/thing")
		mustNoErr(t, err)
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		mustNoErr(t, err)
		mustIf(t, resp.StatusCode != http.StatusCreated || string(body) != "made", "req %d: %d %q", i+1, resp.StatusCode, body)
		mustIf(t, resp.Header.Get("X-Cache") != want, "req %d: X-Cache = %q, want %q", i+1, resp.Header.Get("X-Cache"), want)
	}
}

type freshnessCache struct {
	Cache
	ttls []time.Duration
}

func (c *freshnessCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	c.ttls = append(c.ttls, ttl)
	return c.Cache.Set(ctx, key, value, ttl)
}

type freshnessCase struct {
	name      string
	cc        []string
	age       string
	outer     bool
	ttl, want time.Duration
}

func runFreshnessCase(t *testing.T, tc freshnessCase) {
	t.Helper()
	fc, calls := &freshnessCache{Cache: newMemCache(t)}, 0
	addCC := func(h http.Header) {
		for _, v := range tc.cc {
			h.Add("Cache-Control", v)
		}
	}
	h := CacheMiddleware(fc, tc.ttl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if !tc.outer {
			addCC(w.Header())
		}
		if tc.age != "" {
			w.Header().Set("Age", tc.age)
		}
		_, _ = w.Write([]byte("fresh"))
	}))
	for range 2 {
		rec := httptest.NewRecorder()
		if tc.outer {
			addCC(rec.Header())
		}
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://example.com/page", nil))
	}
	if tc.want == 0 {
		mustLogIf(t, calls != 2 || len(fc.ttls) != 0, "stale response reused: origin=%d TTLs=%v", calls, fc.ttls)
		return
	}
	mustLogIf(t, calls != 1 || len(fc.ttls) != 1 || fc.ttls[0] != tc.want, "origin=%d TTLs=%v, want one store at %s", calls, fc.ttls, tc.want)
}

func TestOriginFreshnessBoundsReuse(t *testing.T) {
	for _, tc := range []freshnessCase{
		{name: "zero", cc: []string{"public, max-age=0"}, ttl: time.Minute},
		{name: "revalidate zero", cc: []string{"must-revalidate, max-age=0"}, ttl: time.Minute},
		{name: "shared zero", cc: []string{"max-age=60, s-maxage=0"}, ttl: time.Minute},
		{name: "short positive", cc: []string{"max-age=7"}, ttl: time.Minute, want: 7 * time.Second},
		{name: "quoted", cc: []string{`max-age="11"`}, ttl: time.Minute, want: 11 * time.Second},
		{name: "shared priority", cc: []string{"max-age=0", "S-MAXAGE=13"}, ttl: time.Minute, want: 13 * time.Second},
		{name: "configured cap", cc: []string{"max-age=100"}, ttl: 17 * time.Second, want: 17 * time.Second},
		{name: "aged", cc: []string{"s-maxage=40"}, age: "23", ttl: time.Minute, want: 17 * time.Second},
		{name: "already stale", cc: []string{"max-age=19"}, age: "20", ttl: time.Minute},
		{name: "invalid", cc: []string{"max-age=oops"}, ttl: time.Minute},
		{name: "negative", cc: []string{"max-age=-1"}, ttl: time.Minute},
		{name: "duplicate", cc: []string{"max-age=20", "max-age=30"}, ttl: time.Minute},
		{name: "no expiry config", cc: []string{"max-age=29"}, want: 29 * time.Second},
		{name: "huge lifetime", cc: []string{"max-age=18446744073709551615"}, ttl: 31 * time.Second, want: 31 * time.Second},
		{name: "overflow lifetime", cc: []string{"max-age=18446744073709551616"}, ttl: time.Minute},
		{name: "bad age", cc: []string{"max-age=70"}, age: "not-a-number", ttl: time.Minute},
		{name: "outer zero", cc: []string{"max-age=0"}, outer: true, ttl: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) { runFreshnessCase(t, tc) })
	}
}

func TestOriginDatesLimitFreshness(t *testing.T) {
	for _, cc := range []string{"max-age=30", "s-maxage=30", ""} {
		fc := &freshnessCache{Cache: newMemCache(t)}
		calls := 0
		origin := CacheMiddleware(fc, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Date", time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat))
			if cc != "" {
				w.Header().Set("Cache-Control", cc)
			} else {
				w.Header().Set("Expires", time.Now().Add(-time.Second).UTC().Format(http.TimeFormat))
			}
			_, _ = w.Write([]byte("stale"))
		}))
		for range 2 {
			serveReq(origin, httptest.NewRequest(http.MethodGet, "http://example.com/stale", nil))
		}
		mustLogIf(t, calls != 2 || len(fc.ttls) != 0, "%q reused stale origin: calls=%d TTLs=%v", cc, calls, fc.ttls)
	}
}

func TestCacheHonoursOuterNoStore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		outer func(http.ResponseWriter)
	}{
		{"no-store", func(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }},
		{"private", func(w http.ResponseWriter) { w.Header().Set("Cache-Control", "private") }},
		{"set-cookie", func(w http.ResponseWriter) { w.Header().Add("Set-Cookie", "sid=abc") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, runs := countingCache(t, tc.outer, okBody)
			got := serveTwice(t, h, plainGet)
			mustIf(t, got != "MISS" || *runs != 2, "second X-Cache = %q, runs = %d; want MISS and 2", got, *runs)
		})
	}
}

func TestCacheReadsEveryCacheControlLine(t *testing.T) {
	t.Run("response", func(t *testing.T) {
		h, runs := countingCache(t, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Cache-Control", "max-age=60")
			w.Header().Add("Cache-Control", "no-store")
			okBody(w, r)
		})
		got := serveTwice(t, h, plainGet)
		mustIf(t, got != "MISS" || *runs != 2, "second X-Cache = %q, runs = %d; want MISS and 2", got, *runs)
	})
	for _, directive := range []string{"no-cache", "no-store"} {
		t.Run("request "+directive, func(t *testing.T) {
			h, runs := countingCache(t, nil, okBody)
			serveReq(h, plainGet())
			req := plainGet()
			req.Header.Add("Cache-Control", "max-age=0")
			req.Header.Add("Cache-Control", directive)
			got := serveReq(h, req).Header().Get("X-Cache")
			mustIf(t, got != "MISS" || *runs != 2, "X-Cache = %q, runs = %d; want %s bypass", got, *runs, directive)
		})
	}
}

func TestCacheMiddleware_OverCapStreamsAndDoesNotStore(t *testing.T) {
	big := strings.Repeat("x", 4096)
	var hits int
	h := CacheMiddlewareWithLimit(newMemCache(t), time.Minute, 1024)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte(big))
	}))
	rr1 := serveReq(h, httptest.NewRequest(http.MethodGet, "/big", nil))
	mustIf(t, rr1.Code != http.StatusOK || rr1.Body.Len() != len(big), "first: %d len=%d", rr1.Code, rr1.Body.Len())
	mustLogIf(t, rr1.Header().Get("X-Cache") != "MISS", "X-Cache = %q, want MISS", rr1.Header().Get("X-Cache"))
	rr2 := serveReq(h, httptest.NewRequest(http.MethodGet, "/big", nil))
	mustLogIf(t, hits != 2 || rr2.Body.Len() != len(big), "hits=%d len=%d", hits, rr2.Body.Len())
}

func TestCacheMiddleware_UnderCapStillCaches(t *testing.T) {
	var hits int
	h := CacheMiddlewareWithLimit(newMemCache(t), time.Minute, 1024)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte("small"))
	}))
	for range 2 {
		rr := serveReq(h, httptest.NewRequest(http.MethodGet, "/small", nil))
		mustIf(t, rr.Body.String() != "small", "body = %q", rr.Body.String())
	}
	mustLogIf(t, hits != 1, "origin hits = %d, want 1", hits)
}

func TestCacheLimitRefusesNegative(t *testing.T) {
	defer func() {
		r := recover()
		msg, _ := r.(string)
		mustIf(t, !strings.Contains(msg, "maxBodyBytes -1"), "recover() = %v, want panic naming maxBodyBytes -1", r)
	}()
	CacheMiddlewareWithLimit(newMemCache(t), time.Minute, -1)
}

func TestConditionalGETReachesOrigin(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("document"))
	}))
	serveReq(h, httptest.NewRequest("GET", "/", nil))
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("If-None-Match", `"v1"`)
	w := serveReq(h, r)
	mustIf(t, w.Code != http.StatusNotModified || w.Body.Len() != 0, "got %d %q", w.Code, w.Body)
}

func TestFailedHijackKeepsResponseWritable(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		mustIf(t, err == nil, "unexpected hijack")
		http.Error(w, "upgrade unavailable", http.StatusNotImplemented)
	}))
	w := serveReq(h, httptest.NewRequest("GET", "/", nil))
	mustIf(t, w.Code != http.StatusNotImplemented || !strings.Contains(w.Body.String(), "upgrade unavailable"), "got %d %q", w.Code, w.Body)
}

type hintsRecorder struct {
	*httptest.ResponseRecorder
	statuses []int
}

func (w *hintsRecorder) WriteHeader(code int) {
	w.statuses = append(w.statuses, code)
	if code >= 200 {
		w.ResponseRecorder.WriteHeader(code)
	}
}

func TestCacheMissForwardsEarlyHints(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.WriteHeader(http.StatusOK)
	}))
	w := &hintsRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	mustIf(t, len(w.statuses) != 2 || w.statuses[0] != http.StatusEarlyHints || w.statuses[1] != http.StatusOK, "statuses = %v", w.statuses)
}

func TestCacheStreamPreservesTrailersAfterFlush(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "X-Completion")
		_, _ = w.Write([]byte("body"))
		mustNoErr(t, http.NewResponseController(w).Flush())
		w.Header().Set("X-Completion", "ok")
	}))
	got := serveReq(h, httptest.NewRequest("GET", "/", nil)).Result()
	defer got.Body.Close()
	mustIf(t, got.Trailer.Get("X-Completion") != "ok", "trailers = %v", got.Trailer)
}

type streamWriter struct {
	*httptest.ResponseRecorder
	deadlineSet bool
}

func (s *streamWriter) SetWriteDeadline(time.Time) error { s.deadlineSet = true; return nil }

func TestCacheLetsStreamsFlush(t *testing.T) {
	h, runs := countingCache(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		mustLogIf(t, rc.SetWriteDeadline(time.Now().Add(time.Second)) != nil, "SetWriteDeadline failed")
		_, _ = w.Write([]byte("data: one\n\n"))
		mustLogIf(t, rc.Flush() != nil, "Flush failed")
	})
	for range 2 {
		sw := &streamWriter{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(sw, plainGet())
		mustIf(t, !sw.Flushed || sw.Body.String() != "data: one\n\n", "flushed=%v body=%q", sw.Flushed, sw.Body.String())
		mustIf(t, sw.Header().Get("Content-Type") != "text/event-stream", "Content-Type = %q", sw.Header().Get("Content-Type"))
		mustIf(t, !sw.deadlineSet, "write deadline never reached client writer")
	}
	mustIf(t, *runs != 2, "handler ran %d times, want 2: streamed response was cached", *runs)
}

func newTestRecorder(w http.ResponseWriter) *responseRecorder {
	return &responseRecorder{header: http.Header{}, body: &bytes.Buffer{}, statusCode: http.StatusOK, w: w}
}

func TestCacheStreamKeepsNoBody(t *testing.T) {
	const event = "data: one\n\n"
	rec := newTestRecorder(httptest.NewRecorder())
	_, _ = rec.Write([]byte(event))
	mustIf(t, rec.body.Len() != len(event), "buffered %d, want %d", rec.body.Len(), len(event))
	mustNoErr(t, rec.FlushError())
	_, _ = rec.Write([]byte(event))
	mustLogIf(t, rec.body.Cap() != 0, "stream still holds %d byte body", rec.body.Cap())
}

type hijackableWriter struct{ *httptest.ResponseRecorder }

func (hijackableWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

func TestCacheHijackKeepsNoBody(t *testing.T) {
	rec := newTestRecorder(hijackableWriter{httptest.NewRecorder()})
	_, _ = rec.Write([]byte("dropped by the upgrade"))
	_, _, err := rec.Hijack()
	mustNoErr(t, err)
	mustLogIf(t, rec.body.Cap() != 0, "hijacked connection still holds %d byte body", rec.body.Cap())
}

type lockedWriter struct {
	mu sync.Mutex
	*httptest.ResponseRecorder
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ResponseRecorder.Write(b)
}
func (l *lockedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }
func (l *lockedWriter) Flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ResponseRecorder.Flush()
}

func TestCacheFlushWhileWriting(t *testing.T) {
	const line = "0123456789"
	out := httptest.NewRecorder()
	rec := newTestRecorder(&lockedWriter{ResponseRecorder: out})
	_, _ = rec.Write([]byte(line))
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		for range 50 {
			_ = rec.FlushError()
		}
	}()
	for range 200 {
		_, _ = rec.Write([]byte(line))
	}
	<-flushed
	mustLogIf(t, out.Body.String() != strings.Repeat(line, 201), "client got %d bytes, want %d", out.Body.Len(), 201*len(line))
}

func TestCacheFlushDuringEachCall(t *testing.T) {
	for name, call := range map[string]func(*responseRecorder){
		"Header":      func(r *responseRecorder) { r.Header() },
		"WriteHeader": func(r *responseRecorder) { r.WriteHeader(http.StatusOK) },
		"Write":       func(r *responseRecorder) { _, _ = r.Write([]byte("x")) },
		"Hijack":      func(r *responseRecorder) { _, _, _ = r.Hijack() },
	} {
		t.Run(name, func(t *testing.T) {
			rec := newTestRecorder(&lockedWriter{ResponseRecorder: httptest.NewRecorder()})
			flushed := make(chan struct{})
			go func() {
				defer close(flushed)
				_ = rec.FlushError()
			}()
			call(rec)
			<-flushed
		})
	}
}

func dialWSUpgrade(t *testing.T, addr string) string {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	mustNoErr(t, err)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("GET /ws HTTP/1.1\r\nHost: " + addr +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"))
	status, err := bufio.NewReader(conn).ReadString('\n')
	mustNoErr(t, err)
	return status
}

func TestCacheLetsWebSocketsUpgrade(t *testing.T) {
	var runs atomic.Int64
	h := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runs.Add(1)
		c, err := stream.Upgrade(w, r, stream.WSConfig{})
		if err != nil {
			t.Errorf("Upgrade behind cache: %v", err)
			return
		}
		_ = c.Close()
	}))
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		done <- struct{}{}
	}))
	defer srv.Close()

	for i := range 2 {
		status := dialWSUpgrade(t, srv.Listener.Addr().String())
		mustIf(t, !strings.HasPrefix(status, "HTTP/1.1 101"), "upgrade %d answered %q, want 101", i, strings.TrimSpace(status))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("upgrade %d: handler never returned", i)
		}
	}
	mustIf(t, runs.Load() != 2, "handler ran %d times, want 2", runs.Load())
}

func TestCacheKeepsStatusWhenHijackFails(t *testing.T) {
	h := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := stream.Upgrade(w, r, stream.WSConfig{}); err == nil {
			t.Error("Upgrade succeeded on a writer that cannot hijack")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.Error(w, "upgrade failed", http.StatusInternalServerError)
	}))
	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "/ws", nil)
		for k, v := range map[string]string{
			"Upgrade": "websocket", "Connection": "Upgrade",
			"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
		} {
			req.Header.Set(k, v)
		}
		rec := serveReq(h, req)
		mustIf(t, rec.Code != http.StatusInternalServerError, "req %d: status %d, want 500", i, rec.Code)
		mustLogIf(t, !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain"), "req %d: Content-Type %q", i, rec.Header().Get("Content-Type"))
		mustLogIf(t, rec.Header().Get("X-Cache") != "MISS", "req %d: X-Cache %q, want MISS", i, rec.Header().Get("X-Cache"))
	}
}

func TestNavigationFetchesBypassCache(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			_, _ = w.Write([]byte("PARTIAL"))
			return
		}
		_, _ = w.Write([]byte("FULL PAGE"))
	}))
	w := serveReq(h, httptest.NewRequest(http.MethodGet, "/orders", nil))
	mustIf(t, w.Body.String() != "FULL PAGE" || w.Header().Get("X-Cache") != "MISS", "plain GET: %q %q", w.Body.String(), w.Header().Get("X-Cache"))

	nav := httptest.NewRequest(http.MethodGet, "/orders", nil)
	nav.Header.Set("X-Gofastr-Navigate", "1")
	w = serveReq(h, nav)
	mustLogIf(t, w.Header().Get("X-Cache") != "BYPASS", "SECURITY: [navigate-cache] X-Cache %q", w.Header().Get("X-Cache"))
	mustLogIf(t, w.Body.String() != "PARTIAL", "nav body %q, want PARTIAL", w.Body.String())

	w = serveReq(h, httptest.NewRequest(http.MethodGet, "/orders", nil))
	mustLogIf(t, w.Body.String() != "FULL PAGE", "plain GET after nav got %q, want FULL PAGE", w.Body.String())
}

func TestPrimed304IsNotReplayed(t *testing.T) {
	c := newMemCache(t, WithTTL(time.Minute))
	req := httptest.NewRequest(http.MethodGet, "http://example.com/doc", nil)
	_ = c.Set(context.Background(), getKey(req), cachedResponse{StatusCode: http.StatusNotModified, Headers: map[string][]string{}}, time.Minute)
	h := CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("fresh")) }))
	rec := serveReq(h, req)
	mustIf(t, rec.Code != http.StatusOK || rec.Body.String() != "fresh", "stored 304 replayed: %d %q", rec.Code, rec.Body.String())
}

type keyRecorder struct {
	*MemoryCache
	keys   []string
	values []any
}

func (r *keyRecorder) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	r.keys = append(r.keys, key)
	r.values = append(r.values, value)
	return r.MemoryCache.Set(ctx, key, value, ttl)
}

func TestVariantKeysHideHeaderValues(t *testing.T) {
	rec := &keyRecorder{MemoryCache: newMemCache(t, WithTTL(time.Hour))}
	h := CacheMiddleware(rec, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "X-Team")
		w.Header().Set("X-Origin", "kept-on-variant")
		_, _ = io.WriteString(w, r.Header.Get("X-Team"))
	}))
	req := httptest.NewRequest(http.MethodGet, "/page", nil)
	req.Header.Set("X-Team", "team-sentinel-value")
	serveReq(h, req)

	mustIf(t, len(rec.keys) != 2, "Set calls = %v, want variant then index", rec.keys)
	for _, key := range rec.keys {
		mustLogIf(t, strings.Contains(key, "team-sentinel-value"), "key %q carries request header value", key)
	}
	index, ok := rec.values[1].(varyIndex)
	mustIf(t, !ok || index.Generation == "" || rec.keys[1] != getKey(req), "second Set = %q %#v", rec.keys[1], rec.values[1])
	var decoded cachedResponse
	mustNoErr(t, rec.Get(context.Background(), getKey(req), &decoded))
	bad := decoded.Headers != nil || decoded.Body != nil || decoded.StatusCode != 0 || lookupStored(context.Background(), rec, req, getKey(req)) == nil
	mustLogIf(t, bad, "index decoded as %#v", decoded)
	mustLogIf(t, variantMatches(req, index.Vary), "index bare Vary names matched as a variant")
	variant, ok := rec.values[0].(cachedResponse)
	mustLogIf(t, !ok || variant.Headers["X-Origin"] == nil || string(variant.Body) != "team-sentinel-value", "variant = %#v", rec.values[0])
}

func TestVariantKeysSeparateFields(t *testing.T) {
	mustIf(t, variantKey("k", "g", []string{"A:1B:2", "B:"}) == variantKey("k", "g", []string{"A:1", "B:2B:"}), "variants with different fields share a key")
}

func TestVaryStarOnSecondLineNotStored(t *testing.T) {
	rec := &responseRecorder{header: http.Header{"Vary": {"Accept", "*"}}, body: &bytes.Buffer{}, statusCode: http.StatusOK}
	mustIf(t, isStoreable(rec, http.Header{}, false, false), "Vary: * on second Vary line was storeable")
}

func cacheReplayTest(t *testing.T, label string, decorate func(int, http.ResponseWriter), bodyPrefix, urlPath string, status int) {
	t.Helper()
	var hits atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if decorate != nil {
			decorate(int(n), w)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		fmt.Fprintf(w, "%s-%d", bodyPrefix, n)
	}))
	rec1 := serveReq(h, httptest.NewRequest(http.MethodGet, urlPath, nil))
	rec2 := serveReq(h, httptest.NewRequest(http.MethodGet, urlPath, nil))
	mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
		"SECURITY: [cache] %s. body1=%q body2=%q", label, rec1.Body.String(), rec2.Body.String())
}

func cacheHeaderPair(t *testing.T, label, header, urlPath, v1, v2, bodyPrefix string, setVary, failOnHit bool) {
	t.Helper()
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setVary {
			w.Header().Set("Vary", header)
		}
		_, _ = w.Write([]byte(bodyPrefix + r.Header.Get(header)))
	}))
	req1 := httptest.NewRequest(http.MethodGet, urlPath, nil)
	req1.Header.Set(header, v1)
	serveReq(h, req1)

	req2 := httptest.NewRequest(http.MethodGet, urlPath, nil)
	req2.Header.Set(header, v2)
	rec2 := serveReq(h, req2)
	mustIf(t, (failOnHit && rec2.Header().Get("X-Cache") == "HIT") || rec2.Body.String() != bodyPrefix+v2,
		"SECURITY: [cache] %s: second=%q (X-Cache=%q), want %q", label, rec2.Body.String(), rec2.Header().Get("X-Cache"), bodyPrefix+v2)
}

func cacheRequestDirectiveTest(t *testing.T, label, directive, bodyPrefix string) {
	t.Helper()
	var hits atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s-%d", bodyPrefix, hits.Add(1))
	}))
	rec1 := serveReq(h, httptest.NewRequest(http.MethodGet, "/refresh", nil))
	req2 := httptest.NewRequest(http.MethodGet, "/refresh", nil)
	req2.Header.Set("Cache-Control", directive)
	rec2 := serveReq(h, req2)
	mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
		"SECURITY: [cache] %s. body1=%q body2=%q", label, rec1.Body.String(), rec2.Body.String())
}

func TestCacheMiddleware_DoesNotCacheSetCookieResponses(t *testing.T) {
	cacheReplayTest(t, "response with Set-Cookie was cached and replayed", func(n int, w http.ResponseWriter) {
		http.SetCookie(w, &http.Cookie{Name: "session_id", Value: fmt.Sprintf("token-%d", n), Path: "/", HttpOnly: true})
	}, "request", "/account", http.StatusOK)
}

func TestCacheMiddleware_DoesNotCachePrivateResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: private response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "private, max-age=60")
	}, "private", "/profile", http.StatusOK)
}

func TestCacheMiddleware_DoesNotCacheNoStoreResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: no-store response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-store")
	}, "nostore", "/billing", http.StatusOK)
}

func TestCacheMiddleware_HonorsVaryAuthorization(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Authorization", "Authorization", "/me", "Bearer alice", "Bearer bob", "user=", true, false)
}

func TestCacheMiddleware_DoesNotCacheVaryStar(t *testing.T) {
	for _, varyVal := range []string{"*", "Accept-Language, *", " * "} {
		var hits atomic.Int32
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Vary", varyVal)
			fmt.Fprintf(w, "personalized-%d-for-%s", hits.Add(1), r.Header.Get("X-User"))
		}))
		req1 := httptest.NewRequest(http.MethodGet, "/me", nil)
		req1.Header.Set("X-User", "alice")
		rec1 := serveReq(h, req1)
		req2 := httptest.NewRequest(http.MethodGet, "/me", nil)
		req2.Header.Set("X-User", "bob")
		rec2 := serveReq(h, req2)
		mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
			"SECURITY: [cache] Vary:%q replayed cross-user: body2=%q X-Cache=%q", varyVal, rec2.Body.String(), rec2.Header().Get("X-Cache"))
	}
}

func TestCacheMiddleware_DoesNotCacheNoCacheResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: no-cache response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-cache")
	}, "nocache", "/statement", http.StatusOK)
}

func TestCacheMiddleware_HonorsVaryCookie(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Cookie", "Cookie", "/dashboard", "session=alice", "session=bob", "cookie=", true, false)
}

func TestCacheMiddleware_DoesNotCacheAuthorizationRequestsByDefault(t *testing.T) {
	cacheHeaderPair(t, "cached Authorization-bearing request by default", "Authorization", "/me", "Bearer alice", "Bearer bob", "auth=", false, true)
}

func TestCacheMiddleware_DoesNotCacheCookieAuthenticatedRequestsByDefault(t *testing.T) {
	cacheHeaderPair(t, "cached cookie-authenticated request by default", "Cookie", "/account", "session=alice", "session=bob", "cookie=", false, true)
}

func TestCacheMiddleware_DoesNotCacheServerErrors(t *testing.T) {
	cacheReplayTest(t, "500 response was cached and replayed", nil, "db-down", "/healthz", http.StatusInternalServerError)
}

func TestCacheMiddleware_HonorsVaryAcceptLanguage(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Accept-Language", "Accept-Language", "/landing", "en-US", "fr-FR", "lang=", true, false)
}

func TestCacheMiddleware_HonorsVaryOrigin(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Origin", "Origin", "/cors", "https://alice.example", "https://bob.example", "origin=", true, false)
}

func TestCacheMiddleware_RequestNoCacheBypassesStoredVariant(t *testing.T) {
	cacheRequestDirectiveTest(t, "request Cache-Control: no-cache did not bypass", "no-cache", "refresh")
}

func TestCacheMiddleware_RangeDoesNotPoisonFullGet(t *testing.T) {
	const full = "FULL-DOCUMENT-CONTENTS"
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-5/"+fmt.Sprint(len(full)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(full[:6]))
			return
		}
		_, _ = w.Write([]byte(full))
	}))
	reqRange := httptest.NewRequest(http.MethodGet, "/file", nil)
	reqRange.Header.Set("Range", "bytes=0-5")
	serveReq(h, reqRange)

	for range 2 {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/file", nil))
		mustIf(t, rec.Code == http.StatusPartialContent || rec.Body.String() != full,
			"SECURITY: [cache] 206 Range poisoned full GET: %d %q", rec.Code, rec.Body.String())
	}
}

func TestCacheMiddleware_DoesNotLeakAcrossHosts(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("host=" + r.Host))
	}))
	serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-a.app.com/dashboard", nil))
	recB := serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-b.app.com/dashboard", nil))
	mustIf(t, recB.Body.String() != "host=tenant-b.app.com", "SECURITY: [cache] cross-host leak: %q", recB.Body.String())
	recA2 := serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-a.app.com/dashboard", nil))
	mustIf(t, recA2.Body.String() != "host=tenant-a.app.com", "same-host caching regressed: %q", recA2.Body.String())
}

func TestCacheKeysEscapedSlashApart(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("path=" + r.URL.EscapedPath()))
	}))
	for _, p := range []string{"/a/b", "/a%2Fb"} {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, p, nil))
		mustIf(t, rec.Body.String() != "path="+p, "GET %s served %q (X-Cache=%s)", p, rec.Body.String(), rec.Header().Get("X-Cache"))
	}
}

func TestCacheMiddleware_RequestNoStoreBypassesStoredVariant(t *testing.T) {
	cacheRequestDirectiveTest(t, "request Cache-Control: no-store did not bypass", "no-store", "nostore-req")
}

func TestCacheMiddleware_DoesNotCacheEmbedGrantResponses(t *testing.T) {
	var n atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		subject := "alice"
		if n.Add(1) > 1 {
			subject = "bob"
		}
		_, _ = w.Write([]byte(subject))
	}))
	get := func(grant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/reports", nil)
		req.Header.Set("X-Gofastr-Embed", grant)
		return serveReq(h, req)
	}
	first, second := get("emg_alice-grant"), get("emg_bob-grant")
	mustIf(t, second.Body.String() == first.Body.String(), "second grant holder received first response (%q)", second.Body.String())
	mustLogIf(t, second.Header().Get("X-Cache") == "HIT", "X-Cache = HIT for grant-authenticated request")
}

func TestRedisCache_BackendErrorNotMiss(t *testing.T) {
	for _, o := range []struct {
		name string
		err  error
	}{
		{"connection refused", errors.New("dial tcp 127.0.0.1:6379: connect: connection refused")},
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
	err := GetOrSet(context.Background(), NewRedisCache(&stubRedisClient{getErr: errors.New("connection refused")}), "hot-key", time.Minute, &got,
		func(context.Context) (any, error) { loads++; return "loaded", nil })
	mustIf(t, err == nil, "expected outage to surface as error")
	mustIf(t, errors.Is(err, ErrCacheMiss), "SECURITY: [cache] GetOrSet reported outage as ErrCacheMiss (%v, loads=%d)", err, loads)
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

func TestCacheMiddleware_VaryAllHeaderValues(t *testing.T) {
	run := func(t *testing.T, prime, probe []string, want string) {
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Vary", "X-Team")
			_, _ = w.Write([]byte(strings.Join(r.Header.Values("X-Team"), ",")))
		}))
		get := func(vals []string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
			for _, v := range vals {
				req.Header.Add("X-Team", v)
			}
			return serveReq(h, req)
		}
		get(prime)
		rec := get(probe)
		mustIf(t, rec.Body.String() != want, "SECURITY: [cache] Vary multi-value got %q (X-Cache=%s), want %q", rec.Body.String(), rec.Header().Get("X-Cache"), want)
	}
	t.Run("single-value request must not receive multi-value variant", func(t *testing.T) {
		run(t, []string{"alpha", "omega"}, []string{"alpha"}, "alpha")
	})
	t.Run("multi-value request must not receive single-value variant", func(t *testing.T) {
		run(t, []string{"alpha"}, []string{"alpha", "omega"}, "alpha,omega")
	})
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

func TestCacheMiddleware_DoesNotCache304(t *testing.T) {
	const fullBody = "FULL-REPRESENTATION"
	origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Cache-Control", "max-age=60")
		inm := r.Header.Get("If-None-Match")
		if inm == `"v1"` || inm == "*" || r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(fullBody))
	})
	for _, p := range []struct {
		name, key, val string
	}{
		{"if-none-match exact", "If-None-Match", `"v1"`},
		{"if-none-match wildcard", "If-None-Match", "*"},
		{"if-modified-since", "If-Modified-Since", "Wed, 21 Oct 2099 07:28:00 GMT"},
	} {
		t.Run(p.name, func(t *testing.T) {
			h := CacheMiddleware(newMemCache(t), time.Minute)(origin)
			prime := httptest.NewRequest(http.MethodGet, "/page", nil)
			prime.Header.Set(p.key, p.val)
			mustIf(t, serveReq(h, prime).Code != http.StatusNotModified, "prime want 304")
			victim := serveReq(h, httptest.NewRequest(http.MethodGet, "/page", nil))
			mustLogIf(t, victim.Code != http.StatusOK || victim.Body.String() != fullBody,
				"SECURITY: [cache-304] unconditional GET got %d %q (X-Cache=%q)", victim.Code, victim.Body.String(), victim.Header().Get("X-Cache"))
		})
	}
}

func TestCacheMiddleware_StoreableStatuses(t *testing.T) {
	for _, tc := range []struct {
		status    int
		storeable bool
	}{
		{http.StatusOK, true}, {http.StatusCreated, true}, {http.StatusNoContent, true},
		{http.StatusPartialContent, false}, {http.StatusMultiStatus, true}, {http.StatusMultipleChoices, true},
		{http.StatusMovedPermanently, true}, {http.StatusFound, true}, {http.StatusSeeOther, true},
		{http.StatusNotModified, false}, {http.StatusTemporaryRedirect, true}, {http.StatusPermanentRedirect, true},
		{http.StatusBadRequest, false}, {http.StatusNotFound, false}, {http.StatusInternalServerError, false},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			rec := &responseRecorder{header: make(http.Header), statusCode: tc.status}
			got := isStoreable(rec, http.Header{}, false, false)
			mustLogIf(t, got != tc.storeable, "SECURITY: [cache-304] isStoreable(%d) = %v, want %v", tc.status, got, tc.storeable)
		})
	}
	partial := &responseRecorder{header: http.Header{"Content-Range": {"bytes 0-5/20"}}, statusCode: http.StatusOK}
	mustLogIf(t, isStoreable(partial, http.Header{}, false, false), "isStoreable stored a 200 with Content-Range")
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

func TestCacheSkipsAPIKeyRequests(t *testing.T) {
	cacheHeaderPair(t, "middleware cached X-API-Key request by default", "X-API-Key", "/me", "ak-alice", "ak-bob", "key=", false, true)
}

func checkCredIsolation(t *testing.T, name string, lines []string) {
	t.Helper()
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "for:%s", strings.Join(r.Header.Values(name), ","))
	}))
	get := func(vals []string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		for _, v := range vals {
			req.Header.Add(name, v)
		}
		return serveReq(h, req)
	}
	credBody := "for:" + strings.Join(lines, ",")
	get(lines)
	anon := get(nil)
	mustIf(t, anon.Header().Get("X-Cache") == "HIT" || anon.Body.String() != "for:", "%s %q: anon got %q (%q)", name, lines, anon.Body.String(), anon.Header().Get("X-Cache"))
	cred := get(lines)
	mustIf(t, cred.Header().Get("X-Cache") == "HIT" || cred.Body.String() != credBody, "%s %q: cred got %q (%q)", name, lines, cred.Body.String(), cred.Header().Get("X-Cache"))
}

func TestCredentialedAndAnonymousNeverShareAnEntry(t *testing.T) {
	for _, name := range credheader.Names() {
		for _, lines := range [][]string{{"alice"}, {"", "alice"}} {
			checkCredIsolation(t, name, lines)
		}
	}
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

func plainGet() *http.Request { return httptest.NewRequest(http.MethodGet, "/page", nil) }

func okBody(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("per-user")) }

func serveReq(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func countingCache(t *testing.T, outer func(http.ResponseWriter), h http.HandlerFunc) (http.Handler, *int) {
	t.Helper()
	runs := new(int)
	inner := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*runs++
		h(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if outer != nil {
			outer(w)
		}
		inner.ServeHTTP(w, r)
	}), runs
}

func serveTwice(t *testing.T, h http.Handler, req func() *http.Request) string {
	t.Helper()
	var last string
	for range 2 {
		last = serveReq(h, req()).Header().Get("X-Cache")
	}
	return last
}

// stubRedisClient stands in for one Redis server shared by several RedisCache instances.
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
	miss := NewRedisCache(&stubRedisClient{getErr: fmt.Errorf("pool: %w", ErrCacheMiss)}).Get(ctx, "k", &got)
	mustIf(t, !errors.Is(miss, ErrCacheMiss) || strings.Contains(miss.Error(), "redis get"), "a client's own miss = %v", miss)
}

type closingCache struct {
	Cache
	err    error
	closed int
}

func (c *closingCache) Close() error { c.closed++; return c.err }

func TestBatteryHandsOutItsCacheAndClosesOneThatCanFail(t *testing.T) {
	ctx := context.Background()
	inner := &closingCache{Cache: newMemCache(t), err: errors.New("flush failed")}
	b := NewBattery(inner)
	mustIf(t, b.Cache() != Cache(inner), "Cache() = %v, want the wrapped cache", b.Cache())
	mustNoErr(t, b.Init(nil))
	mustNoErr(t, b.OnStart(ctx))
	mustIf(t, inner.closed != 0, "the cache was closed %d times before OnStop", inner.closed)
	err := b.OnStop(ctx)
	mustIf(t, err != inner.err || inner.closed != 1, "OnStop = %v after %d closes, want the cache's error after one", err, inner.closed)
}
