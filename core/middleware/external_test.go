package middleware_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const (
	extUpstreamTrace = "0af7651916cd43dd8448eb211c80319c"
	extUpstreamSpan  = "b7ad6b7169203331"
	extW3CTrace      = "4bf92f3577b34da6a3ce929d0e0e4736"
	extW3CSpan       = "00f067aa0ba902b7"
)

func withRecordingTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prev, rec := otel.GetTracerProvider(), tracetest.NewSpanRecorder()
	otel.SetTracerProvider(trace.NewTracerProvider(trace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return rec
}

func withGlobalPropagator(t *testing.T, p propagation.TextMapPropagator) {
	t.Helper()
	prev := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(p)
	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })
}

func attrsAsMap(attrs []attribute.KeyValue) map[string]any {
	out := make(map[string]any, len(attrs))
	for _, kv := range attrs {
		out[string(kv.Key)] = kv.Value.AsInterface()
	}
	return out
}

func tracedRouter(pattern string, h http.HandlerFunc) *router.Router {
	rt := router.New()
	rt.Use(middleware.Tracing())
	rt.Get(pattern, h)
	return rt
}

func serveTraced(t *testing.T, hdr map[string]string) (traceID, parentID string, bag baggage.Baggage) {
	t.Helper()
	rec := withRecordingTracer(t)
	rt := tracedRouter("/", func(w http.ResponseWriter, r *http.Request) {
		bag = baggage.FromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rt.ServeHTTP(httptest.NewRecorder(), req)
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	return spans[0].SpanContext().TraceID().String(), spans[0].Parent().SpanID().String(), bag
}

type testB3Propagator struct{}

func (testB3Propagator) Inject(ctx context.Context, c propagation.TextMapCarrier) {
	if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
		c.Set("x-test-trace", sc.TraceID().String()+"-"+sc.SpanID().String())
	}
}

func (testB3Propagator) Extract(ctx context.Context, c propagation.TextMapCarrier) context.Context {
	if raw := c.Get("x-test-bag"); raw != "" {
		k, v, _ := strings.Cut(raw, "=")
		if m, err := baggage.NewMember(k, v); err == nil {
			if b, err := baggage.New(m); err == nil {
				ctx = baggage.ContextWithBaggage(ctx, b)
			}
		}
	}
	tid, sid, ok := strings.Cut(c.Get("x-test-trace"), "-")
	if !ok {
		return ctx
	}
	traceID, err1 := oteltrace.TraceIDFromHex(tid)
	spanID, err2 := oteltrace.SpanIDFromHex(sid)
	if err1 != nil || err2 != nil {
		return ctx
	}
	return oteltrace.ContextWithRemoteSpanContext(ctx, oteltrace.NewSpanContext(oteltrace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: oteltrace.FlagsSampled, Remote: true,
	}))
}

func (testB3Propagator) Fields() []string { return []string{"x-test-trace", "x-test-bag"} }

func TestTracing_RecordsSpan(t *testing.T) {
	rec := withRecordingTracer(t)
	rt := tracedRouter("/posts/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/posts/p1", nil))
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	if want := "HTTP GET GET /posts/{id}"; spans[0].Name() != want {
		t.Errorf("span name: got %q, want %q", spans[0].Name(), want)
	}
	attrs := attrsAsMap(spans[0].Attributes())
	for k, want := range map[string]any{
		"http.method": "GET", "http.route": "GET /posts/{id}",
		"http.status_code": int64(200), "http.target": "/posts/p1",
	} {
		if attrs[k] != want {
			t.Errorf("%s: got %v, want %v", k, attrs[k], want)
		}
	}
}

func TestTracing_ResponseErrorType(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		spanStatus codes.Code
		errorType  string
	}{
		{"ok", http.StatusOK, codes.Unset, ""},
		{"not found", http.StatusNotFound, codes.Unset, ""},
		{"client error", 499, codes.Unset, ""},
		{"internal server error", http.StatusInternalServerError, codes.Error, "500"},
		{"service unavailable", http.StatusServiceUnavailable, codes.Error, "503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := withRecordingTracer(t)
			middleware.Tracing()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
			spans := rec.Ended()
			if len(spans) != 1 || spans[0].Status().Code != tc.spanStatus {
				t.Fatalf("spans=%d status=%v want %v", len(spans), spans[0].Status().Code, tc.spanStatus)
			}
			got, present := attrsAsMap(spans[0].Attributes())["error.type"]
			if (tc.errorType != "" && got != tc.errorType) || (tc.errorType == "" && present) {
				t.Errorf("error.type = %v (present=%v), want %q", got, present, tc.errorType)
			}
		})
	}
}

func TestTracing_PropagatesIncomingTrace(t *testing.T) {
	traceID, _, _ := serveTraced(t, map[string]string{"traceparent": "00-" + extUpstreamTrace + "-" + extUpstreamSpan + "-01"})
	if traceID != extUpstreamTrace {
		t.Fatalf("expected propagated trace id, got %q", traceID)
	}
}

func TestTracing_NoProviderIsSafe(t *testing.T) {
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	rt := tracedRouter("/", func(w http.ResponseWriter, r *http.Request) {
		_ = middleware.SpanFromRequest(r)
		w.WriteHeader(http.StatusOK)
	})
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
}

func TestTracing_SpanFromRequest(t *testing.T) {
	_ = withRecordingTracer(t)
	ran := false
	rt := tracedRouter("/", func(w http.ResponseWriter, r *http.Request) {
		ran = true
		if !middleware.SpanFromRequest(r).SpanContext().IsValid() {
			t.Error("expected valid span context inside handler")
		}
		w.WriteHeader(http.StatusOK)
	})
	rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if !ran {
		t.Fatal("handler did not run")
	}
}

func TestTracing_ResponseCarriesTraceparent(t *testing.T) {
	withRecordingTracer(t)
	withGlobalPropagator(t, propagation.TraceContext{})
	rt := tracedRouter("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Result().Header.Get("traceparent") == "" {
		t.Fatal("response carries no traceparent")
	}
}

func TestTracing_GlobalPropagatorJoinsUpstream(t *testing.T) {
	withGlobalPropagator(t, testB3Propagator{})
	tr, par, _ := serveTraced(t, map[string]string{"x-test-trace": extUpstreamTrace + "-" + extUpstreamSpan})
	if tr != extUpstreamTrace || par != extUpstreamSpan {
		t.Fatalf("got trace=%s parent=%s", tr, par)
	}
}

func TestTracing_GlobalWithoutW3CFallsBackToTraceparent(t *testing.T) {
	withGlobalPropagator(t, testB3Propagator{})
	tr, par, bag := serveTraced(t, map[string]string{
		"traceparent": "00-" + extW3CTrace + "-" + extW3CSpan + "-01", "baggage": "tenant=acme",
	})
	if tr != extW3CTrace || par != extW3CSpan || bag.Member("tenant").Value() != "acme" {
		t.Fatalf("trace=%s parent=%s tenant=%q", tr, par, bag.Member("tenant").Value())
	}
}

func TestTracing_GlobalSpanContextWinsOverTraceparent(t *testing.T) {
	withGlobalPropagator(t, testB3Propagator{})
	tr, par, _ := serveTraced(t, map[string]string{
		"x-test-trace": extUpstreamTrace + "-" + extUpstreamSpan,
		"traceparent":  "00-" + extW3CTrace + "-" + extW3CSpan + "-01",
	})
	if tr != extUpstreamTrace || par != extUpstreamSpan {
		t.Fatalf("global lost to traceparent: trace=%s parent=%s", tr, par)
	}
}

func TestTracing_FallbackKeepsGlobalBaggage(t *testing.T) {
	withGlobalPropagator(t, testB3Propagator{})
	_, _, bag := serveTraced(t, map[string]string{
		"x-test-bag":  "tenant=from-global",
		"traceparent": "00-" + extW3CTrace + "-" + extW3CSpan + "-01",
		"baggage":     "other=from-w3c",
	})
	if got := bag.Member("tenant").Value(); got != "from-global" {
		t.Fatalf("global baggage overwritten: %v", bag)
	}
}

func TestTracing_NoGlobalPropagatorUnchanged(t *testing.T) {
	withGlobalPropagator(t, propagation.NewCompositeTextMapPropagator())
	tr, par, bag := serveTraced(t, map[string]string{
		"traceparent": "00-" + extW3CTrace + "-" + extW3CSpan + "-01", "baggage": "tenant=acme",
	})
	if tr != extW3CTrace || par != extW3CSpan || bag.Member("tenant").Value() != "acme" {
		t.Fatalf("trace=%s parent=%s tenant=%q", tr, par, bag.Member("tenant").Value())
	}
	if tr, _, _ := serveTraced(t, map[string]string{"x-test-trace": extUpstreamTrace + "-" + extUpstreamSpan}); tr == extUpstreamTrace {
		t.Fatal("non-W3C header joined trace without global propagator")
	}
}

func TestEraseRemovesCachedReplays(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := middleware.NewSQLIdempotencyStore(db, middleware.WithSQLIdempotencyTable("replays"))
	if err != nil {
		t.Fatal(err)
	}
	h := middleware.Idempotency(middleware.IdempotencyConfig{
		Store: store, Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("order for " + r.Header.Get("X-User")))
	}))
	for _, user := range []string{"victim", "bystander"} {
		req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "k1")
		req.Header.Set("X-User", user)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", user, rec.Code)
		}
	}
	ctx, app, dir := context.Background(), framework.NewApp(framework.WithDB(db)), t.TempDir()
	if err := app.ExportData(ctx, dir); err != nil {
		t.Fatalf("ExportData: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "idempotency_keys-replays.ndjson"))
	if err != nil {
		t.Fatalf("export missing: %v", err)
	}
	if n := bytes.Count(bytes.TrimSpace(data), []byte("\n")) + 1; n != 2 {
		t.Errorf("export holds %d replay(s), want 2", n)
	}
	if _, err := app.EraseUserData(ctx, "victim"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	if bodies := sqltest.Column(t, db, `SELECT body FROM replays`); len(bodies) != 1 || bodies[0] != "order for bystander" {
		t.Errorf("replays after erase = %q, want only bystander", bodies)
	}
}

func TestIdemStoreAddsPrincipalColumn(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE idempotency_keys (key TEXT PRIMARY KEY, fingerprint TEXT NOT NULL,
		status INTEGER, headers TEXT, body BLOB, expires_at DATETIME NOT NULL, created_at DATETIME NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := middleware.NewSQLIdempotencyStore(db); err != nil {
			t.Fatalf("NewSQLIdempotencyStore over old table: %v", err)
		}
	}
	if _, err := db.Exec(`SELECT principal FROM idempotency_keys`); err != nil {
		t.Errorf("principal column missing: %v", err)
	}
}
