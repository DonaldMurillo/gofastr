package ratelimit

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// Behind an appending proxy the leftmost X-Forwarded-For entry is whatever
// the client sent. ClientIP feeds the auth login and register limiters, so
// keying on it let one client rotate a fresh budget per request.

func xffRequest(peer string, xff ...string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.RemoteAddr = peer
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	return r
}

func TestClientIPIgnoresClientXFFPrefix(t *testing.T) {
	r := trustingProxies(xffRequest("10.0.0.1:5555", "198.51.100.1, 203.0.113.7"), "10.0.0.1")
	if got := ClientIP(r); got != "203.0.113.7" {
		t.Fatalf("ClientIP = %q, want the hop the proxy wrote, 203.0.113.7", got)
	}
}

func trustingProxies(r *http.Request, entries ...string) *http.Request {
	return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(entries)))
}

// A peer that is not a trusted proxy cannot name its own rate-limit key:
// every X-Forwarded-For it makes up still counts against its address.
func TestClientIPIgnoresXFFFromUntrustedPeer(t *testing.T) {
	for _, r := range []*http.Request{
		xffRequest("203.0.113.5:1", "1.2.3.4"),
		trustingProxies(xffRequest("203.0.113.5:1", "1.2.3.4"), "10.0.0.0/8"),
	} {
		if got := ClientIP(r); got != "203.0.113.5" {
			t.Fatalf("ClientIP = %q, want the untrusted peer 203.0.113.5", got)
		}
	}
	rl := NewLimiter(Config{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute})
	h := rl.MiddlewareByKey(func(r *http.Request) string {
		return IPKey(ClientIP(r))
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	allowed := 0
	for i := 1; i <= 10; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, xffRequest("203.0.113.5:1", fmt.Sprintf("1.2.3.%d", i)))
		if rec.Code == http.StatusOK {
			allowed++
		}
	}
	if allowed > 2 {
		t.Fatalf("SECURITY: rotating X-Forwarded-For from an untrusted peer got %d of 10 through, cap 2", allowed)
	}
}

func TestLimiterAppendedXFFRotationCapped(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute, TrustForwardedFor: true})
	h := rl.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	allowed := 0
	for i := 1; i <= 10; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, xffRequest("10.0.0.1:5555", fmt.Sprintf("198.51.100.%d, 203.0.113.7", i)))
		if rec.Code == http.StatusOK {
			allowed++
		}
	}
	if allowed > 2 {
		t.Fatalf("rotating the XFF prefix got %d of 10 through, cap 2", allowed)
	}
}

// With TrustedProxies set, inner tiers are skipped and only a listed peer
// may speak for the header at all.
func TestLimiterClientIPSkipsTrustedTiers(t *testing.T) {
	rl := NewLimiter(Config{TrustForwardedFor: true, TrustedProxies: []string{"10.0.0.0/8"}})
	r := xffRequest("10.0.0.1:5555", "198.51.100.1, 203.0.113.7, 10.2.3.4")
	if got := rl.ClientIP(r); got != "203.0.113.7" {
		t.Fatalf("Limiter.ClientIP = %q, want 203.0.113.7", got)
	}
	direct := xffRequest("203.0.113.50:1234", "198.51.100.1")
	if got := rl.ClientIP(direct); got != "203.0.113.50" {
		t.Fatalf("untrusted peer spoke for XFF: got %q, want the peer", got)
	}
}

func TestLimiterBoundsRetainedKeyBytes(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   3,
		Window:        time.Hour,
		BlockDuration: time.Hour,
	})
	key := strings.Repeat("x", 1<<20)

	if allowed, _ := rl.Allow(key); !allowed {
		t.Fatal("first request was denied")
	}

	if testHasState(rl, key) {
		t.Fatalf("limiter retained an attacker-controlled %d-byte map key", len(key))
	}
}

func testHasState(rl *Limiter, key string) bool {
	s := &rl.shards[shardIndex(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.states[key]
	return ok
}

func testStateCount(rl *Limiter) int {
	total := 0
	for i := range rl.shards {
		s := &rl.shards[i]
		s.mu.Lock()
		total += len(s.states)
		s.mu.Unlock()
	}
	return total
}

func testPutState(rl *Limiter, key string, st *rlState) {
	s := &rl.shards[shardIndex(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.states[key]; !exists {
		rl.totalKeys.Add(1)
	}
	st.key = key
	st.heapSlot = -1
	s.states[key] = st
	s.trackDeadlineLocked(st, stateDeadline(st, rl.cfg.Window))
}

func testEvictAll(rl *Limiter, now time.Time) {
	rl.evictGlobal(now)
}

func TestKeyFloodKeepsActiveBlocks(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   1,
		Window:        time.Hour,
		BlockDuration: time.Hour,
	})

	if allowed, _ := rl.Allow("victim"); !allowed {
		t.Fatal("victim's first request was denied")
	}
	if allowed, _ := rl.Allow("victim"); allowed {
		t.Fatal("victim was not blocked")
	}

	for i := range maxKeys - 1 {
		key := uniqueKey(i)
		rl.Allow(key)
		rl.Allow(key)
	}

	if allowed, _ := rl.Allow("victim"); allowed {
		t.Fatal("key flood evicted the victim's active block")
	}
}

// A block whose duration has elapsed is not a lockout, but it keeps a
// non-zero blockedUntil until that key is touched again. AllowContext
// clears it lazily, and a key nobody touches again is never cleared.
//
// That stale timestamp is read twice by eviction, and it was wrong both
// times: the entry survived the idle sweep (its attempts are still inside
// Window, so it looks busy) and then sorted among the ACTIVE blocks, where
// its older timestamp ranked it as more protected than a live lockout.
//
// Driving this through Allow would need two different BlockDurations in one
// limiter, which the config cannot express, so the state is built directly
// and evictLocked called once. That also keeps the test off the 100k-key
// flood path.
func TestElapsedBlockIsReclaimed(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   1,
		Window:        time.Hour,
		BlockDuration: time.Hour,
	})
	now := time.Now()

	// Elapsed block, but with an attempt still inside Window so the idle
	// sweep sees a busy key rather than an idle one.
	testPutState(rl, "stale", &rlState{
		attempts:     []time.Time{now.Add(-time.Minute)},
		blockedUntil: now.Add(-time.Minute),
		blockOrder:   1,
	})
	// A genuinely live lockout.
	testPutState(rl, "victim", &rlState{
		attempts:     []time.Time{now},
		blockedUntil: now.Add(time.Hour),
		blockOrder:   2,
	})

	testEvictAll(rl, now)

	if testHasState(rl, "stale") {
		t.Error("an elapsed block was retained and ranked among active blocks")
	}
	if !testHasState(rl, "victim") {
		t.Error("eviction dropped a live block")
	}
}

// These tests travel with the limiter internals (the map cap + eviction
// machinery): they poke the unexported shard fields directly. They moved
// here from battery/auth when the limiter was promoted to framework/ratelimit.

// Property: the rate limiter must not let attacker-chosen keys grow process
// memory without bound. Distinct non-existent login emails (or rotated IPs)
// each insert a state; without eviction the map grows until OOM.
func TestLimiter_BoundedUnderKeyFlood(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   3,
		Window:        50 * time.Millisecond,
		BlockDuration: 50 * time.Millisecond,
	})

	// Flood with far more distinct keys than the cap allows.
	const flood = maxKeys * 3
	for i := range flood {
		rl.Allow(uniqueKey(i))
	}

	n := testStateCount(rl)

	if n >= flood {
		t.Fatalf("limiter map grew unbounded: %d entries for %d distinct keys", n, flood)
	}
	if n > maxKeys {
		t.Fatalf("limiter map exceeded cap: %d entries, cap %d", n, maxKeys)
	}
}

// Idle states (block elapsed, attempts aged out of the window) must be
// reclaimed rather than pinned forever, one-shot probes shouldn't leak.
func TestLimiter_EvictsIdleStates(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   3,
		Window:        20 * time.Millisecond,
		BlockDuration: 20 * time.Millisecond,
	})

	for i := range 1000 {
		rl.Allow(uniqueKey(i))
	}
	// Let every attempt age out of the window.
	time.Sleep(40 * time.Millisecond)

	// A single fresh call triggers the lazy sweep; the stale singletons go.
	rl.Allow("trigger-sweep")

	n := testStateCount(rl)

	if n > 50 {
		t.Fatalf("idle states not reclaimed: %d entries remain after window elapsed", n)
	}
}

// An active block must still be honoured even while the limiter is shedding
// idle keys, eviction must not become a block-bypass primitive.
func TestLimiter_BlockSurvivesEviction(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   2,
		Window:        time.Hour,
		BlockDuration: time.Hour,
	})

	// Trip the block for the victim key.
	rl.Allow("victim")
	rl.Allow("victim")
	if allowed, _ := rl.Allow("victim"); allowed {
		t.Fatalf("victim key should be blocked after exceeding MaxAttempts")
	}

	// Flood with unrelated keys to drive eviction.
	for i := range 100_000 {
		rl.Allow(uniqueKey(i))
	}

	// The victim must remain blocked, not silently freed by the sweep.
	if allowed, _ := rl.Allow("victim"); allowed {
		t.Fatalf("eviction released an active block — DoS-control bypass")
	}
}

func uniqueKey(i int) string {
	// Deterministic distinct keys; readability over micro-optimisation.
	const hex = "0123456789abcdef"
	var b [8]byte
	for j := range 8 {
		b[j] = hex[(i>>(uint(j)*4))&0xF]
	}
	return "account:" + string(b[:])
}

// Per-IP limits keyed IPv6 clients by their full address. One subscriber
// is routinely handed a /64, so a single client rotated past every per-IP
// limit with a fresh source address per request (2026-11-01 battery/auth
// bug bash). Keys collapse IPv6 to its /64.
func TestIPKeyCollapsesIPv6ToSlash64(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9":              "203.0.113.9",
		"::ffff:203.0.113.9":       "203.0.113.9",
		"2001:db8:1:2::1":          "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:ffff::": "2001:db8:1:2::/64",
		"fe80::1%eth0":             "fe80::/64",
		"not-an-ip":                "not-an-ip",
	} {
		if got := IPKey(in); got != want {
			t.Errorf("IPKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMiddlewareLimitsAWholeSlash64(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute})
	h := rl.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	allowed := 0
	for i := range 10 {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = fmt.Sprintf("[2001:db8:1:2::%x]:443", i+1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusTooManyRequests {
			allowed++
		}
	}
	if allowed != 3 {
		t.Errorf("SECURITY: one /64 rotating its source address got %d requests through a 3-per-minute limit", allowed)
	}
	// Another /64 has its own budget.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "[2001:db8:9:9::1]:443"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code == http.StatusTooManyRequests {
		t.Error("a different /64 was limited")
	}
}

func TestLimiterDeployShape(t *testing.T) {
	cases := []struct {
		scope string
		shape deploy.Shape
		says  []string // one entry per finding, each a warning
	}{
		{"login", deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, nil},
		{"login", deploy.Shape{Replicas: 2}, []string{"The login rate limiter counts attempts in memory, so each of the 2 replicas"}},
		{"login", deploy.Shape{Replicas: 1, ScaleToZero: true}, []string{"The login rate limiter counts attempts in memory and forgets them"}},
		{"", deploy.Shape{Replicas: 3, ScaleToZero: true}, []string{"A rate limiter counts", "A rate limiter counts"}},
	}
	for _, tc := range cases {
		got := NewLimiter(Config{Scope: tc.scope}).CheckDeployShape(tc.shape)
		if len(got) != len(tc.says) {
			t.Fatalf("%q on %v: got %+v, want %d findings", tc.scope, tc.shape, got, len(tc.says))
		}
		for i, f := range got {
			if f.Refuse || f.Fix == "" || !strings.HasPrefix(f.Problem, tc.says[i]) {
				t.Errorf("%q on %v: finding %d = %+v, want a warning starting %q", tc.scope, tc.shape, i, f, tc.says[i])
			}
		}
	}
}

type sharedStore struct{ Store }

func TestLimiterWithAStoreFitsAnyShape(t *testing.T) {
	shape := deploy.Shape{Replicas: 3, ScaleToZero: true}
	for name, cfg := range map[string]Config{"store": {Store: sharedStore{}}, "dev mode": {DevMode: true}} {
		l := NewLimiter(cfg)
		if !l.Shared() {
			t.Fatalf("%s: Shared() = false", name)
		}
		if got := l.CheckDeployShape(shape); len(got) != 0 {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if NewLimiter(Config{}).Shared() {
		t.Fatal("a limiter counting in memory reports Shared")
	}
}

func TestRetryAfterRoundsUpToNextSecond(t *testing.T) {
	limiter := NewLimiter(Config{MaxAttempts: 1, BlockDuration: 200 * time.Millisecond})
	serve := limiter.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serve.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	refused := httptest.NewRecorder()
	serve.ServeHTTP(refused, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := refused.Header().Get("Retry-After"); refused.Code != http.StatusTooManyRequests || got != "1" {
		t.Fatalf("got status %d and Retry-After %q, want 429 and 1", refused.Code, got)
	}
}

// TestLimiter_AllowsUpToMaxThenBlocks pins the core sliding-window contract:
// exactly MaxAttempts requests pass, the MaxAttempts+1th is denied and reports
// a retryAfter equal to the configured BlockDuration.
func TestLimiter_AllowsUpToMaxThenBlocks(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 3, Window: time.Hour, BlockDuration: 30 * time.Minute})

	for i := 1; i <= 3; i++ {
		if ok, _ := rl.Allow("1.2.3.4"); !ok {
			t.Fatalf("attempt %d should be allowed", i)
		}
	}
	ok, retry := rl.Allow("1.2.3.4")
	if ok {
		t.Fatal("attempt 4 must be blocked")
	}
	if retry <= 0 || retry > 30*time.Minute {
		t.Fatalf("retryAfter should be ~BlockDuration, got %v", retry)
	}
}

// TestLimiter_WindowResetsAttempts: attempts older than Window no longer count,
// so a caller under the threshold is never blocked by stale history.
func TestLimiter_WindowResetsAttempts(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 3, Window: 40 * time.Millisecond, BlockDuration: time.Hour})

	rl.Allow("k") // counts now
	time.Sleep(50 * time.Millisecond)
	// Window has elapsed; the stale attempt must not contribute to the count.
	for i := range 3 {
		if ok, _ := rl.Allow("k"); !ok {
			t.Fatalf("attempt after window reset should be allowed (i=%d)", i)
		}
	}
}

// TestLimiter_BlockExpires: once BlockDuration elapses the key is unblocked and
// allowed again (state is cleared, not just decremented).
func TestLimiter_BlockExpires(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: 40 * time.Millisecond})

	if ok, _ := rl.Allow("k"); !ok {
		t.Fatal("first attempt should pass")
	}
	if ok, _ := rl.Allow("k"); ok {
		t.Fatal("second attempt must be blocked")
	}
	time.Sleep(50 * time.Millisecond)
	if ok, _ := rl.Allow("k"); !ok {
		t.Fatal("should be allowed again after block expires")
	}
}

// TestLimiter_DevModeAdmitsAll: the dev-only short-circuit never denies,
// regardless of how many attempts fire.
func TestLimiter_DevModeAdmitsAll(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, DevMode: true})
	for i := range 50 {
		if ok, _ := rl.Allow("k"); !ok {
			t.Fatalf("DevMode must admit every attempt (i=%d)", i)
		}
	}
}

// TestLimiter_StoreDelegates: when a Store is configured the limiter consults
// it instead of process memory, and a store error fails closed (denies).
func TestLimiter_StoreDelegates(t *testing.T) {
	var seen []string
	store := recordingStore{allow: true, seen: &seen}
	rl := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour, Store: store, Scope: "checkout"})

	if ok, _ := rl.Allow("9.9.9.9"); !ok {
		t.Fatal("store-backed allow must pass")
	}
	if len(seen) != 1 || seen[0] != "checkout|9.9.9.9" {
		t.Fatalf("store should see namespaced key %q, got %v", "checkout|9.9.9.9", seen)
	}

	rl2 := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour, Store: errorStore{}})
	if ok, _ := rl2.Allow("k"); ok {
		t.Fatal("store error must fail closed (deny)")
	}
}

func TestLimiter_ScopeSeparatorCannotCollide(t *testing.T) {
	var seen []string
	store := recordingStore{allow: true, seen: &seen}
	first := NewLimiter(Config{Store: store, Scope: "auth"})
	second := NewLimiter(Config{Store: store, Scope: "auth|reset"})

	first.Allow("reset|victim")
	second.Allow("victim")
	if len(seen) != 2 || seen[0] == seen[1] {
		t.Fatalf("distinct scopes collided in shared store: %v", seen)
	}
}

// TestMiddleware_BlocksAfterMaxAndSetsRetryAfter is the general-purpose
// quickstart: wrap any handler, hammer one IP, the MaxAttempts+1th response is
// 429 carrying a Retry-After header.
func TestMiddleware_BlocksAfterMaxAndSetsRetryAfter(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 2, Window: time.Hour, BlockDuration: time.Minute})
	h := rl.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	hit := func(remote string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		h.ServeHTTP(rec, req)
		return rec
	}

	for i := range 2 {
		if rec := hit("5.5.5.5:1"); rec.Code != http.StatusOK {
			t.Fatalf("request %d should be 200, got %d", i, rec.Code)
		}
	}
	blocked := hit("5.5.5.5:1")
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd request from same IP must be 429, got %d", blocked.Code)
	}
	if blocked.Header().Get("Retry-After") == "" {
		t.Fatal("429 must carry a Retry-After header")
	}
}

// TestMiddleware_DifferentIPsAreIndependent: the default IP key gives each
// RemoteAddr its own budget.
func TestMiddleware_DifferentIPsAreIndependent(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Minute})
	h := rl.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))

	hit := func(remote string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if hit("1.1.1.1:1") != 200 || hit("2.2.2.2:1") != 200 {
		t.Fatal("distinct IPs must each get their own first-request budget")
	}
	if hit("1.1.1.1:1") != 429 {
		t.Fatal("second hit from the same IP must be 429")
	}
}

// TestMiddlewareByKey_CustomKeyFunc pins the general-purpose escape hatch:
// group by any request-derived identity (API key, user id, route param) rather
// than IP.
func TestMiddlewareByKey_CustomKeyFunc(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Minute})
	byAPIKey := func(r *http.Request) string { return r.Header.Get("X-Api-Key") }
	h := rl.MiddlewareByKey(byAPIKey)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))

	hit := func(key string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Api-Key", key)
		// Same RemoteAddr for both, the key func, not IP, must drive the bucket.
		req.RemoteAddr = "7.7.7.7:1"
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if hit("alpha") != 200 || hit("beta") != 200 {
		t.Fatal("distinct api keys must each get their own budget")
	}
	if hit("alpha") != 429 {
		t.Fatal("second hit on the same api key must be 429")
	}
}

// TestClientIP_XFFHandling pins the proxy-trust posture: X-Forwarded-For is
// ignored unless the peer is a trusted proxy on the request context.
func TestClientIP_XFFHandling(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Forwarded-For", "9.9.9.9")
	r.RemoteAddr = "1.2.3.4:5678"

	if got := ClientIP(r); got != "1.2.3.4" {
		t.Fatalf("default must ignore XFF, got %q", got)
	}
	trusted := r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"1.2.3.4"})))
	if got := ClientIP(trusted); got != "9.9.9.9" {
		t.Fatalf("a trusted peer's XFF entry must be used, got %q", got)
	}
}

// TestLimiter_ConcurrentSafety hammers a single key from many goroutines. The
// invariant: Allow never panics and the total allowed count never exceeds
// MaxAttempts (the lock serializes the read-count-append). Run under -race to
// also pin the data-race freedom of the in-memory map.
func TestLimiter_ConcurrentSafety(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 100, Window: time.Hour, BlockDuration: time.Hour})

	const workers = 32
	const perWorker = 50
	var wg sync.WaitGroup
	wg.Add(workers)
	var allowed int64
	var mu sync.Mutex
	for range workers {
		go func() {
			defer wg.Done()
			for range perWorker {
				if ok, _ := rl.Allow("shared"); ok {
					mu.Lock()
					allowed++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if allowed > 100 {
		t.Fatalf("allowed=%d must not exceed MaxAttempts=100", allowed)
	}
}

// --- fake stores for the Store-contract test ---

type recordingStore struct {
	allow bool
	seen  *[]string
}

func (s recordingStore) Allow(_ context.Context, key string, _ Config) (bool, time.Duration, error) {
	*s.seen = append(*s.seen, key)
	return s.allow, 0, nil
}

type errorStore struct{}

func (errorStore) Allow(_ context.Context, _ string, _ Config) (bool, time.Duration, error) {
	return false, 0, fmt.Errorf("backend down")
}

// #669 (was #657): the generic limiter middleware formatted Retry-After
// with %.0f, which rounds to nearest, so a block with under half a
// second left answered "Retry-After: 0" — telling a still-blocked
// client to retry at once. The header must round up: while the caller
// is limited, at least one whole second is the honest answer.
func TestMiddlewareRetryAfterNeverZeroWhileLimited(t *testing.T) {
	rl := NewLimiter(Config{
		MaxAttempts:   1,
		Window:        time.Second,
		BlockDuration: 400 * time.Millisecond,
	})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := rl.Middleware()(next)
	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/x", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("first attempt not allowed: %d", first.Code)
	}
	blocked := httptest.NewRecorder()
	h.ServeHTTP(blocked, httptest.NewRequest(http.MethodPost, "/x", nil))
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", blocked.Code)
	}
	if got := blocked.Header().Get("Retry-After"); got != "1" {
		t.Errorf("SECURITY: [retry-after-zero] Retry-After under a half-second block = %q, want \"1\"", got)
	}
	// A huge configured block must not overflow the ceiling into a
	// negative wait (review finding: d+time.Second-1 overflows near
	// MaxInt64 and printed a negative Retry-After).
	if got := RetryAfterSeconds(time.Duration(1)<<62 + 750*time.Millisecond); got != "4611686020" {
		t.Errorf("RetryAfterSeconds near the duration ceiling = %q", got)
	}
}

// A client-chosen key a SQL store cannot hold (invalid UTF-8, a NUL) is
// digested before it reaches the store: Postgres answers such a bind with
// 22021, which the limiter reads as an outage and turns into a 429 for
// that client plus an outage warning. Each such key keeps its own bucket.
func TestStoreKeyUnstorableIsDigested(t *testing.T) {
	var seen []string
	store := recordingStore{allow: true, seen: &seen}
	rl := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour, Store: store, Scope: "api"})

	for _, key := range []string{"key-\xff", "key-\x00", "key-\xfe", "key-\xff"} {
		rl.Allow(key)
	}
	rl.Allow("ordinary-key")
	for _, k := range seen {
		if !utf8.ValidString(k) || strings.ContainsRune(k, 0) {
			t.Fatalf("store saw unstorable key %q", k)
		}
	}
	if seen[0] != seen[3] {
		t.Errorf("one key digested two ways: %q vs %q", seen[0], seen[3])
	}
	if seen[0] == seen[1] || seen[0] == seen[2] {
		t.Errorf("distinct unstorable keys share a bucket: %q", seen[:3])
	}
	if seen[4] != "api|ordinary-key" {
		t.Errorf("a storable key changed: %q", seen[4])
	}
}

func TestDigestNamespaceDoesNotAliasCallerKeys(t *testing.T) {
	for _, key := range []string{"key-\xff", "key-\x00", strings.Repeat("long", maxKeyLen)} {
		digest := foldKey(key)
		if digest == foldKey(digest) {
			t.Errorf("caller key %q aliases digest identity %q", key, digest)
		}
		limiter := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour})
		if allowed, _ := limiter.Allow(key); !allowed {
			t.Fatal("first attempt denied")
		}
		if allowed, _ := limiter.Allow(digest); !allowed {
			t.Error("a distinct caller's literal digest key shared the exhausted bucket")
		}
		if allowed, _ := limiter.Allow(key); allowed {
			t.Error("original caller's budget was not retained")
		}
	}
}

// StoreKey is the key a Limiter hands its Store, for a key stored as
// written and for one folded: a caller that erases a store's rows by key
// derives the key the limiter used.
func TestStoreKeyIsTheKeyTheStoreSees(t *testing.T) {
	var seen []string
	store := recordingStore{allow: true, seen: &seen}
	rl := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour, Store: store, Scope: "a|b%c"})
	keys := []string{"plain", strings.Repeat("long", maxKeyLen), "key-\xff"}
	for _, key := range keys {
		rl.Allow(key)
		if got, want := seen[len(seen)-1], StoreKey("a|b%c", key); got != want {
			t.Errorf("the store saw %q for %q, want StoreKey %q", got, key, want)
		}
	}
	if !strings.Contains(seen[1], "|sha256:") || seen[0] != "a%7Cb%25c|plain" {
		t.Errorf("StoreKey folded %q or left %q in the wrong form", keys[1], keys[0])
	}
}

func TestRetryAfterSecondsEdges(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-1500 * time.Millisecond:     "0",
		0:                            "0",
		time.Nanosecond:              "1",
		time.Duration(math.MaxInt64): "9223372037",
	} {
		if got := RetryAfterSeconds(d); got != want {
			t.Errorf("RetryAfterSeconds(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestWindowDropsOnlyStaleAttempts(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 2, Window: 100 * time.Millisecond, BlockDuration: time.Hour})
	rl.Allow("k")
	time.Sleep(60 * time.Millisecond)
	rl.Allow("k")
	time.Sleep(60 * time.Millisecond)
	if ok, _ := rl.Allow("k"); !ok {
		t.Fatal("an attempt older than Window still counted")
	}
}

func TestEvictKeepsBlockOutlastingWindow(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Minute, BlockDuration: time.Hour})
	now := time.Now()
	testPutState(rl, "victim", &rlState{attempts: []time.Time{now.Add(-time.Hour)}, blockedUntil: now.Add(time.Hour), blockOrder: 1})
	testEvictAll(rl, now)
	if !testHasState(rl, "victim") {
		t.Fatal("eviction dropped an active block whose attempts left the window")
	}
}

func TestShedBreaksExpiryTiesNewestFirstDownToLowWater(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Minute, BlockDuration: time.Hour})
	now := time.Now()
	until := now.Add(time.Hour)
	for i := range maxKeys {
		order := uint64(i + 2)
		if i == 0 {
			order = 1
		}
		testPutState(rl, uniqueKey(i), &rlState{blockedUntil: until, blockOrder: order})
	}
	testEvictAll(rl, now)
	if !testHasState(rl, uniqueKey(0)) {
		t.Fatal("a same-tick tie shed the oldest block")
	}
	if got := testStateCount(rl); got != maxKeys*9/10 {
		t.Fatalf("shed left %d entries, want the low-water mark %d", got, maxKeys*9/10)
	}
}

func TestSingleShardFloodDoesNotShedBelowGlobalCap(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour})
	const targetShard = 0
	const want = (maxKeys / numShards) + 500
	added := 0
	for i := 0; added < want; i++ {
		k := uniqueKey(i)
		if shardIndex(k) != targetShard {
			continue
		}
		rl.Allow(k)
		added++
	}
	if got := testStateCount(rl); got != want {
		t.Fatalf("single-shard flood shed keys below global cap: got %d, want %d", got, want)
	}
}

func TestNewLimiterFillsDefaults(t *testing.T) {
	rl := NewLimiter(Config{})
	if rl.cfg.MaxAttempts != 10 || rl.cfg.Window != 15*time.Minute || rl.cfg.BlockDuration != 30*time.Minute {
		t.Fatalf("defaults = %d/%v/%v, want 10/15m/30m", rl.cfg.MaxAttempts, rl.cfg.Window, rl.cfg.BlockDuration)
	}
}

func TestAdmitReportsStoreErrorAndDenies(t *testing.T) {
	rl := NewLimiter(Config{Store: errorStore{}})
	ok, retry, err := rl.Admit(context.Background(), "k")
	if ok || err == nil || retry != storeErrRetryAfter {
		t.Fatalf("Admit on a failing store = %v, %v, %v; want false, %v, an error", ok, retry, err, storeErrRetryAfter)
	}
}

func TestMiddlewareSendsNoBudgetHeaders(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour})
	h := rl.MiddlewareByKey(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for i, step := range []struct {
		addr string
		code int
	}{{"1.2.3.4:1", 200}, {"1.2.3.4:1", 429}, {"5.6.7.8:1", 200}} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = step.addr
		h.ServeHTTP(rec, req)
		for _, name := range []string{"RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset", "X-RateLimit-Remaining"} {
			if rec.Header().Get(name) != "" {
				t.Fatalf("response %d carries %s", i, name)
			}
		}
		if rec.Code != step.code {
			t.Fatalf("a nil keyFunc must key on the client IP; request %d from %s got %d, want %d", i, step.addr, rec.Code, step.code)
		}
	}
}

func TestLimiterDeadlineAndScopeCoverage(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if !stateDeadline(&rlState{}, time.Minute).IsZero() {
		t.Fatal("empty rlState must have zero deadline")
	}
	st := &rlState{attempts: []time.Time{now, now.Add(5 * time.Second)}}
	if got := stateDeadline(st, time.Minute); !got.Equal(now.Add(65 * time.Second)) {
		t.Fatalf("attempts deadline = %v, want %v", got, now.Add(65*time.Second))
	}
	st.blockedUntil = now.Add(2 * time.Hour)
	if got := stateDeadline(st, time.Minute); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("blocked deadline = %v, want %v", got, now.Add(2*time.Hour))
	}
	rl := NewLimiter(Config{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute, Scope: "login"})
	if rl.Scope() != "login" {
		t.Fatalf("Scope() = %q, want login", rl.Scope())
	}
	rl.Allow("k1")
	rl.lastSweep.Store(0)
	rl.sweepIfDue(time.Now().Add(2 * time.Minute))
	if rl.totalKeys.Load() != 0 {
		t.Fatalf("totalKeys after expired sweep = %d, want 0", rl.totalKeys.Load())
	}
	rl.Allow("k2")
	rl.lockAllShards()
	rl.evictAllLocked(time.Now().Add(2 * time.Minute))
	rl.unlockAllShards()
}
