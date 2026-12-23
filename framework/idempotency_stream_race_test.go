package framework

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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

// Two goroutines may both make the first write, with no WriteHeader
// before them. One of them sends the status, and both are recorded.
func TestIdempotencyFirstWritesAtOnce(t *testing.T) {
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	a.Router().Post("/pair", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var both sync.WaitGroup
		for _, part := range []string{"a", "b"} {
			both.Go(func() { _, _ = w.Write([]byte(part)) })
		}
		both.Wait()
	}))
	for i := range 20 {
		send := func() string {
			req := httptest.NewRequest(http.MethodPost, "/pair", nil)
			req.Header.Set("Idempotency-Key", strconv.Itoa(i))
			rec := httptest.NewRecorder()
			a.Router().ServeHTTP(rec, req)
			return rec.Body.String()
		}
		if sent, replayed := send(), send(); len(sent) != 2 || sent != replayed {
			t.Fatalf("the client got %q and the retry %q", sent, replayed)
		}
	}
}

type hijackableRecorder struct{ *httptest.ResponseRecorder }

func (hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

// Every method reads or sets what a write on another goroutine does, so
// each takes the recorder's lock. Only the race detector sees one that
// does not, and CI races this package but not core/middleware.
func TestIdempotencyWriteDuringEachCall(t *testing.T) {
	for name, call := range map[string]func(http.ResponseWriter){
		"WriteHeader": func(w http.ResponseWriter) { w.WriteHeader(http.StatusCreated) },
		"Write":       func(w http.ResponseWriter) { _, _ = w.Write([]byte("x")) },
		"Flush":       func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() },
		"Hijack":      func(w http.ResponseWriter) { _, _, _ = http.NewResponseController(w).Hijack() },
	} {
		t.Run(name, func(t *testing.T) {
			h := middleware.Idempotency(middleware.IdempotencyConfig{
				Store:     middleware.NewMemoryIdempotencyStore(time.Hour),
				Principal: func(*http.Request) string { return "u" },
			})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				written := make(chan struct{})
				go func() {
					defer close(written)
					_, _ = w.Write([]byte("x"))
				}()
				call(w)
				<-written
			}))
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Header.Set("Idempotency-Key", "k")
			h.ServeHTTP(hijackableRecorder{httptest.NewRecorder()}, req)
		})
	}
}
