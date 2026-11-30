package cache

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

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
