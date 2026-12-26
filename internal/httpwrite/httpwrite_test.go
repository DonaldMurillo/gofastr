package httpwrite

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

type precompRecorder struct {
	*httptest.ResponseRecorder
	accepts   bool
	lastFlate []byte
	lastCRC   uint32
	lastRaw   string
	hint      int
}

func (r *precompRecorder) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	r.lastFlate = flateBytes
	r.lastCRC = rawCRC
	r.lastRaw = raw
	return len(raw), nil
}

func (r *precompRecorder) AcceptsPrecompressedDeflate() bool { return r.accepts }

func (r *precompRecorder) HintBodySize(n int) { r.hint = n }

type unwrapWriter struct {
	http.ResponseWriter
}

func (u *unwrapWriter) Unwrap() http.ResponseWriter { return u.ResponseWriter }

func TestWritePrecompressedDeflate(t *testing.T) {
	rec := &precompRecorder{ResponseRecorder: httptest.NewRecorder(), accepts: true}
	n, err := WritePrecompressedDeflate(rec, []byte{1, 2, 3}, 0xdeadbeef, "hello")
	if err != nil || n != 5 || rec.lastCRC != 0xdeadbeef || rec.lastRaw != "hello" || len(rec.lastFlate) != 3 {
		t.Fatalf("unexpected precompressed write: n=%d err=%v rec=%+v", n, err, rec)
	}

	// Empty flateBytes falls back to raw string write.
	rec2 := &precompRecorder{ResponseRecorder: httptest.NewRecorder()}
	n, err = WritePrecompressedDeflate(rec2, nil, 0, "plain")
	if err != nil || n != 5 || rec2.Body.String() != "plain" || rec2.lastRaw != "" {
		t.Fatalf("expected raw fallback, got n=%d err=%v body=%q", n, err, rec2.Body.String())
	}

	// Plain writer falls back to WriteString.
	var buf bytes.Buffer
	n, err = WritePrecompressedDeflate(&buf, []byte{1}, 1, "raw")
	if err != nil || n != 3 || buf.String() != "raw" {
		t.Fatalf("expected plain fallback, got n=%d err=%v body=%q", n, err, buf.String())
	}
}

func TestAcceptsPrecompressedDeflateAndHintBodySize(t *testing.T) {
	rec := &precompRecorder{ResponseRecorder: httptest.NewRecorder(), accepts: true}
	wrapped := &unwrapWriter{ResponseWriter: &unwrapWriter{ResponseWriter: rec}}
	if !AcceptsPrecompressedDeflate(wrapped) {
		t.Fatalf("expected wrapped precompRecorder to report accepts=true")
	}
	rec.accepts = false
	if AcceptsPrecompressedDeflate(wrapped) {
		t.Fatalf("expected wrapped precompRecorder to report accepts=false")
	}

	HintBodySize(wrapped, 4096)
	if rec.hint != 4096 {
		t.Fatalf("expected hint=4096 across unwrap chain, got %d", rec.hint)
	}
	HintBodySize(wrapped, 0)
	if rec.hint != 4096 {
		t.Fatalf("expected non-positive hint to be ignored, got %d", rec.hint)
	}

	plain := httptest.NewRecorder()
	if AcceptsPrecompressedDeflate(plain) {
		t.Fatalf("expected plain recorder to report accepts=false")
	}
	HintBodySize(plain, 1024)
}
