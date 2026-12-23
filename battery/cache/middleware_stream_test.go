package cache

import (
	"bufio"
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// streamWriter is a recorder with the net/http writer's deadline and
// flush surface, so http.ResponseController has something to reach.
type streamWriter struct {
	*httptest.ResponseRecorder
	deadlineSet bool
}

func (s *streamWriter) SetWriteDeadline(time.Time) error { s.deadlineSet = true; return nil }

// The cache recorder hid the client writer from http.ResponseController:
// an SSE handler behind the cache could not flush or set a write
// deadline, so its events sat in the buffer (2026-10-27 B16). A flush
// streams the response through, uncached.
func TestCacheLetsStreamsFlush(t *testing.T) {
	h, runs := countingCache(nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Errorf("SetWriteDeadline behind the cache: %v", err)
		}
		_, _ = w.Write([]byte("data: one\n\n"))
		if err := rc.Flush(); err != nil {
			t.Errorf("Flush behind the cache: %v", err)
		}
	})
	for range 2 {
		sw := &streamWriter{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(sw, plainGet())
		if !sw.Flushed || sw.Body.String() != "data: one\n\n" {
			t.Fatalf("flushed %v, body %q: the event never reached the client", sw.Flushed, sw.Body.String())
		}
		if ct := sw.Header().Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("Content-Type = %q, want the handler's header", ct)
		}
		if !sw.deadlineSet {
			t.Fatal("the write deadline never reached the client writer")
		}
	}
	if *runs != 2 {
		t.Fatalf("handler ran %d times, want 2: a streamed response was cached", *runs)
	}
}

// A streamed or hijacked response is never stored and can stay open for
// hours, so the recorder lets go of what it buffered for the store.
func TestCacheStreamKeepsNoBody(t *testing.T) {
	const event = "data: one\n\n"
	rec := &responseRecorder{header: http.Header{}, body: &bytes.Buffer{}, statusCode: http.StatusOK, w: httptest.NewRecorder()}
	_, _ = rec.Write([]byte(event))
	if rec.body.Len() != len(event) {
		t.Fatalf("buffered %d bytes before the flush, want %d", rec.body.Len(), len(event))
	}
	if err := rec.FlushError(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	_, _ = rec.Write([]byte(event))
	if rec.body.Cap() != 0 {
		t.Errorf("the stream still holds a %d byte body", rec.body.Cap())
	}
}

type hijackableWriter struct{ *httptest.ResponseRecorder }

func (hijackableWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

func TestCacheHijackKeepsNoBody(t *testing.T) {
	rec := &responseRecorder{header: http.Header{}, body: &bytes.Buffer{}, statusCode: http.StatusOK, w: hijackableWriter{httptest.NewRecorder()}}
	_, _ = rec.Write([]byte("dropped by the upgrade"))
	if _, _, err := rec.Hijack(); err != nil {
		t.Fatalf("hijack: %v", err)
	}
	if rec.body.Cap() != 0 {
		t.Errorf("the hijacked connection still holds a %d byte body", rec.body.Cap())
	}
}

// A handler may flush from a ticker goroutine while it writes, and the
// flush drops the body the write appends to. The race detector is what
// sees an unlocked recorder, and CI races this package.
func TestCacheFlushWhileWriting(t *testing.T) {
	const line = "0123456789"
	out := httptest.NewRecorder()
	rec := &responseRecorder{header: http.Header{}, body: &bytes.Buffer{}, statusCode: http.StatusOK, w: &lockedWriter{ResponseRecorder: out}}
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
	if got := out.Body.String(); got != strings.Repeat(line, 201) {
		t.Errorf("the client got %d bytes, want %d", len(got), 201*len(line))
	}
}

// A flush changes what every other method reads, so each of them takes
// the recorder's lock. Only the race detector sees one that does not.
func TestCacheFlushDuringEachCall(t *testing.T) {
	for name, call := range map[string]func(*responseRecorder){
		"Header":      func(r *responseRecorder) { r.Header() },
		"WriteHeader": func(r *responseRecorder) { r.WriteHeader(http.StatusOK) },
		"Write":       func(r *responseRecorder) { _, _ = r.Write([]byte("x")) },
		"Hijack":      func(r *responseRecorder) { _, _, _ = r.Hijack() },
	} {
		t.Run(name, func(t *testing.T) {
			rec := &responseRecorder{header: http.Header{}, body: &bytes.Buffer{}, statusCode: http.StatusOK, w: &lockedWriter{ResponseRecorder: httptest.NewRecorder()}}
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

// lockedWriter takes calls from several goroutines, as the request
// timeout's writer outside the cache does.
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
