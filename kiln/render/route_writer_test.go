package render

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRouteWriterForwardsFlushError(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &routeResponseWriter{ResponseWriter: struct{ http.ResponseWriter }{rec}}
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
		t.Fatalf("Flush = %v, want unsupported", err)
	}
	if w.wroteHeader {
		t.Fatal("an unsupported flush marked the response as started")
	}

	w.ResponseWriter = rec
	w.Flush()
	if !rec.Flushed || !w.wroteHeader {
		t.Fatal("successful flush did not commit the response")
	}
}
