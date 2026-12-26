package middleware

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func testPrincipal(r *http.Request) string {
	if c := r.Header.Get("X-Caller"); c != "" {
		return c
	}
	return "test-principal"
}

func idemPostReq(target, key, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set(IdempotencyKeyHeader, key)
	}
	return r
}

func openSQLIdemStoreWithOpts(t *testing.T, opts ...SQLIdempotencyOption) (*sql.DB, *SQLIdempotencyStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLIdempotencyStore(db, opts...)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

func openSQLIdemStore(t *testing.T) (*sql.DB, *SQLIdempotencyStore) {
	t.Helper()
	return openSQLIdemStoreWithOpts(t)
}

func claimIdempotencyKey(t *testing.T, s IdempotencyStore, key string) {
	t.Helper()
	if _, ok, err := s.Begin(context.Background(), key, "fp"); err != nil || ok {
		t.Fatalf("Begin(%q): want fresh claim, got ok=%v err=%v", key, ok, err)
	}
}

type stubIdemStore struct {
	beginResp *IdempotentResponse
	beginOK   bool
	beginErr  error
	finishErr error
}

func (s stubIdemStore) Begin(context.Context, string, string) (*IdempotentResponse, bool, error) {
	return s.beginResp, s.beginOK, s.beginErr
}
func (s stubIdemStore) Finish(context.Context, string, string, *IdempotentResponse) error {
	return s.finishErr
}

// --- Core middleware tests ---

func TestIdempotency_BypassesSafeMethods(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	for range 3 {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set(IdempotencyKeyHeader, "k")
		if rec := serveReq(h, r); rec.Code != http.StatusOK {
			t.Fatalf("GET got %d", rec.Code)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("got %d calls, want 3", calls.Load())
	}
}

func TestIdempotency_NoKey_OptionalPasses(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := serveReq(h, idemPostReq("/", "", `{"a":1}`)); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("code=%d calls=%d", rec.Code, calls.Load())
	}
}

func TestIdempotency_NoKey_RequiredRejects(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Required: true, Principal: testPrincipal})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler invoked")
	}))
	if rec := serveReq(h, idemPostReq("/", "", `{}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

func TestIdempotency_ReplaysCachedResponse(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("X-Custom", "first")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":42}`))
	}))
	r1 := serveReq(h, idemPostReq("/orders", "abc-123", `{"qty":1}`))
	r2 := serveReq(h, idemPostReq("/orders", "abc-123", `{"qty":1}`))
	if r1.Code != http.StatusCreated || r1.Body.String() != `{"id":42}` || r1.Header().Get("Idempotent-Replay") != "" {
		t.Fatalf("first: %d %q", r1.Code, r1.Body.String())
	}
	if r2.Code != http.StatusCreated || r2.Body.String() != `{"id":42}` || r2.Header().Get("Idempotent-Replay") != "true" || r2.Header().Get("X-Custom") != "first" || calls.Load() != 1 {
		t.Fatalf("replay: %d %q hdr=%v calls=%d", r2.Code, r2.Body.String(), r2.Header(), calls.Load())
	}
}

func TestIdempotency_FingerprintMismatchReturns422(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := serveReq(h, idemPostReq("/orders", "same-key", `{"qty":1}`)); rec.Code != http.StatusCreated {
		t.Fatalf("first=%d", rec.Code)
	}
	if rec := serveReq(h, idemPostReq("/orders", "same-key", `{"qty":2}`)); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatch=%d, want 422", rec.Code)
	}
}

func TestIdempotency_NonSuccessReleasesClaim(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	if serveReq(h, idemPostReq("/", "release-me", "{}")).Code != http.StatusInternalServerError {
		t.Fatal("first did not 500")
	}
	if rec := serveReq(h, idemPostReq("/", "release-me", "{}")); rec.Code != http.StatusCreated || calls.Load() != 2 {
		t.Fatalf("retry code=%d calls=%d", rec.Code, calls.Load())
	}
}

func TestIdempotency_PanicReleasesClaim(t *testing.T) {
	for name, pv := range map[string]any{"panic": "boom", "abort": http.ErrAbortHandler} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					panic(pv)
				}
				w.WriteHeader(http.StatusCreated)
			}))
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				h.ServeHTTP(httptest.NewRecorder(), idemPostReq("/orders", "panic-key", `{"n":1}`))
			}()
			if recovered != pv {
				t.Fatalf("recovered %v, want %v", recovered, pv)
			}
			if rec := serveReq(h, idemPostReq("/orders", "panic-key", `{"n":1}`)); rec.Code != http.StatusCreated || calls.Load() != 2 {
				t.Fatalf("retry code=%d calls=%d", rec.Code, calls.Load())
			}
		})
	}
}

func TestIdempotency_MaxInt64BodyCapKeepsBody(t *testing.T) {
	var got string
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal, MaxBodyBytes: math.MaxInt64})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusCreated)
	}))
	serveReq(h, idemPostReq("/orders", "maxint-key", `{"amount":42}`))
	if got != `{"amount":42}` || sentinelLimit(math.MaxInt64) != math.MaxInt64 {
		t.Fatalf("got=%q sentinel=%d", got, sentinelLimit(math.MaxInt64))
	}
}

func TestIdempotency_TooLongKeyRejected(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached") }))
	if rec := serveReq(h, idemPostReq("/", strings.Repeat("a", 256), "{}")); rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

func TestIdempotency_BodyTooLargeBypassesCleanly(t *testing.T) {
	var calls atomic.Int32
	var captured []byte
	h := Idempotency(IdempotencyConfig{MaxBodyBytes: 16, Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		captured, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	payload := strings.Repeat("x", 64)
	r1 := serveReq(h, idemPostReq("/", "big", payload))
	if r1.Code != http.StatusCreated || r1.Header().Get("Idempotent-Bypass") != "body-too-large" || string(captured) != payload {
		t.Fatalf("bypass failed: code=%d hdr=%q len=%d", r1.Code, r1.Header().Get("Idempotent-Bypass"), len(captured))
	}
	serveReq(h, idemPostReq("/", "big", payload))
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
}

func TestIdempotency_ConcurrentReturnsInFlight(t *testing.T) {
	start, release := make(chan struct{}), make(chan struct{})
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		start <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	res := make(chan int, 1)
	go func() { res <- serveReq(h, idemPostReq("/", "in-flight", "{}")).Code }()
	<-start
	rr := serveReq(h, idemPostReq("/", "in-flight", "{}"))
	close(release)
	if rr.Code != http.StatusConflict || rr.Header().Get("Retry-After") == "" || <-res != http.StatusOK {
		t.Fatalf("conflict=%d retry-after=%q", rr.Code, rr.Header().Get("Retry-After"))
	}
}

func pgIdemTable(t *testing.T) (*sql.DB, string) {
	t.Helper()
	return pgtest.DB(t), "idempotency_keys"
}

func assertStoreFailClosed(t *testing.T, target string, failOpen bool, wantCode int, wantCalls int32) {
	t.Helper()
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Store: stubIdemStore{beginErr: errors.New("down")}, FailOpen: failOpen, Principal: testPrincipal})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(http.StatusOK) }))
	if rec := serveReq(h, idemPostReq(target, "k1", "{}")); rec.Code != wantCode || calls.Load() != wantCalls {
		t.Fatalf("code=%d calls=%d want %d/%d", rec.Code, calls.Load(), wantCode, wantCalls)
	}
}

func TestIdempotency_StoreFailureFailsClosedByDefault(t *testing.T) {
	assertStoreFailClosed(t, "/", false, http.StatusServiceUnavailable, 0)
}

func TestMemoryStore_TTLExpiry(t *testing.T) {
	s := NewMemoryIdempotencyStore(30 * time.Millisecond)
	_, _, _ = s.Begin(nil, "k", "fp")
	_ = s.Finish(nil, "k", "fp", &IdempotentResponse{Status: 201, Header: http.Header{}, Body: []byte("ok")})
	if got, ok, err := s.Begin(nil, "k", "fp"); err != nil || !ok || got == nil {
		t.Fatalf("cached hit failed: %v %v %v", got, ok, err)
	}
	time.Sleep(50 * time.Millisecond)
	if got, ok, err := s.Begin(nil, "k", "fp"); err != nil || ok || got != nil {
		t.Fatalf("post-expiry: %v %v %v", got, ok, err)
	}
}

func TestIdempotency_ReplayDoesNotOverwriteUpstreamHeaders(t *testing.T) {
	var reqID atomic.Int32
	upstream := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-ID", "req-"+strconv.Itoa(int(reqID.Add(1))))
			next.ServeHTTP(w, r)
		})
	}
	chain := upstream(Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Handler-Set", "by-handler")
		w.WriteHeader(http.StatusCreated)
	})))
	first, second := serveReq(chain, idemPostReq("/", "k", "{}")), serveReq(chain, idemPostReq("/", "k", "{}"))
	if first.Header().Get("X-Request-ID") != "req-1" || second.Header().Get("Idempotent-Replay") != "true" ||
		second.Header().Get("X-Request-ID") != "req-2" || second.Header().Get("X-Handler-Set") != "by-handler" {
		t.Fatalf("first=%v second=%v", first.Header(), second.Header())
	}
}

func TestIdempotency_OversizedResponseBypassesCache(t *testing.T) {
	bigBody := strings.Repeat("x", 128)
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{MaxResponseBytes: 64, Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(bigBody))
	}))
	r1, r2 := serveReq(h, idemPostReq("/", "big-resp", "{}")), serveReq(h, idemPostReq("/", "big-resp", "{}"))
	if r1.Body.String() != bigBody || r2.Header().Get("Idempotent-Replay") != "" || calls.Load() != 2 {
		t.Fatalf("r2=%v calls=%d", r2.Header(), calls.Load())
	}
}

func callAsCaller(h http.Handler, caller, key string) *httptest.ResponseRecorder {
	r := idemPostReq("/orders", key, `{"n":1}`)
	r.Header.Set("X-Caller", caller)
	return serveReq(h, r)
}

func TestIdempotencyRequiresPrincipal(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Store: NewMemoryIdempotencyStore(time.Minute)})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("body-for-" + r.Header.Get("X-Caller")))
	}))
	if callAsCaller(h, "alice", "order-1").Body.String() != "body-for-alice" || callAsCaller(h, "bob", "order-1").Body.String() != "body-for-bob" {
		t.Fatal("nil Principal leaked across callers")
	}
}

func TestIdempotencyPrincipalNamespacesReplay(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Store: NewMemoryIdempotencyStore(time.Minute), Principal: testPrincipal})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("body-for-" + r.Header.Get("X-Caller")))
		}))
	_ = callAsCaller(h, "alice", "order-1")
	if callAsCaller(h, "bob", "order-1").Body.String() != "body-for-bob" || callAsCaller(h, "alice", "order-1").Body.String() != "body-for-alice" {
		t.Fatal("principal namespace broken")
	}
}

// --- Security tests ---

func TestIdempotency_StripsHandlerSetCookieFromReplay(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "secret", Path: "/"})
		w.Header().Set("Authorization", "Bearer tok")
		w.WriteHeader(http.StatusCreated)
	}))
	r1, r2 := serveReq(h, idemPostReq("/orders", "k1", "{}")), serveReq(h, idemPostReq("/orders", "k1", "{}"))
	if r1.Header().Get("Set-Cookie") == "" || r2.Header().Get("Idempotent-Replay") != "true" || r2.Header().Get("Set-Cookie") != "" || r2.Header().Get("Authorization") != "" {
		t.Fatalf("r1=%v r2=%v", r1.Header(), r2.Header())
	}
}

func TestIdempotency_FingerprintNamespacedByPrincipal(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: func(r *http.Request) string { return r.Header.Get("X-User-ID") }})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			fmt.Fprintf(w, "tenant=%s", r.Header.Get("X-User-ID"))
		}))
	send := func(u string) string {
		r := idemPostReq("/x", "k1", "{}")
		r.Header.Set("X-User-ID", u)
		return serveReq(h, r).Body.String()
	}
	if send("alice") != "tenant=alice" || send("bob") != "tenant=bob" || calls.Load() != 2 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestIdempotency_FailsClosedOnStoreError(t *testing.T) {
	assertStoreFailClosed(t, "/x", false, http.StatusServiceUnavailable, 0)
}

func TestIdempotency_FailOpenOptionPreservesAvailability(t *testing.T) {
	assertStoreFailClosed(t, "/x", true, http.StatusOK, 1)
}

type recordingIdemStore struct {
	mu           sync.Mutex
	finishCalled bool
	finishCtxErr error
}

func (s *recordingIdemStore) Begin(context.Context, string, string) (*IdempotentResponse, bool, error) {
	return nil, false, nil
}
func (s *recordingIdemStore) Finish(ctx context.Context, _, _ string, _ *IdempotentResponse) error {
	s.mu.Lock()
	s.finishCalled, s.finishCtxErr = true, ctx.Err()
	s.mu.Unlock()
	return nil
}

func TestMemoryStore_EvictsIdleFirst(t *testing.T) {
	s, ctx := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(3)), context.Background()
	for _, k := range []string{"k1", "k2", "k3"} {
		_, _, _ = s.Begin(ctx, k, "fp")
		_ = s.Finish(ctx, k, "fp", &IdempotentResponse{Status: 200, Body: []byte("b")})
		time.Sleep(time.Millisecond)
	}
	if _, ok, _ := s.Begin(ctx, "k1", "fp"); !ok {
		t.Fatal("k1 not cached")
	}
	time.Sleep(time.Millisecond)
	for i := range 2 {
		_, _, _ = s.Begin(ctx, fmt.Sprintf("flood-%d", i), "fp")
		time.Sleep(time.Millisecond)
	}
	if _, ok, _ := s.Begin(ctx, "k1", "fp"); !ok {
		t.Fatal("warm k1 evicted before idle entries")
	}
}

func TestMemoryStore_DefaultEntriesBounded(t *testing.T) {
	s := NewMemoryIdempotencyStore(time.Hour).(*memoryIdempotencyStore)
	if s.maxEntries != defaultMaxIdemEntries || s.maxEntryBytes != defaultMaxIdemEntryBytes {
		t.Fatalf("defaults=%d/%d", s.maxEntries, s.maxEntryBytes)
	}
	for i := range defaultMaxIdemEntries + 5_000 {
		_, _, _ = s.Begin(context.Background(), strconv.Itoa(i), "fp")
	}
	if len(s.entries) > defaultMaxIdemEntries {
		t.Fatalf("len=%d > cap %d", len(s.entries), defaultMaxIdemEntries)
	}
}

func TestMemoryStore_InFlightClaimsEvictedLast(t *testing.T) {
	s := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(2)).(*memoryIdempotencyStore)
	for _, k := range []string{"claim-1", "claim-2", "claim-3"} {
		_, _, _ = s.Begin(context.Background(), k, "fp")
		time.Sleep(time.Millisecond)
	}
	if len(s.entries) > 2 {
		t.Fatalf("len=%d > 2", len(s.entries))
	}
}

func TestMemoryStore_EntryByteCapDropsOversized(t *testing.T) {
	s, ctx := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntryBytes(64)), context.Background()
	_, _, _ = s.Begin(ctx, "big", "fp")
	_ = s.Finish(ctx, "big", "fp", &IdempotentResponse{Status: 200, Body: make([]byte, 128)})
	if _, ok, _ := s.Begin(ctx, "big", "fp"); ok {
		t.Fatal("oversized retained")
	}
	_, _, _ = s.Begin(ctx, "small", "fp")
	_ = s.Finish(ctx, "small", "fp", &IdempotentResponse{Status: 200, Body: []byte("ok")})
	if _, ok, _ := s.Begin(ctx, "small", "fp"); !ok {
		t.Fatal("under-cap not replayed")
	}
}

func TestIdempotency_FinishUsesUncancelledContext(t *testing.T) {
	store := &recordingIdemStore{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/x", strings.NewReader(`{}`))
	r.Header.Set(IdempotencyKeyHeader, "k1")
	serveReq(Idempotency(IdempotencyConfig{Store: store, Principal: testPrincipal})(okHandler), r)
	if !store.finishCalled || store.finishCtxErr != nil {
		t.Fatalf("called=%v err=%v", store.finishCalled, store.finishCtxErr)
	}
}

func TestIdemFinishOnlyWritesOwnClaim(t *testing.T) {
	run := func(t *testing.T, s IdempotencyStore) {
		ctx := context.Background()
		if _, ok, err := s.Begin(ctx, "k-f1", "fp-A"); err != nil || ok {
			t.Fatalf("A claim: %v %v", ok, err)
		}
		time.Sleep(80 * time.Millisecond)
		if _, ok, err := s.Begin(ctx, "k-f1", "fp-B"); err != nil || ok {
			t.Fatalf("B reclaim: %v %v", ok, err)
		}
		_ = s.Finish(ctx, "k-f1", "fp-A", &IdempotentResponse{Status: 200, Body: []byte("SECRET-A")})
		if replay, ok, _ := s.Begin(ctx, "k-f1", "fp-B"); ok && replay != nil && string(replay.Body) == "SECRET-A" {
			t.Fatal("B received A's body")
		}
	}
	t.Run("memory", func(t *testing.T) {
		run(t, &memoryIdempotencyStore{ttl: time.Second, inFlightTTL: 50 * time.Millisecond, entries: map[string]*idemEntry{}})
	})
	t.Run("sql", func(t *testing.T) {
		_, s := openSQLIdemStore(t)
		s.inFlightTTL = 50 * time.Millisecond
		run(t, s)
	})
}

func runReclaimIter(t *testing.T, s IdempotencyStore, key string) {
	t.Helper()
	const racers = 60
	var fresh atomic.Int64
	unexpected := make(chan error, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, ok, err := s.Begin(context.Background(), key, fmt.Sprintf("fp-%d", i))
			switch {
			case err == nil && !ok:
				fresh.Add(1)
			case errors.Is(err, ErrInFlight), errors.Is(err, ErrFingerprintMismatch):
			case err == nil && ok:
				unexpected <- errors.New("unexpected replay")
			default:
				unexpected <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(unexpected)
	for e := range unexpected {
		t.Fatalf("unexpected Begin error: %v", e)
	}
	if fresh.Load() != 1 {
		t.Fatalf("expected 1 fresh claimant, got %d", fresh.Load())
	}
}

func TestIdemReclaimKeepsFreshRow(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const hold = idemReapEvery / 120
			ms := NewMemoryIdempotencyStore(time.Minute, WithMemoryIdempotencyInFlightTTL(hold))
			claimIdempotencyKey(t, ms, "k-f4")
			for range 60 {
				time.Sleep(hold)
				runReclaimIter(t, ms, "k-f4")
			}
		})
	})
	t.Run("sql", func(t *testing.T) {
		dsn := filepath.Join(t.TempDir(), "idem_f4.db") + "?_pragma=journal_mode(WAL)"
		db, err := sql.Open("sqlite3", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyInFlightTTL(30*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		_, _, _ = s.Begin(context.Background(), "warmup", "fp-warmup")
		for range 60 {
			_, _ = db.Exec("DELETE FROM idempotency_keys WHERE key = ?", "k-f4")
			now := time.Now().UTC()
			_, _ = db.Exec("INSERT INTO idempotency_keys (key, fingerprint, expires_at, created_at) VALUES (?, ?, ?, ?)",
				"k-f4", "fp-seed", now.Add(-time.Second), now.Add(-2*time.Second))
			runReclaimIter(t, s, "k-f4")
		}
	})
}

func TestReplayStripsAllCredentialHeaders(t *testing.T) {
	for _, hdr := range []string{"Cookie", "Authorization", "Proxy-Authorization", "Www-Authenticate"} {
		h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(hdr, "secret")
			w.Header().Set("X-Trace", "keep-me")
			w.WriteHeader(http.StatusCreated)
		}))
		_ = callAsCaller(h, "u1", "k-"+hdr)
		rep := callAsCaller(h, "u1", "k-"+hdr)
		if rep.Header().Get(hdr) != "" || rep.Header().Get("X-Trace") != "keep-me" {
			t.Fatalf("%s replay hdr=%v", hdr, rep.Header())
		}
	}
}

func TestFingerprintBindsFullRequestShape(t *testing.T) {
	type spec struct{ method, target, ct, body string }
	for _, tc := range []struct {
		name         string
		first, retry spec
	}{
		{"path", spec{"POST", "/orders", "", ""}, spec{"POST", "/transfers", "", ""}},
		{"escaped slash", spec{"POST", "/items/a%2Fb", "", ""}, spec{"POST", "/items/a/b", "", ""}},
		{"query", spec{"POST", "/pay?x=1", "", ""}, spec{"POST", "/pay?x=2", "", ""}},
		{"method", spec{"POST", "/pay", "", ""}, spec{"PUT", "/pay", "", ""}},
		{"ct", spec{"POST", "/pay", "", "same"}, spec{"POST", "/pay", "text/plain", "same"}},
		{"body", spec{"POST", "/pay", "", "a"}, spec{"POST", "/pay", "", "b"}},
	} {
		var calls atomic.Int32
		h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusCreated)
		}))
		send := func(s spec) int {
			r := httptest.NewRequest(s.method, s.target, strings.NewReader(s.body))
			if s.ct != "" {
				r.Header.Set("Content-Type", s.ct)
			}
			r.Header.Set("X-Caller", "u1")
			r.Header.Set(IdempotencyKeyHeader, "shared-key")
			return serveReq(h, r).Code
		}
		if send(tc.first) != http.StatusCreated || send(tc.retry) != http.StatusUnprocessableEntity || calls.Load() != 1 {
			t.Fatalf("%s: calls=%d", tc.name, calls.Load())
		}
	}
}

func TestIdemStoreKeyShardedByPrincipal(t *testing.T) {
	run := func(t *testing.T, s IdempotencyStore) {
		ctx, k1, k2 := context.Background(), "u1\x00shared", "u2\x00shared"
		claimIdempotencyKey(t, s, k1)
		claimIdempotencyKey(t, s, k2)
		_ = s.Finish(ctx, k1, "fp", &IdempotentResponse{Status: 201, Body: []byte("u1-secret")})
		_ = s.Finish(ctx, k2, "fp", &IdempotentResponse{Status: 201, Body: []byte("u2-secret")})
		if resp, ok, err := s.Begin(ctx, k2, "fp"); err != nil || !ok || string(resp.Body) != "u2-secret" {
			t.Fatalf("u2 replay: %v %v %v", resp, ok, err)
		}
	}
	t.Run("memory", func(t *testing.T) { run(t, NewMemoryIdempotencyStore(time.Minute)) })
	t.Run("sql", func(t *testing.T) { _, s := openSQLIdemStore(t); run(t, s) })
}

func TestIdemShardAmbiguousUnderNULPrincipal(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Principal: func(r *http.Request) string { return r.Header.Get("X-Caller") }})(okHandler)
	if callAsCaller(h, "a\x00b", "c").Code != http.StatusOK || callAsCaller(h, "a", "b\x00c").Code != http.StatusBadRequest || callAsCaller(h, "a\x00", "bc").Code != http.StatusOK {
		t.Fatal("NUL shard check failed")
	}
}

func TestIdemFingerprintInjectiveUnderNUL(t *testing.T) {
	u, _ := url.Parse("/pay")
	r1, r2 := &http.Request{Method: "c", URL: u, Header: http.Header{}}, &http.Request{Method: "b\x00c", URL: u, Header: http.Header{}}
	if requestFingerprint(r1, nil, "a\x00b") == requestFingerprint(r2, nil, "a") ||
		requestFingerprint(r1, nil, "a\x00b") != requestFingerprint(r1, nil, "a\x00b") {
		t.Fatal("fingerprint injectivity/stability broken")
	}
}

func TestIdempotencyFinishLogKeyScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	h := Idempotency(IdempotencyConfig{
		Store: stubIdemStore{finishErr: errors.New("db down")}, Principal: testPrincipal, Logger: slog.New(sink),
	})(okHandler)
	for _, key := range []string{"k\x01quiet", "k\x1b[31mred", "k\x7fdel"} {
		sink.Reset()
		callAsCaller(h, "u1", key)
		if got := sink.Get("key"); textsafe.ContainsUnsafe(got) {
			t.Errorf("unsafe key logged: %q", got)
		}
	}
}

func TestIdempotencyInFlightSetsRetryAfter(t *testing.T) {
	h := Idempotency(IdempotencyConfig{Store: stubIdemStore{beginErr: ErrInFlight}, Principal: testPrincipal})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached") }))
	if rec := callAsCaller(h, "u1", "k"); rec.Code != http.StatusConflict || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("code=%d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestIdempotencyKeyLengthBoundary(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	if callAsCaller(h, "u1", strings.Repeat("k", 255)).Code != http.StatusOK ||
		callAsCaller(h, "u1", strings.Repeat("k", 256)).Code != http.StatusBadRequest || calls.Load() != 1 {
		t.Fatalf("boundary failed: calls=%d", calls.Load())
	}
}

// --- SQL & Postgres store tests ---

func TestSQLIdempotency_FreshClaimAndReplay(t *testing.T) {
	_, s := openSQLIdemStore(t)
	ctx := context.Background()
	claimIdempotencyKey(t, s, "k1")
	if _, _, err := s.Begin(ctx, "k1", "fp"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("got %v, want ErrInFlight", err)
	}
	if err := s.Finish(ctx, "k1", "fp", &IdempotentResponse{Status: 201, Header: http.Header{"X-Custom": {"v"}}, Body: []byte(`{"id":1}`)}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Begin(ctx, "k1", "fp"); err != nil || !ok || got.Status != 201 || string(got.Body) != `{"id":1}` || got.Header.Get("X-Custom") != "v" {
		t.Fatalf("replay=%+v ok=%v err=%v", got, ok, err)
	}
}

func TestSQLIdempotency_FingerprintMismatch(t *testing.T) {
	_, s := openSQLIdemStore(t)
	ctx := context.Background()
	claimIdempotencyKey(t, s, "k")
	_ = s.Finish(ctx, "k", "fp", &IdempotentResponse{Status: 200, Body: []byte("ok")})
	if _, _, err := s.Begin(ctx, "k", "other"); !errors.Is(err, ErrFingerprintMismatch) {
		t.Fatalf("got %v", err)
	}
}

func TestSQLIdempotency_FinishNilReleasesClaim(t *testing.T) {
	_, s := openSQLIdemStore(t)
	claimIdempotencyKey(t, s, "k")
	if err := s.Finish(context.Background(), "k", "fp", nil); err != nil {
		t.Fatal(err)
	}
	claimIdempotencyKey(t, s, "k")
}

func TestSQLIdempotency_ExpiryAllowsFreshClaim(t *testing.T) {
	_, s := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyTTL(20*time.Millisecond))
	claimIdempotencyKey(t, s, "k")
	_ = s.Finish(context.Background(), "k", "fp", &IdempotentResponse{Status: 200, Body: []byte("ok")})
	time.Sleep(40 * time.Millisecond)
	claimIdempotencyKey(t, s, "k")
}

func TestSQLIdempotency_UnsafeTableNameRejected(t *testing.T) {
	db, _ := openSQLIdemStore(t)
	if _, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyTable("bad name; DROP")); err == nil {
		t.Fatal("unsafe table accepted")
	}
}

func TestSQLIdempotency_DoubleInsertIsErrInFlightNotRawError(t *testing.T) {
	db, s := openSQLIdemStore(t)
	now := time.Now().UTC()
	_, err := db.Exec("INSERT INTO idempotency_keys (key, fingerprint, expires_at, created_at) VALUES (?, ?, ?, ?)", "k-c", "fp1", now.Add(30*time.Second), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Begin(context.Background(), "k-c", "fp1"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("got %v, want ErrInFlight", err)
	}
}

func TestSQLIdempotency_CorruptStoredHeadersRefuseReplay(t *testing.T) {
	db, s := openSQLIdemStore(t)
	claimIdempotencyKey(t, s, "k-corrupt")
	_, _ = db.Exec("UPDATE idempotency_keys SET status = 200, headers = ?, body = ?, expires_at = ? WHERE key = ?",
		`{not json`, []byte("ok"), time.Now().UTC().Add(time.Minute), "k-corrupt")
	if _, _, err := s.Begin(context.Background(), "k-corrupt", "fp"); err == nil {
		t.Fatal("corrupt headers replayed")
	}
}

func TestSQLIdempotencyPostgres_CreatesTable(t *testing.T) {
	db := pgtest.DB(t)
	if _, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyTable("idempotency_keys")); err != nil {
		t.Fatal(err)
	}
	var typ string
	if err := db.QueryRow(`SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = 'body'`, "idempotency_keys").Scan(&typ); err != nil || typ != "bytea" {
		t.Fatalf("body type=%q err=%v", typ, err)
	}
}

func TestSQLIdempotencyPostgres_StoreKeyRoundTrip(t *testing.T) {
	db := pgtest.DB(t)
	s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyTable("idempotency_keys"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, key := context.Background(), idemStoreKey(`CORP\alice`, "t1", "", "order-1")
	claimIdempotencyKey(t, s, key)
	if err := s.Finish(ctx, key, "fp", &IdempotentResponse{Status: 201, Header: http.Header{"X-A": {"1"}}, Body: []byte("ok\x00bin")}); err != nil {
		t.Fatal(err)
	}
	if rep, ok, err := s.Begin(ctx, key, "fp"); err != nil || !ok || string(rep.Body) != "ok\x00bin" {
		t.Fatalf("replay=%+v ok=%v err=%v", rep, ok, err)
	}
	var principal string
	if err := db.QueryRow("SELECT principal FROM idempotency_keys").Scan(&principal); err != nil || principal != `CORP\alice` {
		t.Fatalf("principal=%q err=%v", principal, err)
	}
	claimIdempotencyKey(t, s, "a\x00b")
	claimIdempotencyKey(t, s, `a\0b`)
	_ = s.Finish(ctx, "a\x00b", "fp", nil)
	claimIdempotencyKey(t, s, "a\x00b")
}

func TestSQLIdempotencyPostgres_NULPrincipalRefused(t *testing.T) {
	db := pgtest.DB(t)
	s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyTable("idempotency_keys"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, ok, err := s.Begin(ctx, idemStoreKey("bad\x00id", "", "", "k"), "fp"); !errors.Is(err, errPrincipalNUL) || ok {
		t.Fatalf("NUL principal: ok=%v err=%v", ok, err)
	}
	var n int
	_ = db.QueryRow("SELECT count(*) FROM idempotency_keys").Scan(&n)
	if n != 0 {
		t.Fatalf("wrote %d rows", n)
	}
	claimIdempotencyKey(t, s, idemStoreKey(`bad\0id`, "", "", "k"))
	var p string
	_ = db.QueryRow("SELECT principal FROM idempotency_keys").Scan(&p)
	if p != `bad\0id` {
		t.Fatalf("principal=%q", p)
	}
}

func TestSQLIdempotencyPostgres_NULPrincipalFailsClosed(t *testing.T) {
	s, err := NewSQLIdempotencyStore(pgtest.DB(t), WithSQLIdempotencyTable("idempotency_keys"))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := Idempotency(IdempotencyConfig{Store: s, Principal: func(*http.Request) string { return "bad\x00id" }})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusCreated) }))
	if rec := serveReq(h, idemPostReq("/orders", "pg-nul", `{"n":1}`)); rec.Code != http.StatusServiceUnavailable || calls != 0 {
		t.Fatalf("code=%d calls=%d", rec.Code, calls)
	}
}

func TestSQLIdempotencyPostgres_Middleware(t *testing.T) {
	s, err := NewSQLIdempotencyStore(pgtest.DB(t), WithSQLIdempotencyTable("idempotency_keys"))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := Idempotency(IdempotencyConfig{Store: s, Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("made"))
	}))
	for range 2 {
		if rec := serveReq(h, idemPostReq("/orders", "pg-key", `{"n":1}`)); rec.Code != http.StatusCreated {
			t.Fatalf("code=%d", rec.Code)
		}
	}
	if calls != 1 {
		t.Fatalf("calls=%d, want 1", calls)
	}
}

func TestPgKeyInjective(t *testing.T) {
	seen := map[string]string{}
	for _, k := range []string{"", "a", "a\x00b", `a\0b`, `a\\0b`, "a\\\x00b", `\`, "\x00", `\\`, "\\0"} {
		enc := pgKey(k)
		if strings.IndexByte(enc, 0) >= 0 {
			t.Fatalf("pgKey(%q) still has NUL", k)
		}
		if prev, dup := seen[enc]; dup {
			t.Fatalf("collision: %q and %q -> %q", k, prev, enc)
		}
		seen[enc] = k
	}
	if k := idemStoreKey("p", "", "", "k"); (&SQLIdempotencyStore{dialect: "sqlite"}).columnKey(k) != k {
		t.Fatal("sqlite columnKey altered key")
	}
}

func TestColumnPrincipalNUL(t *testing.T) {
	pg, lite := &SQLIdempotencyStore{dialect: "postgres"}, &SQLIdempotencyStore{dialect: "sqlite"}
	for _, p := range []string{`CORP\alice`, `bad\0id`, "", "alice"} {
		if got, err := pg.columnPrincipal(idemStoreKey(p, "", "", "k")); err != nil || got != p {
			t.Fatalf("pg %q -> %q, %v", p, got, err)
		}
	}
	if _, err := pg.columnPrincipal(idemStoreKey("bad\x00id", "", "", "k")); !errors.Is(err, errPrincipalNUL) {
		t.Fatalf("pg NUL err=%v", err)
	}
	if got, err := lite.columnPrincipal(idemStoreKey("bad\x00id", "", "", "k")); err != nil || got != "bad\x00id" {
		t.Fatalf("sqlite NUL: %q %v", got, err)
	}
	if _, _, err := pg.Begin(context.Background(), idemStoreKey("bad\x00id", "", "", "k"), "fp"); !errors.Is(err, errPrincipalNUL) {
		t.Fatalf("pg Begin NUL err=%v", err)
	}
}

// --- Eviction, expiry, reap, defaults, 1xx, streams ---

func TestMemoryIdempotencyEvictsExpiredBeforeLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const hold, capacity = idemReapEvery / 2, 11
		s := NewMemoryIdempotencyStore(time.Hour, WithMemoryStoreMaxEntries(capacity), WithMemoryIdempotencyInFlightTTL(hold))
		claimIdempotencyKey(t, s, "completed")
		time.Sleep(hold / 2)
		claimIdempotencyKey(t, s, "abandoned")
		resp := &IdempotentResponse{Status: http.StatusCreated}
		_ = s.Finish(context.Background(), "completed", "fp", resp)
		time.Sleep(hold / 2)
		for i := range capacity - 2 {
			claimIdempotencyKey(t, s, strconv.Itoa(i))
		}
		time.Sleep(hold / 2)
		claimIdempotencyKey(t, s, "new")
		if rep, ok, err := s.Begin(context.Background(), "completed", "fp"); err != nil || !ok || rep != resp {
			t.Fatalf("live key evicted: %v %v %v", rep, ok, err)
		}
	})
}

func TestMemoryIdempotencyEvictsExpiredCompletionBeforeLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = idemReapEvery / 4
		s, ctx := NewMemoryIdempotencyStore(ttl, WithMemoryStoreMaxEntries(3), WithMemoryIdempotencyInFlightTTL(idemReapEvery)), context.Background()
		resp := &IdempotentResponse{Status: http.StatusCreated}
		claimIdempotencyKey(t, s, "in-flight")
		time.Sleep(ttl / 4)
		claimIdempotencyKey(t, s, "short-lived")
		_ = s.Finish(ctx, "short-lived", "fp", resp)
		time.Sleep(ttl / 4)
		claimIdempotencyKey(t, s, "live")
		_ = s.Finish(ctx, "live", "fp", resp)
		time.Sleep(ttl / 4)
		_, _, _ = s.Begin(ctx, "short-lived", "fp")
		time.Sleep(ttl / 2)
		claimIdempotencyKey(t, s, "new")
		if _, ok, err := s.Begin(ctx, "live", "fp"); err != nil || !ok {
			t.Fatalf("live key evicted: ok=%v err=%v", ok, err)
		}
	})
}

func assertExpiryIndexInSync(t *testing.T, s *memoryIdempotencyStore) {
	t.Helper()
	if s.expiries.Len() != len(s.entries) {
		t.Fatalf("heap=%d entries=%d", s.expiries.Len(), len(s.entries))
	}
	for i, e := range s.expiries.Entries() {
		if s.entries[e.key] != e || e.expiryIndex != i {
			t.Fatalf("heap desync at %d key=%q", i, e.key)
		}
	}
}

func TestMemoryIdempotencyExpiryIndexFollowsEntryRemoval(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, IdempotencyStore)
	}{
		{"expired replaced", func(t *testing.T, s IdempotencyStore) {
			time.Sleep(idemReapEvery / 2)
			claimIdempotencyKey(t, s, "old")
		}},
		{"released", func(t *testing.T, s IdempotencyStore) { _ = s.Finish(context.Background(), "old", "fp", nil) }},
		{"oversized", func(t *testing.T, s IdempotencyStore) {
			_ = s.Finish(context.Background(), "old", "fp", &IdempotentResponse{Body: []byte("too big")})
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
				assertExpiryIndexInSync(t, s)
			})
		})
	}
}

func benchBeginCapacity(b *testing.B, capacity int, expired bool) {
	ctx, resp := context.Background(), &IdempotentResponse{Status: http.StatusCreated}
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
		for _, k := range keys[:capacity-1] {
			_, _, _ = s.Begin(ctx, k, "fp")
			_ = s.Finish(ctx, k, "fp", resp)
		}
		_, _, _ = s.Begin(ctx, keys[capacity-1], "fp")
		b.StartTimer()
		_, _, _ = s.Begin(ctx, "new", "fp")
	}
}

func BenchmarkMemoryIdempotencyBeginCapacity(b *testing.B) {
	for _, cap := range []int{defaultMaxIdemEntries / 100, defaultMaxIdemEntries} {
		for _, exp := range []bool{false, true} {
			b.Run(fmt.Sprintf("cap=%d/expired=%t", cap, exp), func(b *testing.B) { benchBeginCapacity(b, cap, exp) })
		}
	}
}

func TestIdempotencyRecordsPastEarlyHints(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Link", "</app.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":7}`))
	})))
	t.Cleanup(srv.Close)
	send := func() (int, string, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/orders", strings.NewReader(`{"qty":1}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(IdempotencyKeyHeader, "hints-1")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, string(b), resp.Header.Get("Idempotent-Replay")
	}
	c1, b1, _ := send()
	c2, b2, rep := send()
	if c1 != http.StatusCreated || b1 != `{"id":7}` || c2 != http.StatusCreated || b2 != `{"id":7}` || rep != "true" || calls.Load() != 1 {
		t.Fatalf("first=%d/%q second=%d/%q rep=%q calls=%d", c1, b1, c2, b2, rep, calls.Load())
	}
}

func runEndedCtxCase(t *testing.T, cancelled, writes, wantReplay bool) {
	t.Helper()
	var runs atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: testPrincipal})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		if writes {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("created"))
		}
	}))
	send := func(ctx context.Context) *httptest.ResponseRecorder {
		return serveReq(h, idemPostReq("/orders", "order-1", `{"a":1}`).WithContext(ctx))
	}
	ctx, cancel := context.WithCancel(context.Background())
	if cancelled {
		cancel()
	}
	send(ctx)
	cancel()
	retry := send(context.Background())
	wantRuns := int32(2)
	if wantReplay {
		wantRuns = 1
	}
	if (retry.Header().Get("Idempotent-Replay") == "true") != wantReplay || runs.Load() != wantRuns {
		t.Fatalf("replay=%q runs=%d wantReplay=%v", retry.Header().Get("Idempotent-Replay"), runs.Load(), wantReplay)
	}
	if wantReplay && writes && (retry.Code != http.StatusCreated || retry.Body.String() != "created") {
		t.Fatalf("replay=%d %q", retry.Code, retry.Body.String())
	}
}

func TestIdempotencyUnwrittenResponseAndEndedContext(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		cancelled, writes, replay bool
	}{
		{"cancelled unwritten", true, false, false},
		{"live unwritten", false, false, true},
		{"cancelled written", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) { runEndedCtxCase(t, tc.cancelled, tc.writes, tc.replay) })
	}
}

func TestMemoryIdempotencyStoreDeployShape(t *testing.T) {
	deploytest.Run(t, NewMemoryIdempotencyStore(0).(*memoryIdempotencyStore),
		deploytest.Grid([]string{deploytest.Refuse}, []string{deploytest.Warn}, []string{deploytest.Refuse, deploytest.Warn}))
}

func TestEmptyPrincipalSkipsCache(t *testing.T) {
	var calls atomic.Int32
	h := Idempotency(IdempotencyConfig{Principal: func(r *http.Request) string { return r.Header.Get("X-User") }})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "call=%d body=%s", calls.Add(1), b)
		}))
	for i := 1; i <= 2; i++ {
		rec := serveReq(h, idemPostReq("/orders", "order-1", `{"sku":"a"}`))
		if rec.Body.String() != fmt.Sprintf(`call=%d body={"sku":"a"}`, i) || rec.Header().Get("Idempotent-Replay") != "" {
			t.Fatalf("req %d: %q hdr=%v", i, rec.Body.String(), rec.Header())
		}
	}
}

type expiryParitySite struct {
	store     IdempotencyStore
	forceReap func()
	resident  func() int
}

func sqlExpirySite(t *testing.T, s *SQLIdempotencyStore) expiryParitySite {
	return expiryParitySite{s, func() { s.lastReapUnix.Store(0) }, func() int {
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + s.table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}}
}

func runExpiryParity(t *testing.T, site expiryParitySite, ttl time.Duration) {
	t.Helper()
	s, ctx := site.store, context.Background()
	claimIdempotencyKey(t, s, "done")
	_ = s.Finish(ctx, "done", "fp", &IdempotentResponse{Status: 201, Body: []byte("x")})
	if _, ok, err := s.Begin(ctx, "done", "fp"); !ok || err != nil {
		t.Fatalf("replay inside TTL: %v %v", ok, err)
	}
	claimIdempotencyKey(t, s, "claim")
	if _, _, err := s.Begin(ctx, "claim", "fp"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("in-flight: %v", err)
	}
	time.Sleep(ttl + 100*time.Millisecond)
	claimIdempotencyKey(t, s, "claim")
	site.forceReap()
	claimIdempotencyKey(t, s, "fresh")
	if n := site.resident(); n != 2 {
		t.Fatalf("resident=%d, want 2", n)
	}
	claimIdempotencyKey(t, s, "done")
}

func TestIdempotencyStoresExpireAlike(t *testing.T) {
	const ttl = 300 * time.Millisecond
	t.Run("memory", func(t *testing.T) {
		s := NewMemoryIdempotencyStore(ttl, WithMemoryIdempotencyInFlightTTL(ttl)).(*memoryIdempotencyStore)
		runExpiryParity(t, expiryParitySite{s, func() { s.lastReap = time.Time{} }, func() int { return len(s.entries) }}, ttl)
	})
	t.Run("sqlite", func(t *testing.T) {
		_, s := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyTTL(ttl), WithSQLIdempotencyInFlightTTL(ttl))
		runExpiryParity(t, sqlExpirySite(t, s), ttl)
	})
	t.Run("postgres", func(t *testing.T) {
		s, err := NewSQLIdempotencyStore(pgtest.DB(t), WithSQLIdempotencyTTL(ttl), WithSQLIdempotencyInFlightTTL(ttl))
		if err != nil {
			t.Fatal(err)
		}
		runExpiryParity(t, sqlExpirySite(t, s), ttl)
	})
}

func TestMemoryIdempotencyReapsExpired(t *testing.T) {
	s, ctx := NewMemoryIdempotencyStore(time.Millisecond).(*memoryIdempotencyStore), context.Background()
	for _, k := range []string{"a", "b", "c"} {
		_, _, _ = s.Begin(ctx, k, "fp")
		_ = s.Finish(ctx, k, "fp", &IdempotentResponse{Status: 200, Body: []byte("x")})
	}
	time.Sleep(20 * time.Millisecond)
	_, _, _ = s.Begin(ctx, "inside", "fp")
	if len(s.entries) != 4 {
		t.Fatalf("reaped early: %d", len(s.entries))
	}
	s.lastReap = time.Now().Add(-2 * idemReapEvery)
	_, _, _ = s.Begin(ctx, "after", "fp")
	if len(s.entries) != 2 || s.entries["inside"] == nil || s.entries["after"] == nil {
		t.Fatalf("entries=%v", s.entries)
	}
}

func TestMemoryIdempotencyBeginBoundsReapExpiryChecks(t *testing.T) {
	for _, tc := range []struct {
		name           string
		expired, spare int
		wait           time.Duration
	}{
		{"at-capacity-live", 0, 0, idemReapEvery / 2},
		{"at-capacity-with-expired", 3, 0, idemReapEvery / 2},
		{"periodic-with-expired", 3, 1, 2 * idemReapEvery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const entries = defaultMaxIdemEntries / 10
				s := NewMemoryIdempotencyStore(idemReapEvery/4,
					WithMemoryStoreMaxEntries(entries+tc.spare), WithMemoryIdempotencyInFlightTTL(3*idemReapEvery)).(*memoryIdempotencyStore)
				for i := range entries {
					k := strconv.Itoa(i)
					claimIdempotencyKey(t, s, k)
					if i < tc.expired {
						_ = s.Finish(t.Context(), k, "fp", &IdempotentResponse{Status: http.StatusCreated})
					}
				}
				time.Sleep(tc.wait)
				checks := 0
				s.expiryChecks = &checks
				claimIdempotencyKey(t, s, "new")
				if checks == 0 || checks > tc.expired+1 {
					t.Fatalf("checks=%d want 1..%d", checks, tc.expired+1)
				}
			})
		})
	}
}

func TestSQLIdempotencyExpiryIgnoresLocalOffset(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("EDT", -4*3600)
	_, s := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyInFlightTTL(50*time.Millisecond), WithSQLIdempotencyTTL(50*time.Millisecond))
	claimIdempotencyKey(t, s, "claim")
	claimIdempotencyKey(t, s, "done")
	_ = s.Finish(context.Background(), "done", "fp", &IdempotentResponse{Status: 200})
	if _, _, err := s.Begin(context.Background(), "claim", "fp"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("got %v", err)
	}
	time.Local = time.FixedZone("EST", -5*3600)
	time.Sleep(200 * time.Millisecond)
	claimIdempotencyKey(t, s, "claim")
	claimIdempotencyKey(t, s, "done")
}

func TestIdempotency_FinishErrorLogged(t *testing.T) {
	var buf bytes.Buffer
	h := Idempotency(IdempotencyConfig{
		Store:     stubIdemStore{beginOK: true, finishErr: errors.New("finish failed: db down")},
		Principal: testPrincipal,
		Logger:    slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})),
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	}))
	rec := callAsCaller(h, "alice", "order-7")
	if rec.Code != http.StatusCreated || rec.Body.String() != "created" || !strings.Contains(strings.ToLower(buf.String()), "finish") {
		t.Fatalf("code=%d body=%q log=%q", rec.Code, rec.Body.String(), buf.String())
	}
}

func TestSQLIdempotencyNonPositiveTTLKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Minute} {
		_, s1 := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyInFlightTTL(d))
		claimIdempotencyKey(t, s1, "k")
		if _, _, err := s1.Begin(context.Background(), "k", "fp"); !errors.Is(err, ErrInFlight) {
			t.Fatalf("inflight %v: err=%v", d, err)
		}
		_, s2 := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyTTL(d))
		claimIdempotencyKey(t, s2, "k")
		_ = s2.Finish(context.Background(), "k", "fp", &IdempotentResponse{Status: 201, Body: []byte("ok")})
		if got, ok, err := s2.Begin(context.Background(), "k", "fp"); err != nil || !ok || got == nil {
			t.Fatalf("ttl %v: ok=%v err=%v", d, ok, err)
		}
	}
}

func TestMemoryIdempotencyInFlightTTLOption(t *testing.T) {
	if NewMemoryIdempotencyStore(time.Hour).(InFlightTTLStore).InFlightTTL() != 30*time.Second ||
		NewMemoryIdempotencyStore(time.Hour, WithMemoryIdempotencyInFlightTTL(5*time.Minute)).(InFlightTTLStore).InFlightTTL() != 5*time.Minute {
		t.Fatal("in-flight TTL mismatch")
	}
	for _, d := range []time.Duration{0, -time.Second} {
		if got := NewMemoryIdempotencyStore(time.Hour, WithMemoryIdempotencyInFlightTTL(d)).(InFlightTTLStore).InFlightTTL(); got != 30*time.Second {
			t.Fatalf("got %v", got)
		}
	}
}

func TestMemoryIdempotencyInFlightClaimExpires(t *testing.T) {
	s := NewMemoryIdempotencyStore(time.Hour, WithMemoryIdempotencyInFlightTTL(40*time.Millisecond))
	claimIdempotencyKey(t, s, "k")
	if _, _, err := s.Begin(context.Background(), "k", "fp"); !errors.Is(err, ErrInFlight) {
		t.Fatalf("got %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	claimIdempotencyKey(t, s, "k")
}

func TestSQLIdempotencyStoreReportsInFlightTTL(t *testing.T) {
	_, s := openSQLIdemStore(t)
	_, sized := openSQLIdemStoreWithOpts(t, WithSQLIdempotencyInFlightTTL(2*time.Minute))
	if s.InFlightTTL() != 30*time.Second || sized.InFlightTTL() != 2*time.Minute {
		t.Fatalf("ttls=%v/%v", s.InFlightTTL(), sized.InFlightTTL())
	}
}

func TestIdempotencyRedVaryAppendNotSet(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://ok.example"}})(
		Idempotency(IdempotencyConfig{MaxBodyBytes: 16, Principal: testPrincipal})(okHandler))
	r := idemPostReq("/orders", "vary-1", strings.Repeat("x", 64))
	r.Header.Set("Origin", "https://ok.example")
	r.Header.Set("X-Caller", "alice")
	rec := serveReq(h, r)
	vary := strings.ToLower(strings.Join(rec.Header().Values("Vary"), ","))
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://ok.example" || rec.Header().Get("Idempotent-Bypass") != "body-too-large" ||
		!strings.Contains(vary, "origin") || !strings.Contains(vary, "idempotency-key") {
		t.Fatalf("hdr=%v", rec.Header())
	}
}

func TestIdempotencyNegativeTTLPanics(t *testing.T) {
	assertPanics(t, "", func() { _ = Idempotency(IdempotencyConfig{TTL: -time.Minute}) })
}

func TestNewMemoryIdemStoreNegativeTTLPanics(t *testing.T) {
	assertPanics(t, "", func() { _ = NewMemoryIdempotencyStore(-time.Minute) })
}

func TestIdemTTLZeroKeepsDefault(t *testing.T) {
	if NewMemoryIdempotencyStore(0) == nil || Idempotency(IdempotencyConfig{}) == nil {
		t.Fatal("zero TTL failed")
	}
}

func runIdemLimitCase(t *testing.T, reqSize, respSize int, wait time.Duration, want int) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		runs := 0
		cfg := IdempotencyConfig{Principal: testPrincipal}
		if respSize > 1 {
			cfg.Store = NewMemoryIdempotencyStore(0, WithMemoryStoreMaxEntryBytes(4<<20))
		}
		h := Idempotency(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { runs++; _, _ = w.Write(make([]byte, respSize)) }))
		for i := range 2 {
			if i > 0 {
				time.Sleep(wait)
			}
			serveReq(h, idemPostReq("/", "k", strings.Repeat("x", reqSize)))
		}
		if runs != want {
			t.Errorf("runs=%d want %d", runs, want)
		}
	})
}

func TestDefaultIdempotencyLimits(t *testing.T) {
	const mib = 1 << 20
	for name, c := range map[string]struct {
		req, resp int
		wait      time.Duration
		want      int
	}{
		"inside 24h":    {1, 1, 24*time.Hour - time.Second, 1},
		"after 24h":     {1, 1, 24*time.Hour + time.Second, 2},
		"1 MiB req":     {mib, 1, time.Second, 1},
		"past 1 MiB":    {mib + 1, 1, time.Second, 2},
		"under 1 MiB":   {1, mib - 1024, time.Second, 1},
		"past 1 MiB rp": {1, mib + 1, time.Second, 2},
	} {
		t.Run(name, func(t *testing.T) { runIdemLimitCase(t, c.req, c.resp, c.wait, c.want) })
	}
}

func TestDefaultIdempotencyStoreHolds100000Entries(t *testing.T) {
	s := NewMemoryIdempotencyStore(0).(*memoryIdempotencyStore)
	for i := range 100_000 {
		claimIdempotencyKey(t, s, strconv.Itoa(i))
	}
	if len(s.entries) != 100_000 {
		t.Fatalf("len=%d", len(s.entries))
	}
	claimIdempotencyKey(t, s, "one-more")
	if len(s.entries) > 100_000 {
		t.Fatalf("len=%d > 100_000", len(s.entries))
	}
}

func TestDefaultIdempotencyStoreKeeps1MiBFor24Hours(t *testing.T) {
	const mib = 1 << 20
	for name, c := range map[string]struct {
		size int
		wait time.Duration
		want bool
	}{
		"1 MiB inside 24h": {mib, 24*time.Hour - time.Second, true},
		"after 24h":        {1, 24*time.Hour + time.Second, false},
		"past 1 MiB":       {mib + 1, time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, ctx := NewMemoryIdempotencyStore(0), context.Background()
				claimIdempotencyKey(t, s, "k")
				_ = s.Finish(ctx, "k", "fp", &IdempotentResponse{Body: make([]byte, c.size)})
				time.Sleep(c.wait)
				if _, ok, err := s.Begin(ctx, "k", "fp"); err != nil || ok != c.want {
					t.Errorf("ok=%v err=%v want %v", ok, err, c.want)
				}
			})
		})
	}
}

// --- Stream & hijack buffer tests ---

type streamBase struct {
	*httptest.ResponseRecorder
	writeDeadlineSet bool
}

func (f *streamBase) SetWriteDeadline(time.Time) error { f.writeDeadlineSet = true; return nil }

func streamThrough(t *testing.T, mw Middleware, req func() *http.Request) {
	t.Helper()
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Errorf("SetWriteDeadline: %v", err)
		}
		_, _ = w.Write([]byte("data: one\n\n"))
		if err := rc.Flush(); err != nil {
			t.Errorf("Flush: %v", err)
		}
	}))
	base := &streamBase{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(base, req())
	if !base.writeDeadlineSet || !base.Flushed || base.Body.String() != "data: one\n\n" {
		t.Fatalf("deadline=%v flushed=%v body=%q", base.writeDeadlineSet, base.Flushed, base.Body.String())
	}
}

func TestIdempotencyLetsStreamsThrough(t *testing.T) {
	var calls atomic.Int32
	mw := Idempotency(IdempotencyConfig{Principal: testPrincipal})
	post := func() *http.Request { return idemPostReq("/", "stream-key", "") }
	streamThrough(t, mw, post)
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("data: one\n\n"))
		_ = http.NewResponseController(w).Flush()
	}))
	serveReq(h, post())
	serveReq(h, post())
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
}

func TestTimeoutLetsStreamsThrough(t *testing.T) {
	streamThrough(t, Timeout(5*time.Second), func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) })
}

func TestIdempotencyStreamKeepsNoBody(t *testing.T) {
	rec := httptest.NewRecorder()
	r := &idempotencyRecorder{statusRecorder: statusRecorder{ResponseWriter: rec}, maxBody: 1 << 20}
	event := strings.Repeat("x", 4096)
	_, _ = r.Write([]byte(event))
	if r.body.Len() != len(event) || http.NewResponseController(r).Flush() != nil {
		t.Fatal("flush/buffer failed")
	}
	_, _ = r.Write([]byte(event))
	if r.body.Cap() != 0 || rec.Body.String() != event+event {
		t.Fatalf("cap=%d len=%d", r.body.Cap(), rec.Body.Len())
	}
}

func TestIdempotencyOverCapBodyIsFreed(t *testing.T) {
	r := &idempotencyRecorder{statusRecorder: statusRecorder{ResponseWriter: httptest.NewRecorder()}, maxBody: 4096}
	_, _ = r.Write(make([]byte, 4096))
	_, _ = r.Write([]byte("x"))
	if !r.bodyOverflow || r.body.Cap() != 0 {
		t.Fatalf("overflow=%v cap=%d", r.bodyOverflow, r.body.Cap())
	}
}

func sendIdemHijacker(t *testing.T, conn func() http.ResponseWriter) (runs int) {
	t.Helper()
	h := Idempotency(IdempotencyConfig{Store: NewMemoryIdempotencyStore(time.Hour), Principal: func(*http.Request) string { return "u" }})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			runs++
			_, _ = w.Write([]byte("before"))
			_, _, err := http.NewResponseController(w).Hijack()
			_, _ = w.Write([]byte("after"))
			if held := w.(*idempotencyRecorder).body.Cap(); err == nil && held != 0 {
				t.Errorf("hijacked still holds %d bytes", held)
			}
		}))
	for range 2 {
		h.ServeHTTP(conn(), idemPostReq("/", "k", ""))
	}
	return runs
}

func TestIdempotencyHijackIsNotStored(t *testing.T) {
	if runs := sendIdemHijacker(t, func() http.ResponseWriter { return &hijackRecorder{ResponseRecorder: httptest.NewRecorder()} }); runs != 2 {
		t.Fatalf("runs=%d, want 2", runs)
	}
}

func TestIdempotencyRefusedHijackIsStored(t *testing.T) {
	var last *httptest.ResponseRecorder
	runs := sendIdemHijacker(t, func() http.ResponseWriter { last = httptest.NewRecorder(); return refusedHijack{last} })
	if runs != 1 || last.Body.String() != "beforeafter" || last.Header().Get("Idempotent-Replay") != "true" {
		t.Fatalf("runs=%d body=%q hdr=%v", runs, last.Body.String(), last.Header())
	}
}

type overtakeWriter struct {
	*httptest.ResponseRecorder
	mu         sync.Mutex
	aIn, bDone chan struct{}
}

func (w *overtakeWriter) Write(p []byte) (int, error) {
	if string(p) == "a" {
		close(w.aIn)
		select {
		case <-w.bDone:
		case <-time.After(50 * time.Millisecond):
		}
	} else {
		defer close(w.bDone)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ResponseRecorder.Write(p)
}

func TestIdempotencyReplayKeepsTheOrderSent(t *testing.T) {
	first := &overtakeWriter{ResponseRecorder: httptest.NewRecorder(), aIn: make(chan struct{}), bDone: make(chan struct{})}
	h := Idempotency(IdempotencyConfig{Store: NewMemoryIdempotencyStore(time.Hour), Principal: func(*http.Request) string { return "u" }})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			written := make(chan struct{})
			go func() { defer close(written); _, _ = w.Write([]byte("a")) }()
			<-first.aIn
			_, _ = w.Write([]byte("b"))
			<-written
		}))
	retry := httptest.NewRecorder()
	h.ServeHTTP(first, idemPostReq("/", "k", ""))
	h.ServeHTTP(retry, idemPostReq("/", "k", ""))
	if first.Body.String() != retry.Body.String() {
		t.Fatalf("client=%q retry=%q", first.Body.String(), retry.Body.String())
	}
}
