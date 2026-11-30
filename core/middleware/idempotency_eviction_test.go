package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestMemoryIdempotencyEvictsExpiredBeforeLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const hold = idemReapEvery / 2
		const capacity = 11
		s := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(capacity), WithMemoryIdempotencyInFlightTTL(hold))
		ctx := context.Background()
		claimIdempotencyKey(t, s, "completed")
		time.Sleep(hold / 2)
		claimIdempotencyKey(t, s, "abandoned")
		resp := &IdempotentResponse{Status: http.StatusCreated}
		if err := s.Finish(ctx, "completed", "fp", resp); err != nil {
			t.Fatal(err)
		}
		time.Sleep(hold / 2)
		for i := range capacity - 2 {
			claimIdempotencyKey(t, s, strconv.Itoa(i))
		}
		time.Sleep(hold / 2)
		claimIdempotencyKey(t, s, "new")
		if replay, ok, err := s.Begin(ctx, "completed", "fp"); err != nil || !ok || replay != resp {
			t.Fatalf("live completed key lost its replay at capacity: replay=%v, ok=%v, err=%v", replay, ok, err)
		}
	})
}

func TestMemoryIdempotencyEvictsExpiredCompletionBeforeLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = idemReapEvery / 4
		s := NewMemoryIdempotencyStore(ttl, WithMemoryStoreMaxEntries(3), WithMemoryIdempotencyInFlightTTL(idemReapEvery))
		ctx := context.Background()
		claimIdempotencyKey(t, s, "in-flight")
		time.Sleep(ttl / 4)
		claimIdempotencyKey(t, s, "short-lived")
		resp := &IdempotentResponse{Status: http.StatusCreated}
		if err := s.Finish(ctx, "short-lived", "fp", resp); err != nil {
			t.Fatal(err)
		}
		time.Sleep(ttl / 4)
		claimIdempotencyKey(t, s, "live")
		if err := s.Finish(ctx, "live", "fp", resp); err != nil {
			t.Fatal(err)
		}
		time.Sleep(ttl / 4)
		if _, ok, err := s.Begin(ctx, "short-lived", "fp"); err != nil || !ok {
			t.Fatalf("expected to refresh short-lived key's last access: ok=%v, err=%v", ok, err)
		}
		time.Sleep(ttl / 2)
		claimIdempotencyKey(t, s, "new")
		if _, ok, err := s.Begin(ctx, "live", "fp"); err != nil || !ok {
			t.Fatalf("live completed key lost its replay at capacity: ok=%v, err=%v", ok, err)
		}
	})
}

func TestMemoryIdempotencyExpiryIndexFollowsEntryRemoval(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, IdempotencyStore)
	}{
		{"expired claim replaced", func(t *testing.T, s IdempotencyStore) {
			time.Sleep(idemReapEvery / 2)
			claimIdempotencyKey(t, s, "old")
		}},
		{"released", func(t *testing.T, s IdempotencyStore) {
			if err := s.Finish(context.Background(), "old", "fp", nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversized response", func(t *testing.T, s IdempotencyStore) {
			if err := s.Finish(context.Background(), "old", "fp", &IdempotentResponse{Body: []byte("too big")}); err != nil {
				t.Fatal(err)
			}
		}},
		{"live eviction", func(t *testing.T, s IdempotencyStore) {
			claimIdempotencyKey(t, s, "second")
			claimIdempotencyKey(t, s, "third")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(2), WithMemoryStoreMaxEntryBytes(1), WithMemoryIdempotencyInFlightTTL(idemReapEvery/2)).(*memoryIdempotencyStore)
				claimIdempotencyKey(t, s, "old")
				tc.run(t, s)
				if s.expiries.Len() != len(s.entries) {
					t.Fatalf("expiry index holds %d entries, store holds %d", s.expiries.Len(), len(s.entries))
				}
				for i, e := range s.expiries.Entries() {
					if s.entries[e.key] != e || e.expiryIndex != i {
						t.Fatalf("expiry index out of sync for key %q at position %d", e.key, i)
					}
				}
			})
		})
	}
}

func claimIdempotencyKey(t *testing.T, s IdempotencyStore, key string) {
	t.Helper()
	if _, ok, err := s.Begin(context.Background(), key, "fp"); err != nil || ok {
		t.Fatalf("Begin(%q): want a fresh claim, got replay=%v, err=%v", key, ok, err)
	}
}

func BenchmarkMemoryIdempotencyBeginCapacity(b *testing.B) {
	for _, capacity := range []int{defaultMaxIdemEntries / 100, defaultMaxIdemEntries} {
		for _, expired := range []bool{false, true} {
			b.Run(fmt.Sprintf("cap=%d/expired=%t", capacity, expired), func(b *testing.B) {
				ctx := context.Background()
				resp := &IdempotentResponse{Status: http.StatusCreated}
				keys := make([]string, capacity)
				for i := range keys {
					keys[i] = strconv.Itoa(i)
				}
				hold := time.Hour
				if expired {
					hold = time.Nanosecond
				}
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					s := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(capacity), WithMemoryIdempotencyInFlightTTL(hold))
					for _, key := range keys[:capacity-1] {
						_, _, _ = s.Begin(ctx, key, "fp")
						_ = s.Finish(ctx, key, "fp", resp)
					}
					_, _, _ = s.Begin(ctx, keys[capacity-1], "fp")
					b.StartTimer()
					_, _, _ = s.Begin(ctx, "new", "fp")
				}
			})
		}
	}
}
