package middleware

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var (
	testKey32   = []byte("0123456789abcdef0123456789abcdef")
	noopHandler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	okHandler   = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	noContentH  = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
)

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }
func csrfHandler() http.Handler   { return okHandler }

func mustRandomKey() []byte {
	k := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, k); err != nil {
		panic(err)
	}
	return k
}

func serveReq(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func assertPanics(t *testing.T, wantSubstr string, fn func()) {
	t.Helper()
	defer func() {
		v := recover()
		if v == nil {
			t.Fatalf("expected panic (containing %q), did not panic", wantSubstr)
		}
		if wantSubstr != "" && !strings.Contains(fmt.Sprint(v), wantSubstr) {
			t.Fatalf("panic %v does not contain %q", v, wantSubstr)
		}
	}()
	fn()
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func findCookieSuffix(cookies []*http.Cookie, suffix string) *http.Cookie {
	for _, c := range cookies {
		if strings.HasSuffix(c.Name, suffix) {
			return c
		}
	}
	return nil
}

type failNthWriteRW struct {
	header http.Header
	failAt int
	writes int
	buf    bytes.Buffer
	err    error
}

func (f *failNthWriteRW) Header() http.Header { return f.header }
func (f *failNthWriteRW) WriteHeader(int)     {}
func (f *failNthWriteRW) Write(p []byte) (int, error) {
	f.writes++
	if f.writes == f.failAt {
		return 0, f.err
	}
	return f.buf.Write(p)
}

type failedFlushWriter struct{ *httptest.ResponseRecorder }

func (*failedFlushWriter) FlushError() error { return io.ErrClosedPipe }

type failedWriteRecorder struct{ *httptest.ResponseRecorder }

func (*failedWriteRecorder) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (*failedWriteRecorder) FlushError() error         { return nil }

type hijackRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

type noHijackRecorder struct{ *httptest.ResponseRecorder }

type refusedHijack struct{ *httptest.ResponseRecorder }

func (refusedHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, io.ErrClosedPipe
}
