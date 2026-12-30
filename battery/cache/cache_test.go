package cache

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

func TestCacheMiddleware_PreservesHeaders(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	for _, wantCache := range []string{"MISS", "HIT"} {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/api/data", nil))
		mustLogIf(t, rec.Header().Get("X-Cache") != wantCache, "X-Cache = %q, want %s", rec.Header().Get("X-Cache"), wantCache)
		mustLogIf(t, rec.Header().Get("Content-Type") != "application/json", "Content-Type = %q", rec.Header().Get("Content-Type"))
		mustLogIf(t, rec.Code != http.StatusCreated, "status = %d, want 201", rec.Code)
	}
}

func TestDefaultMiddlewareCaches8MiB(t *testing.T) {
	const most = 8 << 20
	for size, want := range map[int]int{most: 1, most + 1: 2} {
		runs := 0
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			runs++
			_, _ = w.Write(make([]byte, size))
		}))
		for range 2 {
			w := serveReq(h, httptest.NewRequest(http.MethodGet, "/x", nil))
			mustLogIf(t, w.Body.Len() != size, "a %d-byte response came back with %d bytes", size, w.Body.Len())
		}
		mustLogIf(t, runs != want, "two requests for %d bytes ran handler %d times, want %d", size, runs, want)
	}
}

func TestBypassesAdvertiseCacheStatus(t *testing.T) {
	calls := 0
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusAccepted)
	}))
	for _, method := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions, http.MethodTrace, http.MethodGet} {
		req := httptest.NewRequest(method, "http://example.com/resource", nil)
		if method == http.MethodGet {
			req.Header.Set("Range", "bytes=0-1")
		}
		rec := serveReq(h, req)
		mustLogIf(t, rec.Header().Get("X-Cache") != "BYPASS" || rec.Code != http.StatusAccepted,
			"%s got %d X-Cache=%q", method, rec.Code, rec.Header().Get("X-Cache"))
	}
	mustLogIf(t, calls != 7, "origin called %d times, want 7", calls)
}

func TestCacheKeepsStatusAfterHints(t *testing.T) {
	srv := httptest.NewServer(CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "made")
	})))
	t.Cleanup(srv.Close)
	for i, want := range []string{"MISS", "HIT"} {
		resp, err := srv.Client().Get(srv.URL + "/thing")
		mustNoErr(t, err)
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		mustNoErr(t, err)
		mustIf(t, resp.StatusCode != http.StatusCreated || string(body) != "made", "req %d: %d %q", i+1, resp.StatusCode, body)
		mustIf(t, resp.Header.Get("X-Cache") != want, "req %d: X-Cache = %q, want %q", i+1, resp.Header.Get("X-Cache"), want)
	}
}

type freshnessCache struct {
	Cache
	ttls []time.Duration
}

func (c *freshnessCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	c.ttls = append(c.ttls, ttl)
	return c.Cache.Set(ctx, key, value, ttl)
}

type freshnessCase struct {
	name      string
	cc        []string
	age       string
	outer     bool
	ttl, want time.Duration
}

func runFreshnessCase(t *testing.T, tc freshnessCase) {
	t.Helper()
	fc, calls := &freshnessCache{Cache: newMemCache(t)}, 0
	addCC := func(h http.Header) {
		for _, v := range tc.cc {
			h.Add("Cache-Control", v)
		}
	}
	h := CacheMiddleware(fc, tc.ttl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if !tc.outer {
			addCC(w.Header())
		}
		if tc.age != "" {
			w.Header().Set("Age", tc.age)
		}
		_, _ = w.Write([]byte("fresh"))
	}))
	for range 2 {
		rec := httptest.NewRecorder()
		if tc.outer {
			addCC(rec.Header())
		}
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://example.com/page", nil))
	}
	if tc.want == 0 {
		mustLogIf(t, calls != 2 || len(fc.ttls) != 0, "stale response reused: origin=%d TTLs=%v", calls, fc.ttls)
		return
	}
	mustLogIf(t, calls != 1 || len(fc.ttls) != 1 || fc.ttls[0] != tc.want, "origin=%d TTLs=%v, want one store at %s", calls, fc.ttls, tc.want)
}

func TestOriginFreshnessBoundsReuse(t *testing.T) {
	for _, tc := range []freshnessCase{
		{name: "zero", cc: []string{"public, max-age=0"}, ttl: time.Minute},
		{name: "revalidate zero", cc: []string{"must-revalidate, max-age=0"}, ttl: time.Minute},
		{name: "shared zero", cc: []string{"max-age=60, s-maxage=0"}, ttl: time.Minute},
		{name: "short positive", cc: []string{"max-age=7"}, ttl: time.Minute, want: 7 * time.Second},
		{name: "quoted", cc: []string{`max-age="11"`}, ttl: time.Minute, want: 11 * time.Second},
		{name: "shared priority", cc: []string{"max-age=0", "S-MAXAGE=13"}, ttl: time.Minute, want: 13 * time.Second},
		{name: "configured cap", cc: []string{"max-age=100"}, ttl: 17 * time.Second, want: 17 * time.Second},
		{name: "aged", cc: []string{"s-maxage=40"}, age: "23", ttl: time.Minute, want: 17 * time.Second},
		{name: "already stale", cc: []string{"max-age=19"}, age: "20", ttl: time.Minute},
		{name: "invalid", cc: []string{"max-age=oops"}, ttl: time.Minute},
		{name: "negative", cc: []string{"max-age=-1"}, ttl: time.Minute},
		{name: "duplicate", cc: []string{"max-age=20", "max-age=30"}, ttl: time.Minute},
		{name: "no expiry config", cc: []string{"max-age=29"}, want: 29 * time.Second},
		{name: "huge lifetime", cc: []string{"max-age=18446744073709551615"}, ttl: 31 * time.Second, want: 31 * time.Second},
		{name: "overflow lifetime", cc: []string{"max-age=18446744073709551616"}, ttl: time.Minute},
		{name: "bad age", cc: []string{"max-age=70"}, age: "not-a-number", ttl: time.Minute},
		{name: "outer zero", cc: []string{"max-age=0"}, outer: true, ttl: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) { runFreshnessCase(t, tc) })
	}
}

func TestOriginDatesLimitFreshness(t *testing.T) {
	for _, cc := range []string{"max-age=30", "s-maxage=30", ""} {
		fc := &freshnessCache{Cache: newMemCache(t)}
		calls := 0
		origin := CacheMiddleware(fc, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Date", time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat))
			if cc != "" {
				w.Header().Set("Cache-Control", cc)
			} else {
				w.Header().Set("Expires", time.Now().Add(-time.Second).UTC().Format(http.TimeFormat))
			}
			_, _ = w.Write([]byte("stale"))
		}))
		for range 2 {
			serveReq(origin, httptest.NewRequest(http.MethodGet, "http://example.com/stale", nil))
		}
		mustLogIf(t, calls != 2 || len(fc.ttls) != 0, "%q reused stale origin: calls=%d TTLs=%v", cc, calls, fc.ttls)
	}
}

func TestCacheHonoursOuterNoStore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		outer func(http.ResponseWriter)
	}{
		{"no-store", func(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }},
		{"private", func(w http.ResponseWriter) { w.Header().Set("Cache-Control", "private") }},
		{"set-cookie", func(w http.ResponseWriter) { w.Header().Add("Set-Cookie", "sid=abc") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, runs := countingCache(t, tc.outer, okBody)
			got := serveTwice(t, h, plainGet)
			mustIf(t, got != "MISS" || *runs != 2, "second X-Cache = %q, runs = %d; want MISS and 2", got, *runs)
		})
	}
}

func TestCacheReadsEveryCacheControlLine(t *testing.T) {
	t.Run("response", func(t *testing.T) {
		h, runs := countingCache(t, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Cache-Control", "max-age=60")
			w.Header().Add("Cache-Control", "no-store")
			okBody(w, r)
		})
		got := serveTwice(t, h, plainGet)
		mustIf(t, got != "MISS" || *runs != 2, "second X-Cache = %q, runs = %d; want MISS and 2", got, *runs)
	})
	for _, directive := range []string{"no-cache", "no-store"} {
		t.Run("request "+directive, func(t *testing.T) {
			h, runs := countingCache(t, nil, okBody)
			serveReq(h, plainGet())
			req := plainGet()
			req.Header.Add("Cache-Control", "max-age=0")
			req.Header.Add("Cache-Control", directive)
			got := serveReq(h, req).Header().Get("X-Cache")
			mustIf(t, got != "MISS" || *runs != 2, "X-Cache = %q, runs = %d; want %s bypass", got, *runs, directive)
		})
	}
}

func TestCacheMiddleware_OverCapStreamsAndDoesNotStore(t *testing.T) {
	big := strings.Repeat("x", 4096)
	var hits int
	h := CacheMiddlewareWithLimit(newMemCache(t), time.Minute, 1024)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte(big))
	}))
	rr1 := serveReq(h, httptest.NewRequest(http.MethodGet, "/big", nil))
	mustIf(t, rr1.Code != http.StatusOK || rr1.Body.Len() != len(big), "first: %d len=%d", rr1.Code, rr1.Body.Len())
	mustLogIf(t, rr1.Header().Get("X-Cache") != "MISS", "X-Cache = %q, want MISS", rr1.Header().Get("X-Cache"))
	rr2 := serveReq(h, httptest.NewRequest(http.MethodGet, "/big", nil))
	mustLogIf(t, hits != 2 || rr2.Body.Len() != len(big), "hits=%d len=%d", hits, rr2.Body.Len())
}

func TestCacheMiddleware_UnderCapStillCaches(t *testing.T) {
	var hits int
	h := CacheMiddlewareWithLimit(newMemCache(t), time.Minute, 1024)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte("small"))
	}))
	for range 2 {
		rr := serveReq(h, httptest.NewRequest(http.MethodGet, "/small", nil))
		mustIf(t, rr.Body.String() != "small", "body = %q", rr.Body.String())
	}
	mustLogIf(t, hits != 1, "origin hits = %d, want 1", hits)
}

func TestCacheLimitRefusesNegative(t *testing.T) {
	defer func() {
		r := recover()
		msg, _ := r.(string)
		mustIf(t, !strings.Contains(msg, "maxBodyBytes -1"), "recover() = %v, want panic naming maxBodyBytes -1", r)
	}()
	CacheMiddlewareWithLimit(newMemCache(t), time.Minute, -1)
}

func TestConditionalGETReachesOrigin(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("document"))
	}))
	serveReq(h, httptest.NewRequest("GET", "/", nil))
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("If-None-Match", `"v1"`)
	w := serveReq(h, r)
	mustIf(t, w.Code != http.StatusNotModified || w.Body.Len() != 0, "got %d %q", w.Code, w.Body)
}

func TestFailedHijackKeepsResponseWritable(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		mustIf(t, err == nil, "unexpected hijack")
		http.Error(w, "upgrade unavailable", http.StatusNotImplemented)
	}))
	w := serveReq(h, httptest.NewRequest("GET", "/", nil))
	mustIf(t, w.Code != http.StatusNotImplemented || !strings.Contains(w.Body.String(), "upgrade unavailable"), "got %d %q", w.Code, w.Body)
}

type hintsRecorder struct {
	*httptest.ResponseRecorder
	statuses []int
}

func (w *hintsRecorder) WriteHeader(code int) {
	w.statuses = append(w.statuses, code)
	if code >= 200 {
		w.ResponseRecorder.WriteHeader(code)
	}
}

func TestCacheMissForwardsEarlyHints(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.WriteHeader(http.StatusOK)
	}))
	w := &hintsRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	mustIf(t, len(w.statuses) != 2 || w.statuses[0] != http.StatusEarlyHints || w.statuses[1] != http.StatusOK, "statuses = %v", w.statuses)
}

func TestCacheStreamPreservesTrailersAfterFlush(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "X-Completion")
		_, _ = w.Write([]byte("body"))
		mustNoErr(t, http.NewResponseController(w).Flush())
		w.Header().Set("X-Completion", "ok")
	}))
	got := serveReq(h, httptest.NewRequest("GET", "/", nil)).Result()
	defer got.Body.Close()
	mustIf(t, got.Trailer.Get("X-Completion") != "ok", "trailers = %v", got.Trailer)
}

type streamWriter struct {
	*httptest.ResponseRecorder
	deadlineSet bool
}

func (s *streamWriter) SetWriteDeadline(time.Time) error { s.deadlineSet = true; return nil }

func TestCacheLetsStreamsFlush(t *testing.T) {
	h, runs := countingCache(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		mustLogIf(t, rc.SetWriteDeadline(time.Now().Add(time.Second)) != nil, "SetWriteDeadline failed")
		_, _ = w.Write([]byte("data: one\n\n"))
		mustLogIf(t, rc.Flush() != nil, "Flush failed")
	})
	for range 2 {
		sw := &streamWriter{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(sw, plainGet())
		mustIf(t, !sw.Flushed || sw.Body.String() != "data: one\n\n", "flushed=%v body=%q", sw.Flushed, sw.Body.String())
		mustIf(t, sw.Header().Get("Content-Type") != "text/event-stream", "Content-Type = %q", sw.Header().Get("Content-Type"))
		mustIf(t, !sw.deadlineSet, "write deadline never reached client writer")
	}
	mustIf(t, *runs != 2, "handler ran %d times, want 2: streamed response was cached", *runs)
}

func newTestRecorder(w http.ResponseWriter) *responseRecorder {
	return &responseRecorder{header: http.Header{}, body: &bytes.Buffer{}, statusCode: http.StatusOK, w: w}
}

func TestCacheStreamKeepsNoBody(t *testing.T) {
	const event = "data: one\n\n"
	rec := newTestRecorder(httptest.NewRecorder())
	_, _ = rec.Write([]byte(event))
	mustIf(t, rec.body.Len() != len(event), "buffered %d, want %d", rec.body.Len(), len(event))
	mustNoErr(t, rec.FlushError())
	_, _ = rec.Write([]byte(event))
	mustLogIf(t, rec.body.Cap() != 0, "stream still holds %d byte body", rec.body.Cap())
}

type hijackableWriter struct{ *httptest.ResponseRecorder }

func (hijackableWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

func TestCacheHijackKeepsNoBody(t *testing.T) {
	rec := newTestRecorder(hijackableWriter{httptest.NewRecorder()})
	_, _ = rec.Write([]byte("dropped by the upgrade"))
	_, _, err := rec.Hijack()
	mustNoErr(t, err)
	mustLogIf(t, rec.body.Cap() != 0, "hijacked connection still holds %d byte body", rec.body.Cap())
}

type lockedWriter struct {
	mu sync.Mutex
	*httptest.ResponseRecorder
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ResponseRecorder.Write(b)
}
func (l *lockedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }
func (l *lockedWriter) Flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ResponseRecorder.Flush()
}

func TestCacheFlushWhileWriting(t *testing.T) {
	const line = "0123456789"
	out := httptest.NewRecorder()
	rec := newTestRecorder(&lockedWriter{ResponseRecorder: out})
	_, _ = rec.Write([]byte(line))
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		for range 50 {
			_ = rec.FlushError()
		}
	}()
	for range 200 {
		_, _ = rec.Write([]byte(line))
	}
	<-flushed
	mustLogIf(t, out.Body.String() != strings.Repeat(line, 201), "client got %d bytes, want %d", out.Body.Len(), 201*len(line))
}

func TestCacheFlushDuringEachCall(t *testing.T) {
	for name, call := range map[string]func(*responseRecorder){
		"Header":      func(r *responseRecorder) { r.Header() },
		"WriteHeader": func(r *responseRecorder) { r.WriteHeader(http.StatusOK) },
		"Write":       func(r *responseRecorder) { _, _ = r.Write([]byte("x")) },
		"Hijack":      func(r *responseRecorder) { _, _, _ = r.Hijack() },
	} {
		t.Run(name, func(t *testing.T) {
			rec := newTestRecorder(&lockedWriter{ResponseRecorder: httptest.NewRecorder()})
			flushed := make(chan struct{})
			go func() {
				defer close(flushed)
				_ = rec.FlushError()
			}()
			call(rec)
			<-flushed
		})
	}
}

func dialWSUpgrade(t *testing.T, addr string) string {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	mustNoErr(t, err)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("GET /ws HTTP/1.1\r\nHost: " + addr +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"))
	status, err := bufio.NewReader(conn).ReadString('\n')
	mustNoErr(t, err)
	return status
}

func TestCacheLetsWebSocketsUpgrade(t *testing.T) {
	var runs atomic.Int64
	h := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runs.Add(1)
		c, err := stream.Upgrade(w, r, stream.WSConfig{})
		if err != nil {
			t.Errorf("Upgrade behind cache: %v", err)
			return
		}
		_ = c.Close()
	}))
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		done <- struct{}{}
	}))
	defer srv.Close()

	for i := range 2 {
		status := dialWSUpgrade(t, srv.Listener.Addr().String())
		mustIf(t, !strings.HasPrefix(status, "HTTP/1.1 101"), "upgrade %d answered %q, want 101", i, strings.TrimSpace(status))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("upgrade %d: handler never returned", i)
		}
	}
	mustIf(t, runs.Load() != 2, "handler ran %d times, want 2", runs.Load())
}

func TestCacheKeepsStatusWhenHijackFails(t *testing.T) {
	h := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := stream.Upgrade(w, r, stream.WSConfig{}); err == nil {
			t.Error("Upgrade succeeded on a writer that cannot hijack")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.Error(w, "upgrade failed", http.StatusInternalServerError)
	}))
	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "/ws", nil)
		for k, v := range map[string]string{
			"Upgrade": "websocket", "Connection": "Upgrade",
			"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
		} {
			req.Header.Set(k, v)
		}
		rec := serveReq(h, req)
		mustIf(t, rec.Code != http.StatusInternalServerError, "req %d: status %d, want 500", i, rec.Code)
		mustLogIf(t, !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain"), "req %d: Content-Type %q", i, rec.Header().Get("Content-Type"))
		mustLogIf(t, rec.Header().Get("X-Cache") != "MISS", "req %d: X-Cache %q, want MISS", i, rec.Header().Get("X-Cache"))
	}
}

func TestNavigationFetchesBypassCache(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			_, _ = w.Write([]byte("PARTIAL"))
			return
		}
		_, _ = w.Write([]byte("FULL PAGE"))
	}))
	w := serveReq(h, httptest.NewRequest(http.MethodGet, "/orders", nil))
	mustIf(t, w.Body.String() != "FULL PAGE" || w.Header().Get("X-Cache") != "MISS", "plain GET: %q %q", w.Body.String(), w.Header().Get("X-Cache"))

	nav := httptest.NewRequest(http.MethodGet, "/orders", nil)
	nav.Header.Set("X-Gofastr-Navigate", "1")
	w = serveReq(h, nav)
	mustLogIf(t, w.Header().Get("X-Cache") != "BYPASS", "SECURITY: [navigate-cache] X-Cache %q", w.Header().Get("X-Cache"))
	mustLogIf(t, w.Body.String() != "PARTIAL", "nav body %q, want PARTIAL", w.Body.String())

	w = serveReq(h, httptest.NewRequest(http.MethodGet, "/orders", nil))
	mustLogIf(t, w.Body.String() != "FULL PAGE", "plain GET after nav got %q, want FULL PAGE", w.Body.String())
}

func TestPrimed304IsNotReplayed(t *testing.T) {
	c := newMemCache(t, WithTTL(time.Minute))
	req := httptest.NewRequest(http.MethodGet, "http://example.com/doc", nil)
	_ = c.Set(context.Background(), getKey(req), cachedResponse{StatusCode: http.StatusNotModified, Headers: map[string][]string{}}, time.Minute)
	h := CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("fresh")) }))
	rec := serveReq(h, req)
	mustIf(t, rec.Code != http.StatusOK || rec.Body.String() != "fresh", "stored 304 replayed: %d %q", rec.Code, rec.Body.String())
}

type keyRecorder struct {
	*MemoryCache
	keys   []string
	values []any
}

func (r *keyRecorder) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	r.keys = append(r.keys, key)
	r.values = append(r.values, value)
	return r.MemoryCache.Set(ctx, key, value, ttl)
}

func TestVariantKeysHideHeaderValues(t *testing.T) {
	rec := &keyRecorder{MemoryCache: newMemCache(t, WithTTL(time.Hour))}
	h := CacheMiddleware(rec, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "X-Team")
		w.Header().Set("X-Origin", "kept-on-variant")
		_, _ = io.WriteString(w, r.Header.Get("X-Team"))
	}))
	req := httptest.NewRequest(http.MethodGet, "/page", nil)
	req.Header.Set("X-Team", "team-sentinel-value")
	serveReq(h, req)

	mustIf(t, len(rec.keys) != 2, "Set calls = %v, want variant then index", rec.keys)
	for _, key := range rec.keys {
		mustLogIf(t, strings.Contains(key, "team-sentinel-value"), "key %q carries request header value", key)
	}
	index, ok := rec.values[1].(varyIndex)
	mustIf(t, !ok || index.Generation == "" || rec.keys[1] != getKey(req), "second Set = %q %#v", rec.keys[1], rec.values[1])
	var decoded cachedResponse
	mustNoErr(t, rec.Get(context.Background(), getKey(req), &decoded))
	bad := decoded.Headers != nil || decoded.Body != nil || decoded.StatusCode != 0 || lookupStored(context.Background(), rec, req, getKey(req)) == nil
	mustLogIf(t, bad, "index decoded as %#v", decoded)
	mustLogIf(t, variantMatches(req, index.Vary), "index bare Vary names matched as a variant")
	variant, ok := rec.values[0].(cachedResponse)
	mustLogIf(t, !ok || variant.Headers["X-Origin"] == nil || string(variant.Body) != "team-sentinel-value", "variant = %#v", rec.values[0])
}

func TestVariantKeysSeparateFields(t *testing.T) {
	mustIf(t, variantKey("k", "g", []string{"A:1B:2", "B:"}) == variantKey("k", "g", []string{"A:1", "B:2B:"}), "variants with different fields share a key")
}

func TestVaryStarOnSecondLineNotStored(t *testing.T) {
	rec := &responseRecorder{header: http.Header{"Vary": {"Accept", "*"}}, body: &bytes.Buffer{}, statusCode: http.StatusOK}
	mustIf(t, isStoreable(rec, http.Header{}, false, false), "Vary: * on second Vary line was storeable")
}

func cacheReplayTest(t *testing.T, label string, decorate func(int, http.ResponseWriter), bodyPrefix, urlPath string, status int) {
	t.Helper()
	var hits atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if decorate != nil {
			decorate(int(n), w)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		fmt.Fprintf(w, "%s-%d", bodyPrefix, n)
	}))
	rec1 := serveReq(h, httptest.NewRequest(http.MethodGet, urlPath, nil))
	rec2 := serveReq(h, httptest.NewRequest(http.MethodGet, urlPath, nil))
	mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
		"SECURITY: [cache] %s. body1=%q body2=%q", label, rec1.Body.String(), rec2.Body.String())
}

func cacheHeaderPair(t *testing.T, label, header, urlPath, v1, v2, bodyPrefix string, setVary, failOnHit bool) {
	t.Helper()
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setVary {
			w.Header().Set("Vary", header)
		}
		_, _ = w.Write([]byte(bodyPrefix + r.Header.Get(header)))
	}))
	req1 := httptest.NewRequest(http.MethodGet, urlPath, nil)
	req1.Header.Set(header, v1)
	serveReq(h, req1)

	req2 := httptest.NewRequest(http.MethodGet, urlPath, nil)
	req2.Header.Set(header, v2)
	rec2 := serveReq(h, req2)
	mustIf(t, (failOnHit && rec2.Header().Get("X-Cache") == "HIT") || rec2.Body.String() != bodyPrefix+v2,
		"SECURITY: [cache] %s: second=%q (X-Cache=%q), want %q", label, rec2.Body.String(), rec2.Header().Get("X-Cache"), bodyPrefix+v2)
}

func cacheRequestDirectiveTest(t *testing.T, label, directive, bodyPrefix string) {
	t.Helper()
	var hits atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s-%d", bodyPrefix, hits.Add(1))
	}))
	rec1 := serveReq(h, httptest.NewRequest(http.MethodGet, "/refresh", nil))
	req2 := httptest.NewRequest(http.MethodGet, "/refresh", nil)
	req2.Header.Set("Cache-Control", directive)
	rec2 := serveReq(h, req2)
	mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
		"SECURITY: [cache] %s. body1=%q body2=%q", label, rec1.Body.String(), rec2.Body.String())
}

func TestCacheMiddleware_DoesNotCacheSetCookieResponses(t *testing.T) {
	cacheReplayTest(t, "response with Set-Cookie was cached and replayed", func(n int, w http.ResponseWriter) {
		http.SetCookie(w, &http.Cookie{Name: "session_id", Value: fmt.Sprintf("token-%d", n), Path: "/", HttpOnly: true})
	}, "request", "/account", http.StatusOK)
}

func TestCacheMiddleware_DoesNotCachePrivateResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: private response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "private, max-age=60")
	}, "private", "/profile", http.StatusOK)
}

func TestCacheMiddleware_DoesNotCacheNoStoreResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: no-store response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-store")
	}, "nostore", "/billing", http.StatusOK)
}

func TestCacheMiddleware_HonorsVaryAuthorization(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Authorization", "Authorization", "/me", "Bearer alice", "Bearer bob", "user=", true, false)
}

func TestCacheMiddleware_DoesNotCacheVaryStar(t *testing.T) {
	for _, varyVal := range []string{"*", "Accept-Language, *", " * "} {
		var hits atomic.Int32
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Vary", varyVal)
			fmt.Fprintf(w, "personalized-%d-for-%s", hits.Add(1), r.Header.Get("X-User"))
		}))
		req1 := httptest.NewRequest(http.MethodGet, "/me", nil)
		req1.Header.Set("X-User", "alice")
		rec1 := serveReq(h, req1)
		req2 := httptest.NewRequest(http.MethodGet, "/me", nil)
		req2.Header.Set("X-User", "bob")
		rec2 := serveReq(h, req2)
		mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
			"SECURITY: [cache] Vary:%q replayed cross-user: body2=%q X-Cache=%q", varyVal, rec2.Body.String(), rec2.Header().Get("X-Cache"))
	}
}

func TestCacheMiddleware_DoesNotCacheNoCacheResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: no-cache response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-cache")
	}, "nocache", "/statement", http.StatusOK)
}

func TestCacheMiddleware_HonorsVaryCookie(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Cookie", "Cookie", "/dashboard", "session=alice", "session=bob", "cookie=", true, false)
}

func TestCacheMiddleware_DoesNotCacheAuthorizationRequestsByDefault(t *testing.T) {
	cacheHeaderPair(t, "cached Authorization-bearing request by default", "Authorization", "/me", "Bearer alice", "Bearer bob", "auth=", false, true)
}

func TestCacheMiddleware_DoesNotCacheCookieAuthenticatedRequestsByDefault(t *testing.T) {
	cacheHeaderPair(t, "cached cookie-authenticated request by default", "Cookie", "/account", "session=alice", "session=bob", "cookie=", false, true)
}

func TestCacheMiddleware_DoesNotCacheServerErrors(t *testing.T) {
	cacheReplayTest(t, "500 response was cached and replayed", nil, "db-down", "/healthz", http.StatusInternalServerError)
}

func TestCacheMiddleware_HonorsVaryAcceptLanguage(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Accept-Language", "Accept-Language", "/landing", "en-US", "fr-FR", "lang=", true, false)
}

func TestCacheMiddleware_HonorsVaryOrigin(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Origin", "Origin", "/cors", "https://alice.example", "https://bob.example", "origin=", true, false)
}

func TestCacheMiddleware_RequestNoCacheBypassesStoredVariant(t *testing.T) {
	cacheRequestDirectiveTest(t, "request Cache-Control: no-cache did not bypass", "no-cache", "refresh")
}

func TestCacheMiddleware_RangeDoesNotPoisonFullGet(t *testing.T) {
	const full = "FULL-DOCUMENT-CONTENTS"
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-5/"+fmt.Sprint(len(full)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(full[:6]))
			return
		}
		_, _ = w.Write([]byte(full))
	}))
	reqRange := httptest.NewRequest(http.MethodGet, "/file", nil)
	reqRange.Header.Set("Range", "bytes=0-5")
	serveReq(h, reqRange)

	for range 2 {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/file", nil))
		mustIf(t, rec.Code == http.StatusPartialContent || rec.Body.String() != full,
			"SECURITY: [cache] 206 Range poisoned full GET: %d %q", rec.Code, rec.Body.String())
	}
}

func TestCacheMiddleware_DoesNotLeakAcrossHosts(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("host=" + r.Host))
	}))
	serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-a.app.com/dashboard", nil))
	recB := serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-b.app.com/dashboard", nil))
	mustIf(t, recB.Body.String() != "host=tenant-b.app.com", "SECURITY: [cache] cross-host leak: %q", recB.Body.String())
	recA2 := serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-a.app.com/dashboard", nil))
	mustIf(t, recA2.Body.String() != "host=tenant-a.app.com", "same-host caching regressed: %q", recA2.Body.String())
}

func TestCacheKeysEscapedSlashApart(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("path=" + r.URL.EscapedPath()))
	}))
	for _, p := range []string{"/a/b", "/a%2Fb"} {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, p, nil))
		mustIf(t, rec.Body.String() != "path="+p, "GET %s served %q (X-Cache=%s)", p, rec.Body.String(), rec.Header().Get("X-Cache"))
	}
}

func TestCacheMiddleware_RequestNoStoreBypassesStoredVariant(t *testing.T) {
	cacheRequestDirectiveTest(t, "request Cache-Control: no-store did not bypass", "no-store", "nostore-req")
}

func TestCacheMiddleware_DoesNotCacheEmbedGrantResponses(t *testing.T) {
	var n atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		subject := "alice"
		if n.Add(1) > 1 {
			subject = "bob"
		}
		_, _ = w.Write([]byte(subject))
	}))
	get := func(grant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/reports", nil)
		req.Header.Set("X-Gofastr-Embed", grant)
		return serveReq(h, req)
	}
	first, second := get("emg_alice-grant"), get("emg_bob-grant")
	mustIf(t, second.Body.String() == first.Body.String(), "second grant holder received first response (%q)", second.Body.String())
	mustLogIf(t, second.Header().Get("X-Cache") == "HIT", "X-Cache = HIT for grant-authenticated request")
}

func TestCacheMiddleware_VaryAllHeaderValues(t *testing.T) {
	run := func(t *testing.T, prime, probe []string, want string) {
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Vary", "X-Team")
			_, _ = w.Write([]byte(strings.Join(r.Header.Values("X-Team"), ",")))
		}))
		get := func(vals []string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
			for _, v := range vals {
				req.Header.Add("X-Team", v)
			}
			return serveReq(h, req)
		}
		get(prime)
		rec := get(probe)
		mustIf(t, rec.Body.String() != want, "SECURITY: [cache] Vary multi-value got %q (X-Cache=%s), want %q", rec.Body.String(), rec.Header().Get("X-Cache"), want)
	}
	t.Run("single-value request must not receive multi-value variant", func(t *testing.T) {
		run(t, []string{"alpha", "omega"}, []string{"alpha"}, "alpha")
	})
	t.Run("multi-value request must not receive single-value variant", func(t *testing.T) {
		run(t, []string{"alpha"}, []string{"alpha", "omega"}, "alpha,omega")
	})
}

func TestCacheMiddleware_DoesNotCache304(t *testing.T) {
	const fullBody = "FULL-REPRESENTATION"
	origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Cache-Control", "max-age=60")
		inm := r.Header.Get("If-None-Match")
		if inm == `"v1"` || inm == "*" || r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(fullBody))
	})
	for _, p := range []struct {
		name, key, val string
	}{
		{"if-none-match exact", "If-None-Match", `"v1"`},
		{"if-none-match wildcard", "If-None-Match", "*"},
		{"if-modified-since", "If-Modified-Since", "Wed, 21 Oct 2099 07:28:00 GMT"},
	} {
		t.Run(p.name, func(t *testing.T) {
			h := CacheMiddleware(newMemCache(t), time.Minute)(origin)
			prime := httptest.NewRequest(http.MethodGet, "/page", nil)
			prime.Header.Set(p.key, p.val)
			mustIf(t, serveReq(h, prime).Code != http.StatusNotModified, "prime want 304")
			victim := serveReq(h, httptest.NewRequest(http.MethodGet, "/page", nil))
			mustLogIf(t, victim.Code != http.StatusOK || victim.Body.String() != fullBody,
				"SECURITY: [cache-304] unconditional GET got %d %q (X-Cache=%q)", victim.Code, victim.Body.String(), victim.Header().Get("X-Cache"))
		})
	}
}

func TestCacheMiddleware_StoreableStatuses(t *testing.T) {
	for _, tc := range []struct {
		status    int
		storeable bool
	}{
		{http.StatusOK, true}, {http.StatusCreated, true}, {http.StatusNoContent, true},
		{http.StatusPartialContent, false}, {http.StatusMultiStatus, true}, {http.StatusMultipleChoices, true},
		{http.StatusMovedPermanently, true}, {http.StatusFound, true}, {http.StatusSeeOther, true},
		{http.StatusNotModified, false}, {http.StatusTemporaryRedirect, true}, {http.StatusPermanentRedirect, true},
		{http.StatusBadRequest, false}, {http.StatusNotFound, false}, {http.StatusInternalServerError, false},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			rec := &responseRecorder{header: make(http.Header), statusCode: tc.status}
			got := isStoreable(rec, http.Header{}, false, false)
			mustLogIf(t, got != tc.storeable, "SECURITY: [cache-304] isStoreable(%d) = %v, want %v", tc.status, got, tc.storeable)
		})
	}
	partial := &responseRecorder{header: http.Header{"Content-Range": {"bytes 0-5/20"}}, statusCode: http.StatusOK}
	mustLogIf(t, isStoreable(partial, http.Header{}, false, false), "isStoreable stored a 200 with Content-Range")
}

func TestCacheSkipsAPIKeyRequests(t *testing.T) {
	cacheHeaderPair(t, "middleware cached X-API-Key request by default", "X-API-Key", "/me", "ak-alice", "ak-bob", "key=", false, true)
}

func checkCredIsolation(t *testing.T, name string, lines []string) {
	t.Helper()
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "for:%s", strings.Join(r.Header.Values(name), ","))
	}))
	get := func(vals []string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		for _, v := range vals {
			req.Header.Add(name, v)
		}
		return serveReq(h, req)
	}
	credBody := "for:" + strings.Join(lines, ",")
	get(lines)
	anon := get(nil)
	mustIf(t, anon.Header().Get("X-Cache") == "HIT" || anon.Body.String() != "for:", "%s %q: anon got %q (%q)", name, lines, anon.Body.String(), anon.Header().Get("X-Cache"))
	cred := get(lines)
	mustIf(t, cred.Header().Get("X-Cache") == "HIT" || cred.Body.String() != credBody, "%s %q: cred got %q (%q)", name, lines, cred.Body.String(), cred.Header().Get("X-Cache"))
}

func TestCredentialedAndAnonymousNeverShareAnEntry(t *testing.T) {
	for _, name := range credheader.Names() {
		for _, lines := range [][]string{{"alice"}, {"", "alice"}} {
			checkCredIsolation(t, name, lines)
		}
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func newMemCache(t testing.TB, opts ...Option) *MemoryCache {
	t.Helper()
	c := NewMemoryCache(opts...)
	t.Cleanup(c.Close)
	return c
}

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func plainGet() *http.Request { return httptest.NewRequest(http.MethodGet, "/page", nil) }

func okBody(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("per-user")) }

func serveReq(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func countingCache(t *testing.T, outer func(http.ResponseWriter), h http.HandlerFunc) (http.Handler, *int) {
	t.Helper()
	runs := new(int)
	inner := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*runs++
		h(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if outer != nil {
			outer(w)
		}
		inner.ServeHTTP(w, r)
	}), runs
}

func serveTwice(t *testing.T, h http.Handler, req func() *http.Request) string {
	t.Helper()
	var last string
	for range 2 {
		last = serveReq(h, req()).Header().Get("X-Cache")
	}
	return last
}

// stubRedisClient stands in for one Redis server shared by several RedisCache instances.

type closingCache struct {
	Cache
	err    error
	closed int
}

func (c *closingCache) Close() error { c.closed++; return c.err }

func TestBatteryHandsOutItsCacheAndClosesOneThatCanFail(t *testing.T) {
	ctx := context.Background()
	inner := &closingCache{Cache: newMemCache(t), err: errors.New("flush failed")}
	b := NewBattery(inner)
	mustIf(t, b.Cache() != Cache(inner), "Cache() = %v, want the wrapped cache", b.Cache())
	mustNoErr(t, b.Init(nil))
	mustNoErr(t, b.OnStart(ctx))
	mustIf(t, inner.closed != 0, "the cache was closed %d times before OnStop", inner.closed)
	err := b.OnStop(ctx)
	mustIf(t, err != inner.err || inner.closed != 1, "OnStop = %v after %d closes, want the cache's error after one", err, inner.closed)
}

type twoCallRedis struct {
	RedisClient
	held map[string]string
}

func (r twoCallRedis) Get(_ context.Context, k string) (string, error) {
	v, ok := r.held[k]
	if !ok {
		return "", ErrCacheMiss
	}
	return v, nil
}

func (r twoCallRedis) Set(_ context.Context, k, v string, _ time.Duration) error {
	r.held[k] = v
	return nil
}

func TestRedisCacheFromThisPackageKeepsItsOptions(t *testing.T) {
	ctx := context.Background()
	srv := twoCallRedis{held: map[string]string{}}
	c := NewRedisCache(srv, WithPrefix("app"))
	mustNoErr(t, c.Set(ctx, "k", "v", time.Minute))
	var got string
	mustNoErr(t, c.Get(ctx, "k", &got))
	var keys []string
	for k := range srv.held {
		keys = append(keys, k)
	}
	mustIf(t, got != "v" || len(keys) != 1 || !strings.HasPrefix(keys[0], "app") || keys[0] == "k", "read %q back from keys %v, want v under the app prefix", got, keys)
}

func TestCachedHandlerMayFlushThroughTheFlusherInterface(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("first"))
		w.(http.Flusher).Flush()
	}))
	rec := serveReq(h, plainGet())
	mustIf(t, !rec.Flushed || rec.Body.String() != "first", "flushed = %t, body %q", rec.Flushed, rec.Body.String())
}
