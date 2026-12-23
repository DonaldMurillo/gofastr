package middleware

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A response that streams is never replayed or compressed whole, and it
// can stay open for hours, so no wrapper keeps the bytes it buffered to
// find out. Timeout has its own tests.

func TestIdempotencyStreamKeepsNoBody(t *testing.T) {
	rec := httptest.NewRecorder()
	r := &idempotencyRecorder{statusRecorder: statusRecorder{ResponseWriter: rec}, maxBody: 1 << 20}
	event := strings.Repeat("x", 4096)
	_, _ = r.Write([]byte(event))
	if r.body.Len() != len(event) {
		t.Fatalf("recorded %d bytes before the flush, want %d", r.body.Len(), len(event))
	}
	if err := http.NewResponseController(r).Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	_, _ = r.Write([]byte(event))
	if r.body.Cap() != 0 {
		t.Errorf("the stream still records its body: %d bytes held", r.body.Cap())
	}
	if rec.Body.String() != event+event {
		t.Errorf("the client got %d bytes, want %d", rec.Body.Len(), 2*len(event))
	}
}

func TestIdempotencyOverCapBodyIsFreed(t *testing.T) {
	r := &idempotencyRecorder{statusRecorder: statusRecorder{ResponseWriter: httptest.NewRecorder()}, maxBody: 4096}
	_, _ = r.Write(make([]byte, 4096))
	_, _ = r.Write([]byte("x"))
	if !r.bodyOverflow || r.body.Cap() != 0 {
		t.Errorf("overflow = %v with %d bytes held, want none", r.bodyOverflow, r.body.Cap())
	}
}

type refusedHijack struct{ *httptest.ResponseRecorder }

func (refusedHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("refused")
}

// sendHijacker posts one key twice to a handler that hijacks and then
// answers, and returns how often the handler ran.
func sendHijacker(t *testing.T, conn func() http.ResponseWriter) (runs int) {
	t.Helper()
	h := Idempotency(IdempotencyConfig{
		Store:     NewMemoryIdempotencyStore(time.Hour),
		Principal: func(*http.Request) string { return "u" },
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs++
		_, _ = w.Write([]byte("before"))
		_, _, err := http.NewResponseController(w).Hijack()
		_, _ = w.Write([]byte("after"))
		if held := w.(*idempotencyRecorder).body.Cap(); err == nil && held != 0 {
			t.Errorf("the hijacked connection still holds a %d byte body", held)
		}
	}))
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("Idempotency-Key", "k")
		h.ServeHTTP(conn(), req)
	}
	return runs
}

// A hijacked connection's answer never passes the recorder, so there is
// nothing to replay and the retry has to run the handler.
func TestIdempotencyHijackIsNotStored(t *testing.T) {
	runs := sendHijacker(t, func() http.ResponseWriter {
		return &lateCallRecorder{ResponseRecorder: httptest.NewRecorder()}
	})
	if runs != 2 {
		t.Errorf("the handler ran %d times, want 2: a hijacked response was replayed", runs)
	}
}

// HTTP/2 refuses every hijack. The handler then answers as usual, and
// that answer has to be stored or the retry writes twice.
func TestIdempotencyRefusedHijackIsStored(t *testing.T) {
	var last *httptest.ResponseRecorder
	runs := sendHijacker(t, func() http.ResponseWriter {
		last = httptest.NewRecorder()
		return refusedHijack{last}
	})
	if runs != 1 {
		t.Errorf("the handler ran %d times, want 1", runs)
	}
	if got := last.Body.String(); got != "beforeafter" || last.Header().Get("Idempotent-Replay") != "true" {
		t.Errorf("the retry got %q with headers %v, want the first answer replayed", got, last.Header())
	}
}

// overtakeWriter holds the write of "a" until "b" passes it, or long
// enough to show that "b" has to wait.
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

// Two goroutines may write one response. The replay has to give the
// retry the bytes in the order the first client got them.
func TestIdempotencyReplayKeepsTheOrderSent(t *testing.T) {
	first := &overtakeWriter{ResponseRecorder: httptest.NewRecorder(), aIn: make(chan struct{}), bDone: make(chan struct{})}
	h := Idempotency(IdempotencyConfig{
		Store:     NewMemoryIdempotencyStore(time.Hour),
		Principal: func(*http.Request) string { return "u" },
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		written := make(chan struct{})
		go func() {
			defer close(written)
			_, _ = w.Write([]byte("a"))
		}()
		<-first.aIn
		_, _ = w.Write([]byte("b"))
		<-written
	}))
	retry := httptest.NewRecorder()
	for _, w := range []http.ResponseWriter{first, retry} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("Idempotency-Key", "k")
		h.ServeHTTP(w, req)
	}
	if sent, replayed := first.Body.String(), retry.Body.String(); sent != replayed {
		t.Errorf("the client got %q and the retry %q", sent, replayed)
	}
}

func TestCompressStreamKeepsNoBuffer(t *testing.T) {
	t.Run("passthrough", func(t *testing.T) { compressStreamKeepsNoBuffer(t, "text/event-stream") })
	t.Run("gzip", func(t *testing.T) { compressStreamKeepsNoBuffer(t, "text/plain") })
}

func compressStreamKeepsNoBuffer(t *testing.T, contentType string) {
	event := "data: " + strings.Repeat("x", 4096) + "\n\n"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(event[:100]))
		_, _ = w.Write([]byte(event[100:]))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}
		if held := w.(*compressWriter).buf.Cap(); held != 0 {
			t.Errorf("the stream still holds a %d byte buffer", held)
		}
	})).ServeHTTP(rec, req)
	if rec.Body.Len() == 0 {
		t.Error("nothing reached the client")
	}
}
