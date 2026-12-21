package telemetry

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVisitorStatusWriterPreservesHTMLContentTypeSniffing(t *testing.T) {
	type plainReader struct{ io.Reader }
	html := "<!doctype html><html><body>hello</body></html>"

	// io.Copy via ReadFrom (reader lacking WriterTo) must preserve HTML sniffing.
	rec1 := httptest.NewRecorder()
	w1 := &visitorStatusWriter{ResponseWriter: rec1, status: http.StatusOK}
	if n, err := io.Copy(w1, plainReader{strings.NewReader(html)}); err != nil || n != int64(len(html)) {
		t.Fatalf("ReadFrom HTML = (%d, %v), want (%d, nil)", n, err, len(html))
	}
	if ct := rec1.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("ReadFrom Content-Type = %q, want text/html; charset=utf-8", ct)
	}

	// Direct Write without prior WriteHeader must also preserve HTML sniffing.
	rec2 := httptest.NewRecorder()
	w2 := &visitorStatusWriter{ResponseWriter: rec2, status: http.StatusOK}
	if n, err := w2.Write([]byte(html)); err != nil || n != len(html) {
		t.Fatalf("Write HTML = (%d, %v), want (%d, nil)", n, err, len(html))
	}
	if ct := rec2.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("Write Content-Type = %q, want text/html; charset=utf-8", ct)
	}
}
