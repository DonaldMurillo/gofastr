package log

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// sendfileRecorder implements io.ReaderFrom like net/http's own writer.
type sendfileRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *sendfileRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(r.ResponseRecorder, src)
}

// TestAccessWriterLatchesOnFlush: a flush sends the headers (200 unless
// a status was set). The access-log writer latched wroteHeader only in
// Write and WriteHeader, so a WriteHeader(500) after a flush, which
// net/http drops, was logged as the status of a 200 stream.
func TestAccessWriterLatchesOnFlush(t *testing.T) {
	rw := &countingResponseWriter{ResponseWriter: httptest.NewRecorder(), status: http.StatusOK}
	rw.Flush()
	rw.WriteHeader(http.StatusInternalServerError)
	if rw.status != http.StatusOK {
		t.Fatalf("logged status %d after a flush, want the 200 the client got", rw.status)
	}
}

func TestAccessWriterReportsFlushError(t *testing.T) {
	rw := &countingResponseWriter{ResponseWriter: failingFlushWriter{httptest.NewRecorder()}, status: http.StatusOK}
	if err := rw.FlushError(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("FlushError = %v, want io.ErrClosedPipe", err)
	}
	rw.WriteHeader(http.StatusInternalServerError)
	if rw.status != http.StatusOK {
		t.Fatalf("logged status %d after a failed flush, want 200", rw.status)
	}
}

// TestAccessWriterKeepsReadFrom: embedding http.ResponseWriter does not
// promote ReadFrom, so a file served behind the access log lost the
// connection's sendfile path. The writer forwards it, latching the
// implicit 200 and counting the bytes.
func TestAccessWriterKeepsReadFrom(t *testing.T) {
	inner := &sendfileRecorder{ResponseRecorder: httptest.NewRecorder()}
	rw := &countingResponseWriter{ResponseWriter: inner, status: http.StatusOK}
	body := "file body"
	if _, err := io.Copy(rw, io.LimitReader(strings.NewReader(body), int64(len(body)))); err != nil {
		t.Fatal(err)
	}
	if !inner.readFrom {
		t.Fatal("the body went through Write: ReadFrom (sendfile) was hidden")
	}
	if rw.bytes != int64(len(body)) {
		t.Fatalf("bytes = %d, want %d", rw.bytes, len(body))
	}
	rw.WriteHeader(http.StatusInternalServerError)
	if rw.status != http.StatusOK {
		t.Fatalf("logged status %d after the body, want 200", rw.status)
	}
}

func TestAccessWriterEmptyReadFromDoesNotLatch200(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := &countingResponseWriter{ResponseWriter: rec, status: http.StatusOK}
	type plainReader struct{ io.Reader }
	if n, err := io.Copy(rw, plainReader{strings.NewReader("")}); err != nil || n != 0 {
		t.Fatalf("empty ReadFrom = (%d, %v), want (0, nil)", n, err)
	}
	rw.WriteHeader(http.StatusInternalServerError)
	if rw.status != http.StatusInternalServerError || rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = (%d, %d), want (500, 500)", rw.status, rec.Code)
	}
}

func TestAccessWriterReadFromPreservesHTMLContentTypeSniffing(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := &countingResponseWriter{ResponseWriter: rec, status: http.StatusOK}
	type plainReader struct{ io.Reader }
	html := "<!doctype html><html><body>hello</body></html>"
	if n, err := io.Copy(rw, plainReader{strings.NewReader(html)}); err != nil || n != int64(len(html)) {
		t.Fatalf("ReadFrom HTML = (%d, %v), want (%d, nil)", n, err, len(html))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/html; charset=utf-8", ct)
	}
}

// TestRecoveryAfterStartCutsConnection: the log battery's recover wrote
// its 500 unconditionally, so a panic after the handler had sent a 200
// and part of the body appended the error document to that body. It now
// reports the panic and aborts the connection once the response started.
func TestRecoveryAfterStartCutsConnection(t *testing.T) {
	h := recoveryMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "partial")
		panic("mid-body bug")
	}))
	rec := httptest.NewRecorder()
	var v any
	func() {
		defer func() { v = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	if v != http.ErrAbortHandler {
		t.Fatalf("recovered %v, want http.ErrAbortHandler (cut the started response)", v)
	}
	if rec.Body.String() != "partial" {
		t.Fatalf("body %q: the 500 was spliced onto the started response", rec.Body.String())
	}
}

// TestRecoveryInvalidCodeStill500: WriteHeader(0) panics in net/http
// before anything is sent, so the response has not started and the
// client is still owed its 500.
func TestRecoveryInvalidCodeStill500(t *testing.T) {
	h := recoveryMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(0)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}
