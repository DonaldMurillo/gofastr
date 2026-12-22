package framework

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
)

// A streaming handler may flush from a ticker goroutine while it writes.
// The request timeout serializes both for the wrappers outside it, and
// Idempotency mounts inside it, so its recorder needs a lock of its own:
// without one the flush drops the recorded body under a write. Only the
// race detector sees that reliably, and CI races this package.
func TestIdempotencyFlushWhileWriting(t *testing.T) {
	const line = "0123456789"
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	a.Router().Post("/stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(line))
		flushed := make(chan struct{})
		go func() {
			defer close(flushed)
			for range 50 {
				_ = http.NewResponseController(w).Flush()
			}
		}()
		for range 200 {
			_, _ = w.Write([]byte(line))
		}
		<-flushed
	}))
	for range 20 {
		req := httptest.NewRequest(http.MethodPost, "/stream", nil)
		req.Header.Set("Idempotency-Key", "k")
		rec := httptest.NewRecorder()
		a.Router().ServeHTTP(rec, req)
		if got := rec.Body.String(); got != strings.Repeat(line, 201) {
			t.Fatalf("the client got %d bytes, want %d", len(got), 201*len(line))
		}
	}
}
