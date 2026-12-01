package middleware

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestBoundedMapsShedToLowWater(t *testing.T) {
	for _, limit := range []int{10, 37, 200} {
		buckets := newBucketStoreCapped(5, time.Hour, 1, limit)
		for i := range limit + 1 {
			buckets.take(fmt.Sprint("k", i))
		}
		if got, want := len(buckets.buckets), limit*9/10; got != want {
			t.Errorf("rate limit, cap %d: %d buckets after shedding, want %d", limit, got, want)
		}

		idem := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(limit)).(*memoryIdempotencyStore)
		for i := range limit + 1 {
			if _, _, err := idem.Begin(context.Background(), fmt.Sprint("k", i), "fp"); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := len(idem.entries), limit*9/10+1; got != want {
			t.Errorf("idempotency, cap %d: %d entries after shedding and the new claim, want %d", limit, got, want)
		}
	}
}
