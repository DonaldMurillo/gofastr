package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
