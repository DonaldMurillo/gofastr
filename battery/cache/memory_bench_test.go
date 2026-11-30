package cache

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func BenchmarkMemoryCacheSetCapacity(b *testing.B) {
	for _, tc := range []struct {
		name       string
		entries    int
		maxEntries int
		newKey     bool
	}{
		{"bounded-1000/new-key", 1_000, 1_000, true},
		{"bounded-100000/new-key", 100_000, 100_000, true},
		{"bounded-100000/existing-key", 100_000, 100_000, false},
		{"uncapped-100000/new-key", 100_000, 0, true},
		{"uncapped-100000/existing-key", 100_000, 0, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.Background()
			c := NewMemoryCache(WithMaxEntries(tc.maxEntries), WithTTL(time.Hour), WithCleanupInterval(0))
			defer c.Close()
			for i := range tc.entries {
				if err := c.Set(ctx, strconv.Itoa(i), i, 0); err != nil {
					b.Fatal(err)
				}
			}

			keys := make([]string, b.N)
			for i := range keys {
				if tc.newKey {
					keys[i] = strconv.Itoa(tc.entries + i)
				} else {
					keys[i] = strconv.Itoa(i % tc.entries)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i, key := range keys {
				if err := c.Set(ctx, key, i, 0); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
		})
	}
}
