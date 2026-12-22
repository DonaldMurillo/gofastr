package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// The numbers in this file are idempotency.md's, written out.

// idemRuns sends one keyed request twice, wait apart, and answers how often
// the handler ran.
func idemRuns(t *testing.T, reqBytes, respBytes int, wait time.Duration) int {
	t.Helper()
	runs := 0
	cfg := IdempotencyConfig{Principal: testPrincipal}
	if respBytes > 1 {
		// The default store caps one response itself; this one leaves
		// that to MaxResponseBytes.
		cfg.Store = NewMemoryIdempotencyStore(0, WithMemoryStoreMaxEntryBytes(4<<20))
	}
	h := Idempotency(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs++
		_, _ = w.Write(make([]byte, respBytes))
	}))
	for i := range 2 {
		if i > 0 {
			time.Sleep(wait)
		}
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", reqBytes)))
		req.Header.Set(IdempotencyKeyHeader, "k")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	return runs
}

func TestDefaultIdempotencyLimits(t *testing.T) {
	const mib = 1 << 20
	for name, c := range map[string]struct {
		req, resp int
		wait      time.Duration
		want      int
	}{
		"a repeat just inside 24h":    {1, 1, 24*time.Hour - time.Second, 1},
		"a repeat after 24h":          {1, 1, 24*time.Hour + time.Second, 2},
		"a 1 MiB request":             {mib, 1, time.Second, 1},
		"a request past 1 MiB":        {mib + 1, 1, time.Second, 2},
		"a response just under 1 MiB": {1, mib - 1024, time.Second, 1},
		"a response past 1 MiB":       {1, mib + 1, time.Second, 2},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if got := idemRuns(t, c.req, c.resp, c.wait); got != c.want {
					t.Errorf("the handler ran %d times, want %d", got, c.want)
				}
			})
		})
	}
}

func TestDefaultIdempotencyStoreHolds100000Entries(t *testing.T) {
	s := NewMemoryIdempotencyStore(0).(*memoryIdempotencyStore)
	begin := func(k string) {
		if _, _, err := s.Begin(context.Background(), k, "fp"); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 100_000 {
		begin(strconv.Itoa(i))
	}
	if n := len(s.entries); n != 100_000 {
		t.Errorf("%d entries after 100,000 keys, want all of them", n)
	}
	begin("one-more")
	if n := len(s.entries); n > 100_000 {
		t.Errorf("%d entries, want at most 100,000", n)
	}
}
