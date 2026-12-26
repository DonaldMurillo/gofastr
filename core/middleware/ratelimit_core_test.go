package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

var rateLimitBudgetHdrs = []string{"RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset"}

func countingRateLimiter(cfg RateLimitConfig) (http.Handler, *atomic.Int32) {
	var hits atomic.Int32
	h := RateLimit(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	return h, &hits
}

func serveAddr(h http.Handler, remoteAddr string, hdrKV ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for i := 0; i+1 < len(hdrKV); i += 2 {
		req.Header.Add(hdrKV[i], hdrKV[i+1])
	}
	return serveReq(h, req)
}

func assertNoBudgetHeaders(t *testing.T, hdr http.Header, ctx string) {
	t.Helper()
	for _, k := range rateLimitBudgetHdrs {
		if v := hdr.Get(k); v != "" {
			t.Errorf("%s: %s present (%q) with OmitBudgetHeaders=true", ctx, k, v)
		}
	}
}

func appendingProxyLimiter() http.Handler {
	return RateLimit(RateLimitConfig{
		Capacity: 2, RefillEvery: time.Minute, RefillBy: 1,
		TrustProxyHeaders: true, TrustedProxies: []string{"10.0.0.1", "10.0.1.0/24"},
	})(okHandler)
}

func viaProxy(h http.Handler, xff ...string) int {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	for _, v := range xff {
		req.Header.Add("X-Forwarded-For", v)
	}
	return serveReq(h, req).Code
}

func drainBucket(s *bucketStore, key string, n int) int {
	allowed := 0
	for range n {
		if ok, _, _, _ := s.take(key); ok {
			allowed++
		}
	}
	return allowed
}

func TestRateLimit_BurstThenDenied(t *testing.T) {
	h, _ := countingRateLimiter(RateLimitConfig{Capacity: 3, RefillEvery: time.Hour, RefillBy: 1})
	for i := range 3 {
		if rec := serveAddr(h, "10.0.0.1:1234"); rec.Code != http.StatusOK {
			t.Fatalf("burst %d: got %d", i, rec.Code)
		}
	}
	rec := serveAddr(h, "10.0.0.1:1234")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("4th request: code=%d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestRateLimit_KeyIsolation(t *testing.T) {
	h, hits := countingRateLimiter(RateLimitConfig{Capacity: 1, RefillEvery: time.Hour, RefillBy: 1})
	for _, addr := range []string{"10.0.0.1:1234", "10.0.0.2:5678"} {
		if rec := serveAddr(h, addr); rec.Code != http.StatusOK {
			t.Fatalf("addr %s: got %d", addr, rec.Code)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2", hits.Load())
	}
	if rec := serveAddr(h, "10.0.0.1:9999"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("reused IP got %d, want 429", rec.Code)
	}
}

func TestRateLimit_RefillsOverTime(t *testing.T) {
	h, _ := countingRateLimiter(RateLimitConfig{Capacity: 1, RefillEvery: 50 * time.Millisecond, RefillBy: 1})
	if rec := serveAddr(h, "10.0.0.3:1234"); rec.Code != http.StatusOK {
		t.Fatalf("first: %d", rec.Code)
	}
	if rec := serveAddr(h, "10.0.0.3:1234"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("immediate retry: %d", rec.Code)
	}
	time.Sleep(75 * time.Millisecond)
	if rec := serveAddr(h, "10.0.0.3:1234"); rec.Code != http.StatusOK {
		t.Fatalf("post-refill: %d", rec.Code)
	}
}

func TestRateLimit_BudgetHeadersAllowed(t *testing.T) {
	h, _ := countingRateLimiter(RateLimitConfig{Capacity: 5, RefillEvery: time.Hour, RefillBy: 1})
	rec := serveAddr(h, "10.0.0.9:1")
	if rec.Code != http.StatusOK || rec.Header().Get("RateLimit-Limit") != "5" || rec.Header().Get("RateLimit-Remaining") != "4" {
		t.Fatalf("unexpected allowed headers: code=%d hdr=%v", rec.Code, rec.Header())
	}
	if n, err := strconv.Atoi(rec.Header().Get("RateLimit-Reset")); err != nil || n <= 0 {
		t.Fatalf("RateLimit-Reset = %q (err=%v), want > 0", rec.Header().Get("RateLimit-Reset"), err)
	}
}

func TestRateLimit_BudgetHeaders429(t *testing.T) {
	h, _ := countingRateLimiter(RateLimitConfig{Capacity: 1, RefillEvery: time.Hour, RefillBy: 1})
	serveAddr(h, "10.0.0.9:1")
	rec := serveAddr(h, "10.0.0.9:1")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("RateLimit-Limit") != "1" ||
		rec.Header().Get("RateLimit-Remaining") != "0" || rec.Header().Get("RateLimit-Reset") == "" ||
		rec.Header().Get("Retry-After") == "" {
		t.Fatalf("unexpected 429 headers: code=%d hdr=%v", rec.Code, rec.Header())
	}
}

func TestRateLimit_ResetFullIsZero(t *testing.T) {
	s := newBucketStore(10, time.Second, 2)
	now := time.Now()
	if s.timeToFull(10, now, now) != 0 || s.timeToFull(11, now, now) != 0 {
		t.Error("full or over-full bucket reset must be 0")
	}
	prev := time.Duration(0)
	for rem := 9; rem >= 0; rem-- {
		d := s.timeToFull(rem, now, now)
		if d < prev {
			t.Errorf("reset decreased at remaining=%d: %v < %v", rem, d, prev)
		}
		prev = d
	}
	if d := s.timeToFull(8, now, now); d != time.Second {
		t.Errorf("reset for deficit 2 = %v, want 1s", d)
	}
}

func TestRateLimit_OmitBudgetHeaders(t *testing.T) {
	h, _ := countingRateLimiter(RateLimitConfig{Capacity: 1, RefillEvery: time.Hour, RefillBy: 1, OmitBudgetHeaders: true})
	okRec := serveAddr(h, "10.0.0.9:1")
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", okRec.Code)
	}
	assertNoBudgetHeaders(t, okRec.Header(), "allowed")

	denyRec := serveAddr(h, "10.0.0.9:1")
	if denyRec.Code != http.StatusTooManyRequests || denyRec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After, got code=%d retry=%q", denyRec.Code, denyRec.Header().Get("Retry-After"))
	}
	assertNoBudgetHeaders(t, denyRec.Header(), "429")
}

func TestStripPort_PreservesBareIPv6(t *testing.T) {
	cases := []struct{ in, want string }{
		{"::1", "::1"},
		{"2001:db8::1", "2001:db8::1"},
		{"2001:db8::ab", "2001:db8::ab"},
		{"[::1]:8080", "::1"},
		{"[2001:db8::1]:1234", "2001:db8::1"},
		{"10.0.0.1:9000", "10.0.0.1"},
		{"10.0.0.1", "10.0.0.1"},
	}
	for _, tc := range cases {
		if got := stripPort(tc.in); got != tc.want {
			t.Errorf("stripPort(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRateLimit_XFFRotationDoesNotBypass(t *testing.T) {
	srv, allowed := countingRateLimiter(RateLimitConfig{Capacity: 3, RefillEvery: time.Minute, RefillBy: 1})
	for i := range 10 {
		serveAddr(srv, "", "X-Forwarded-For", fmt.Sprintf("1.2.3.%d", i))
	}
	if allowed.Load() > 3 {
		t.Errorf("XFF rotation bypassed rate limit: %d allowed (cap 3)", allowed.Load())
	}
}

func TestRateLimit_ConcurrentBurstCapped(t *testing.T) {
	srv, allowed := countingRateLimiter(RateLimitConfig{Capacity: 5, RefillEvery: time.Minute, RefillBy: 1})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { serveReq(srv, httptest.NewRequest(http.MethodGet, "/", nil)) })
	}
	wg.Wait()
	if allowed.Load() > 5 {
		t.Errorf("concurrent burst allowed %d (cap 5)", allowed.Load())
	}
}

func TestRateLimit_HexIPNormalizesToSameBucket(t *testing.T) {
	srv, allowed := countingRateLimiter(RateLimitConfig{Capacity: 2, RefillEvery: time.Minute, RefillBy: 1})
	for _, addr := range []string{"1.2.3.4:1234", "1.2.3.4:5678"} {
		serveAddr(srv, addr)
	}
	if allowed.Load() != 2 {
		t.Errorf("same-IP different-port allowed %d, want 2", allowed.Load())
	}
}

func TestRateLimit_HeaderSplitKeyCollision(t *testing.T) {
	srv, allowed := countingRateLimiter(RateLimitConfig{Capacity: 2, RefillEvery: time.Minute, RefillBy: 1})
	serveAddr(srv, "", "X-Forwarded-For", "1.2.3.4")
	serveAddr(srv, "", "X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	if allowed.Load() != 2 {
		t.Errorf("XFF comma-split allowed %d, want 2", allowed.Load())
	}
}

func TestRateLimit_NoProxyXFFSpoofing(t *testing.T) {
	srv, allowed := countingRateLimiter(RateLimitConfig{Capacity: 2, RefillEvery: time.Minute, RefillBy: 1})
	for i := range 5 {
		serveAddr(srv, "10.0.0.1:1234", "X-Forwarded-For", fmt.Sprintf("spoofed-%d", i))
	}
	if allowed.Load() > 2 {
		t.Errorf("XFF spoofing bypassed rate limit: %d allowed (cap 2)", allowed.Load())
	}
}

func TestRateLimit_RetryAfterCoversTick(t *testing.T) {
	cases := []struct {
		name               string
		capacity, refillBy int
		refillEvery        time.Duration
		minHonest          int
	}{
		{"bulk tick 5/10s", 5, 5, 10 * time.Second, 8},
		{"default shape 60/60s", 60, 60, 60 * time.Second, 55},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := RateLimit(RateLimitConfig{Capacity: tc.capacity, RefillEvery: tc.refillEvery, RefillBy: tc.refillBy})(okHandler)
			for range tc.capacity {
				serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
			}
			rr := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
			got, err := strconv.Atoi(rr.Header().Get("Retry-After"))
			if rr.Code != http.StatusTooManyRequests || err != nil || got < tc.minHonest {
				t.Fatalf("code=%d Retry-After=%q (err=%v), want 429 and >= %ds", rr.Code, rr.Header().Get("Retry-After"), err, tc.minHonest)
			}
		})
	}
}

func TestRateLimitFullBucketRestartsClock(t *testing.T) {
	cases := []struct {
		name             string
		capacity, refill int
		quiet            time.Duration
	}{
		{"default refill, tick about to land", 60, 60, 119900 * time.Millisecond},
		{"one token per tick", 5, 1, 10*time.Minute - 100*time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newBucketStore(tc.capacity, time.Minute, tc.refill)
			s.take("k")
			s.buckets["k"].lastSeen = time.Now().Add(-tc.quiet)
			allowed := drainBucket(s, "k", tc.capacity)
			time.Sleep(150 * time.Millisecond)
			allowed += drainBucket(s, "k", tc.capacity)
			if allowed != tc.capacity {
				t.Fatalf("allowed %d in one burst, want %d", allowed, tc.capacity)
			}
		})
	}
}

func TestRateLimitPartialRefillKeepsClock(t *testing.T) {
	s := newBucketStore(5, time.Minute, 1)
	drainBucket(s, "k", 5)
	s.buckets["k"].lastSeen = time.Now().Add(-90 * time.Second)
	if ok, _, _, _ := s.take("k"); !ok {
		t.Fatal("landed tick token was refused")
	}
	if since := time.Since(s.buckets["k"].lastSeen); since < 29*time.Second || since > 31*time.Second {
		t.Fatalf("tick clock moved: %v into tick, want ~30s", since)
	}
}

func TestRateLimit_IPv6Slash64SharesOneBucket(t *testing.T) {
	for name, cfg := range map[string]RateLimitConfig{
		"default key":     {Capacity: 3, RefillEvery: time.Minute, RefillBy: 1},
		"proxy-aware key": {Capacity: 3, RefillEvery: time.Minute, RefillBy: 1, TrustProxyHeaders: true, TrustedProxies: []string{"10.0.0.1"}},
	} {
		t.Run(name, func(t *testing.T) {
			srv, allowed := countingRateLimiter(cfg)
			for i := range 10 {
				if cfg.TrustProxyHeaders {
					serveAddr(srv, "10.0.0.1:443", "X-Forwarded-For", fmt.Sprintf("2600:1f18:1:2::%x", i+1))
				} else {
					serveAddr(srv, fmt.Sprintf("[2001:db8:1:2::%x]:4711", i+1))
				}
			}
			if allowed.Load() != 3 {
				t.Fatalf("10 IPv6 /64 requests allowed %d, want 3", allowed.Load())
			}
		})
	}
}

func TestDefaultRateLimitKey_CollapsesIPv6Only(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9:4711":          "203.0.113.9",
		"[2001:db8:1:2::5]:4711":    "2001:db8:1:2::/64",
		"[::ffff:203.0.113.9]:4711": "203.0.113.9",
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = in
		if got := defaultRateLimitKey(req); got != want {
			t.Errorf("defaultRateLimitKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRateLimit_TrustProxyHeadersSpoofedValuesShareOneBucket(t *testing.T) {
	spoofs := []struct {
		name, header string
		fmtVal       string
	}{
		{"XFF rotation", "X-Forwarded-For", "198.51.100.%d"},
		{"XFF private", "X-Forwarded-For", "10.0.0.%d"},
		{"XFF arbitrary", "X-Forwarded-For", "attacker-%d"},
		{"X-Real-IP rotation", "X-Real-IP", "198.51.100.%d"},
	}
	for _, s := range spoofs {
		t.Run(s.name, func(t *testing.T) {
			srv, allowed := countingRateLimiter(RateLimitConfig{Capacity: 2, RefillEvery: time.Minute, RefillBy: 1, TrustProxyHeaders: true})
			for i := range 5 {
				serveAddr(srv, "203.0.113.10:1234", s.header, fmt.Sprintf(s.fmtVal, i))
			}
			if allowed.Load() > 2 {
				t.Fatalf("%s bypassed limit: allowed=%d cap=2", s.name, allowed.Load())
			}
		})
	}
}

func TestReapKeepsExhaustedBucket(t *testing.T) {
	s := newBucketStore(1, time.Hour, 1)
	if ok, _, _, _ := s.take("attacker"); !ok {
		t.Fatal("first request denied")
	}
	s.mu.Lock()
	s.buckets["attacker"].lastSeen = time.Now().Add(-6 * time.Minute)
	s.mu.Unlock()
	for i := range 63 {
		s.take(fmt.Sprintf("other-%d", i))
	}
	if ok, _, _, _ := s.take("attacker"); ok {
		t.Fatal("exhausted 1/hour bucket was reaped after 6m")
	}
}

func TestReapDropsFullBucket(t *testing.T) {
	s := newBucketStore(2, time.Minute, 1)
	s.take("idle")
	s.mu.Lock()
	s.buckets["idle"].lastSeen = time.Now().Add(-2 * time.Minute)
	s.mu.Unlock()
	for i := range 63 {
		s.take(fmt.Sprintf("other-%d", i))
	}
	s.mu.Lock()
	_, kept := s.buckets["idle"]
	s.mu.Unlock()
	if kept {
		t.Fatal("full bucket survived reap")
	}
}

func TestEvictKeepsExhaustedBucket(t *testing.T) {
	s := newBucketStoreCapped(2, time.Hour, 1, 10)
	s.take("attacker")
	s.take("attacker")
	if ok, _, _, _ := s.take("attacker"); ok {
		t.Fatal("third request allowed")
	}
	for i := range 20 {
		s.take(fmt.Sprintf("flood-%d", i))
	}
	if ok, _, _, _ := s.take("attacker"); ok {
		t.Fatal("eviction shed exhausted bucket before fuller flood buckets")
	}
}

func TestEvictKeepsExhaustedBucketDefaultRefill(t *testing.T) {
	h := RateLimit(RateLimitConfig{
		Capacity: 2, RefillEvery: time.Hour, MaxKeys: 10,
		KeyFunc: func(r *http.Request) string { return r.Header.Get("X-User") },
	})(okHandler)
	hit := func(user string) int {
		r := httptest.NewRequest(http.MethodPost, "/login", nil)
		r.Header.Set("X-User", user)
		return serveReq(h, r).Code
	}
	hit("alice")
	hit("alice")
	if code := hit("alice"); code != http.StatusTooManyRequests {
		t.Fatalf("third request got %d, want 429", code)
	}
	for i := range 20 {
		hit(fmt.Sprintf("junk-%d", i))
	}
	if code := hit("alice"); code != http.StatusTooManyRequests {
		t.Fatalf("exhausted key reset after flood: status %d", code)
	}
}

func TestEvictRanksRefilledTokens(t *testing.T) {
	s := newBucketStoreCapped(2, time.Minute, 1, 10)
	for i := range 10 {
		s.take(fmt.Sprintf("k-%d", i))
	}
	s.mu.Lock()
	s.buckets["k-0"].tokens, s.buckets["k-0"].lastSeen = 0, time.Now().Add(-10*time.Minute)
	s.mu.Unlock()
	s.take("k-10")
	s.mu.Lock()
	_, kept := s.buckets["k-0"]
	s.mu.Unlock()
	if kept {
		t.Fatal("shed kept refilled-full bucket and dropped live ones")
	}
}

func TestEvictShedsFullBucketsFirst(t *testing.T) {
	s := newBucketStoreCapped(2, time.Minute, 1, 10)
	for i := range 10 {
		s.take(fmt.Sprintf("k-%d", i))
	}
	now := time.Now()
	s.mu.Lock()
	s.buckets["k-0"].tokens, s.buckets["k-0"].lastSeen = 0, now.Add(-90*time.Second)
	s.buckets["k-1"].tokens, s.buckets["k-1"].lastSeen = 0, now.Add(-80*time.Second)
	s.buckets["k-2"].lastSeen = now.Add(-70 * time.Second)
	s.mu.Unlock()
	s.take("k-10")

	s.mu.Lock()
	_, kept := s.buckets["k-2"]
	n := len(s.buckets)
	s.mu.Unlock()
	if kept || n != 9 {
		t.Fatalf("k-2 kept=%v resident=%d, want false and 9", kept, n)
	}
}

func TestRateLimitAppendedXFFRotationCapped(t *testing.T) {
	h := appendingProxyLimiter()
	allowed := 0
	for i := 1; i <= 10; i++ {
		if viaProxy(h, fmt.Sprintf("198.51.100.%d, 203.0.113.7", i)) == http.StatusOK {
			allowed++
		}
	}
	if allowed > 2 {
		t.Fatalf("rotating XFF prefix allowed %d/10, cap 2", allowed)
	}
}

func TestRateLimitAppendedXFFNoVictimLockout(t *testing.T) {
	h := appendingProxyLimiter()
	for range 3 {
		viaProxy(h, "8.8.4.4, 203.0.113.7")
	}
	if code := viaProxy(h, "8.8.4.4"); code != http.StatusOK {
		t.Fatalf("victim 8.8.4.4 got %d", code)
	}
}

func TestRateLimitXFFSkipsTrustedInnerHops(t *testing.T) {
	h := appendingProxyLimiter()
	allowed := 0
	for i := 1; i <= 6; i++ {
		if viaProxy(h, fmt.Sprintf("198.51.100.%d, 203.0.113.9", i), "10.0.1.5") == http.StatusOK {
			allowed++
		}
	}
	if allowed != 2 || viaProxy(h, "203.0.113.10", "10.0.1.5") != http.StatusOK {
		t.Fatalf("two-tier proxy: allowed=%d", allowed)
	}
}

func TestRateLimitBucketStoreCapped(t *testing.T) {
	const limit = 100_000
	s := newBucketStore(60, time.Minute, 60)
	for i := range limit + 5_000 {
		s.take(fmt.Sprintf("2001:db8::%x:%x", i>>16, i&0xffff))
	}
	s.mu.Lock()
	got := len(s.buckets)
	s.mu.Unlock()
	if got > limit {
		t.Fatalf("resident buckets = %d, want <= %d", got, limit)
	}
}

func TestBoundedMapsShedToLowWater(t *testing.T) {
	for _, limit := range []int{10, 37, 200} {
		buckets := newBucketStoreCapped(5, time.Hour, 1, limit)
		for i := range limit + 1 {
			buckets.take(fmt.Sprint("k", i))
		}
		if got, want := len(buckets.buckets), limit*9/10; got != want {
			t.Errorf("rate limit cap %d: got %d, want %d", limit, got, want)
		}
		idem := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(limit)).(*memoryIdempotencyStore)
		for i := range limit + 1 {
			if _, _, err := idem.Begin(context.Background(), fmt.Sprint("k", i), "fp"); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := len(idem.entries), limit*9/10+1; got != want {
			t.Errorf("idempotency cap %d: got %d, want %d", limit, got, want)
		}
	}
}

func TestChainOrder(t *testing.T) {
	var order []string
	record := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, "pre-"+name)
				next.ServeHTTP(w, r)
				order = append(order, "post-"+name)
			})
		}
	}
	final := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		order = append(order, "handler")
		w.WriteHeader(http.StatusOK)
	})
	serveReq(Chain(record("A"), record("B"), record("C"))(final), httptest.NewRequest(http.MethodGet, "/", nil))
	want := []string{"pre-A", "pre-B", "pre-C", "handler", "post-C", "post-B", "post-A"}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestChainEmpty(t *testing.T) {
	called := false
	serveReq(Chain()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })), httptest.NewRequest(http.MethodGet, "/", nil))
	if !called {
		t.Fatal("handler not called")
	}
}

func TestPipelineBuild(t *testing.T) {
	var order []string
	record := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	p := NewPipeline(record("a"), record("b"))
	p.Use(record("c"))
	serveReq(p.Build(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "final") })), httptest.NewRequest(http.MethodGet, "/", nil))
	if want := []string{"a", "b", "c", "final"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestRequestIDGenerates(t *testing.T) {
	var ctxID string
	h := RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctxID = GetRequestID(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	if ctxID == "" || len(rec.Header().Get(HeaderRequestID)) != 36 {
		t.Fatalf("ctxID=%q hdr=%q", ctxID, rec.Header().Get(HeaderRequestID))
	}
}

func TestRequestIDReusesIncoming(t *testing.T) {
	const incoming = "test-id-123"
	var ctxID string
	h := RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctxID = GetRequestID(r.Context()) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, incoming)
	rec := serveReq(h, req)
	if ctxID != incoming || rec.Header().Get(HeaderRequestID) != incoming {
		t.Errorf("ctxID=%q hdr=%q, want %q", ctxID, rec.Header().Get(HeaderRequestID), incoming)
	}
}

func TestRequestIDRejectsOversized(t *testing.T) {
	huge := strings.Repeat("a", MaxRequestIDLen+1)
	var ctxID string
	h := RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctxID = GetRequestID(r.Context()) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, huge)
	rec := serveReq(h, req)
	if ctxID == huge || ctxID == "" || rec.Header().Get(HeaderRequestID) == huge {
		t.Fatalf("oversized request ID accepted: ctx=%q hdr=%q", ctxID, rec.Header().Get(HeaderRequestID))
	}
}

func TestRequestIDRejectsBadCharset(t *testing.T) {
	for _, c := range []string{"with space", "<script>", "with/slash", "semi;colon"} {
		h := RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if GetRequestID(r.Context()) == c {
				t.Errorf("%q passed validation", c)
			}
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(HeaderRequestID, c)
		serveReq(h, req)
	}
}

func TestRequestIDUnique(t *testing.T) {
	ids := make(map[string]bool)
	h := RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ids[GetRequestID(r.Context())] = true }))
	for range 100 {
		serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if len(ids) != 100 {
		t.Errorf("expected 100 unique IDs, got %d", len(ids))
	}
}

func TestLoggingOutput(t *testing.T) {
	var buf bytes.Buffer
	h := LoggingWithWriter(&buf)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	serveReq(h, httptest.NewRequest(http.MethodPost, "/test/path", nil))
	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("invalid JSON %q: %v", buf.String(), err)
	}
	if entry["method"] != "POST" || entry["path"] != "/test/path" || entry["status"] != float64(http.StatusCreated) || entry["duration"] == nil {
		t.Errorf("unexpected log entry: %v", entry)
	}
}

func TestRecoveryCatchesPanic(t *testing.T) {
	h := Recovery()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	if rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rec.Code)
	}
}

func TestRecoveryPassesThrough(t *testing.T) {
	called := false
	h := Recovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusOK) }))
	if rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)); !called || rec.Code != http.StatusOK {
		t.Errorf("called=%v code=%d", called, rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	rec := serveReq(SecurityHeaders(SecurityHeadersConfig{})(okHandler), httptest.NewRequest(http.MethodGet, "/", nil))
	for hdr, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"X-Frame-Options":        "DENY",
		"Permissions-Policy":     "geolocation=(), microphone=(), camera=()",
	} {
		if got := rec.Header().Get(hdr); got != want {
			t.Errorf("%s = %q, want %q", hdr, got, want)
		}
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "img-src 'self' data:", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP missing %q: %q", want, csp)
		}
	}
	for _, bad := range []string{"'unsafe-inline'", "'unsafe-eval'"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP must not contain %q: %q", bad, csp)
		}
	}
}

func TestCORSSetsHeaders(t *testing.T) {
	h := CORS(CORSConfig{
		AllowedOrigins: []string{"https://example.com"},
		AllowedMethods: []string{"GET", "POST"},
		AllowedHeaders: []string{"Content-Type"},
	})(okHandler)
	req := httptest.NewRequest(http.MethodGet, "/api", nil)
	req.Header.Set("Origin", "https://example.com")
	rec := serveReq(h, req)
	for hdr, want := range map[string]string{
		"Access-Control-Allow-Origin":  "https://example.com",
		"Vary":                         "Origin",
		"Access-Control-Allow-Methods": "GET, POST",
		"Access-Control-Allow-Headers": "Content-Type",
	} {
		if got := rec.Header().Get(hdr); got != want {
			t.Errorf("%s = %q, want %q", hdr, got, want)
		}
	}
}

func TestCORSPreflight(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"*"}})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("next handler called for preflight")
	}))
	req := httptest.NewRequest(http.MethodOptions, "/api", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := serveReq(h, req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("preflight: code=%d acao=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestFullPipeline(t *testing.T) {
	var buf bytes.Buffer
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if GetRequestID(r.Context()) == "" {
			t.Error("missing request ID")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	h := NewPipeline(Recovery(), RequestID(), LoggingWithWriter(&buf)).Build(final)
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/hello", nil))
	if rec.Code != http.StatusOK || rec.Header().Get(HeaderRequestID) == "" || !strings.Contains(buf.String(), "GET") {
		t.Errorf("pipeline failed: code=%d id=%q log=%q", rec.Code, rec.Header().Get(HeaderRequestID), buf.String())
	}
}

func TestCORSMultipleOrigins(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://app.example.com", "https://admin.example.com"}})(okHandler)
	for origin, want := range map[string]string{
		"https://app.example.com":   "https://app.example.com",
		"https://admin.example.com": "https://admin.example.com",
		"https://evil.com":          "",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api", nil)
		req.Header.Set("Origin", origin)
		if got := serveReq(h, req).Header().Get("Access-Control-Allow-Origin"); got != want {
			t.Errorf("origin %q: got %q, want %q", origin, got, want)
		}
	}
}

func TestSweepCSRFCookieIsScriptReadableAndLax(t *testing.T) {
	rec := serveReq(CSRF(CSRFConfig{})(csrfHandler()), httptest.NewRequest(http.MethodGet, "/", nil))
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected csrf cookies: %+v", cookies)
	}
}

func TestSweepSecurityHeadersDisableXSSAuditor(t *testing.T) {
	rec := serveReq(SecurityHeaders(SecurityHeadersConfig{})(csrfHandler()), httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Header().Get("X-XSS-Protection"); got != "0" {
		t.Fatalf("X-XSS-Protection = %q, want 0", got)
	}
}

func TestSweepDevCSRFKeyDirIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	if _, err := DevCSRFKeyFromFile(filepath.Join(dir, "csrf.key")); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
}

func TestSweepMemoryFinishSkipsAnotherOwnersClaim(t *testing.T) {
	s := NewMemoryIdempotencyStore(time.Hour, WithMemoryIdempotencyInFlightTTL(20*time.Millisecond))
	ctx := context.Background()
	_, _, _ = s.Begin(ctx, "k", "fp-a")
	time.Sleep(40 * time.Millisecond)
	_, _, _ = s.Begin(ctx, "k", "fp-b")
	_ = s.Finish(ctx, "k", "fp-a", &IdempotentResponse{Status: http.StatusOK, Body: []byte("a-secret")})
	if replay, ok, _ := s.Begin(ctx, "k", "fp-b"); ok && replay != nil {
		t.Fatalf("b was served a's response %q", replay.Body)
	}
}

func TestSweepMemoryEvictsCompletedBeforeInFlight(t *testing.T) {
	s := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(2))
	ctx := context.Background()
	_, _, _ = s.Begin(ctx, "in-flight", "fp")
	time.Sleep(time.Millisecond)
	_, _, _ = s.Begin(ctx, "done", "fp")
	_ = s.Finish(ctx, "done", "fp", &IdempotentResponse{Status: http.StatusOK})
	time.Sleep(time.Millisecond)
	_, _, _ = s.Begin(ctx, "new", "fp")
	if _, _, err := s.Begin(ctx, "in-flight", "fp"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("in-flight claim evicted before completed: err=%v", err)
	}
}

func TestSweepIdemStoreKeyInjectiveAcrossParts(t *testing.T) {
	if idemStoreKey("a\x00b", "c", "", "k") == idemStoreKey("a", "b\x00c", "", "k") ||
		idemStoreKey("p", "a\x00b", "c", "k") == idemStoreKey("p", "a", "b\x00c", "k") {
		t.Fatal("idemStoreKey parts collided")
	}
}

func TestSweepIdempotencyDoesNotCacheClientErrors(t *testing.T) {
	calls := 0
	h := Idempotency(IdempotencyConfig{Principal: func(*http.Request) string { return "u" }})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set(IdempotencyKeyHeader, "k")
		serveReq(h, req)
	}
	if calls != 2 {
		t.Fatalf("4xx was replayed: calls=%d", calls)
	}
}

func TestSweepIdempotencyPassesEntryByteCapToDefaultStore(t *testing.T) {
	calls := 0
	h := Idempotency(IdempotencyConfig{Principal: func(*http.Request) string { return "u" }, MaxStoreEntryBytes: 4})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte("more than four bytes"))
	}))
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set(IdempotencyKeyHeader, "k")
		serveReq(h, req)
	}
	if calls != 2 {
		t.Fatalf("response over MaxStoreEntryBytes was replayed: calls=%d", calls)
	}
}

func TestSweepMetricsCollectorRunsOutsideTheLock(t *testing.T) {
	m := NewMetrics()
	m.RegisterCollector("reentrant", func(io.Writer) { m.RegisterCollector("other", nil) })
	done := make(chan struct{})
	go func() {
		serveReq(MetricsHandler(m), httptest.NewRequest(http.MethodGet, "/metrics", nil))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reentrant collector deadlocked scrape")
	}
}

func TestSweepSampledLoggingAlwaysLogsErrors(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&out, nil))
	status := http.StatusOK
	h := SampledLoggingFn(1000, time.Hour, func() *slog.Logger { return logger })(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	for _, s := range []int{http.StatusOK, http.StatusOK, http.StatusInternalServerError} {
		status = s
		serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if n := strings.Count(out.String(), "\n"); n != 2 {
		t.Fatalf("logged %d lines, want 2:\n%s", n, out.String())
	}
}

func TestSweepCeilSecondsRoundsUp(t *testing.T) {
	if got := ceilSeconds(1500 * time.Millisecond); got != 2 {
		t.Fatalf("ceilSeconds(1.5s) = %d, want 2", got)
	}
}

func TestSweepRateLimitForwardedOnlyFromTrustedPeer(t *testing.T) {
	for _, c := range []struct{ name, peer, hopFmt string }{
		{"untrusted peer", "203.0.113.9:1", "198.51.100.%d"},
		{"private hop", "192.0.2.1:1", "10.0.0.%d"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, allowed := countingRateLimiter(RateLimitConfig{Capacity: 2, RefillEvery: time.Hour, TrustProxyHeaders: true, TrustedProxies: []string{"192.0.2.1"}})
			for i := range 5 {
				serveAddr(h, c.peer, "X-Forwarded-For", fmt.Sprintf(c.hopFmt, i+1))
			}
			if allowed.Load() != 2 {
				t.Fatalf("got %d through, want 2", allowed.Load())
			}
		})
	}
}

func TestSweepSQLReleaseKeepsAnotherOwnersClaim(t *testing.T) {
	_, s := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyInFlightTTL(20*time.Millisecond))
	ctx := context.Background()
	_, _, _ = s.Begin(ctx, "k", "fp-a")
	time.Sleep(1100 * time.Millisecond)
	s.inFlightTTL = time.Hour
	if _, _, err := s.Begin(ctx, "k", "fp-b"); err != nil {
		t.Fatal(err)
	}
	_ = s.Finish(ctx, "k", "fp-a", nil)
	if _, _, err := s.Begin(ctx, "k", "fp-b"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("a's release removed b's claim: err=%v", err)
	}
}

func TestSweepIdempotencyPassesEntryCapToDefaultStore(t *testing.T) {
	calls := 0
	h := Idempotency(IdempotencyConfig{Principal: func(*http.Request) string { return "u" }, MaxStoreEntries: 2})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
	}))
	for _, key := range []string{"k1", "k2", "k3", "k1"} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set(IdempotencyKeyHeader, key)
		serveReq(h, req)
		time.Sleep(time.Millisecond)
	}
	if calls != 4 {
		t.Fatalf("k1 cached past MaxStoreEntries 2: calls=%d", calls)
	}
}
