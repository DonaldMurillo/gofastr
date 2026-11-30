package renderdiag

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
)

// TestResponse returns a writer that answers 500 once a render panic is
// reported on the request, in test binaries only. Use it only for a
// finite render response.
func TestResponse(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request) {
	if !testing.Testing() {
		return w, r
	}
	if allowed, _ := r.Context().Value(productionStatusKey{}).(*atomic.Bool); allowed != nil && allowed.Load() {
		return w, r
	}
	out := &testResponse{ResponseWriter: w}
	previous, _ := r.Context().Value(observerKey{}).(func(string))
	ctx := WithObserver(r.Context(), func(message string) {
		out.failed.Store(true)
		if previous != nil {
			previous(message)
		}
	})
	r = r.WithContext(ctx)
	if _, ok := w.(http.Flusher); ok {
		return &flushingTestResponse{testResponse: out}, r
	}
	return out, r
}

type productionStatusKey struct{}

// ProductionStatus scopes production recovery status to a test-owned handler.
func ProductionStatus(t testing.TB, next http.Handler) http.Handler {
	t.Helper()
	active := TestExemption(t, "renderdiag: production status exemption")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), productionStatusKey{}, active)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ProductionContext returns ctx carrying the ProductionStatus exemption.
func ProductionContext(t testing.TB, ctx context.Context) context.Context {
	t.Helper()
	return context.WithValue(ctx, productionStatusKey{}, TestExemption(t, "renderdiag: production status exemption"))
}

// TestExemption returns a flag that stays true until t ends, for a helper
// arming a test-only posture; who names the panic outside a test binary.
func TestExemption(t testing.TB, who string) *atomic.Bool {
	t.Helper()
	if !testing.Testing() {
		panic(who + " requires a test binary")
	}
	active := new(atomic.Bool)
	active.Store(true)
	t.Cleanup(func() { active.Store(false) })
	return active
}

type testResponse struct {
	http.ResponseWriter
	failed      atomic.Bool
	wroteHeader bool
}

func (w *testResponse) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.wroteHeader = true
	if w.failed.Load() {
		status = http.StatusInternalServerError
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *testResponse) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *testResponse) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type flushingTestResponse struct{ *testResponse }

func (w *flushingTestResponse) Flush() { _ = w.FlushError() }

func (w *flushingTestResponse) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}
