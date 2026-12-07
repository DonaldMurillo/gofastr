package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCompressReadsEveryAcceptEncodingLine: Compress read
// Header.Get("Accept-Encoding"), the first field line only, so a client
// listing "br" then "gzip" on separate lines (RFC 9110 §5.3) was served
// identity.
func TestCompressReadsEveryAcceptEncodingLine(t *testing.T) {
	body := strings.Repeat("compress me ", 400)
	h := Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(body))
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header["Accept-Encoding"] = []string{"br", "gzip"}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding %q, want gzip from the second Accept-Encoding line", got)
	}
}

// TestCompressReadsEveryIfNoneMatchLine: Compress rewrote only
// Header.Get("If-None-Match"), so a gzip tag on a later field line
// never mapped back to the handler's tag and a 304 never carried the
// gzip representation's ETag.
func TestCompressReadsEveryIfNoneMatchLine(t *testing.T) {
	var seen string
	h := Compress()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("If-None-Match")
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("ETag", `"abc"`)
		if strings.Contains(seen, `"abc"`) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(bigHTML))
	}))
	req := gzipReq("/a.js")
	req.Header["If-None-Match"] = []string{`"other"`, `"abc-gzip"`}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen != `"other", "abc"` {
		t.Fatalf("handler If-None-Match = %q, want the gzip suffix stripped on the joined list", seen)
	}
	if rec.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != `"abc-gzip"` {
		t.Fatalf("304 ETag = %q, want the gzip tag echoed", got)
	}
}

// TestCompressReadsEveryIfMatchLine: the same first-line-only rewrite
// left a gzip If-Match tag on a later line unchanged, so a PUT echoing
// the tag Compress issued failed the handler's precondition.
func TestCompressReadsEveryIfMatchLine(t *testing.T) {
	var seen string
	h := Compress()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("If-Match")
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodPut, "/items", strings.NewReader(`{}`))
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header["If-Match"] = []string{`"other"`, `"rev-7-gzip"`}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen != `"other", "rev-7"` {
		t.Fatalf("handler If-Match = %q, want the gzip suffix stripped on the joined list", seen)
	}
}

func TestCompressSkipsBlankETagLines(t *testing.T) {
	h := Compress()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"If-Match", "If-None-Match"} {
			if got := r.Header.Get(name); got != `"abc"` {
				t.Errorf("handler %s = %q, want %q", name, got, `"abc"`)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := gzipReq("/a.js")
	for _, name := range []string{"If-Match", "If-None-Match"} {
		req.Header[name] = []string{" \t", `"abc-gzip"`, " "}
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
}

// TestCompressHoldsImmutableOnSecondLine: an immutable directive on a
// second Cache-Control line is as immutable as one on the first; the
// writer read only the first line, so such a body was streamed rather
// than held whole for the compressed-copy cache.
func TestCompressHoldsImmutableOnSecondLine(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header()["Cache-Control"] = []string{"public", "max-age=31536000, immutable"}
	w := &compressWriter{rw: rec, accepts: true, status: http.StatusOK}
	if !w.holdsWhole() {
		t.Fatal("an immutable directive on the second Cache-Control line was not seen")
	}
}
