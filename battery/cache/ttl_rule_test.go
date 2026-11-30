package cache

import (
	"context"
	"testing"
	"time"
)

func TestSetTTLRuleIsShared(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		def, ttl, want time.Duration
	}{
		{0, 0, 0},
		{time.Minute, 0, time.Minute},
		{time.Minute, 30 * time.Second, 30 * time.Second},
		{0, time.Hour, time.Hour},
		{time.Minute, -time.Second, -time.Second},
		{-time.Second, 0, -time.Second},
		{time.Minute, -1, -1},
	} {
		if got := applyOptions(WithTTL(tc.def)).ttlFor(tc.ttl); got != tc.want {
			t.Errorf("ttlFor(default %v, ttl %v) = %v, want %v", tc.def, tc.ttl, got, tc.want)
		}
		mc := NewMemoryCache(WithTTL(tc.def), WithCleanupInterval(time.Hour))
		cl := newGoRedisLikeClient()
		rc := NewRedisCache(cl, WithTTL(tc.def))
		for _, c := range []Cache{mc, rc} {
			_ = c.Set(ctx, "k", 1, time.Hour)
			if err := c.Set(ctx, "k", 2, tc.ttl); err != nil {
				t.Fatal(err)
			}
		}
		mc.mu.Lock()
		e, stored := mc.items[mc.prefixedKey("k")]
		var memTTL time.Duration
		if stored && !e.expiresAt.IsZero() {
			memTTL = time.Until(e.expiresAt).Round(time.Second)
		}
		mc.mu.Unlock()
		mc.Close()
		_, redisStored := cl.vals["k"]
		redisTTL := cl.ttls[len(cl.ttls)-1]
		if tc.want < 0 {
			if stored || redisStored {
				t.Errorf("default %v, ttl %v: memory kept %v, redis kept %v; an expired Set drops the key", tc.def, tc.ttl, stored, redisStored)
			}
			continue
		}
		if !stored || memTTL != tc.want {
			t.Errorf("default %v, ttl %v: memory stored %v with ttl %v, want %v", tc.def, tc.ttl, stored, memTTL, tc.want)
		}
		if !redisStored || redisTTL != tc.want {
			t.Errorf("default %v, ttl %v: redis stored %v with ttl %v, want %v", tc.def, tc.ttl, redisStored, redisTTL, tc.want)
		}
	}
}
