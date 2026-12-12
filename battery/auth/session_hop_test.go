package auth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type failingHopFlush struct{ *httptest.ResponseRecorder }

func (failingHopFlush) FlushError() error { return io.ErrClosedPipe }

func TestArrivalWriterFlushResult(t *testing.T) {
	w := &arrivalHopWriter{ResponseWriter: failingHopFlush{httptest.NewRecorder()}}
	if err := http.NewResponseController(w).Flush(); err != io.ErrClosedPipe || !w.wrote {
		t.Fatalf("flush = %v, wrote = %t, want closed pipe and a committed writer", err, w.wrote)
	}
	w.hopped = true
	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatalf("flush after replacement = %v", err)
	}
}
