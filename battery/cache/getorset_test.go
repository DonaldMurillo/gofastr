package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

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
