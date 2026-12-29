package middleware

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type discardWriter struct{ h http.Header }

func (d *discardWriter) Header() http.Header         { return d.h }
func (d *discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardWriter) WriteHeader(int)             {}

type lateCallRecorder struct {
	*httptest.ResponseRecorder
	codes    []int
	hijacked bool
}

func (h *lateCallRecorder) WriteHeader(code int) {
	h.codes = append(h.codes, code)
	h.ResponseRecorder.WriteHeader(code)
}

func (h *lateCallRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

type pipeHijackRecorder struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (p *pipeHijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return p.conn, bufio.NewReadWriter(bufio.NewReader(p.conn), bufio.NewWriter(p.conn)), nil
}

type flushableRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *flushableRecorder) Flush() { f.flushed = true }

func pageHandler() http.Handler {
	chunk := bytes.Repeat([]byte("x"), 4<<10)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		for range 24 {
			_, _ = w.Write(chunk)
		}
	})
}

func benchPage(b *testing.B, h http.Handler) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	b.ReportAllocs()
	b.SetBytes(96 << 10)
	for b.Loop() {
		h.ServeHTTP(&discardWriter{h: http.Header{}}, r)
	}
}

func stampedRequest(budget time.Duration) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/reports/big", nil)
	return req.WithContext(WithRouteTimeout(req.Context(), RouteTimeout{
		Method: http.MethodGet, Pattern: "/reports/{id}", Budget: budget,
	}))
}

func awaitHandler(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never returned after the deadline")
	}
}

func captureDefaultSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func assertRouteTimeoutOK(t *testing.T, routeBudget time.Duration) {
	t.Helper()
	h := Timeout(30 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(h, stampedRequest(routeBudget))
	if rec.Code != http.StatusOK {
		t.Errorf("route budget %v: status = %d, want 200", routeBudget, rec.Code)
	}
}

func BenchmarkTimeoutPage(b *testing.B)     { benchPage(b, Timeout(time.Minute)(pageHandler())) }
func BenchmarkTimeoutPageBare(b *testing.B) { benchPage(b, pageHandler()) }

func TestTimeoutFastHandler(t *testing.T) {
	rec := serveReq(Timeout(5*time.Second)(okHandler), httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func assertSlowHandlerTimesOut(t *testing.T, budget, sleep time.Duration) {
	t.Helper()
	h := Timeout(budget)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(sleep)
		w.WriteHeader(http.StatusOK)
	}))
	if rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Code != http.StatusGatewayTimeout {
		t.Errorf("slow handler returned %d, want 504", rec.Code)
	}
}

func TestTimeoutSlowHandler(t *testing.T) {
	assertSlowHandlerTimesOut(t, 50*time.Millisecond, 500*time.Millisecond)
}

func TestTimeoutContextCancelled(t *testing.T) {
	ctxErrCh := make(chan error, 1)
	h := Timeout(50 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		ctxErrCh <- r.Context().Err()
	}))
	serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	select {
	case err := <-ctxErrCh:
		if err != context.DeadlineExceeded {
			t.Errorf("expected DeadlineExceeded, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for context cancellation")
	}
}

func TestTimeoutConcurrentRequests(t *testing.T) {
	h := Timeout(100 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)) })
	}
	wg.Wait()
}

func TestTimeoutHeaderRaceAfterTimeout(t *testing.T) {
	h := Timeout(15 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("X-Late-Header-1", "v1")
		w.Header().Set("X-Late-Header-2", "v2")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("late body"))
	}))
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() { serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)) })
	}
	wg.Wait()
}

func TestTimeoutPassesFlushThrough(t *testing.T) {
	rec := &flushableRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := Timeout(5 * time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("inner handler should see an http.Flusher")
		}
		_, _ = w.Write([]byte("partial"))
		flusher.Flush()
	}))
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !rec.flushed {
		t.Error("Flush did not propagate to the underlying ResponseWriter")
	}
}

func TestSweepTimeoutContextReportsNoDeadline(t *testing.T) {
	var has bool
	Timeout(time.Second)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, has = r.Context().Deadline()
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if has {
		t.Fatal("handler context advertises a deadline a streaming response may never reach")
	}
}

func TestSweepTimeoutKeepsFirstStatus(t *testing.T) {
	rec := serveReq(Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.WriteHeader(http.StatusInternalServerError)
	})), httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
}

func TestTimeoutKeepsUpstreamHeaders(t *testing.T) {
	var seen string
	h := Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen = w.Header().Get("Content-Security-Policy")
		w.Header().Set("Content-Security-Policy", seen+"; style-src 'self'")
		w.Header().Add("Vary", "Cookie")
		w.Header().Del("X-Upstream")
		_, _ = w.Write([]byte("ok"))
	}))
	w := httptest.NewRecorder()
	w.Header().Set("Content-Security-Policy", "default-src 'self'")
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("X-Upstream", "1")
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

	if seen != "default-src 'self'" || w.Header().Get("Content-Security-Policy") != "default-src 'self'; style-src 'self'" {
		t.Errorf("policy seen=%q got=%q", seen, w.Header().Get("Content-Security-Policy"))
	}
	if got := w.Header().Values("Vary"); !slices.Equal(got, []string{"Accept-Encoding", "Cookie"}) {
		t.Errorf("Vary = %q", got)
	}
	if w.Header().Get("X-Upstream") != "" {
		t.Error("handler Del of upstream header was undone")
	}
}

func TestTimeoutStreamKeepsUpstreamHeaders(t *testing.T) {
	h := Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Vary", "Cookie")
		w.Header().Del("X-Upstream")
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("data: x\n\n"))
	}))
	w := httptest.NewRecorder()
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("X-Upstream", "1")
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := w.Header().Values("Vary"); !slices.Equal(got, []string{"Accept-Encoding", "Cookie"}) {
		t.Errorf("Vary = %q", got)
	}
	if w.Header().Get("X-Upstream") != "" {
		t.Error("handler Del of upstream header was undone")
	}
}

func TestTimeoutBoundaryIsDeterministic(t *testing.T) {
	const budget = 50 * time.Millisecond
	fast := Timeout(budget)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(time.Millisecond)
		_, _ = w.Write([]byte("OK"))
	}))
	for range 50 {
		if rec := serveReq(fast, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Code != http.StatusOK {
			t.Fatalf("under-budget handler got status %d", rec.Code)
		}
	}
	full := Timeout(budget)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(budget)
		_, _ = w.Write([]byte("OK"))
	}))
	got504 := 0
	for range 20 {
		if serveReq(full, httptest.NewRequest(http.MethodGet, "/", nil)).Code == http.StatusGatewayTimeout {
			got504++
		}
	}
	if got504 < 18 {
		t.Fatalf("full-budget handler only 504'd %d/20 times", got504)
	}
}

func TestTimeoutDoneVsTimerRaceProbe(t *testing.T) {
	if os.Getenv("GOFASTR_TIMEOUT_RACE_PROBE") == "" {
		t.Skip("set GOFASTR_TIMEOUT_RACE_PROBE=1 to run the load-dependent T2 race probe")
	}
	const budget, sleep = 3 * time.Millisecond, 2 * time.Millisecond
	var mu sync.Mutex
	var gen, reportGen uint64
	var reportElapsed time.Duration
	h := Timeout(budget)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		start, g := time.Now(), atomic.LoadUint64(&gen)
		time.Sleep(sleep)
		_, _ = w.Write([]byte("OK"))
		mu.Lock()
		if g == atomic.LoadUint64(&gen) {
			reportGen, reportElapsed = g, time.Since(start)
		}
		mu.Unlock()
	}))
	var misfires, raw504, unattributed int
	for range 2000 {
		mu.Lock()
		g := atomic.AddUint64(&gen, 1)
		reportGen, reportElapsed = 0, 0
		mu.Unlock()
		if serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)).Code != http.StatusGatewayTimeout {
			continue
		}
		raw504++
		mu.Lock()
		elapsed, mine := reportElapsed, reportGen == g
		mu.Unlock()
		if mine && elapsed > 0 && elapsed < budget {
			misfires++
		} else if !mine {
			unattributed++
		}
	}
	t.Logf("raw 504s=%d/2000, proven misfires=%d, unattributed=%d", raw504, misfires, unattributed)
	if misfires != 0 {
		t.Fatalf("handler finished under budget yet got 504 %d times", misfires)
	}
}

func TestSQLReplayKeepsSecurityHeaders(t *testing.T) {
	_, store := openSQLIdemStore(t)
	var calls atomic.Int32
	inner := SecurityHeaders(SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'"})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "secret-token", Path: "/"})
			w.Header().Set("X-Custom", "v")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
		}),
	)
	mw := Idempotency(IdempotencyConfig{
		Store:     store,
		Principal: func(r *http.Request) string { return r.Header.Get("X-User-ID") },
	})(inner)
	do := func(user string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/orders", io.NopCloser(strings.NewReader(`{"qty":1}`)))
		r.Header.Set("X-User-ID", user)
		r.Header.Set(IdempotencyKeyHeader, "order-1")
		r.Header.Set("Content-Type", "application/json")
		return serveReq(mw, r)
	}

	first := do("alice")
	if first.Code != http.StatusCreated || first.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("first: code=%d csp=%q", first.Code, first.Header().Get("Content-Security-Policy"))
	}
	replay := do("alice")
	if calls.Load() != 1 || replay.Header().Get("Idempotent-Replay") != "true" ||
		replay.Header().Get("Content-Security-Policy") != "default-src 'self'" ||
		replay.Header().Get("X-Custom") != "v" || replay.Header().Get("Set-Cookie") != "" ||
		replay.Code != http.StatusCreated || replay.Body.String() != `{"id":1}` {
		t.Fatalf("replay mismatch: calls=%d code=%d body=%q hdr=%v", calls.Load(), replay.Code, replay.Body.String(), replay.Header())
	}
	bob := do("bob")
	if calls.Load() != 2 || bob.Header().Get("Idempotent-Replay") == "true" {
		t.Fatalf("bob cross-principal: calls=%d replay=%q", calls.Load(), bob.Header().Get("Idempotent-Replay"))
	}
}

func TestSQLConcurrentClaimsOneWinner(t *testing.T) {
	_, s := openSQLIdemStore(t)
	ctx := context.Background()
	const n = 32
	var winners, inFlight atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			<-start
			_, ok, err := s.Begin(ctx, "race-key", "fp-same")
			switch {
			case err == nil && !ok:
				winners.Add(1)
			case errors.Is(err, ErrInFlight):
				inFlight.Add(1)
			default:
				t.Errorf("unexpected Begin: ok=%v err=%v", ok, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if winners.Load() != 1 || inFlight.Load() != n-1 {
		t.Fatalf("winners=%d inFlight=%d, want 1 and %d", winners.Load(), inFlight.Load(), n-1)
	}
	if err := s.Finish(ctx, "race-key", "fp-same", &IdempotentResponse{
		Status: http.StatusOK, Header: http.Header{"X-Winner": []string{"1"}}, Body: []byte("done"),
	}); err != nil {
		t.Fatalf("finish: %v", err)
	}
	for range n {
		got, ok, err := s.Begin(ctx, "race-key", "fp-same")
		if err != nil || !ok || got == nil || string(got.Body) != "done" {
			t.Fatalf("post-finish replay: ok=%v err=%v resp=%+v", ok, err, got)
		}
	}
}

func TestTimeoutLateWriteIsRefused(t *testing.T) {
	var kept http.ResponseWriter
	mw := Timeout(time.Second)
	serveReq(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		kept = w
		_, _ = w.Write([]byte("first"))
	})), httptest.NewRequest(http.MethodGet, "/", nil))
	if _, err := kept.Write([]byte("LEAK")); !errors.Is(err, errWriteAfterReturn) {
		t.Fatalf("late write err = %v, want errWriteAfterReturn", err)
	}
	rec := serveReq(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("second"))
	})), httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Body.String() != "second" {
		t.Fatalf("second response = %q", rec.Body.String())
	}
}

func TestTimeoutRecycledBufferStartsEmpty(t *testing.T) {
	stale := newTimeoutWriter(httptest.NewRecorder())
	_, _ = stale.Write([]byte("stale"))
	stale.expire()
	stale.release()

	rec := httptest.NewRecorder()
	fresh := newTimeoutWriter(rec)
	_, _ = fresh.Write([]byte("b"))
	fresh.finish()
	if rec.Body.String() != "b" {
		t.Fatalf("response = %q, want b", rec.Body.String())
	}
}

func TestTimeoutBigBufferNotPooled(t *testing.T) {
	if !poolableBody(bytes.NewBuffer(make([]byte, 0, maxPooledBody))) {
		t.Error("buffer at cap was refused")
	}
	if poolableBody(bytes.NewBuffer(make([]byte, 0, maxPooledBody+1))) {
		t.Error("buffer past cap was pooled")
	}
	big := newTimeoutWriter(httptest.NewRecorder())
	_, _ = big.Write(make([]byte, maxPooledBody+1))
	big.release()
	for range 8 {
		if b := timeoutBodies.Get().(*bytes.Buffer); !poolableBody(b) {
			t.Fatalf("pool handed out %d byte buffer over cap %d", b.Cap(), maxPooledBody)
		}
	}
}

func TestTimeoutLateStreamWriteRefused(t *testing.T) {
	var kept http.ResponseWriter
	rec := serveReq(Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		kept = w
		_, _ = w.Write([]byte("live"))
		w.(http.Flusher).Flush()
	})), httptest.NewRequest(http.MethodGet, "/", nil))
	if _, err := kept.Write([]byte("LEAK")); !errors.Is(err, errWriteAfterReturn) || rec.Body.String() != "live" {
		t.Fatalf("late stream write: err=%v body=%q", err, rec.Body.String())
	}
}

func TestTimeoutLateFlushIsInert(t *testing.T) {
	var kept http.ResponseWriter
	rec := serveReq(Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		kept = w
		_, _ = w.Write([]byte("done"))
	})), httptest.NewRequest(http.MethodGet, "/", nil))
	kept.WriteHeader(http.StatusTeapot)
	kept.(http.Flusher).Flush()
	if rec.Flushed || rec.Code != http.StatusOK {
		t.Fatalf("late Flush reached writer: flushed=%v code=%d", rec.Flushed, rec.Code)
	}
	if _, err := kept.Write([]byte("LEAK")); !errors.Is(err, errWriteAfterReturn) {
		t.Fatalf("write after late Flush err = %v", err)
	}
}

func TestTimeoutPanicReleasesWriter(t *testing.T) {
	var kept http.ResponseWriter
	h := Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		kept = w
		panic("boom")
	}))
	assertPanics(t, "boom", func() { serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)) })
	if _, err := kept.Write([]byte("LEAK")); !errors.Is(err, errWriteAfterReturn) {
		t.Fatalf("write after panic err = %v", err)
	}
}

func TestTimeoutLateStreamCallsInert(t *testing.T) {
	var kept http.ResponseWriter
	rec := &lateCallRecorder{ResponseRecorder: httptest.NewRecorder()}
	Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		kept = w
		w.(http.Flusher).Flush()
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	kept.WriteHeader(http.StatusTeapot)
	if len(rec.codes) != 0 {
		t.Errorf("late WriteHeader reached writer: %v", rec.codes)
	}
	if _, _, err := kept.(http.Hijacker).Hijack(); !errors.Is(err, errWriteAfterReturn) || rec.hijacked {
		t.Errorf("late Hijack: err=%v hijacked=%v", err, rec.hijacked)
	}
}

func TestTimeoutStreamFreesTheBuffer(t *testing.T) {
	h := Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tw := w.(*timeoutWriter)
		if tw.body == nil {
			t.Error("no buffer before first flush")
		}
		_, _ = w.Write([]byte("open "))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		if tw.body != nil {
			t.Error("stream still holds body buffer")
		}
		_, _ = w.Write([]byte("tick "))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("second flush: %v", err)
		}
		_, _ = w.Write([]byte("tock"))
	}))
	if rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Body.String() != "open tick tock" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestTimeoutHijackFreesTheBuffer(t *testing.T) {
	rec := &lateCallRecorder{ResponseRecorder: httptest.NewRecorder()}
	Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, _, err := w.(http.Hijacker).Hijack(); err != nil {
			t.Errorf("hijack: %v", err)
		}
		if w.(*timeoutWriter).body != nil {
			t.Error("hijacked writer still holds body buffer")
		}
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !rec.hijacked {
		t.Fatal("hijack never reached connection")
	}
}

func TestTimeoutRouteOverrideLengthens(t *testing.T) { assertRouteTimeoutOK(t, 2*time.Second) }
func TestTimeoutNoTimeoutBudgetExempts(t *testing.T) { assertRouteTimeoutOK(t, -1) }
func TestTimeoutZeroBudgetExempts(t *testing.T)      { assertRouteTimeoutOK(t, 0) }

func TestTimeoutRouteOverrideShortens(t *testing.T) {
	h := Timeout(2 * time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	}))
	start := time.Now()
	if rec := serveReq(h, stampedRequest(40*time.Millisecond)); rec.Code != http.StatusGatewayTimeout || time.Since(start) > time.Second {
		t.Errorf("code=%d elapsed=%v, want 504 quickly", rec.Code, time.Since(start))
	}
}

func TestTimeoutFireLogsMethodAndPattern(t *testing.T) {
	buf := captureDefaultSlog(t)
	h := Timeout(20 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	if rec := serveReq(h, stampedRequest(20*time.Millisecond)); rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504, got %d", rec.Code)
	}
	log := buf.String()
	for _, want := range []string{"request timeout", "method=GET", "pattern=/reports/{id}", "path=/reports/big"} {
		if !strings.Contains(log, want) {
			t.Errorf("timeout log missing %q:\n%s", want, log)
		}
	}
}

func TestTimeoutStreamingPastDeadlineDoesNotLog(t *testing.T) {
	buf := captureDefaultSlog(t)
	h := Timeout(20 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		time.Sleep(80 * time.Millisecond)
	}))
	serveReq(h, stampedRequest(20*time.Millisecond))
	if strings.Contains(buf.String(), "request timeout") {
		t.Errorf("streaming response must not log a timeout:\n%s", buf.String())
	}
}

func TestTimeoutClientDisconnectDoesNotLog(t *testing.T) {
	buf := captureDefaultSlog(t)
	h := Timeout(5 * time.Second)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	req := stampedRequest(5 * time.Second).WithContext(WithRouteTimeout(ctx, RouteTimeout{
		Method: "GET", Pattern: "/reports/{id}", Budget: 5 * time.Second,
	}))
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	serveReq(h, req)
	if strings.Contains(buf.String(), "request timeout") {
		t.Errorf("client disconnect must not log a timeout:\n%s", buf.String())
	}
}

func TestRouteTimeoutFromContextRoundTrip(t *testing.T) {
	rt := RouteTimeout{Method: "POST", Pattern: "/x", Budget: time.Minute}
	if got, ok := RouteTimeoutFromContext(WithRouteTimeout(context.Background(), rt)); !ok || got != rt {
		t.Errorf("round trip failed: got %+v ok=%v", got, ok)
	}
	if _, ok := RouteTimeoutFromContext(context.Background()); ok {
		t.Error("bare context must report no route timeout")
	}
}

func TestTimeoutAbandonsPartialResponse(t *testing.T) {
	writeErr := make(chan error, 1)
	handlerDone := make(chan struct{})
	h := Timeout(30 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		w.Header().Set("X-Partial-Secret", "handler-state-leak")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("PARTIAL-BODY-LEAK"))
		<-r.Context().Done()
		_, err := w.Write([]byte("POST-TIMEOUT-BYTE"))
		writeErr <- err
	}))
	rec := httptest.NewRecorder()
	rec.Header().Set("Cache-Control", "public, max-age=3600")
	rec.Header().Set("ETag", `"old"`)
	rec.Header().Set("Content-Encoding", "gzip")
	rec.Header().Set("Content-Security-Policy", "default-src 'none'")
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/slow", nil))
	awaitHandler(t, handlerDone)

	hdr := rec.Result().Header
	body := rec.Body.String()
	if rec.Code != http.StatusGatewayTimeout || body != "Gateway Timeout\n" || rec.Header().Get("X-Partial-Secret") != "" {
		t.Fatalf("504 leaked partial response: code=%d body=%q secret=%q", rec.Code, body, rec.Header().Get("X-Partial-Secret"))
	}
	if hdr.Get("Cache-Control") != "no-store" || hdr.Get("ETag") != "" || hdr.Get("Content-Encoding") != "" ||
		hdr.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Errorf("unexpected timeout headers: %v", hdr)
	}
	select {
	case err := <-writeErr:
		if !errors.Is(err, http.ErrHandlerTimeout) {
			t.Fatalf("post-timeout Write err = %v, want http.ErrHandlerTimeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler never observed deadline")
	}
}

func checkTimeoutFlushWins(t *testing.T, frame string) {
	h := Timeout(40 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		for range 8 {
			_, _ = w.Write([]byte(frame))
			w.(http.Flusher).Flush()
			time.Sleep(15 * time.Millisecond)
		}
	}))
	body := serveReq(h, httptest.NewRequest(http.MethodGet, "/sse", nil)).Body.String()
	if strings.Contains(body, "Gateway Timeout") || strings.Count(body, frame) != 8 {
		t.Fatalf("unexpected flush-wins body: %q", body)
	}
}

func checkTimeoutTimerWins(t *testing.T, frame string) {
	const buffered = "ABANDONED-PARTIAL"
	handlerDone := make(chan struct{})
	h := Timeout(20 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(handlerDone)
		_, _ = w.Write([]byte(buffered))
		time.Sleep(60 * time.Millisecond)
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte(frame))
	}))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/late", nil))
	awaitHandler(t, handlerDone)
	body := rec.Body.String()
	if rec.Code != http.StatusGatewayTimeout || strings.Contains(body, buffered) || strings.Contains(body, frame) {
		t.Fatalf("timer-wins leaked: code=%d body=%q", rec.Code, body)
	}
}

func runTimeoutBoundaryIter(t *testing.T, i int, delay time.Duration, frame string) (streamed, gw bool) {
	iterDone := make(chan struct{})
	h := Timeout(15 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(iterDone)
		time.Sleep(delay)
		w.(http.Flusher).Flush()
		for range 4 {
			_, _ = w.Write([]byte(frame))
			time.Sleep(5 * time.Millisecond)
		}
	}))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/race", nil))
	awaitHandler(t, iterDone)
	body := rec.Body.String()
	streamed, gw = strings.Contains(body, frame), strings.Contains(body, "Gateway Timeout")
	if streamed && gw {
		t.Fatalf("iter %d (%s): 504 interleaved with stream:\n%s", i, delay, body)
	}
	if !streamed && rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("iter %d (%s): neither stream nor 504 (code=%d)", i, delay, rec.Code)
	}
	return streamed, gw
}

func TestTimeoutFlushTimerNeverInterleaves(t *testing.T) {
	const frame = "data: frame\n\n"
	t.Run("flush-wins", func(t *testing.T) { checkTimeoutFlushWins(t, frame) })
	t.Run("timer-wins", func(t *testing.T) { checkTimeoutTimerWins(t, frame) })
	t.Run("boundary-race", func(t *testing.T) {
		delays := []time.Duration{0, 5, 12, 14, 15, 16, 18, 30}
		var streamedN, gwN int
		for i := range 32 {
			streamed, gw := runTimeoutBoundaryIter(t, i, delays[i%len(delays)]*time.Millisecond, frame)
			if streamed {
				streamedN++
			}
			if gw {
				gwN++
			}
		}
		if streamedN == 0 || gwN == 0 {
			t.Fatalf("sweep never straddled deadline: %d streamed, %d timed out", streamedN, gwN)
		}
	})
}

func TestTimeoutRefusesHijackAfterDeadline(t *testing.T) {
	hijackErr := make(chan error, 1)
	handlerDone := make(chan struct{})
	h := Timeout(20 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		<-r.Context().Done()
		_, _, err := w.(http.Hijacker).Hijack()
		hijackErr <- err
	}))
	rec := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	awaitHandler(t, handlerDone)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", rec.Code)
	}
	select {
	case err := <-hijackErr:
		if err == nil || !strings.Contains(err.Error(), "already timed out") {
			t.Fatalf("Hijack err = %v, want post-timeout refusal", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler never attempted hijack")
	}
}

func TestTimeoutHijackBeforeDeadlineKeepsTheConnection(t *testing.T) {
	srv, cli := net.Pipe()
	t.Cleanup(func() { _ = srv.Close(); _ = cli.Close() })
	leaked := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 512)
		if n, _ := cli.Read(buf); n > 0 {
			leaked <- buf[:n]
		}
		close(leaked)
	}()
	handlerDone := make(chan struct{})
	h := Timeout(300 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(handlerDone)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack refused: %v", err)
			return
		}
		time.Sleep(600 * time.Millisecond)
		_, _ = conn.Write([]byte("UPGRADED-PROTOCOL-FRAME"))
	}))
	rec := &pipeHijackRecorder{ResponseRecorder: httptest.NewRecorder(), conn: srv}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	awaitHandler(t, handlerDone)
	if rec.Code == http.StatusGatewayTimeout {
		t.Fatal("504 written after hijack")
	}
	select {
	case b := <-leaked:
		if strings.Contains(string(b), "Gateway Timeout") {
			t.Fatalf("504 written onto hijacked connection: %q", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nothing reached hijacked connection")
	}
}

func TestTimeoutStreamingOutlivesDeadline(t *testing.T) {
	type outcome struct {
		panicked any
		writeErr error
	}
	outcomeCh := make(chan outcome, 1)
	h := Timeout(40 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var out outcome
		defer func() { out.panicked = recover(); outcomeCh <- out }()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: first\n\n"))
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		_, out.writeErr = w.Write([]byte("data: second\n\n"))
		w.(http.Flusher).Flush()
	}))
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	out := <-outcomeCh
	if out.panicked != nil || out.writeErr != nil || readErr != nil || !strings.Contains(string(body), "data: second") {
		t.Fatalf("stream failed: panic=%v writeErr=%v readErr=%v body=%q", out.panicked, out.writeErr, readErr, body)
	}
}

func runStreamUntilCancel(w http.ResponseWriter, r *http.Request, unwound chan<- string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: first\n\n"))
	w.(http.Flusher).Flush()

	reqCtx := r.Context()
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	go func() {
		<-reqCtx.Done()
		if reqCtx.Err() == context.Canceled {
			streamCancel()
		}
	}()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-streamCtx.Done():
			unwound <- "canceled"
			return
		case <-tick.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				if streamCtx.Err() != nil {
					unwound <- "canceled"
				} else {
					unwound <- "write-error"
				}
				return
			}
			w.(http.Flusher).Flush()
		}
	}
}

func TestTimeoutStreamDisconnectAfterDeadline(t *testing.T) {
	unwound := make(chan string, 1)
	srv := httptest.NewServer(Timeout(40 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runStreamUntilCancel(w, r, unwound)
	})))
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: t\r\n\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(make([]byte, 512)); err != nil {
		t.Fatalf("read head: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	_ = conn.Close()

	select {
	case reason := <-unwound:
		if reason != "canceled" {
			t.Fatalf("unwound via %q, want canceled", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream never unwound after post-deadline disconnect")
	}
}

func TestTimeoutHungHandlerStill504s(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(Timeout(30 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte("too late"))
	})))
	defer srv.Close()
	defer close(release)

	start := time.Now()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusGatewayTimeout || time.Since(start) > 2*time.Second || strings.Contains(string(body), "too late") {
		t.Fatalf("hung handler: code=%d elapsed=%v body=%q", resp.StatusCode, time.Since(start), body)
	}
}

func TestTimeoutFailedHijackKeepsBuffering(t *testing.T) {
	t.Run("headers", func(t *testing.T) {
		rec := noHijackRecorder{httptest.NewRecorder()}
		h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, _, err := http.NewResponseController(w).Hijack(); err == nil {
				t.Fatal("premise: recorder cannot hijack")
			}
			w.Header().Set("X-Fallback", "1")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "upgrade unavailable")
		})
		Timeout(time.Minute)(h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
		if rec.Header().Get("X-Fallback") != "1" || rec.Body.String() != "upgrade unavailable" {
			t.Fatalf("after failed hijack: X-Fallback=%q body=%q", rec.Header().Get("X-Fallback"), rec.Body.String())
		}
	})
	t.Run("deadline", func(t *testing.T) {
		rec := noHijackRecorder{httptest.NewRecorder()}
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _, _ = http.NewResponseController(w).Hijack()
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		start := time.Now()
		Timeout(50*time.Millisecond)(h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
		if rec.Code != http.StatusGatewayTimeout || time.Since(start) > time.Second {
			t.Fatalf("status %d after %v, want 504", rec.Code, time.Since(start))
		}
	})
}

func TestTimeoutExpireWaitsOutHijack(t *testing.T) {
	for _, hijacked := range []bool{true, false} {
		tw := newTimeoutWriter(httptest.NewRecorder())
		tw.mu.Lock()
		tw.hijacking = true
		tw.mu.Unlock()
		got := make(chan bool, 1)
		go func() { got <- tw.expire() }()
		select {
		case v := <-got:
			t.Fatalf("expire decided (%v) mid-hijack", v)
		case <-time.After(50 * time.Millisecond):
		}
		tw.mu.Lock()
		tw.hijacking = false
		tw.streaming = hijacked
		tw.hijackDone.Broadcast()
		tw.mu.Unlock()
		if v := <-got; v != !hijacked {
			t.Fatalf("hijacked=%v: expire=%v, want %v", hijacked, v, !hijacked)
		}
	}
}

func TestTimeoutZeroOrNegativeMeansNoDeadline(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			served := 0
			h := Timeout(d)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				served++
				time.Sleep(20 * time.Millisecond)
				w.WriteHeader(http.StatusOK)
			}))
			if rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Code != http.StatusOK || served != 1 {
				t.Errorf("Timeout(%v): code=%d served=%d", d, rec.Code, served)
			}
		})
	}
	t.Run("route budget agrees", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(WithRouteTimeout(req.Context(), RouteTimeout{Budget: 0}))
		if rec := serveReq(Timeout(time.Minute)(okHandler), req); rec.Code != http.StatusOK {
			t.Errorf("RouteTimeout{Budget:0} returned %d", rec.Code)
		}
	})
	t.Run("a positive duration still times out", func(t *testing.T) {
		assertSlowHandlerTimesOut(t, 10*time.Millisecond, 2*time.Second)
	})
}

func probeDeadlineRaceIter(t *testing.T, i int, budget, work time.Duration) (misfire, overrun bool) {
	var mu sync.Mutex
	var elapsed time.Duration
	finished := make(chan struct{})
	h := Timeout(budget)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		start := time.Now()
		time.Sleep(work)
		w.WriteHeader(http.StatusOK)
		mu.Lock()
		elapsed = time.Since(start)
		mu.Unlock()
		close(finished)
	}))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatalf("iteration %d: handler never finished", i)
	}
	mu.Lock()
	e := elapsed
	mu.Unlock()
	if rec.Code == http.StatusOK {
		return false, false
	}
	if e >= budget {
		return false, true
	}
	t.Errorf("handler returned in %v (< %v) and got 504", e, budget)
	return true, false
}

func TestTimeoutDeadlineRaceProbe(t *testing.T) {
	if os.Getenv("GOFASTR_TIMEOUT_RACE_PROBE") == "" {
		t.Skip("load-dependent probe; set GOFASTR_TIMEOUT_RACE_PROBE=1")
	}
	var misfires, overruns int
	for i := range 2000 {
		m, o := probeDeadlineRaceIter(t, i, 3*time.Millisecond, 2*time.Millisecond)
		if m {
			misfires++
		}
		if o {
			overruns++
		}
	}
	t.Logf("proven misfires=%d genuine overruns=%d", misfires, overruns)
}

func TestHandlerBeatTheDeadlineComparesFinishTime(t *testing.T) {
	deadline := time.Now()
	closed := make(chan struct{})
	close(closed)
	cases := []struct {
		name string
		done chan struct{}
		fin  time.Time
		want bool
	}{
		{"finished inside the budget is delivered", closed, deadline.Add(-10 * time.Millisecond), true},
		{"finished after the deadline is not", closed, deadline.Add(10 * time.Millisecond), false},
		{"exactly on the deadline is a 504", closed, deadline, false},
		{"still running is never delivered", make(chan struct{}), time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fin := tc.fin
			if got := handlerBeatTheDeadline(tc.done, &fin, deadline); got != tc.want {
				t.Errorf("handlerBeatTheDeadline = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHandlerAlreadyFinishedReportsAClosedDone(t *testing.T) {
	closed := make(chan struct{})
	close(closed)
	if !handlerAlreadyFinished(closed) {
		t.Error("closed done must report finished")
	}
	if handlerAlreadyFinished(make(chan struct{})) {
		t.Error("open done must not report finished")
	}
	returned := make(chan bool, 1)
	go func() { returned <- handlerAlreadyFinished(make(chan struct{})) }()
	select {
	case got := <-returned:
		if got {
			t.Error("open done reported finished")
		}
	case <-time.After(time.Second):
		t.Error("handlerAlreadyFinished blocked on open done")
	}
}

func TestTimeoutStillAbandonsAnOverrunHandler(t *testing.T) {
	released := make(chan struct{})
	defer close(released)
	h := Timeout(10 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-released
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("middleware never returned for hung handler")
	}
	if rec.Code != http.StatusGatewayTimeout {
		t.Errorf("hung handler returned %d, want 504", rec.Code)
	}
}

func TestTimeoutKeepsContextValuesAndBuffersStringWrites(t *testing.T) {
	type ctxKey struct{}
	var got any
	h := Timeout(time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Context().Value(ctxKey{})
		_, _ = io.WriteString(w, "hello")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(context.Background(), ctxKey{}, "caller")))
	if got != "caller" || rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("value=%v status=%d body=%q", got, rec.Code, rec.Body.String())
	}
}
