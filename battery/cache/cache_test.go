package cache

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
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
		_ = c.Set(ctx, "k", 1, time.Hour)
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
