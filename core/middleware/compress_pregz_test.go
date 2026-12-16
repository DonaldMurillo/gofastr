package middleware

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func deflateSyncOnce(s string) ([]byte, uint32) {
	var out bytes.Buffer
	fw, _ := flate.NewWriter(&out, flate.DefaultCompression)
	_, _ = io.WriteString(fw, s)
	_ = fw.Flush()
	return out.Bytes(), crc32.ChecksumIEEE([]byte(s))
}

func assertPrecompressedGzipBody(t *testing.T, rec *httptest.ResponseRecorder, styleFlate []byte, want string) {
	t.Helper()
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !bytes.Contains(rec.Body.Bytes(), styleFlate) {
		t.Fatalf("expected precompressed deflate bytes in wire output")
	}
	br := bytes.NewReader(rec.Body.Bytes())
	zr, err := gzip.NewReader(br)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	// Single-member assertion: browsers and curl reject/truncate multi-member HTTP gzip.
	zr.Multistream(false)
	dec, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip ReadAll (single-member): %v", err)
	}
	if string(dec) != want {
		t.Fatalf("decoded len=%d, want len=%d", len(dec), len(want))
	}
	if br.Len() != 0 {
		t.Fatalf("expected zero unread bytes after single gzip member, got %d trailing bytes", br.Len())
	}
}

func assertPrecompressedIdentityBody(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want empty", got)
	}
	if rec.Body.String() != want {
		t.Fatalf("raw body mismatch: got len=%d, want len=%d", rec.Body.Len(), len(want))
	}
}

func newPrecompressedTestHandler(t *testing.T, prefix, styleRaw string, styleFlate []byte, styleCRC uint32, appRaw string, appFlate []byte, appCRC uint32, suffix string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, prefix)
		pw, ok := w.(precompressedFlateWriter)
		if !ok {
			t.Fatalf("expected precompressedFlateWriter, got %T", w)
		}
		if _, err := pw.WritePrecompressedDeflate(styleFlate, styleCRC, styleRaw); err != nil {
			t.Fatalf("WritePrecompressedDeflate style: %v", err)
		}
		if _, err := pw.WritePrecompressedDeflate(appFlate, appCRC, appRaw); err != nil {
			t.Fatalf("WritePrecompressedDeflate app: %v", err)
		}
		_, _ = io.WriteString(w, suffix)
	})
}

func TestCompressWritePrecompressedDeflateSingleMember(t *testing.T) {
	prefix := "<!DOCTYPE html><html><head><title>Hi</title>"
	styleRaw := "<style>" + strings.Repeat(".a{color:red}", 200) + "</style>\n"
	styleFlate, styleCRC := deflateSyncOnce(styleRaw)
	appRaw := `<style id="cui-app-css">` + strings.Repeat("body{margin:0}", 120) + "</style>\n"
	appFlate, appCRC := deflateSyncOnce(appRaw)
	suffix := "</head><body><p>Hello world</p></body></html>"
	want := prefix + styleRaw + appRaw + suffix
	handler := newPrecompressedTestHandler(t, prefix, styleRaw, styleFlate, styleCRC, appRaw, appFlate, appCRC, suffix)

	cases := []struct {
		name  string
		chain Middleware
		ae    string
		wantG bool
	}{
		{name: "compress gzip", chain: Compress(), ae: "gzip", wantG: true},
		{name: "compress identity", chain: Compress(), ae: "", wantG: false},
		{name: "compress+timeout gzip", chain: Chain(Compress(), Timeout(2*time.Second)), ae: "gzip", wantG: true},
		{name: "compress+timeout identity", chain: Chain(Compress(), Timeout(2*time.Second)), ae: "", wantG: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.ae != "" {
				req.Header.Set("Accept-Encoding", tc.ae)
			}
			rec := httptest.NewRecorder()
			tc.chain(handler).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if tc.wantG {
				assertPrecompressedGzipBody(t, rec, styleFlate, want)
				return
			}
			assertPrecompressedIdentityBody(t, rec, want)
		})
	}
}

func TestCompressWriteString(t *testing.T) {
	large := strings.Repeat("<p>streaming html payload</p>", 400) // > 4096 B
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := io.WriteString(w, "<!DOCTYPE html>"); err != nil {
			t.Errorf("WriteString head: %v", err)
		}
		if _, err := io.WriteString(w, large); err != nil {
			t.Errorf("WriteString body: %v", err)
		}
	})
	want := "<!DOCTYPE html>" + large

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	Compress()(handler).ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	got, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	if string(got) != want {
		t.Fatalf("body len = %d, want %d", len(got), len(want))
	}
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

func TestCompressGzipHeaderWriteErrorPropagates(t *testing.T) {
	errBoom := errors.New("broken pipe on header")
	fw := &failNthWriteRW{header: http.Header{}, failAt: 1, err: errBoom}
	large := strings.Repeat("<p>streaming payload</p>", 120)

	var firstErr, secondErr error
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, firstErr = io.WriteString(w, large)
		_, secondErr = io.WriteString(w, large)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	Compress()(handler).ServeHTTP(fw, req)

	if !errors.Is(firstErr, errBoom) {
		t.Fatalf("first WriteString err = %v, want %v", firstErr, errBoom)
	}
	if !errors.Is(secondErr, errBoom) {
		t.Fatalf("subsequent WriteString err = %v, want %v", secondErr, errBoom)
	}
	if fw.buf.Len() != 0 {
		t.Fatalf("expected no body or trailer written after gzip header failure, got %d bytes", fw.buf.Len())
	}
}

func TestCompressBlockWriteErrorIsSticky(t *testing.T) {
	errBlock := errors.New("block write failed")
	styleRaw := "<style>" + strings.Repeat(".a{color:red}", 200) + "</style>\n"
	styleFlate, styleCRC := deflateSyncOnce(styleRaw)

	fw := &failNthWriteRW{header: http.Header{}, failAt: 2, err: errBlock}
	var preErr, suffixErr, flushErr error
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		pw := w.(precompressedFlateWriter)
		_, preErr = pw.WritePrecompressedDeflate(styleFlate, styleCRC, styleRaw)
		_, suffixErr = io.WriteString(w, "<p>trailing suffix</p>")
		flushErr = http.NewResponseController(w).Flush()
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	Compress()(handler).ServeHTTP(fw, req)

	if !errors.Is(preErr, errBlock) {
		t.Fatalf("precompressed write err = %v, want %v", preErr, errBlock)
	}
	if !errors.Is(suffixErr, errBlock) {
		t.Fatalf("suffix write after block failure err = %v, want %v", suffixErr, errBlock)
	}
	if !errors.Is(flushErr, errBlock) {
		t.Fatalf("flush after block failure = %v, want %v", flushErr, errBlock)
	}
	if fw.buf.Len() != len(gzipHeaderBytes) {
		t.Fatalf("expected only the 10-byte header written before sticky error, got %d bytes", fw.buf.Len())
	}
}

func TestTimeoutFlushReportsSegmentWriteFailure(t *testing.T) {
	const block = "static content"
	compressed, crc := deflateSyncOnce(block)
	for i, part := range []string{"prefix", "block", "suffix"} {
		t.Run(part, func(t *testing.T) {
			dst := &failNthWriteRW{header: http.Header{}, failAt: i + 1, err: io.ErrClosedPipe}
			var flushErr error
			h := Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "before")
				_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(compressed, crc, block)
				_, _ = io.WriteString(w, "after")
				flushErr = http.NewResponseController(w).Flush()
			}))
			h.ServeHTTP(dst, httptest.NewRequest(http.MethodGet, "/", nil))
			if !errors.Is(flushErr, io.ErrClosedPipe) || dst.writes != dst.failAt {
				t.Fatalf("flush = %v after %d writes, want closed pipe on write %d", flushErr, dst.writes, dst.failAt)
			}
		})
	}
}
