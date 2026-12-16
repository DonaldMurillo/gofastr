package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

// A panicking request has to leave a trace an operator can follow: the
// stack of the code that panicked, a metrics sample, an error span.

//go:noinline
func panicSiteForStackTest() { panic("deep handler bug") }

// TestTimeoutPanicKeepsHandlerStack: Timeout runs the handler on its own
// goroutine and re-raised the panic VALUE on the request goroutine, so
// the stack Recovery logged was Timeout's re-raise site and never named
// the code that panicked. Timeout now captures the stack where the panic
// happened and Recovery logs that one.
func TestTimeoutPanicKeepsHandlerStack(t *testing.T) {
	logs := &scrubtest.Sink{}
	h := RecoveryFn(func() *slog.Logger { return slog.New(logs) })(Timeout(time.Minute)(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panicSiteForStackTest() })))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if got := logs.Get("error"); got != "deep handler bug" {
		t.Fatalf("logged error %q, want the handler's panic value", got)
	}
	if stack := logs.Get("stack"); !strings.Contains(stack, "panicSiteForStackTest") {
		t.Fatalf("logged stack does not name the panicking function:\n%s", stack)
	}
}

// TestTimeoutLatePanicLogsStack: a handler that panics after its 504 is
// logged from a watcher goroutine; that line carries the stack too.
func TestTimeoutLatePanicLogsStack(t *testing.T) {
	logs := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, logs)
	h := Timeout(30 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		panicSiteForStackTest()
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && logs.Get("stack") == "" {
		time.Sleep(5 * time.Millisecond)
	}
	if stack := logs.Get("stack"); !strings.Contains(stack, "panicSiteForStackTest") {
		t.Fatalf("late-panic log stack does not name the panicking function:\n%s", stack)
	}
}

// serveRecovered serves h, recovering a re-raised panic the way an
// outer Recovery or net/http would, and returns the value it saw.
func serveRecovered(h http.Handler) (rec *httptest.ResponseRecorder, v any) {
	rec = httptest.NewRecorder()
	func() {
		defer func() { v = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	return rec, v
}

// TestMetricsCountsPanickedRequest: MetricsMiddleware recorded after the
// handler returned, inline, so a panicking request (a 500 to the client)
// was missing from http_requests_total. It now records the 500, or the
// status already sent when the response had started, and re-raises the
// same panic value.
func TestMetricsCountsPanickedRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want string
	}{
		"before the response": {func(http.ResponseWriter, *http.Request) { panic("boom") }, `status="500"`},
		"after a 201": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			panic("boom")
		}, `status="201"`},
	} {
		t.Run(name, func(t *testing.T) {
			m := NewMetrics()
			if _, v := serveRecovered(MetricsMiddleware(m)(tc.h)); v != "boom" {
				t.Fatalf("recovered %v, want the handler's panic value re-raised", v)
			}
			scrape := httptest.NewRecorder()
			MetricsHandler(m).ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if !strings.Contains(scrape.Body.String(), tc.want) {
				t.Fatalf("panicked request not counted under %s:\n%s", tc.want, scrape.Body.String())
			}
		})
	}
}

// TestTracingMarksPanickedSpan: the span of a panicking request ended
// with no status code and no error status, though the client got a 500
// (or a cut connection). It now carries the status sent, Error, and one
// exception event (the SDK's End records the in-flight panic).
func TestTracingMarksPanickedSpan(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want int64
	}{
		"before the response": {func(http.ResponseWriter, *http.Request) { panic("boom") }, http.StatusInternalServerError},
		"after a 200": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			panic("boom")
		}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			prev := otel.GetTracerProvider()
			sr := tracetest.NewSpanRecorder()
			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
			t.Cleanup(func() { otel.SetTracerProvider(prev) })

			if _, v := serveRecovered(Tracing()(tc.h)); v != "boom" {
				t.Fatalf("recovered %v, want the handler's panic value re-raised", v)
			}
			spans := sr.Ended()
			if len(spans) != 1 {
				t.Fatalf("spans = %d, want 1", len(spans))
			}
			assertPanickedSpan(t, spans[0], tc.want)
		})
	}
}

func assertPanickedSpan(t *testing.T, span sdktrace.ReadOnlySpan, wantStatus int64) {
	t.Helper()
	if span.Status().Code != codes.Error || span.Status().Description != "" {
		t.Fatalf("span status %+v, want Error with empty description (never panic text)", span.Status())
	}
	var status int64
	var errorType string
	for _, kv := range span.Attributes() {
		switch kv.Key {
		case "http.status_code":
			status = kv.Value.AsInt64()
		case "error.type":
			errorType = kv.Value.AsString()
		}
	}
	if status != wantStatus {
		t.Fatalf("span http.status_code = %d, want %d", status, wantStatus)
	}
	if errorType != tracing.ErrorTypePanic {
		t.Errorf("span error.type = %q, want %q", errorType, tracing.ErrorTypePanic)
	}
	assertNoExceptionMessage(t, span)
}

func assertNoExceptionMessage(t *testing.T, span sdktrace.ReadOnlySpan) {
	t.Helper()
	for _, ev := range span.Events() {
		for _, kv := range ev.Attributes {
			if kv.Key == "exception.message" {
				t.Fatalf("SECURITY: panicked span leaked panic text in exception.message: %q", kv.Value.AsString())
			}
		}
	}
}

// spanStack returns the stack the one span a panicking handler leaves
// carries, and the value the panic re-raised with. The handler is built
// here: Tracing takes its tracer from the provider installed when it is
// called.
func spanStack(t *testing.T, build func() http.Handler) (stack string, v any) {
	t.Helper()
	prev := otel.GetTracerProvider()
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	_, v = serveRecovered(build())
	spans := sr.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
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

// TestTracingSpanCarriesThePanicsStack: a panicking request's span said
// that it panicked and with what, and nothing about where. Recovery
// logged the stack, but outside the span, on a line with no trace ID, so
// nothing tied the stack to the request. The span now carries it, cut to
// start at the function that panicked.
func TestTracingSpanCarriesThePanicsStack(t *testing.T) {
	panics := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panicSiteForStackTest() })

	stack, v := spanStack(t, func() http.Handler { return Tracing()(panics) })
	if v != "deep handler bug" {
		t.Fatalf("recovered %v, want the handler's panic value re-raised", v)
	}
	if !strings.HasPrefix(stack, "github.com/DonaldMurillo/gofastr/core/middleware.panicSiteForStackTest(") {
		t.Fatalf("the stack does not start at the function that panicked:\n%s", stack)
	}
	for _, noise := range []string{"runtime/debug.Stack", "[running]", "\npanic("} {
		if strings.Contains(stack, noise) {
			t.Errorf("the stack still holds %q, the same in every panic:\n%s", noise, stack)
		}
	}
	if !strings.Contains(stack, "panic_observability_test.go:") {
		t.Errorf("the stack names no file and line:\n%s", stack)
	}

	// Timeout runs the handler on a goroutine of its own and re-raises
	// on this one: the stack is the handler's, not the re-raise's.
	stack, v = spanStack(t, func() http.Handler { return Tracing()(Timeout(time.Minute)(panics)) })
	if v == nil || !strings.Contains(stack, "panicSiteForStackTest") {
		t.Fatalf("through Timeout: recovered %v, stack:\n%s", v, stack)
	}

	// A request that does not panic carries none.
	prev := otel.GetTracerProvider()
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	Tracing()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	for _, kv := range sr.Ended()[0].Attributes() {
		if kv.Key == "exception.stacktrace" {
			t.Fatalf("a 500 with no panic carries a stack: %s", kv.Value.AsString())
		}
	}
}

// panicOrigin keeps a stack it cannot read whole, and bounds what a span
// carries.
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
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
	long := panicOrigin([]byte(top + "panic(1)\n\t/p.go:1\n" + strings.Repeat("app.deep(...)\n\t/app/deep.go:1 +0x1\n", 2000)))
	if len(long) > maxSpanStackLen+64 || !strings.HasPrefix(long, "app.deep(") {
		t.Errorf("a deep stack is %d bytes, over the %d a span carries", len(long), maxSpanStackLen)
	}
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

// TestRecoveryLogCarriesTracingSpanContext asserts that when Recovery wraps
// Tracing (the framework's default chain order), Recovery's error log still
// receives Tracing's span context so operators can correlate the log and trace.
func TestRecoveryLogCarriesTracingSpanContext(t *testing.T) {
	prev := otel.GetTracerProvider()
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	capHandler := &traceIDCaptureHandler{Handler: &scrubtest.Sink{}}
	h := RecoveryFn(func() *slog.Logger { return slog.New(capHandler) })(
		Tracing()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("correlated kaboom")
		})),
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	spans := sr.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	wantTraceID := spans[0].SpanContext().TraceID().String()
	if capHandler.traceID != wantTraceID {
		t.Fatalf("recovery log trace_id = %q, want ended span trace_id %q", capHandler.traceID, wantTraceID)
	}
}

// TestRecoveryLogsCyclicPanicValue: a panic value whose fmt rendering
// recurses forever, a map holding itself, overflowed the stack inside
// Recovery's log line and killed the process. Recovery now logs it as its
// Go type, with or without Tracing in between, and answers 500.
func TestRecoveryLogsCyclicPanicValue(t *testing.T) {
	cyclic := func(http.ResponseWriter, *http.Request) {
		m := map[string]any{}
		m["self"] = m
		panic(m)
	}
	for name, inner := range map[string]http.Handler{
		"recovery":         http.HandlerFunc(cyclic),
		"recovery+tracing": Tracing()(http.HandlerFunc(cyclic)),
	} {
		t.Run(name, func(t *testing.T) {
			logs := &scrubtest.Sink{}
			h := RecoveryFn(func() *slog.Logger { return slog.New(logs) })(inner)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/cyclic", nil))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, want 500", rec.Code)
			}
			if got := logs.Get("error"); got != "<map[string]interface {}>" {
				t.Fatalf("logged error %q, want the type fallback", got)
			}
			if got := logs.Get("path"); got != "/cyclic" {
				t.Fatalf("logged path %q, want /cyclic", got)
			}
			if got := logs.Get("method"); got != http.MethodPost {
				t.Fatalf("logged method %q, want POST", got)
			}
		})
	}
}

// TestTimeoutLatePanicLogsCyclicValue: the late-panic watcher had the same
// fmt.Sprint as Recovery, so a cyclic value panicked after the 504 killed
// the process from the watcher goroutine.
func TestTimeoutLatePanicLogsCyclicValue(t *testing.T) {
	logs := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, logs)
	h := Timeout(30 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		m := map[string]any{}
		m["self"] = m
		panic(m)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && logs.Get("error") == "" {
		time.Sleep(5 * time.Millisecond)
	}
	if got := logs.Get("error"); got != "<map[string]interface {}>" {
		t.Fatalf("late-panic logged error %q, want the type fallback", got)
	}
}

// TestPanicWrappersRenderCyclicValues: Timeout and Compress re-raise a panic
// inside an error wrapper, and textsafe.Recovered renders an error through
// Error(). A wrapper that formatted its value with fmt.Sprint overflowed the
// stack at any outer recover site that logged it.
func TestPanicWrappersRenderCyclicValues(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	for _, err := range []error{handlerPanic{v: m}, abortedStream{v: m}} {
		if got := textsafe.Recovered(err); got != "<map[string]interface {}>" {
			t.Fatalf("Recovered(%T) = %q, want the inner value's type fallback", err, got)
		}
	}
}
