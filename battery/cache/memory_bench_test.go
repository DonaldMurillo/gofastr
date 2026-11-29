package cache

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func BenchmarkMemoryCacheSetAt100000(b *testing.B) {
	const entries = 100_000
	for _, tc := range []struct {
		name       string
		maxEntries int
		newKey     bool
	}{
		{"bounded/new-key", entries, true},
		{"bounded/existing-key", entries, false},
		{"uncapped/new-key", 0, true},
		{"uncapped/existing-key", 0, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.Background()
			c := NewMemoryCache(WithMaxEntries(tc.maxEntries), WithTTL(time.Hour), WithCleanupInterval(0))
			defer c.Close()
			for i := range entries {
				if err := c.Set(ctx, strconv.Itoa(i), i, 0); err != nil {
					b.Fatal(err)
				}
			}

			keys := make([]string, b.N)
			for i := range keys {
				if tc.newKey {
					keys[i] = strconv.Itoa(entries + i)
				} else {
					keys[i] = strconv.Itoa(i % entries)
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
