package cache

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestMemoryCacheExpiresAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewMemoryCache(WithMaxEntries(2), WithCleanupInterval(0))
		defer c.Close()
		ctx := t.Context()
		set := func(key string, ttl time.Duration) {
			t.Helper()
			if err := c.Set(ctx, key, key, ttl); err != nil {
				t.Fatal(err)
			}
		}
		set("live", 0)
		set("expired", time.Second)
		time.Sleep(time.Second)
		if got := c.Len(); got != 1 {
			t.Errorf("Len at deadline = %d, want 1", got)
		}
		set("new", time.Second)
		if ok, err := c.Exists(ctx, "live"); err != nil || !ok {
			t.Errorf("live entry evicted at expiry boundary: Exists = %t, %v", ok, err)
		}
		time.Sleep(time.Second)
		var got string
		if err := c.Get(ctx, "new", &got); err != ErrCacheMiss {
			t.Errorf("Get at deadline = %q, %v, want ErrCacheMiss", got, err)
		}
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
		t.Run(tc.name, func(t *testing.T) {
			checkSetAtCapacityExpiryBudget(t, tc.expired, tc.inserts)
		})
	}
}

func checkSetAtCapacityExpiryBudget(t *testing.T, expired, inserts int) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const capacity = 10_000
		c := NewMemoryCache(WithMaxEntries(capacity), WithTTL(time.Hour), WithCleanupInterval(0))
		defer c.Close()
		set := func(i int, ttl time.Duration) {
			t.Helper()
			if err := c.Set(t.Context(), strconv.Itoa(i), i, ttl); err != nil {
				t.Fatal(err)
			}
		}
		for i := range capacity {
			ttl := time.Duration(0)
			if i >= capacity-expired {
				ttl = time.Second
			}
			set(i, ttl)
		}
		time.Sleep(2 * time.Second)

		checks := 0
		c.expiryChecks = &checks
		for i := range inserts {
			set(capacity+i, 0)
		}
		if limit := expired + inserts; checks == 0 || checks > limit {
			t.Fatalf("expiry checks for %d at-capacity Set calls = %d, want 1..%d", inserts, checks, limit)
		}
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
			{"oldest", 0},
			{"later-expiry", 2 * time.Second},
			{"long-lived", time.Hour},
			{"first-expiry", time.Second},
		} {
			if err := c.Set(ctx, entry.key, entry.key, entry.ttl); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(3 * time.Second)
		if err := c.Set(ctx, "new", "new", time.Hour); err != nil {
			t.Fatal(err)
		}

		for _, key := range []string{"oldest", "long-lived", "new"} {
			var got string
			if err := c.Get(ctx, key, &got); err != nil || got != key {
				t.Errorf("Get(%q) = (%q, %v), want (%q, nil)", key, got, err, key)
			}
		}
		for _, key := range []string{"first-expiry", "later-expiry"} {
			if _, found := c.items[key]; found {
				t.Errorf("expired key %q still stored after insertion", key)
			}
		}
		if got := c.lruList.Len(); got != 3 {
			t.Errorf("LRU length = %d, want 3", got)
		}
		checkExpiryHeap(t, c, 2)
	})
}

func TestMemoryCacheExpiryHeapTracksEntryChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := NewMemoryCache(WithMaxEntries(3), WithCleanupInterval(10*time.Second))
		defer c.Close()

		set := func(key string, ttl time.Duration) {
			t.Helper()
			if err := c.Set(ctx, key, key, ttl); err != nil {
				t.Fatal(err)
			}
		}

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
		if exists, err := c.Exists(ctx, "a"); err != nil || exists {
			t.Errorf("Exists after LRU eviction = (%v, %v), want (false, nil)", exists, err)
		}
		checkExpiryHeap(t, c, 3)
		if err := c.Delete(ctx, "c"); err != nil {
			t.Fatal(err)
		}
		checkExpiryHeap(t, c, 2)
		set("d", -time.Second)
		checkExpiryHeap(t, c, 1)

		set("get", time.Second)
		set("exists", time.Second)
		time.Sleep(2 * time.Second)
		var got string
		if err := c.Get(ctx, "get", &got); err != ErrCacheMiss {
			t.Errorf("Get expired key: %v, want ErrCacheMiss", err)
		}
		checkExpiryHeap(t, c, 2)
		if exists, err := c.Exists(ctx, "exists"); err != nil || exists {
			t.Errorf("Exists expired key = (%v, %v), want (false, nil)", exists, err)
		}
		checkExpiryHeap(t, c, 1)

		set("sweep", time.Second)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		checkExpiryHeap(t, c, 1)
		c.mu.RLock()
		_, found := c.items["sweep"]
		c.mu.RUnlock()
		if found {
			t.Error("periodic sweep did not remove expired key")
		}

		if err := c.Clear(ctx); err != nil {
			t.Fatal(err)
		}
		checkExpiryHeap(t, c, 0)
		set("b", time.Hour)
		checkExpiryHeap(t, c, 1)
	})
}

func checkExpiryHeap(t *testing.T, c *MemoryCache, want int) {
	t.Helper()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if got := c.expiries.Len(); got != want {
		t.Fatalf("expiry heap length = %d, want %d", got, want)
	}
	entries := c.expiries.Entries()
	for i, entry := range entries {
		if entry.heapIndex != i || entry.lru == nil || c.items[entry.lru.Value.(string)] != entry || entry.expiresAt.IsZero() {
			t.Fatalf("expiry heap entry %d is not indexed to the current TTL entry", i)
		}
		if i > 0 && entry.expiresAt.Before(entries[(i-1)/2].expiresAt) {
			t.Errorf("expiry heap entry %d expires before its parent", i)
		}
	}
}
