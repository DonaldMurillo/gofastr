package middleware

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

type hijackableRecorder struct{ *httptest.ResponseRecorder }

func (*hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("test hijack: not implemented")
}

type readerFromRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(r.ResponseRecorder, src)
}

type firstReadFailure struct{}

func (firstReadFailure) Read([]byte) (int, error) { return 0, errors.New("source unavailable") }

type loggingReadFromRecorder struct {
	http.ResponseWriter
	called bool
}

func (r *loggingReadFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.called = true
	return io.Copy(r.ResponseWriter, src)
}

type loggingPushRecorder struct{}

func (loggingPushRecorder) Push(string, *http.PushOptions) error { return http.ErrNotSupported }

type deadlineWriter struct {
	http.ResponseWriter
	writeDeadlineSet bool
}

func (d *deadlineWriter) SetWriteDeadline(time.Time) error {
	d.writeDeadlineSet = true
	return nil
}

type panicAfterChunk struct{ sent bool }

func (r *panicAfterChunk) Read(p []byte) (int, error) {
	if r.sent {
		panic("source failed after writing")
	}
	r.sent = true
	return copy(p, "x"), nil
}

type panicHijackWriter struct{ http.ResponseWriter }

func (panicHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	panic("interface conversion: writer is not http.Hijacker")
}

type traceIDCaptureHandler struct {
	slog.Handler
	traceID string
}

func (h *traceIDCaptureHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		h.traceID = sc.TraceID().String()
	}
	return h.Handler.Handle(ctx, r)
}

type invisibleFinishFailStore struct{}

func (invisibleFinishFailStore) Begin(context.Context, string, string) (*IdempotentResponse, bool, error) {
	return nil, false, nil
}
func (invisibleFinishFailStore) Finish(context.Context, string, string, *IdempotentResponse) error {
	return errors.New("store down")
}

var (
	earlyHints = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</app.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "made")
	})
	errSentinel = errors.New("sentinel")
)

func fileLike(s string) io.Reader { return io.LimitReader(strings.NewReader(s), int64(len(s))) }
func discardRecovery() Middleware { return RecoveryFn(func() *slog.Logger { return discardLogger() }) }
func panicsHere()                 { panic("boom") }

//go:noinline
func panicSiteForStackTest() { panic("deep handler bug") }

func scrapeMetrics(m *Metrics) string {
	return serveReq(MetricsHandler(m), httptest.NewRequest(http.MethodGet, "/metrics", nil)).Body.String()
}

func spanRecordingTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prev := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return rec
}

func spanAttr(span sdktrace.ReadOnlySpan, key string) (attribute.Value, bool) {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

func waitSinkAttr(sink *scrubtest.Sink, key string) string {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v := sink.Get(key); v != "" {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	return sink.Get(key)
}

func getFinal(t *testing.T, h http.Handler) (int, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	resp, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func serveRecovered(h http.Handler) (rec *httptest.ResponseRecorder, v any) {
	rec = httptest.NewRecorder()
	func() {
		defer func() { v = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	return rec, v
}

func assertWriterIfaces(t *testing.T, mw Middleware, checkFlusher, checkHijacker bool) {
	t.Helper()
	var sawFlush, sawHijack bool
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, sawFlush = w.(http.Flusher)
		_, sawHijack = w.(http.Hijacker)
	}))
	rec := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if checkFlusher && !sawFlush {
		t.Fatal("Flusher not preserved")
	}
	if checkHijacker && !sawHijack {
		t.Fatal("Hijacker not preserved")
	}
}

func defaultChainFor(h http.Handler) http.Handler {
	return Chain(
		discardRecovery(), RequestID(), Compress(), Tracing(), MetricsMiddleware(NewMetrics()),
		SecurityHeaders(SecurityHeadersConfig{}), Timeout(time.Minute),
	)(h)
}

func loggingOptionalWriter(w http.ResponseWriter, rec *httptest.ResponseRecorder, mask int) http.ResponseWriter {
	hij := &hijackableRecorder{ResponseRecorder: rec}
	push := loggingPushRecorder{}
	switch mask {
	case 1:
		return struct {
			http.ResponseWriter
			http.Flusher
		}{w, rec}
	case 2:
		return struct {
			http.ResponseWriter
			http.Hijacker
		}{w, hij}
	case 3:
		return struct {
			http.ResponseWriter
			http.Flusher
			http.Hijacker
		}{w, rec, hij}
	case 4:
		return struct {
			http.ResponseWriter
			http.Pusher
		}{w, push}
	case 5:
		return struct {
			http.ResponseWriter
			http.Flusher
			http.Pusher
		}{w, rec, push}
	case 6:
		return struct {
			http.ResponseWriter
			http.Hijacker
			http.Pusher
		}{w, hij, push}
	case 7:
		return struct {
			http.ResponseWriter
			http.Flusher
			http.Hijacker
			http.Pusher
		}{w, rec, hij, push}
	default:
		return w
	}
}

// --- Early hints & status latching ---

func TestWrappersKeepStatusAfterHints(t *testing.T) {
	for name, h := range map[string]http.Handler{
		"metrics": MetricsMiddleware(NewMetrics())(earlyHints),
		"tracing": Tracing()(earlyHints),
		"timeout": Timeout(time.Minute)(earlyHints),
		"logging": Logging()(earlyHints),
	} {
		t.Run(name, func(t *testing.T) {
			if code, body := getFinal(t, h); code != http.StatusCreated || body != "made" {
				t.Fatalf("got %d %q, want 201 made", code, body)
			}
		})
	}
}

func TestLoggingRecordsStatusSent(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"103 then implicit 200": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Link", "</a.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
			_, _ = io.WriteString(w, "ok")
		},
		"superfluous WriteHeader after the body": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
			w.WriteHeader(http.StatusInternalServerError)
		},
		"superfluous WriteHeader after a precompressed block": func(w http.ResponseWriter, _ *http.Request) {
			flateBytes, rawCRC := deflateSyncOnce("ok")
			_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, "ok")
			w.WriteHeader(http.StatusInternalServerError)
		},
		"WriteHeader after a flush": func(w http.ResponseWriter, _ *http.Request) {
			_ = http.NewResponseController(w).Flush()
			w.WriteHeader(http.StatusInternalServerError)
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			srv := httptest.NewUnstartedServer(LoggingWithWriter(&buf)(h))
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.Start()
			resp, err := srv.Client().Get(srv.URL + "/")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			srv.Close()
			var entry struct {
				Status int `json:"status"`
			}
			if err := json.Unmarshal(buf.Bytes(), &entry); err != nil || entry.Status != resp.StatusCode {
				t.Fatalf("logged=%d wire=%d err=%v raw=%q", entry.Status, resp.StatusCode, err, buf.String())
			}
		})
	}
}

func TestWrappersLatchStatusOnFlush(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_ = http.NewResponseController(w).Flush()
		http.Error(w, "stream failed", http.StatusInternalServerError)
	})
	t.Run("metrics", func(t *testing.T) {
		m := NewMetrics()
		rec := serveReq(MetricsMiddleware(m)(h), httptest.NewRequest(http.MethodGet, "/events", nil))
		if body := scrapeMetrics(m); rec.Code != http.StatusOK || !strings.Contains(body, `status="200"`) {
			t.Fatalf("code=%d metrics:\n%s", rec.Code, body)
		}
	})
	t.Run("tracing", func(t *testing.T) {
		sr := spanRecordingTracer(t)
		rec := serveReq(Tracing()(h), httptest.NewRequest(http.MethodGet, "/events", nil))
		if v, _ := spanAttr(sr.Ended()[0], "http.status_code"); v.AsInt64() != int64(rec.Code) {
			t.Fatalf("span status=%d, client got %d", v.AsInt64(), rec.Code)
		}
	})
}

func latched(r *statusRecorder) int {
	if !r.wroteHeader {
		return 0
	}
	return r.status
}

func TestStatusWrappersLatchAlike(t *testing.T) {
	steps := []struct {
		name string
		want int
		step func(http.ResponseWriter)
	}{
		{"103 then write", 200, func(w http.ResponseWriter) { w.WriteHeader(103); _, _ = io.WriteString(w, "x") }},
		{"201 then 500", 201, func(w http.ResponseWriter) { w.WriteHeader(201); w.WriteHeader(500) }},
		{"write then 500", 200, func(w http.ResponseWriter) { _, _ = io.WriteString(w, "x"); w.WriteHeader(500) }},
		{"101", 101, func(w http.ResponseWriter) { w.WriteHeader(101) }},
		{"flush then 500", 200, func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush(); w.WriteHeader(500) }},
		{"copy then 500", 200, func(w http.ResponseWriter) { _, _ = io.Copy(w, fileLike("x")); w.WriteHeader(500) }},
		{"103 only", 0, func(w http.ResponseWriter) { w.WriteHeader(103) }},
		{"nothing", 0, func(http.ResponseWriter) {}},
		{"103 then 404 write", 404, func(w http.ResponseWriter) { w.WriteHeader(103); w.WriteHeader(404); _, _ = io.WriteString(w, "x") }},
	}
	wrappers := map[string]func(http.ResponseWriter) (http.ResponseWriter, func() int){
		"logging": func(w http.ResponseWriter) (http.ResponseWriter, func() int) {
			rw := wrapResponseWriter(w)
			return reveal(rw), func() int { return latched(&rw.statusRecorder) }
		},
		"metrics and tracing": func(w http.ResponseWriter) (http.ResponseWriter, func() int) {
			sw := newStatusWriter(w)
			return sw, func() int { return latched(&sw.statusRecorder) }
		},
		"recovery": func(w http.ResponseWriter) (http.ResponseWriter, func() int) {
			rw := &recoveryWriter{statusRecorder: statusRecorder{ResponseWriter: w}}
			return rw, func() int {
				if !rw.started() {
					return 0
				}
				return panickedStatus(rw, false, 0)
			}
		},
	}
	for _, tc := range steps {
		for wname, wrap := range wrappers {
			w, status := wrap(httptest.NewRecorder())
			tc.step(w)
			if got := status(); got != tc.want {
				t.Errorf("%s through %s: latched %d, want %d", tc.name, wname, got, tc.want)
			}
		}
	}
}

func TestStatusRecorderSkipsAStatusTheWriterRefused(t *testing.T) {
	bad := RecoveryFn(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(1000) }))
	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	for name, h := range map[string]http.Handler{
		"logging":     LoggingFn(func() *slog.Logger { return logger })(bad),
		"idempotency": Idempotency(IdempotencyConfig{Principal: testPrincipal})(bad),
		"metrics":     MetricsMiddleware(NewMetrics())(bad),
		"tracing":     Tracing()(bad),
	} {
		srv := httptest.NewServer(h)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/x", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(IdempotencyKeyHeader, "invalid-status-"+name)
		resp, err := srv.Client().Do(req)
		if err != nil {
			srv.Close()
			t.Fatalf("%s: %v", name, err)
		}
		_ = resp.Body.Close()
		srv.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", name, resp.StatusCode)
		}
	}
	if !strings.Contains(logged.String(), "status=500") {
		t.Errorf("logging recorded wrong status:\n%s", logged.String())
	}
}

// --- Logging & ReadFrom ---

func TestLoggingPreservesFlusher(t *testing.T)  { assertWriterIfaces(t, Logging(), true, false) }
func TestLoggingPreservesHijacker(t *testing.T) { assertWriterIfaces(t, Logging(), false, true) }
func TestMetricsPreservesHijacker(t *testing.T) {
	assertWriterIfaces(t, MetricsMiddleware(NewMetrics()), true, true)
}
func TestTracingPreservesHijacker(t *testing.T) { assertWriterIfaces(t, Tracing(), true, true) }

func TestSampledLoggingUsesInjectedLogger(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	h := SampledLoggingFn(1, time.Hour, func() *slog.Logger { return logger })(okHandler)
	for range 3 {
		serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if !strings.Contains(buf.String(), "request") {
		t.Fatalf("injected logger got no output: %q", buf.String())
	}
}

func TestLoggingWriterUnwrapsForResponseController(t *testing.T) {
	base := &deadlineWriter{ResponseWriter: httptest.NewRecorder()}
	var innerErr error
	h := Logging()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		innerErr = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second))
	}))
	h.ServeHTTP(base, httptest.NewRequest(http.MethodGet, "/", nil))
	if innerErr != nil || !base.writeDeadlineSet {
		t.Fatalf("SetWriteDeadline err=%v set=%v", innerErr, base.writeDeadlineSet)
	}
}

func readFromTestHandler(src io.Reader) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.Copy(w, src); err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
}

func checkReadFromLazyCommit(t *testing.T, src io.Reader, wantStatus int, wantBody string, mask int, fast bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	opt := loggingOptionalWriter(struct{ http.ResponseWriter }{rec}, rec, mask)
	rf := &loggingReadFromRecorder{ResponseWriter: opt}
	var dst http.ResponseWriter = opt
	if fast {
		dst = struct {
			http.ResponseWriter
			io.ReaderFrom
		}{opt, rf}
	}
	var buf bytes.Buffer
	LoggingWithWriter(&buf)(readFromTestHandler(src)).ServeHTTP(dst, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != wantStatus || rec.Body.String() != wantBody {
		t.Errorf("wire=%d %q, want %d %q", rec.Code, rec.Body.String(), wantStatus, wantBody)
	}
	if !strings.Contains(buf.String(), fmt.Sprintf(`"status":%d`, wantStatus)) {
		t.Errorf("want logged status %d, got %s", wantStatus, buf.String())
	}
	if fast && !rf.called {
		t.Error("underlying ReaderFrom not reached")
	}
}

func TestLoggingReadFromLazyCommit(t *testing.T) {
	cases := []struct {
		name   string
		source func() io.Reader
		status int
		body   string
	}{
		{"failure", func() io.Reader { return firstReadFailure{} }, http.StatusServiceUnavailable, "unavailable\n"},
		{"empty", func() io.Reader { return fileLike("") }, http.StatusNotFound, ""},
		{"body", func() io.Reader { return fileLike("body") }, http.StatusOK, "body"},
		{"partial-failure", func() io.Reader { return io.MultiReader(fileLike("body"), firstReadFailure{}) }, http.StatusOK, "bodyunavailable\n"},
	}
	for _, tc := range cases {
		for mask := range 8 {
			for _, fast := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/interfaces-%d/fast-%t", tc.name, mask, fast), func(t *testing.T) {
					checkReadFromLazyCommit(t, tc.source(), tc.status, tc.body, mask, fast)
				})
			}
		}
	}
}

func checkReadFromWire(t *testing.T, wrap Middleware, src io.Reader, wantStatus int) {
	t.Helper()
	var buf bytes.Buffer
	h := LoggingWithWriter(&buf)(readFromTestHandler(src))
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	srv.Close()
	if resp.StatusCode != wantStatus || !strings.Contains(buf.String(), fmt.Sprintf(`"status":%d`, wantStatus)) {
		t.Fatalf("wire=%d log=%s, want %d", resp.StatusCode, buf.String(), wantStatus)
	}
}

func TestLoggingReadFromLazyCommitWire(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source io.Reader
		status int
	}{
		{"failure", firstReadFailure{}, http.StatusServiceUnavailable},
		{"empty", fileLike(""), http.StatusNotFound},
		{"body", fileLike("body"), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) { checkReadFromWire(t, nil, tc.source, tc.status) })
	}
}

func TestLoggingReadFromMiddlewareChainWire(t *testing.T) {
	layers := []struct {
		name string
		wrap Middleware
	}{{"metrics", MetricsMiddleware(NewMetrics())}, {"tracing", Tracing()}}
	sources := []struct {
		name   string
		source func() io.Reader
		status int
	}{
		{"empty", func() io.Reader { return fileLike("") }, http.StatusNotFound},
		{"failure", func() io.Reader { return firstReadFailure{} }, http.StatusServiceUnavailable},
		{"body", func() io.Reader { return fileLike("body") }, http.StatusOK},
	}
	for _, l := range layers {
		for _, tc := range sources {
			t.Run(l.name+"/"+tc.name, func(t *testing.T) { checkReadFromWire(t, l.wrap, tc.source(), tc.status) })
		}
	}
}

func TestWrappersKeepReadFrom(t *testing.T) {
	_ = spanRecordingTracer(t)
	serve := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if _, err := io.Copy(w, fileLike("file body")); err != nil {
			t.Errorf("copy: %v", err)
		}
	})
	for name, mw := range map[string]Middleware{
		"metrics": MetricsMiddleware(NewMetrics()),
		"tracing": Tracing(),
		"cors":    CORS(CORSConfig{AllowedOrigins: []string{"*"}}),
	} {
		t.Run(name, func(t *testing.T) {
			rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
			req := httptest.NewRequest(http.MethodGet, "/f", nil)
			req.Header.Set("Origin", "https://a.example")
			mw(serve).ServeHTTP(rec, req)
			if !rec.readFrom || rec.Body.String() != "file body" {
				t.Fatalf("readFrom=%v body=%q", rec.readFrom, rec.Body.String())
			}
			if name == "cors" && rec.Header().Get("Access-Control-Allow-Credentials") != "" {
				t.Fatal("ReadFrom skipped wildcard credentials strip")
			}
		})
	}
}

func TestMetricsReadFromLatchesStatus(t *testing.T) {
	m := NewMetrics()
	h := MetricsMiddleware(m)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(w, fileLike("x"))
		w.WriteHeader(http.StatusInternalServerError)
	}))
	h.ServeHTTP(&readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/f", nil))
	body := scrapeMetrics(m)
	if !strings.Contains(body, `status="200"`) || strings.Contains(body, `status="500"`) {
		t.Fatalf("want status=200 only:\n%s", body)
	}
}

func TestPartialReadFromPanicPreservesCommittedStatus(t *testing.T) {
	spans := spanRecordingTracer(t)
	m := NewMetrics()
	h := MetricsMiddleware(m)(Tracing()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(w, &panicAfterChunk{})
	})))
	rec, recovered := serveRecovered(h)
	if recovered == nil || rec.Code != http.StatusOK || rec.Body.String() != "x" {
		t.Fatalf("panic=%v status=%d body=%q", recovered, rec.Code, rec.Body.String())
	}
	if body := scrapeMetrics(m); !strings.Contains(body, `status="200"`) || strings.Contains(body, `status="500"`) {
		t.Errorf("metrics lost committed status:\n%s", body)
	}
	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("spans=%d, want 1", len(ended))
	}
	if v, ok := spanAttr(ended[0], "http.status_code"); !ok || v.AsInt64() != http.StatusOK {
		t.Errorf("span status ok=%v val=%v, want 200", ok, v)
	}
}

func TestReadFromPreservesContentTypeSniffing(t *testing.T) {
	for _, mw := range []Middleware{MetricsMiddleware(NewMetrics()), Tracing()} {
		srv := httptest.NewServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.Copy(w, fileLike("<!doctype html><html><body>asset</body></html>"))
		})))
		client := srv.Client()
		client.Timeout = 5 * time.Second
		resp, err := client.Get(srv.URL)
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		srv.Close()
		if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("Content-Type=%q, want HTML", ct)
		}
	}
}

func TestInvalidCodePanicRecordedAs500(t *testing.T) {
	invalid := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(0) })
	t.Run("metrics", func(t *testing.T) {
		m := NewMetrics()
		if _, v := serveRecovered(MetricsMiddleware(m)(invalid)); v == nil {
			t.Fatal("WriteHeader(0) did not panic")
		}
		if body := scrapeMetrics(m); !strings.Contains(body, `status="500"`) {
			t.Fatalf("want status=500:\n%s", body)
		}
	})
	t.Run("tracing", func(t *testing.T) {
		sr := spanRecordingTracer(t)
		if _, v := serveRecovered(Tracing()(invalid)); v == nil {
			t.Fatal("WriteHeader(0) did not panic")
		}
		if v, _ := spanAttr(sr.Ended()[0], "http.status_code"); v.AsInt64() != http.StatusInternalServerError {
			t.Fatalf("span http.status_code = %d, want 500", v.AsInt64())
		}
	})
}

// --- Log & Trace scrubbing / bounding ---

func TestSampledLogging_SanitizesMethod(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusOK} {
		var buf strings.Builder
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		h := SampledLoggingFn(2, time.Hour, func() *slog.Logger { return logger })(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Method = "GE\r\nT\x1b]"
		serveReq(h, req)
		out := buf.String()
		if strings.Contains(out, "GE\r\nT") || strings.Contains(out, "\x1b") || !strings.Contains(out, "GE%0d%0aT%1b]") {
			t.Fatalf("status=%d unsanitized method: %q", status, out)
		}
	}
}

func TestLogging_SanitizesMethod(t *testing.T) {
	var buf strings.Builder
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Method = "GE\r\nT"
	serveReq(LoggingWithWriter(&buf)(okHandler), req)
	if strings.Contains(buf.String(), "GE\r\nT") {
		t.Fatalf("logger emitted raw CRLF method: %q", buf.String())
	}
}

func TestLogging_LogInjection(t *testing.T) {
	var buf strings.Builder
	serveReq(LoggingWithWriter(&buf)(okHandler), httptest.NewRequest(http.MethodGet, "/test%0d%0aFAKE-ENTRY:+error=system+compromised", nil))
	if out := buf.String(); strings.Contains(out, "FAKE-ENTRY") && !strings.Contains(out, "/test%0d%0a") {
		t.Errorf("URL-decoded newline in log: %q", out)
	}
}

func TestLogging_LongPathTruncated(t *testing.T) {
	var buf strings.Builder
	longSeg := strings.Repeat("A", 10000)
	serveReq(LoggingWithWriter(&buf)(okHandler), httptest.NewRequest(http.MethodGet, "/"+longSeg, nil))
	if strings.Contains(buf.String(), longSeg) {
		t.Error("full 10KB path logged unbounded")
	}
}

type logSink struct {
	name    string
	handler http.Handler
	async   bool
}

func requestLogSinks() []logSink {
	return []logSink{
		{"logging", Logging()(okHandler), false},
		{"recovery", Recovery()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })), false},
		{"timeout", Timeout(50 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			panic("late")
		})), true},
	}
}

func sinkAttr(cap *scrubtest.Sink, key string, async bool) string {
	if async {
		return waitSinkAttr(cap, key)
	}
	return cap.Get(key)
}

func checkLogSinkScrub(t *testing.T, cap *scrubtest.Sink, sk logSink) {
	for _, b := range []byte{'\r', '\n', 0x00, 0x7f} {
		cap.Reset()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = "/test" + string(b) + "END"
		req.Method = "GE" + string(b) + "T"
		serveReq(sk.handler, req)
		gotPath := sinkAttr(cap, "path", sk.async)
		if gotPath == "" || strings.ContainsRune(gotPath, rune(b)) {
			t.Errorf("byte=%#x: bad path attr %q", b, gotPath)
		}
		if gotMethod := cap.Get("method"); strings.ContainsRune(gotMethod, rune(b)) {
			t.Errorf("byte=%#x: raw control byte in method attr %q", b, gotMethod)
		}
	}
	cap.Reset()
	longSeg := strings.Repeat("A", 10000)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL.Path = "/" + longSeg
	serveReq(sk.handler, req)
	if got := sinkAttr(cap, "path", sk.async); strings.Contains(got, longSeg) {
		t.Errorf("10KB path logged unbounded: %d bytes", len(got))
	}
}

func TestLogSinksScrubAndBound(t *testing.T) {
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)
	for _, sk := range requestLogSinks() {
		t.Run(sk.name, func(t *testing.T) { checkLogSinkScrub(t, cap, sk) })
	}
}

func TestScrubControlBytes_FullC0Range(t *testing.T) {
	for b := range byte(0x20) {
		if out := textsafe.ScrubControlBytes("x" + string(b) + "y"); strings.ContainsRune(out, rune(b)) {
			t.Errorf("byte %#02x survived raw: %q", b, out)
		}
	}
	if out := textsafe.ScrubControlBytes("x\x7fy"); strings.ContainsRune(out, 0x7f) {
		t.Errorf("DEL survived raw: %q", out)
	}
}

func TestLogSinks_BoundMethod(t *testing.T) {
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)
	for _, sk := range requestLogSinks() {
		t.Run(sk.name, func(t *testing.T) {
			cap.Reset()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Method = strings.Repeat("X", 10000)
			serveReq(sk.handler, req)
			got := sinkAttr(cap, "method", sk.async)
			if got == "" || len(got) > maxRecoveryMethodLen {
				t.Errorf("method attr len=%d, want 1..%d", len(got), maxRecoveryMethodLen)
			}
		})
	}
}

type spanRequestValues struct{ name, method, target, route string }

func recordSpanRequestValues(t *testing.T, method, path string) spanRequestValues {
	t.Helper()
	rec := spanRecordingTracer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Method, req.URL.Path = method, path
	serveReq(Tracing()(okHandler), req)
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	out := spanRequestValues{name: spans[0].Name()}
	if v, ok := spanAttr(spans[0], "http.method"); ok {
		out.method = v.Emit()
	}
	if v, ok := spanAttr(spans[0], "http.target"); ok {
		out.target = v.Emit()
	}
	if v, ok := spanAttr(spans[0], "http.route"); ok {
		out.route = v.Emit()
	}
	return out
}

func TestTraceSpanBoundsRequestValues(t *testing.T) {
	for _, tc := range []struct{ name, method, path string }{
		{"ordinary", http.MethodGet, "/orders/1"},
		{"long path", http.MethodGet, "/" + strings.Repeat("A", 10000)},
		{"long method", strings.Repeat("X", 10000), "/"},
		{"CR then long path", http.MethodGet, "/x\r" + strings.Repeat("A", 10000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := recordSpanRequestValues(t, tc.method, tc.path)
			if tc.name == "ordinary" {
				if got.name != "HTTP GET unmatched" || got.method != http.MethodGet || got.target != "/orders/1" {
					t.Fatalf("ordinary span: %+v", got)
				}
				return
			}
			methodLen := len(got.name) - len("HTTP ") - len(" ") - len(got.route)
			if methodLen > maxRecoveryMethodLen || len(got.method) > maxRecoveryMethodLen || len(got.target) > maxRecoveryPathLen ||
				strings.ContainsAny(got.method+got.target+got.name, "\r\n") {
				t.Errorf("unbounded/unscrubbed span: %+v", got)
			}
		})
	}
}

func assertEncodeBeforeTruncate(t *testing.T, h http.Handler, async bool) {
	t.Helper()
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)
	serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	got := sinkAttr(cap, "error", async)
	if got == "" || len(got) > maxRecoveryPanicLen || strings.ContainsRune(got, '\r') {
		t.Fatalf("bad error attr: len=%d val=%q", len(got), got)
	}
}

func TestRecovery_EncodeBeforeTruncate(t *testing.T) {
	h := Recovery()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(strings.Repeat("\ra", 2*maxRecoveryPanicLen))
	}))
	assertEncodeBeforeTruncate(t, h, false)
}

func TestTimeout_EncodeBeforeTruncate(t *testing.T) {
	h := Timeout(50 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		panic(strings.Repeat("\ra", 2*maxRecoveryPanicLen))
	}))
	assertEncodeBeforeTruncate(t, h, true)
}

func hasInvisibleChar(s string) bool {
	for _, r := range s {
		if (r >= 0x80 && r <= 0x9F) || (r >= 0x200B && r <= 0x200F) || r == 0xFEFF || r == 0x2060 ||
			(r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return true
		}
	}
	return false
}

func checkInvisibleHandler(t *testing.T, targets []string, build func(*slog.Logger) http.Handler) {
	var buf bytes.Buffer
	h := build(slog.New(slog.NewJSONHandler(&buf, nil)))
	for _, target := range targets {
		serveReq(h, httptest.NewRequest(http.MethodGet, target, nil))
	}
	if hasInvisibleChar(buf.String()) {
		t.Errorf("emitted raw C1/zero-width/bidi chars: %q", buf.String())
	}
}

func checkInvisibleTracing(t *testing.T, targets []string) {
	rec := spanRecordingTracer(t)
	h := Tracing()(okHandler)
	for _, target := range targets {
		serveReq(h, httptest.NewRequest(http.MethodGet, target, nil))
	}
	for _, span := range rec.Ended() {
		if hasInvisibleChar(span.Name()) {
			t.Errorf("span name has invisible chars: %q", span.Name())
		}
		for _, kv := range span.Attributes() {
			if hasInvisibleChar(kv.Value.Emit()) {
				t.Errorf("span attr %q has invisible chars: %q", kv.Key, kv.Value.Emit())
			}
		}
	}
}

func TestLogTraceScrubInvisibleChars(t *testing.T) {
	targets := []string{"/x%E2%80%AEadmin", "/x%C2%9B31m", "/x%C2%85entry", "/x%E2%80%8B"}
	t.Run("LoggingFn path attr", func(t *testing.T) {
		checkInvisibleHandler(t, targets, func(l *slog.Logger) http.Handler {
			return LoggingFn(func() *slog.Logger { return l })(okHandler)
		})
	})
	t.Run("RecoveryFn panic and path attrs", func(t *testing.T) {
		checkInvisibleHandler(t, targets, func(l *slog.Logger) http.Handler {
			return RecoveryFn(func() *slog.Logger { return l })(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				panic("boom " + r.URL.Path)
			}))
		})
	})
	t.Run("Tracing span name and attributes", func(t *testing.T) { checkInvisibleTracing(t, targets) })
	t.Run("Idempotency Finish-failure key attr", func(t *testing.T) {
		var buf bytes.Buffer
		h := Idempotency(IdempotencyConfig{
			Store: invisibleFinishFailStore{}, Principal: testPrincipal,
			Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
		})(okHandler)
		for _, target := range targets {
			decoded, err := url.PathUnescape(strings.TrimPrefix(target, "/x"))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader("{}"))
			req.Header.Set(IdempotencyKeyHeader, "k"+decoded)
			serveReq(h, req)
		}
		if hasInvisibleChar(buf.String()) {
			t.Errorf("idempotency Finish-failure log has invisible chars: %q", buf.String())
		}
	})
}

// --- Metrics & Collectors ---

func TestMetrics_RecordsRequests(t *testing.T) {
	m := NewMetrics()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /posts/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /posts", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	h := MetricsMiddleware(m)(mux)
	for range 3 {
		if rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/posts/p1", nil)); rec.Code != 200 {
			t.Fatalf("got %d", rec.Code)
		}
	}
	if rec := serveReq(h, httptest.NewRequest(http.MethodPost, "/posts", nil)); rec.Code != 201 {
		t.Fatalf("got %d", rec.Code)
	}
	body := scrapeMetrics(m)
	for _, want := range []string{
		`http_requests_total{method="GET",route="GET /posts/{id}",status="200"} 3`,
		`http_requests_total{method="POST",route="POST /posts",status="201"} 1`,
		"http_request_duration_ms_bucket",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
}

func TestMetrics_HistogramBucketBoundaries(t *testing.T) {
	m := NewMetrics()
	m.record("GET", "/route", 200, 2*time.Millisecond)
	m.record("GET", "/route", 200, 7*time.Millisecond)
	m.record("GET", "/route", 200, 600*time.Millisecond)
	body := scrapeMetrics(m)
	for _, want := range []string{
		`http_request_duration_ms_bucket{route="/route",le="5"} 1`,
		`http_request_duration_ms_bucket{route="/route",le="10"} 2`,
		`http_request_duration_ms_bucket{route="/route",le="1000"} 3`,
		`http_request_duration_ms_count{route="/route"} 3`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
}

func TestMetrics_ConcurrentSafe(t *testing.T) {
	m := NewMetrics()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hot", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := MetricsMiddleware(m)(mux)
	const n = 200
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { serveReq(h, httptest.NewRequest(http.MethodGet, "/hot", nil)) })
	}
	wg.Wait()
	want := fmt.Sprintf(`http_requests_total{method="GET",route="GET /hot",status="200"} %d`, n)
	if body := scrapeMetrics(m); !strings.Contains(body, want) {
		t.Fatalf("missing %q:\n%s", want, body)
	}
}

func TestMetrics_ResponseWriterImplementsFlusher(t *testing.T) {
	assertWriterIfaces(t, MetricsMiddleware(NewMetrics()), true, false)
}

func TestMetrics_UnmatchedRoute(t *testing.T) {
	m := NewMetrics()
	rec := serveReq(MetricsMiddleware(m)(http.NotFoundHandler()), httptest.NewRequest(http.MethodGet, "/no-such-thing", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(scrapeMetrics(m), `route="unmatched"`) {
		t.Fatalf("code=%d metrics=%s", rec.Code, scrapeMetrics(m))
	}
}

func TestMetrics_CollectorAppearsInScrape(t *testing.T) {
	m := NewMetrics()
	m.RegisterCollector("queue", func(w io.Writer) {
		_, _ = io.WriteString(w, "# HELP queue_depth Jobs waiting to be processed.\n# TYPE queue_depth gauge\nqueue_depth{lane=\"ingest\"} 7\n")
	})
	body := scrapeMetrics(m)
	for _, want := range []string{"# TYPE http_requests_total counter", `queue_depth{lane="ingest"} 7`, "# HELP queue_depth Jobs waiting to be processed.\n"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q:\n%s", want, body)
		}
	}
}

func TestMetrics_CollectorsOrderedByName(t *testing.T) {
	m := NewMetrics()
	m.RegisterCollector("zeta", func(w io.Writer) { _, _ = io.WriteString(w, "zeta_line\n") })
	m.RegisterCollector("alpha", func(w io.Writer) { _, _ = io.WriteString(w, "alpha_line\n") })
	body := scrapeMetrics(m)
	if i, j := strings.Index(body, "alpha_line"), strings.Index(body, "zeta_line"); i < 0 || j < 0 || i > j {
		t.Fatalf("collectors not ordered alpha-before-zeta:\n%s", body)
	}
}

func TestMetrics_RegisterCollectorReplaces(t *testing.T) {
	m := NewMetrics()
	m.RegisterCollector("x", func(w io.Writer) { _, _ = io.WriteString(w, "x_old\n") })
	m.RegisterCollector("x", func(w io.Writer) { _, _ = io.WriteString(w, "x_new\n") })
	body := scrapeMetrics(m)
	if strings.Contains(body, "x_old") || !strings.Contains(body, "x_new") {
		t.Fatalf("unexpected collector replace output:\n%s", body)
	}
}

func TestMetrics_ConcurrentRegisterAndScrape(t *testing.T) {
	m := NewMetrics()
	h := MetricsHandler(m)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			m.RegisterCollector(fmt.Sprintf("churn%d", i%8), func(w io.Writer) { _, _ = io.WriteString(w, "churn 1\n") })
		}
	}()
	for range 500 {
		serveReq(h, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	}
	close(stop)
	<-done
}

func TestMetricsBoundsMethodCardinality(t *testing.T) {
	m := NewMetrics()
	h := MetricsMiddleware(m)(okHandler)
	serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, tok := range []string{"FOOBAR", "X1", "X2", "ZZZZZ", "AAAA", "BBBB", "CCCC", "DDDD"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Method = tok
		serveReq(h, req)
	}
	for i := range 1000 {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Method = "M" + strings.Repeat("z", i%7) + string(rune('A'+i%26)) + string(rune('0'+i%10))
		serveReq(h, req)
	}
	m.mu.Lock()
	keys := len(m.counters)
	methods := map[string]struct{}{}
	for k := range m.counters {
		methods[k.Method] = struct{}{}
	}
	m.mu.Unlock()
	if _, ok := methods["other"]; !ok || len(methods) > 2 || keys > 4 {
		t.Fatalf("unbounded method cardinality: keys=%d methods=%v", keys, methods)
	}
}

func checkCollectorPanicIsolation(t *testing.T, badName string, badFn CollectorFunc, forbid string) {
	t.Helper()
	m := NewMetrics()
	m.RegisterCollector("aaa_good", func(w io.Writer) { fmt.Fprintln(w, "good_metric 42") })
	m.RegisterCollector(badName, badFn)
	m.RegisterCollector("zzz_also_good", func(w io.Writer) { fmt.Fprintln(w, "also_good_metric 7") })
	rec := serveReq(MetricsHandler(m), httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "good_metric 42") || !strings.Contains(body, "also_good_metric 7") {
		t.Fatalf("scrape status=%d body:\n%s", rec.Code, body)
	}
	if forbid != "" && strings.Contains(body, forbid) {
		t.Errorf("leaked %q into scrape:\n%s", forbid, body)
	}
}

func TestMetricsCollectorPanicIsolated(t *testing.T) {
	checkCollectorPanicIsolation(t, "bad", func(io.Writer) { panic("collector explosion") }, "")
}

func TestMetricsCollectorPanicDiscardsPartialOutput(t *testing.T) {
	checkCollectorPanicIsolation(t, "partial", func(w io.Writer) {
		fmt.Fprint(w, `partial_metric{label="x"} `)
		panic("mid-write explosion")
	}, "partial_metric")
}

func TestMetrics_UnmatchedPathsOneRouteLabel(t *testing.T) {
	m := NewMetrics()
	h := MetricsMiddleware(m)(okHandler)
	send := func(method, target string) {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatalf("parse %q: %v", target, err)
		}
		serveReq(h, &http.Request{Method: method, URL: u, Header: http.Header{}, Body: http.NoBody, Host: u.Host, RequestURI: target})
	}
	for _, p := range []string{"/a%0d%0aX-Forged:%201", `/x"},evil="1`, `/unmatched/metric",status="200`, "/%C3%A9%E4%B8%AD", strings.Repeat("/seg", 2000)} {
		send(http.MethodGet, p)
	}
	for _, meth := range []string{"G\x01T", "FAKEMETHOD"} {
		send(meth, "/m")
	}
	body := scrapeMetrics(m)
	routes := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if _, rest, ok := strings.Cut(line, `route="`); ok {
			if val, _, ok := strings.Cut(rest, `"`); ok {
				routes[val] = true
			}
		}
	}
	if len(routes) != 1 || !routes["unmatched"] || strings.Contains(body, "/seg") {
		t.Fatalf("unexpected routes=%v body=%s", routes, body)
	}
	if i := strings.IndexFunc(body, func(r rune) bool { return (r < 0x20 && r != '\n') || r == 0x7f }); i >= 0 {
		t.Fatalf("control byte at %d", i)
	}
}

func TestCollectorPanicRedScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	if out := runCollectorSafely("red_probe", func(io.Writer) { panic("boom \x1b]0;pwned \u202e and \u009bCSI") }); out != nil {
		t.Fatal("panicking collector contributed output")
	}
	got := sink.Get("error")
	if got == "" || !strings.Contains(got, "boom") || !strings.Contains(got, "pwned") {
		t.Fatalf("unexpected error attr %q", got)
	}
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("raw %q in error attr %q", bad, got)
		}
	}
}

// --- Observe, Tracing, Recovery, Panics ---

func TestObserveSeesEveryRequestOnce(t *testing.T) {
	var seen []Observation
	obs := Observe(func(o Observation) { seen = append(seen, o) })
	serve := func(h http.HandlerFunc) *httptest.ResponseRecorder {
		return serveReq(Recovery()(obs(h)), httptest.NewRequest(http.MethodGet, "/a", nil))
	}
	serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	serve(func(http.ResponseWriter, *http.Request) {})
	if w := serve(func(http.ResponseWriter, *http.Request) { panicsHere() }); w.Code != http.StatusInternalServerError {
		t.Errorf("Recovery answered %d", w.Code)
	}
	if len(seen) != 3 {
		t.Fatalf("%d observations", len(seen))
	}
	for i, want := range []int{http.StatusTeapot, http.StatusOK, http.StatusInternalServerError} {
		if seen[i].Status != want || seen[i].Request.URL.Path != "/a" || seen[i].Started.IsZero() {
			t.Errorf("obs %d = %+v, want status %d", i, seen[i], want)
		}
	}
	if o := seen[2]; o.Panic != "boom" || !strings.HasPrefix(o.Stack, "github.com/DonaldMurillo/gofastr/core/middleware.panicsHere") {
		t.Errorf("panic=%v stack=%s", o.Panic, o.Stack)
	}
	if seen[0].Panic != nil || seen[0].Stack != "" {
		t.Errorf("non-panic has %v %q", seen[0].Panic, seen[0].Stack)
	}
}

func TestNoteRouteNamesTheSpan(t *testing.T) {
	rec := spanRecordingTracer(t)
	noting := func(routes ...string) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			for _, route := range routes {
				NoteRoute(r.Context(), route)
			}
		})
	}
	h := http.NewServeMux()
	h.Handle("GET /orders/{id}", Tracing()(noting("/ignored")))
	h.Handle("/", Tracing()(noting("/pages/{slug}", "/later")))
	h.Handle("/files/{path...}", Tracing()(noting("/files/by-name")))
	h.Handle("/static/", Tracing()(noting()))

	for _, c := range []struct{ path, name, route string }{
		{"/orders/42", "HTTP GET GET /orders/{id}", "GET /orders/{id}"},
		{"/pages/about", "HTTP GET /pages/{slug}", "/pages/{slug}"},
		{"/files/a/b.txt", "HTTP GET /files/by-name", "/files/by-name"},
		{"/static/app.css", "HTTP GET /static/", "/static/"},
	} {
		serveReq(h, httptest.NewRequest(http.MethodGet, c.path, nil))
		got := rec.Ended()[len(rec.Ended())-1]
		routeVal, _ := spanAttr(got, "http.route")
		if got.Name() != c.name || routeVal.AsString() != c.route {
			t.Errorf("%s: span=%q route=%q, want %q %q", c.path, got.Name(), routeVal.AsString(), c.name, c.route)
		}
	}
	serveReq(Tracing()(noting()), httptest.NewRequest(http.MethodGet, "/x", nil))
	if got := rec.Ended()[len(rec.Ended())-1].Name(); got != "HTTP GET unmatched" {
		t.Errorf("unmatched span=%q", got)
	}
	NoteRoute(httptest.NewRequest(http.MethodGet, "/x", nil).Context(), "/x")
}

func TestTracing_BadTraceparentGetsFreshTrace(t *testing.T) {
	const attackerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	shapes := []string{
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-" + attackerTrace + "-0000000000000000-01",
		"00-" + attackerTrace[:31] + "-00f067aa0ba902b7-01",
		"zz-" + attackerTrace + "-00f067aa0ba902b7-01",
		"00-4bf9zz3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	}
	for _, tp := range shapes {
		t.Run(tp, func(t *testing.T) {
			rec := spanRecordingTracer(t)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("traceparent", tp)
			serveReq(Tracing()(okHandler), req)
			spans := rec.Ended()
			if len(spans) != 1 || !spans[0].SpanContext().TraceID().IsValid() || spans[0].SpanContext().TraceID().String() == attackerTrace {
				t.Fatalf("bad traceparent produced unexpected span: %v", spans)
			}
		})
	}
}

func checkTracingHeaderInjection(t *testing.T, tp, ts, bag string, expectInjected bool) {
	_ = spanRecordingTracer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for k, v := range map[string]string{"traceparent": tp, "tracestate": ts, "baggage": bag} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	rec := serveReq(Tracing()(okHandler), req)
	for k, vs := range rec.Header() {
		for _, v := range vs {
			if textsafe.ContainsUnsafe(v) {
				t.Fatalf("response header %q carries control bytes: %q", k, v)
			}
		}
	}
	if expectInjected && rec.Header().Get("traceparent") == "" {
		t.Fatal("valid trace context not injected")
	}
}

func TestTracing_InjectedHeadersNoCtrlBytes(t *testing.T) {
	const validTP = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	prevProp := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() { otel.SetTextMapPropagator(prevProp) })

	for _, tc := range []struct {
		name, tp, ts, bag string
		inject            bool
	}{
		{"ctrl byte in tracestate", validTP, "a=b\x01c", "", false},
		{"DEL in tracestate", validTP, "a=b\x7fc", "", false},
		{"ctrl byte in baggage", validTP, "", "k=\x01v", false},
		{"DEL in baggage", validTP, "", "k=\x7fv", false},
		{"junk traceparent", "not-a-traceparent", "", "", false},
		{"valid triple injects", validTP, "congo=congos", "k=v", true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkTracingHeaderInjection(t, tc.tp, tc.ts, tc.bag, tc.inject) })
	}
}

func TestTracing_SpanAttrsScrubControlBytes(t *testing.T) {
	rec := spanRecordingTracer(t)
	req := httptest.NewRequest(http.MethodGet, "/ok%0d%0afake-entry", nil)
	req.Method = "GET\x01"
	serveReq(Tracing()(okHandler), req)
	spans := rec.Ended()
	if len(spans) != 1 || textsafe.ContainsUnsafe(spans[0].Name()) {
		t.Fatalf("unsafe span name: %v", spans)
	}
	for _, kv := range spans[0].Attributes() {
		if textsafe.ContainsUnsafe(kv.Value.Emit()) {
			t.Errorf("span attr %q carries control bytes: %q", kv.Key, kv.Value.Emit())
		}
	}
}

func TestTimeoutPanicKeepsHandlerStack(t *testing.T) {
	logs := &scrubtest.Sink{}
	h := RecoveryFn(func() *slog.Logger { return slog.New(logs) })(Timeout(time.Minute)(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panicSiteForStackTest() }),
	))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError || logs.Get("error") != "deep handler bug" || !strings.Contains(logs.Get("stack"), "panicSiteForStackTest") {
		t.Fatalf("code=%d err=%q stack=%s", rec.Code, logs.Get("error"), logs.Get("stack"))
	}
}

func TestTimeoutLatePanicLogsStack(t *testing.T) {
	logs := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, logs)
	h := Timeout(30 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		panicSiteForStackTest()
	}))
	serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	if stack := waitSinkAttr(logs, "stack"); !strings.Contains(stack, "panicSiteForStackTest") {
		t.Fatalf("late-panic stack missing panicSiteForStackTest:\n%s", stack)
	}
}

func TestMetricsCountsPanickedRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want string
	}{
		"before the response": {func(http.ResponseWriter, *http.Request) { panic("boom") }, `status="500"`},
		"after a 201":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated); panic("boom") }, `status="201"`},
	} {
		t.Run(name, func(t *testing.T) {
			m := NewMetrics()
			if _, v := serveRecovered(MetricsMiddleware(m)(tc.h)); v != "boom" {
				t.Fatalf("recovered %v, want boom", v)
			}
			if body := scrapeMetrics(m); !strings.Contains(body, tc.want) {
				t.Fatalf("missing %s:\n%s", tc.want, body)
			}
		})
	}
}

func assertPanickedSpan(t *testing.T, span sdktrace.ReadOnlySpan, wantStatus int64) {
	t.Helper()
	if span.Status().Code != codes.Error || span.Status().Description != "" {
		t.Fatalf("span status %+v, want Error with empty description", span.Status())
	}
	if v, _ := spanAttr(span, "http.status_code"); v.AsInt64() != wantStatus {
		t.Fatalf("span status = %d, want %d", v.AsInt64(), wantStatus)
	}
	if v, _ := spanAttr(span, "error.type"); v.AsString() != tracing.ErrorTypePanic {
		t.Errorf("error.type = %q, want %q", v.AsString(), tracing.ErrorTypePanic)
	}
	for _, ev := range span.Events() {
		for _, kv := range ev.Attributes {
			if kv.Key == "exception.message" {
				t.Fatalf("leaked panic text in exception.message: %q", kv.Value.AsString())
			}
		}
	}
}

func TestTracingMarksPanickedSpan(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want int64
	}{
		"before the response": {func(http.ResponseWriter, *http.Request) { panic("boom") }, http.StatusInternalServerError},
		"after a 200":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK); panic("boom") }, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			sr := spanRecordingTracer(t)
			if _, v := serveRecovered(Tracing()(tc.h)); v != "boom" {
				t.Fatalf("recovered %v", v)
			}
			spans := sr.Ended()
			if len(spans) != 1 {
				t.Fatalf("spans = %d", len(spans))
			}
			assertPanickedSpan(t, spans[0], tc.want)
		})
	}
}

func spanStack(t *testing.T, build func() http.Handler) (string, any) {
	t.Helper()
	sr := spanRecordingTracer(t)
	_, v := serveRecovered(build())
	spans := sr.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	var stack string
	n := 0
	for _, kv := range spans[0].Attributes() {
		if kv.Key == "exception.stacktrace" {
			stack = kv.Value.AsString()
			n++
		}
	}
	if n > 1 {
		t.Fatalf("%d exception.stacktrace attributes", n)
	}
	return stack, v
}

func TestTracingSpanCarriesThePanicsStack(t *testing.T) {
	panics := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panicSiteForStackTest() })
	stack, v := spanStack(t, func() http.Handler { return Tracing()(panics) })
	if v != "deep handler bug" || !strings.HasPrefix(stack, "github.com/DonaldMurillo/gofastr/core/middleware.panicSiteForStackTest(") || !strings.Contains(stack, "observability_test.go:") {
		t.Fatalf("v=%v stack:\n%s", v, stack)
	}
	for _, noise := range []string{"runtime/debug.Stack", "[running]", "\npanic("} {
		if strings.Contains(stack, noise) {
			t.Errorf("stack still holds %q:\n%s", noise, stack)
		}
	}
	if stack, v = spanStack(t, func() http.Handler { return Tracing()(Timeout(time.Minute)(panics)) }); v == nil || !strings.Contains(stack, "panicSiteForStackTest") {
		t.Fatalf("through Timeout: v=%v stack=%s", v, stack)
	}
	sr := spanRecordingTracer(t)
	serveReq(Tracing()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })), httptest.NewRequest(http.MethodGet, "/", nil))
	if _, ok := spanAttr(sr.Ended()[0], "exception.stacktrace"); ok {
		t.Fatal("non-panicking 500 carries exception.stacktrace")
	}
}

func TestPanicOriginCutsAndBounds(t *testing.T) {
	const top = "goroutine 7 [running]:\nruntime/debug.Stack()\n\t/go/debug/stack.go:26 +0x5e\nmw.func1()\n\t/mw.go:9 +0x1\n"
	const origin = "app.handler(...)\n\t/app/h.go:12 +0x2\nnet/http.HandlerFunc.ServeHTTP(...)\n\t/go/http/server.go:1 +0x3\n"
	for name, c := range map[string]struct{ in, want string }{
		"a panic's stack":        {top + "panic({0x1, 0x2})\n\t/go/runtime/panic.go:860 +0x13a\n" + origin, origin},
		"no panic frame":         {top + origin, top + origin},
		"nothing after it":       {top + "panic({0x1, 0x2})\n\t/go/runtime/panic.go:860 +0x13a\n", top + "panic({0x1, 0x2})\n\t/go/runtime/panic.go:860 +0x13a\n"},
		"a panic within a panic": {top + "panic({0x1})\n\t/p.go:1\nmw.again()\n\t/mw.go:20\npanic({0x2})\n\t/p.go:1\n" + origin, origin},
		"empty":                  {"", ""},
	} {
		if got := panicOrigin([]byte(c.in)); got != c.want {
			t.Errorf("%s: got %q want %q", name, got, c.want)
		}
	}
	long := panicOrigin([]byte(top + "panic(1)\n\t/p.go:1\n" + strings.Repeat("app.deep(...)\n\t/app/deep.go:1 +0x1\n", 2000)))
	if len(long) > maxSpanStackLen+64 || !strings.HasPrefix(long, "app.deep(") {
		t.Errorf("deep stack len=%d over cap %d", len(long), maxSpanStackLen)
	}
}

func TestRecoveryLogCarriesTracingSpanContext(t *testing.T) {
	sr := spanRecordingTracer(t)
	capHandler := &traceIDCaptureHandler{Handler: &scrubtest.Sink{}}
	h := RecoveryFn(func() *slog.Logger { return slog.New(capHandler) })(
		Tracing()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("correlated kaboom") })),
	)
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/boom", nil))
	spans := sr.Ended()
	if rec.Code != http.StatusInternalServerError || len(spans) != 1 || capHandler.traceID != spans[0].SpanContext().TraceID().String() {
		t.Fatalf("code=%d spans=%d traceID=%q", rec.Code, len(spans), capHandler.traceID)
	}
}

func TestRecoveryLogsCyclicPanicValue(t *testing.T) {
	cyclic := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		m := map[string]any{}
		m["self"] = m
		panic(m)
	})
	for name, inner := range map[string]http.Handler{"recovery": cyclic, "recovery+tracing": Tracing()(cyclic)} {
		t.Run(name, func(t *testing.T) {
			logs := &scrubtest.Sink{}
			rec := serveReq(RecoveryFn(func() *slog.Logger { return slog.New(logs) })(inner), httptest.NewRequest(http.MethodPost, "/cyclic", nil))
			if rec.Code != http.StatusInternalServerError || logs.Get("error") != "<map[string]interface {}>" ||
				logs.Get("path") != "/cyclic" || logs.Get("method") != http.MethodPost {
				t.Fatalf("code=%d err=%q path=%q method=%q", rec.Code, logs.Get("error"), logs.Get("path"), logs.Get("method"))
			}
		})
	}
}

func TestTimeoutLatePanicLogsCyclicValue(t *testing.T) {
	logs := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, logs)
	h := Timeout(30 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		m := map[string]any{}
		m["self"] = m
		panic(m)
	}))
	serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := waitSinkAttr(logs, "error"); got != "<map[string]interface {}>" {
		t.Fatalf("late-panic error = %q", got)
	}
}

func TestPanicWrappersRenderCyclicValues(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	for _, err := range []error{handlerPanic{v: m}, abortedStream{v: m}} {
		if got := err.Error(); got != "<map[string]interface {}>" {
			t.Fatalf("%T.Error() = %q", err, got)
		}
	}
}

func TestTimeoutHijackPanicStillExpires(t *testing.T) {
	h := Timeout(50 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		func() { defer func() { _ = recover() }(); _, _, _ = w.(http.Hijacker).Hijack() }()
		time.Sleep(300 * time.Millisecond)
	}))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(panicHijackWriter{rec}, httptest.NewRequest(http.MethodGet, "/", nil))
		close(done)
	}()
	select {
	case <-done:
		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("status = %d, want 504", rec.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Timeout goroutine never returned")
	}
}

func TestMetricsPanickedStatusIsWhatTheClientGot(t *testing.T) {
	m := NewMetrics()
	h := RecoveryFn(nil)(Compress()(MetricsMiddleware(m)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("partial"))
		panic("boom")
	}))))
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	if rec := serveReq(h, req); rec.Code != http.StatusInternalServerError {
		t.Fatalf("client status = %d", rec.Code)
	}
	if out := scrapeMetrics(m); !strings.Contains(out, `status="500"`) {
		t.Fatalf("metrics missing status=500:\n%s", out)
	}
}

func TestTimeoutPanicUnwrapsToHandlerError(t *testing.T) {
	var got any
	outer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { got = recover() }()
			next.ServeHTTP(w, r)
		})
	}
	serveReq(outer(Timeout(time.Second)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(errSentinel) }))), httptest.NewRequest(http.MethodGet, "/", nil))
	if err, ok := got.(error); !ok || !errors.Is(err, errSentinel) {
		t.Fatalf("outer recover got %T %v", got, got)
	}
}

func TestRecoveryInvalidStatusStill500(t *testing.T) {
	srv := httptest.NewServer(RecoveryFn(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(0) })))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("connection cut: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 500 {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
}

func TestSQLIdempotencyPostgres_NonUTF8KeyIs400(t *testing.T) {
	db, table := pgIdemTable(t)
	s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyTable(table))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	_, _, berr := s.Begin(context.Background(), idemStoreKey("alice", "", "", "k\xff"), "fp")
	h := Idempotency(IdempotencyConfig{Store: s, Principal: func(*http.Request) string { return "alice" }})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) }),
	)
	req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader("{}"))
	req.Header.Set(IdempotencyKeyHeader, "order-\xff")
	if rec := serveReq(h, req); rec.Code != http.StatusBadRequest || !errors.Is(berr, errKeyNotUTF8) {
		t.Fatalf("code=%d berr=%v, want 400 and errKeyNotUTF8", rec.Code, berr)
	}
}

func TestRecoveryCutsCommittedResponse(t *testing.T) {
	flushThenPanic := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "partial-"+strings.Repeat("x", 2048))
		_ = http.NewResponseController(w).Flush()
		panic("boom")
	})
	chains := map[string]http.Handler{
		"recovery, bare flush": discardRecovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_ = http.NewResponseController(w).Flush()
			panic("boom")
		})),
		"recovery, flush": discardRecovery()(flushThenPanic),
		"recovery, write": discardRecovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "partial-")
			panic("boom")
		})),
		"recovery, implicit 200": discardRecovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "partial-")
			panic("boom")
		})),
		"recovery+timeout, flush": discardRecovery()(Timeout(time.Minute)(flushThenPanic)),
		"default chain, flush":    defaultChainFor(flushThenPanic),
	}
	for name, chain := range chains {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(chain)
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.Start()
			t.Cleanup(srv.Close)
			resp, err := srv.Client().Get(srv.URL + "/")
			if err != nil {
				return
			}
			defer resp.Body.Close()
			raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
			if bytes.Contains(raw, []byte("Internal Server Error")) || rerr == nil {
				t.Fatalf("status=%d body=%q readErr=%v: committed panic must cut connection", resp.StatusCode, raw, rerr)
			}
		})
	}
}

func TestTimeoutMarksStreamedPanicCut(t *testing.T) {
	for name, tc := range map[string]struct{ flush, wantCut bool }{"streamed": {true, true}, "buffered": {false, false}} {
		t.Run(name, func(t *testing.T) {
			_, v := serveRecovered(Timeout(time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "partial-")
				if tc.flush {
					_ = http.NewResponseController(w).Flush()
				}
				panic("boom")
			})))
			if val, _, cut := unwrapPanic(v); val != "boom" || cut != tc.wantCut {
				t.Fatalf("val=%v cut=%v, want boom %v", val, cut, tc.wantCut)
			}
		})
	}
}

func TestRecovery500AfterHintsOnly(t *testing.T) {
	h := discardRecovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</a.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		panic("boom")
	}))
	if code, _ := getFinal(t, h); code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", code)
	}
}

func TestRecovery500DropsHandlerRepresentationHeaders(t *testing.T) {
	h := discardRecovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range map[string]string{
			"Content-Encoding": "gzip", "Cache-Control": "public, max-age=31536000, immutable",
			"ETag": `"asset-v1"`, "Last-Modified": "Wed, 21 Oct 2015 07:28:00 GMT",
			"Content-Length": "123456", "Content-Type": "application/javascript",
			"Content-Range": "bytes 0-99/1000", "Accept-Ranges": "bytes",
			"Content-Disposition": `attachment; filename="app.js"`, "X-Request-Id": "req-1",
		} {
			w.Header().Set(k, v)
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "rotated"})
		panic("boom")
	}))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/app.3f2a.js", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	for _, k := range []string{"Content-Encoding", "ETag", "Last-Modified", "Content-Length", "Content-Range", "Accept-Ranges", "Content-Disposition"} {
		if v := rec.Header().Get(k); v != "" {
			t.Errorf("500 kept %s=%q", k, v)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Header().Get("Content-Type"), "javascript") ||
		!strings.Contains(rec.Header().Get("Set-Cookie"), "sid=rotated") || rec.Header().Get("X-Request-Id") != "req-1" {
		t.Errorf("unexpected 500 headers: %v", rec.Header())
	}
}

func TestRecoveryKeepsReaderFrom(t *testing.T) {
	var sawRF bool
	h := Recovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rf, ok := w.(io.ReaderFrom)
		sawRF = ok
		if ok {
			_, _ = rf.ReadFrom(strings.NewReader("file-bytes"))
		}
		panic("after the file")
	}))
	rec := httptest.NewRecorder()
	defer func() {
		if v := recover(); v != http.ErrAbortHandler || !sawRF || rec.Body.String() != "file-bytes" {
			t.Fatalf("recover=%v sawRF=%v body=%q", v, sawRF, rec.Body.String())
		}
	}()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
}

type capableRecorder struct {
	*httptest.ResponseRecorder
	hijacks int
	pushed  []string
}

var (
	errHijackReached = errors.New("hijack reached the connection")
	errNotOffered    = errors.New("writer does not offer the interface")
)

func (c *capableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c.hijacks++
	return nil, nil, errHijackReached
}

func (c *capableRecorder) Push(target string, _ *http.PushOptions) error {
	c.pushed = append(c.pushed, target)
	return nil
}

func flushHijackPushThrough(mw Middleware, under http.ResponseWriter) (hijackErr, pushErr error) {
	hijackErr, pushErr = errNotOffered, errNotOffered
	mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		if hj, ok := w.(http.Hijacker); ok {
			_, _, hijackErr = hj.Hijack()
		}
		if pu, ok := w.(http.Pusher); ok {
			pushErr = pu.Push("/app.css", nil)
		}
	})).ServeHTTP(under, httptest.NewRequest(http.MethodGet, "/", nil))
	return hijackErr, pushErr
}

func TestWrappersForwardFlushHijackAndPush(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		mw                   Middleware
		pushes               bool
		bareHijack, barePush error
	}{
		{"logging", LoggingFn(discardLogger), true, errNotOffered, errNotOffered},
		{"sampled logging", SampledLogging(2, time.Hour), true, errNotOffered, errNotOffered},
		{"discard logging", DiscardLogging(), true, errNotOffered, errNotOffered},
		{"recovery", discardRecovery(), true, http.ErrNotSupported, http.ErrNotSupported},
		{"metrics", MetricsMiddleware(NewMetrics()), true, http.ErrNotSupported, http.ErrNotSupported},
		{"cors", CORS(CORSConfig{}), false, errNoHijacker, errNotOffered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			under := &capableRecorder{ResponseRecorder: httptest.NewRecorder()}
			hijackErr, pushErr := flushHijackPushThrough(tc.mw, under)
			if !under.Flushed || under.hijacks != 1 || !errors.Is(hijackErr, errHijackReached) {
				t.Errorf("flushed=%v hijacks=%d hijackErr=%v; want the flush and hijack to reach the connection", under.Flushed, under.hijacks, hijackErr)
			}
			if tc.pushes && (pushErr != nil || len(under.pushed) != 1 || under.pushed[0] != "/app.css") {
				t.Errorf("push: err=%v reached=%v", pushErr, under.pushed)
			}
			bare := httptest.NewRecorder()
			hijackErr, pushErr = flushHijackPushThrough(tc.mw, bare)
			if !bare.Flushed || !errors.Is(hijackErr, tc.bareHijack) || !errors.Is(pushErr, tc.barePush) {
				t.Errorf("over a flush-only writer: flushed=%v hijack=%v push=%v; want %v, %v", bare.Flushed, hijackErr, pushErr, tc.bareHijack, tc.barePush)
			}
		})
	}
}
