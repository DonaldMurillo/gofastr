package middleware

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"golang.org/x/net/html"
)

var bigHTML = "<!DOCTYPE html><html><body>" + strings.Repeat("<p>hello compressed world</p>", 200) + "</body></html>"

func gunzip(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return string(out)
}

func serveCompress(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	return serveReq(Compress()(h), req)
}

func htmlHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, body)
	})
}

func gzipReq(target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Header.Set("Accept-Encoding", "gzip, deflate, br")
	return r
}

func etagHandler(etag string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, bigHTML)
	})
}

func deflateSyncOnce(s string) ([]byte, uint32) {
	var out bytes.Buffer
	fw, _ := flate.NewWriter(&out, flate.DefaultCompression)
	_, _ = io.WriteString(fw, s)
	_ = fw.Flush()
	return out.Bytes(), crc32.ChecksumIEEE([]byte(s))
}

func TestCompressGzipsLargeHTML(t *testing.T) {
	rec := serveCompress(htmlHandler(bigHTML), gzipReq("/"))
	if rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") ||
		rec.Header().Get("Content-Length") != "" || rec.Body.Len() >= len(bigHTML)/4 || gunzip(t, rec.Body.Bytes()) != bigHTML {
		t.Fatalf("unexpected gzip response: headers=%v len=%d", rec.Header(), rec.Body.Len())
	}
}

func TestCompressSkipsWithoutAcceptGzip(t *testing.T) {
	for _, ae := range []string{"", "br", "identity", "gzip;q=0", "gzip; q=0.0, br"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if ae != "" {
			r.Header.Set("Accept-Encoding", ae)
		}
		rec := serveCompress(htmlHandler(bigHTML), r)
		if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != bigHTML || !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatalf("ae=%q: encoding=%q vary=%v", ae, rec.Header().Get("Content-Encoding"), rec.Header().Values("Vary"))
		}
	}
}

func TestCompressAcceptsGzipWithQuality(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Encoding", "br;q=1.0, GZIP;q=0.5")
	if got := serveCompress(htmlHandler(bigHTML), r).Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("got %q, want gzip", got)
	}
}

func TestCompressSkipsSmallBody(t *testing.T) {
	if rec := serveCompress(htmlHandler("<p>tiny</p>"), gzipReq("/")); rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != "<p>tiny</p>" {
		t.Fatalf("small body compressed: %q", rec.Header().Get("Content-Encoding"))
	}
}

func TestCompressSkipsBinaryTypes(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, bigHTML)
	})
	if serveCompress(h, gzipReq("/x.png")).Header().Get("Content-Encoding") != "" {
		t.Fatal("image/png compressed")
	}
}

func TestCompressSniffsUntypedBody(t *testing.T) {
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, bigHTML) }), gzipReq("/"))
	if rec.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func TestCompressLeavesEncodedBodies(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "br")
		_, _ = io.WriteString(w, bigHTML)
	})
	if rec := serveCompress(h, gzipReq("/")); rec.Header().Get("Content-Encoding") != "br" || rec.Body.String() != bigHTML {
		t.Fatal("already-encoded body altered")
	}
}

func TestCompressSkipsRangeAndHead(t *testing.T) {
	r := gzipReq("/")
	r.Header.Set("Range", "bytes=0-10")
	if serveCompress(htmlHandler(bigHTML), r).Header().Get("Content-Encoding") != "" {
		t.Fatal("Range compressed")
	}
	head := gzipReq("/")
	head.Method = http.MethodHead
	if serveCompress(htmlHandler(bigHTML), head).Header().Get("Content-Encoding") != "" {
		t.Fatal("HEAD compressed")
	}
}

func TestCompressSkipsEventStream(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+bigHTML+"\n\n")
		w.(http.Flusher).Flush()
	})
	if rec := serveCompress(h, gzipReq("/sse")); rec.Header().Get("Content-Encoding") != "" || !rec.Flushed {
		t.Fatalf("SSE: encoding=%q flushed=%v", rec.Header().Get("Content-Encoding"), rec.Flushed)
	}
}

func TestCompressFlushSendsDecodablePrefix(t *testing.T) {
	first := strings.Repeat("<li>first chunk</li>", 100)
	var mid []byte
	rec := httptest.NewRecorder()
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		mid = append([]byte(nil), rec.Body.Bytes()...)
		_, _ = io.WriteString(w, "<li>tail</li>")
	})).ServeHTTP(rec, gzipReq("/"))
	zr, err := gzip.NewReader(bytes.NewReader(mid))
	if err != nil {
		t.Fatalf("flushed prefix not gzip: %v", err)
	}
	got := make([]byte, len(first))
	if _, err := io.ReadFull(zr, got); err != nil || string(got) != first || gunzip(t, rec.Body.Bytes()) != first+"<li>tail</li>" {
		t.Fatalf("flushed decode mismatch: %v", err)
	}
}

func TestCompressGivesGzipItsOwnETag(t *testing.T) {
	if got := serveCompress(etagHandler(`"abc"`), gzipReq("/a.js")).Header().Get("ETag"); got != `"abc-gzip"` {
		t.Fatalf("gzip ETag = %q", got)
	}
	if got := serveCompress(etagHandler(`"abc"`), httptest.NewRequest(http.MethodGet, "/a.js", nil)).Header().Get("ETag"); got != `"abc"` {
		t.Fatalf("identity ETag = %q", got)
	}
}

func TestCompressRevalidatesGzipETag(t *testing.T) {
	r := gzipReq("/a.js")
	r.Header.Set("If-None-Match", `"abc-gzip"`)
	rec := serveCompress(etagHandler(`"abc"`), r)
	if rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != `"abc-gzip"` || rec.Header().Get("Content-Encoding") != "" || rec.Body.Len() != 0 {
		t.Fatalf("304 mismatch: code=%d hdr=%v len=%d", rec.Code, rec.Header(), rec.Body.Len())
	}
}

func TestFlushReportsBufferedBodyWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		wrap Middleware
	}{{"timeout", Timeout(time.Second)}, {"gzip", Compress()}} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &failedWriteRecorder{httptest.NewRecorder()}
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Accept-Encoding", "gzip")
			var wErr, fErr error
			tc.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				_, wErr = w.Write([]byte("buffered"))
				fErr = http.NewResponseController(w).Flush()
			})).ServeHTTP(rec, r)
			if wErr != nil || !errors.Is(fErr, io.ErrClosedPipe) || (tc.name == "gzip" && rec.Header().Get("Content-Encoding") != "gzip") {
				t.Fatalf("wErr=%v fErr=%v ce=%q", wErr, fErr, rec.Header().Get("Content-Encoding"))
			}
		})
	}
}

func TestStreamFlushFailureThroughMiddleware(t *testing.T) {
	rec := &failedFlushWriter{httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	var err error
	Chain(LoggingFn(discardLogger), MetricsMiddleware(NewMetrics()), Tracing(), CORS(CORSConfig{}), Compress(), Timeout(time.Second))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			err = http.NewResponseController(w).Flush()
		}),
	).ServeHTTP(rec, r)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("flush err = %v", err)
	}
}

func TestCompressServeContentRevalidationKeepsVary(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		http.ServeContent(w, r, "page.html", time.Time{}, strings.NewReader(bigHTML))
	})
	for _, enc := range []string{"gzip", "identity"} {
		r := httptest.NewRequest(http.MethodGet, "/page.html", nil)
		r.Header.Set("Accept-Encoding", enc)
		first := serveCompress(h, r)
		if first.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("%s Vary = %q", enc, first.Header().Get("Vary"))
		}
		r.Header.Set("If-None-Match", first.Header().Get("ETag"))
		reval := serveCompress(h, r)
		if reval.Code != http.StatusNotModified || reval.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s 304: code=%d vary=%v", enc, reval.Code, reval.Header().Values("Vary"))
		}
	}
}

func TestCompressRelabels304OnlyForAMatchedGzipTag(t *testing.T) {
	for _, c := range []struct {
		name          string
		lines         []string
		handler, want string
	}{
		{"identity + stale gzip same line", []string{`"abc", "other-gzip"`}, `"abc"`, `"abc"`},
		{"identity + stale gzip other line", []string{`"abc"`, `"other-gzip"`}, `"abc"`, `"abc"`},
		{"gzip + unrelated identity", []string{`"other", "abc-gzip"`}, `"abc"`, `"abc-gzip"`},
		{"weak gzip vs strong", []string{`W/"abc-gzip"`}, `"abc"`, `"abc-gzip"`},
		{"strong gzip vs weak", []string{`"abc-gzip"`}, `W/"abc"`, `W/"abc-gzip"`},
		{"both named", []string{`"abc", "abc-gzip"`}, `"abc"`, `"abc-gzip"`},
	} {
		r := gzipReq("/a.js")
		for _, l := range c.lines {
			r.Header.Add("If-None-Match", l)
		}
		rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("ETag", c.handler)
			if strings.Contains(r.Header.Get("If-None-Match"), strings.TrimPrefix(c.handler, "W/")) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = io.WriteString(w, bigHTML)
		}), r)
		if rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != c.want {
			t.Fatalf("%s: code=%d etag=%q want %q", c.name, rec.Code, rec.Header().Get("ETag"), c.want)
		}
	}
}

func TestCompressReusesImmutableBodies(t *testing.T) {
	calls := 0
	mw := Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = io.WriteString(w, bigHTML)
	}))
	var bodies [][]byte
	for range 3 {
		rec := serveReq(mw, gzipReq("/app.css?v=1"))
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatal("not gzipped")
		}
		bodies = append(bodies, rec.Body.Bytes())
	}
	if calls != 3 || gunzip(t, bodies[0]) != bigHTML || !bytes.Equal(bodies[1], bodies[2]) || compressCacheLen() == 0 {
		t.Fatalf("immutable cache mismatch: calls=%d cacheLen=%d", calls, compressCacheLen())
	}
}

func serveTaggedSplit(ct, cc string, flush bool) *httptest.ResponseRecorder {
	return serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ct)
		if cc != "" {
			w.Header().Set("Cache-Control", cc)
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = io.WriteString(w, bigHTML[:len(bigHTML)/2])
		if flush {
			w.(http.Flusher).Flush()
		}
		_, _ = io.WriteString(w, bigHTML[len(bigHTML)/2:])
	}), gzipReq("/asset"))
}

func TestCompressFlushedImmutableTagIsWeak(t *testing.T) {
	const cc = "public, max-age=31536000, immutable"
	buffered, flushed := serveTaggedSplit("text/css", cc, false), serveTaggedSplit("text/css", cc, true)
	if gunzip(t, buffered.Body.Bytes()) != bigHTML || gunzip(t, flushed.Body.Bytes()) != bigHTML ||
		bytes.Equal(buffered.Body.Bytes(), flushed.Body.Bytes()) ||
		buffered.Header().Get("ETag") != `"v1-gzip"` || flushed.Header().Get("ETag") != `W/"v1-gzip"` {
		t.Fatalf("etags=%q/%q", buffered.Header().Get("ETag"), flushed.Header().Get("ETag"))
	}
}

func TestCompressFlushedTaggedBodyTagIsWeak(t *testing.T) {
	buffered, flushed := serveTaggedSplit("text/html", "", false), serveTaggedSplit("text/html", "", true)
	if gunzip(t, buffered.Body.Bytes()) != bigHTML || gunzip(t, flushed.Body.Bytes()) != bigHTML ||
		buffered.Header().Get("ETag") != `"v1-gzip"` || flushed.Header().Get("ETag") != `W/"v1-gzip"` {
		t.Fatalf("etags=%q/%q", buffered.Header().Get("ETag"), flushed.Header().Get("ETag"))
	}
}

func TestCompressForwardsHijack(t *testing.T) {
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, _, err := http.NewResponseController(w).Hijack(); err != nil {
			t.Fatalf("hijack: %v", err)
		}
	})).ServeHTTP(rec, gzipReq("/ws"))
	if !rec.hijacked {
		t.Fatal("Hijack did not reach underlying writer")
	}
}

func TestCompressKeepsFirstStatus(t *testing.T) {
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusCreated)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "ok")
	}), gzipReq("/"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201", rec.Code)
	}
	rec2 := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "ok")
		w.WriteHeader(http.StatusInternalServerError)
	}), gzipReq("/"))
	if rec2.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec2.Code)
	}
}

func TestCompressHonorsGzipQZero(t *testing.T) {
	for _, ae := range []string{"gzip;q=0, *;q=1", "*;q=1, gzip;q=0", "x-gzip;q=0, *"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", ae)
		if got := serveCompress(htmlHandler(bigHTML), r).Header().Get("Content-Encoding"); got != "" {
			t.Errorf("%q compressed as %q", ae, got)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Encoding", "br, *;q=0.1")
	if serveCompress(htmlHandler(bigHTML), r).Header().Get("Content-Encoding") != "gzip" {
		t.Error("wildcard alone did not compress")
	}
}

func TestCompressIfMatchGzipTag(t *testing.T) {
	const tag = `"rev-7"`
	body := `{"items":[` + strings.Repeat(`{"name":"widget","qty":1},`, 100) + `{}]}`
	h := Compress()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			if r.Header.Get("If-Match") != tag {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", tag)
		_, _ = io.WriteString(w, body)
	}))
	get := serveReq(h, gzipReq("/items"))
	issued := get.Header().Get("ETag")
	if get.Header().Get("Content-Encoding") != "gzip" || issued != `"rev-7-gzip"` {
		t.Fatalf("GET: ce=%q etag=%q", get.Header().Get("Content-Encoding"), issued)
	}
	put := httptest.NewRequest(http.MethodPut, "/items", strings.NewReader(`{}`))
	put.Header.Set("Accept-Encoding", "gzip")
	put.Header.Set("If-Match", issued)
	if rec := serveReq(h, put); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT got %d, want 204", rec.Code)
	}
}

func TestCompressFailedHijackKeepsWriter(t *testing.T) {
	rec := noHijackRecorder{httptest.NewRecorder()}
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, _, err := http.NewResponseController(w).Hijack(); err == nil {
			t.Fatal("expected hijack error")
		}
		http.Error(w, "upgrade unavailable", http.StatusNotImplemented)
	})).ServeHTTP(rec, gzipReq("/ws"))
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), "upgrade unavailable") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestCompressSuffixesGzipLookingETag(t *testing.T) {
	tag := serveCompress(etagHandler(`"v1-gzip"`), gzipReq("/a.js")).Header().Get("ETag")
	if tag != `"v1-gzip-gzip"` {
		t.Fatalf("tag = %q", tag)
	}
	r := gzipReq("/a.js")
	r.Header.Set("If-None-Match", tag)
	if rec := serveCompress(etagHandler(`"v1-gzip"`), r); rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != tag {
		t.Fatalf("304: code=%d etag=%q", rec.Code, rec.Header().Get("ETag"))
	}
}

func TestCompressSniffsBufferedBytes(t *testing.T) {
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "\n")
		_, _ = io.WriteString(w, bigHTML)
	}), gzipReq("/"))
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || rec.Header().Get("Content-Encoding") != "gzip" || gunzip(t, rec.Body.Bytes()) != "\n"+bigHTML {
		t.Fatalf("buffered sniff failed: %v", rec.Header())
	}
	small := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, " ")
		_, _ = io.WriteString(w, "<!DOCTYPE html><p>hi</p>")
	}), gzipReq("/"))
	if !strings.HasPrefix(small.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("small ct = %q", small.Header().Get("Content-Type"))
	}
}

func TestCompressSniffsOnlyWhereNetHTTPDoes(t *testing.T) {
	srv := httptest.NewServer(Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "br")
		_, _ = io.WriteString(w, "\x1f\x8b\x08 not really")
	})))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		t.Errorf("encoded body sniffed: %q", ct)
	}
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil
		_, _ = io.WriteString(w, bigHTML)
	}), gzipReq("/"))
	if rec.Header().Get("Content-Type") != "" {
		t.Errorf("suppressed ct = %q", rec.Header().Get("Content-Type"))
	}
}

func TestCompressDropsAcceptRanges(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "a.html", time.Time{}, strings.NewReader(bigHTML))
	})
	rec := serveCompress(h, gzipReq("/a.html"))
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Accept-Ranges") != "" {
		t.Fatalf("gzip hdr=%v", rec.Header())
	}
	if serveCompress(h, httptest.NewRequest(http.MethodGet, "/a.html", nil)).Header().Get("Accept-Ranges") != "bytes" {
		t.Fatal("identity lost Accept-Ranges")
	}
}

func TestCompressSniffsAtFlush(t *testing.T) {
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<!DOCTYPE html><html><head><title>t</title></head>")
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, bigHTML)
	}), gzipReq("/"))
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("hdr=%v", rec.Header())
	}
}

func TestCompressCachesOnSecondSighting(t *testing.T) {
	body := []byte(bigHTML + "<!-- one-off " + rand.Text() + " -->")
	before := compressCacheLen()
	cachedGzip(body)
	if compressCacheLen() != before {
		t.Fatal("cached on first sighting")
	}
	cachedGzip(body)
	if compressCacheLen() != before+1 {
		t.Fatal("not cached on second sighting")
	}
}

func TestCompressSightingsShareBytes(t *testing.T) {
	var b strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&b, "<li data-n=%d>row %d of %d</li>", i*7919%1000, i, i%13)
	}
	if !bytes.Equal(cachedGzip([]byte(b.String())), cachedGzip([]byte(b.String()))) {
		t.Fatal("two sightings differed")
	}
}

func TestCompressPanicMidStreamCutsTheResponse(t *testing.T) {
	h := RecoveryFn(discardLogger)(Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, bigHTML)
		_ = http.NewResponseController(w).Flush()
		panic("boom")
	})))
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if resp.Header.Get("Content-Encoding") != "gzip" || !errors.Is(err, io.ErrUnexpectedEOF) || bytes.Contains(raw, []byte("Internal Server Error")) {
		t.Fatalf("ce=%q err=%v raw=%q", resp.Header.Get("Content-Encoding"), err, raw)
	}
}

func TestRecoveryLetsAbortHandlerThrough(t *testing.T) {
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want ErrAbortHandler", v)
		}
	}()
	RecoveryFn(discardLogger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })).
		ServeHTTP(httptest.NewRecorder(), gzipReq("/"))
	t.Fatal("Recovery swallowed ErrAbortHandler")
}

func TestCompressPanicBeforeDecisionIs500(t *testing.T) {
	h := RecoveryFn(discardLogger)(Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<p>partial</p>")
		panic("boom")
	})))
	if rec := serveReq(h, gzipReq("/")); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "partial") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestCompressImmutablePanicIsPlain500(t *testing.T) {
	h := RecoveryFn(discardLogger)(Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("ETag", `"v1"`)
		_, _ = io.WriteString(w, bigHTML)
		panic("boom")
	})))
	if rec := serveReq(h, gzipReq("/a.css")); rec.Code != http.StatusInternalServerError || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("got %d ce=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
}

func TestCompressReadsEveryAcceptEncodingLine(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header["Accept-Encoding"] = []string{"br", "gzip"}
	if got := serveCompress(htmlHandler(bigHTML), r).Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("got %q, want gzip", got)
	}
}

func TestCompressReadsEveryIfNoneMatchLine(t *testing.T) {
	var seen string
	r := gzipReq("/a.js")
	r.Header["If-None-Match"] = []string{`"other"`, `"abc-gzip"`}
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("If-None-Match")
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("ETag", `"abc"`)
		if strings.Contains(seen, `"abc"`) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, bigHTML)
	}), r)
	if seen != `"other", "abc"` || rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != `"abc-gzip"` {
		t.Fatalf("seen=%q code=%d etag=%q", seen, rec.Code, rec.Header().Get("ETag"))
	}
}

func TestCompressReadsEveryIfMatchLine(t *testing.T) {
	var seen string
	r := httptest.NewRequest(http.MethodPut, "/items", strings.NewReader(`{}`))
	r.Header.Set("Accept-Encoding", "gzip")
	r.Header["If-Match"] = []string{`"other"`, `"rev-7-gzip"`}
	serveCompress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("If-Match")
		w.WriteHeader(http.StatusNoContent)
	}), r)
	if seen != `"other", "rev-7"` {
		t.Fatalf("seen = %q", seen)
	}
}

func TestCompressSkipsBlankETagLines(t *testing.T) {
	r := gzipReq("/a.js")
	for _, name := range []string{"If-Match", "If-None-Match"} {
		r.Header[name] = []string{" \t", `"abc-gzip"`, " "}
	}
	serveCompress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"If-Match", "If-None-Match"} {
			if got := r.Header.Get(name); got != `"abc"` {
				t.Errorf("%s = %q", name, got)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}), r)
}

func TestCompressHoldsImmutableOnSecondLine(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header()["Cache-Control"] = []string{"public", "max-age=31536000, immutable"}
	if w := (&compressWriter{rw: rec, accepts: true, status: http.StatusOK}); !w.holdsWhole() {
		t.Fatal("second Cache-Control line immutable not seen")
	}
}

func checkPrecompressedCase(t *testing.T, chain Middleware, h http.Handler, ae string, wantG bool, needle []byte, want string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if ae != "" {
		r.Header.Set("Accept-Encoding", ae)
	}
	rec := serveReq(chain(h), r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if !wantG {
		if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != want {
			t.Fatalf("identity mismatch")
		}
		return
	}
	assertSingleMemberGzip(t, rec, needle, want)
}

func TestCompressWritePrecompressedDeflateSingleMember(t *testing.T) {
	prefix := "<!DOCTYPE html><html><head><title>Hi</title>"
	styleRaw := "<style>" + strings.Repeat(".a{color:red}", 200) + "</style>\n"
	styleFlate, styleCRC := deflateSyncOnce(styleRaw)
	appRaw := `<style id="cui-app-css">` + strings.Repeat("body{margin:0}", 120) + "</style>\n"
	appFlate, appCRC := deflateSyncOnce(appRaw)
	suffix := "</head><body><p>Hello world</p></body></html>"
	want := prefix + styleRaw + appRaw + suffix
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, prefix)
		pw := w.(precompressedFlateWriter)
		if _, err := pw.WritePrecompressedDeflate(styleFlate, styleCRC, styleRaw); err != nil {
			t.Fatal(err)
		}
		if _, err := pw.WritePrecompressedDeflate(appFlate, appCRC, appRaw); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, suffix)
	})
	for _, tc := range []struct {
		name  string
		chain Middleware
		ae    string
		wantG bool
	}{
		{"compress gzip", Compress(), "gzip", true},
		{"compress identity", Compress(), "", false},
		{"compress+timeout gzip", Chain(Compress(), Timeout(2*time.Second)), "gzip", true},
		{"compress+timeout identity", Chain(Compress(), Timeout(2*time.Second)), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPrecompressedCase(t, tc.chain, h, tc.ae, tc.wantG, styleFlate, want)
		})
	}
}

func assertSingleMemberGzip(t *testing.T, rec *httptest.ResponseRecorder, needle []byte, want string) {
	t.Helper()
	if rec.Header().Get("Content-Encoding") != "gzip" || !bytes.Contains(rec.Body.Bytes(), needle) {
		t.Fatal("missing gzip or precompressed bytes")
	}
	br := bytes.NewReader(rec.Body.Bytes())
	zr, err := gzip.NewReader(br)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	zr.Multistream(false)
	dec, err := io.ReadAll(zr)
	if err != nil || string(dec) != want || br.Len() != 0 {
		t.Fatalf("single-member decode failed: err=%v trailing=%d", err, br.Len())
	}
}

func TestCompressWriteString(t *testing.T) {
	large := strings.Repeat("<p>streaming html payload</p>", 400)
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!DOCTYPE html>")
		_, _ = io.WriteString(w, large)
	}), gzipReq("/"))
	if rec.Header().Get("Content-Encoding") != "gzip" || gunzip(t, rec.Body.Bytes()) != "<!DOCTYPE html>"+large {
		t.Fatal("WriteString gzip mismatch")
	}
}

func TestCompressGzipHeaderWriteErrorPropagates(t *testing.T) {
	errBoom := errors.New("broken pipe on header")
	fw := &failNthWriteRW{header: http.Header{}, failAt: 1, err: errBoom}
	large := strings.Repeat("<p>streaming payload</p>", 120)
	var e1, e2 error
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, e1 = io.WriteString(w, large)
		_, e2 = io.WriteString(w, large)
	})).ServeHTTP(fw, gzipReq("/"))
	if !errors.Is(e1, errBoom) || !errors.Is(e2, errBoom) || fw.buf.Len() != 0 {
		t.Fatalf("e1=%v e2=%v len=%d", e1, e2, fw.buf.Len())
	}
}

func TestCompressBlockWriteErrorIsSticky(t *testing.T) {
	errBlock := errors.New("block write failed")
	styleRaw := "<style>" + strings.Repeat(".a{color:red}", 200) + "</style>\n"
	styleFlate, styleCRC := deflateSyncOnce(styleRaw)
	fw := &failNthWriteRW{header: http.Header{}, failAt: 2, err: errBlock}
	var preErr, sufErr, flErr error
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, preErr = w.(precompressedFlateWriter).WritePrecompressedDeflate(styleFlate, styleCRC, styleRaw)
		_, sufErr = io.WriteString(w, "<p>trailing suffix</p>")
		flErr = http.NewResponseController(w).Flush()
	})).ServeHTTP(fw, gzipReq("/"))
	if !errors.Is(preErr, errBlock) || !errors.Is(sufErr, errBlock) || !errors.Is(flErr, errBlock) || fw.buf.Len() != len(gzipHeaderBytes) {
		t.Fatalf("errs=%v/%v/%v len=%d", preErr, sufErr, flErr, fw.buf.Len())
	}
}

func TestTimeoutFlushReportsSegmentWriteFailure(t *testing.T) {
	const block = "static content"
	compressed, crc := deflateSyncOnce(block)
	for i, part := range []string{"prefix", "block", "suffix"} {
		t.Run(part, func(t *testing.T) {
			dst := &failNthWriteRW{header: http.Header{}, failAt: i + 1, err: io.ErrClosedPipe}
			var flushErr error
			Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "before")
				_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(compressed, crc, block)
				_, _ = io.WriteString(w, "after")
				flushErr = http.NewResponseController(w).Flush()
			})).ServeHTTP(dst, httptest.NewRequest(http.MethodGet, "/", nil))
			if !errors.Is(flushErr, io.ErrClosedPipe) || dst.writes != dst.failAt {
				t.Fatalf("flush=%v writes=%d want %d", flushErr, dst.writes, dst.failAt)
			}
		})
	}
}

// --- ReadFrom & stream buffer tests ---

type compressReadError struct{ err error }

func (s compressReadError) Read([]byte) (int, error) { return 0, s.err }

type compressFinalReadError struct {
	body string
	err  error
}

func (s *compressFinalReadError) Read(b []byte) (int, error) {
	if s.body == "" {
		return 0, io.EOF
	}
	n := copy(b, s.body)
	s.body = s.body[n:]
	if s.body == "" {
		return n, s.err
	}
	return n, nil
}

func runIdentityReadFromCase(t *testing.T, accepts, ct, prefix string, initialWrite int) {
	t.Helper()
	body := prefix + strings.Repeat("response bytes\n", 4096)
	rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "/file", nil)
	r.Header.Set("Accept-Encoding", accepts)
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(http.StatusCreated)
		if initialWrite != 0 {
			_, _ = io.WriteString(w, body[:initialWrite])
		}
		if copied, err := io.Copy(w, fileLike(body[initialWrite:])); err != nil || copied != int64(len(body)-initialWrite) {
			t.Fatalf("copy = %d, %v", copied, err)
		}
		w.WriteHeader(http.StatusBadGateway)
	})).ServeHTTP(rec, r)
	if !rec.readFrom || rec.Body.String() != body || rec.Code != http.StatusCreated || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("readFrom=%v code=%d ce=%q", rec.readFrom, rec.Code, rec.Header().Get("Content-Encoding"))
	}
}

func TestCompressKeepsIdentityReadFrom(t *testing.T) {
	for _, tc := range []struct{ name, accepts, ct, prefix string }{
		{"identity text", "", "text/plain", ""},
		{"sniffed text", "", "", ""},
		{"refused gzip", "gzip;q=0", "text/html", ""},
		{"binary", "gzip", "application/octet-stream", ""},
		{"sniffed image", "gzip", "", "\x89PNG\r\n\x1a\n"},
	} {
		for _, initW := range []int{0, 3} {
			t.Run(tc.name+strconv.Itoa(initW), func(t *testing.T) {
				runIdentityReadFromCase(t, tc.accepts, tc.ct, tc.prefix, initW)
			})
		}
	}
}

func TestCompressReadFromKeepsGzip(t *testing.T) {
	for _, etag := range []string{"", `"file"`} {
		body := strings.Repeat("compressible response\n", 2048)
		rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("ETag", etag)
			if _, err := io.Copy(w, fileLike(body)); err != nil {
				t.Fatal(err)
			}
		})).ServeHTTP(rec, gzipReq("/file"))
		if rec.readFrom || rec.Header().Get("Content-Encoding") != "gzip" || gunzip(t, rec.Body.Bytes()) != body {
			t.Fatalf("gzip ReadFrom mismatch: readFrom=%v", rec.readFrom)
		}
	}
}

func runEmptyCopyCase(t *testing.T, ct, accepts string, srcErr error) {
	t.Helper()
	rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "/file", nil)
	r.Header.Set("Accept-Encoding", accepts)
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		copied, err := io.Copy(w, compressReadError{srcErr})
		if copied != 0 || (srcErr == io.EOF && err != nil) || (srcErr != io.EOF && !errors.Is(err, srcErr)) {
			t.Fatalf("empty copy = %d, %v", copied, err)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "unavailable")
	})).ServeHTTP(rec, r)
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "unavailable" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestCompressEmptyCopyKeepsStatus(t *testing.T) {
	want := errors.New("source failed")
	for _, ct := range []string{"text/plain", "application/octet-stream", ""} {
		for _, ae := range []string{"", "gzip", "gzip;q=0"} {
			for _, err := range []error{io.EOF, want} {
				runEmptyCopyCase(t, ct, ae, err)
			}
		}
	}
}

func TestCompressReadFromReturnsErrors(t *testing.T) {
	want := errors.New("source failed")
	for _, sniff := range []bool{false, true} {
		rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if !sniff {
				w.Header().Set("Content-Type", "text/plain")
			}
			src := io.MultiReader(fileLike("partial"), compressReadError{want})
			if copied, err := io.Copy(w, struct{ io.Reader }{src}); copied != 7 || !errors.Is(err, want) {
				t.Fatalf("copy = %d, %v", copied, err)
			}
		}), httptest.NewRequest(http.MethodGet, "/file", nil))
		if rec.Body.String() != "partial" {
			t.Fatalf("partial = %q", rec.Body.String())
		}
	}
}

func runFinalReadErrorCase(t *testing.T, ct, ae string, size int, prefix string, want error) {
	t.Helper()
	body := strings.Repeat("x", size)
	r := httptest.NewRequest(http.MethodGet, "/file", nil)
	r.Header.Set("Accept-Encoding", ae)
	rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if prefix != "" {
			_, _ = io.WriteString(w, prefix)
		}
		if copied, err := io.Copy(w, &compressFinalReadError{body, want}); copied != int64(size) || !errors.Is(err, want) {
			t.Fatalf("copy = %d, %v", copied, err)
		}
	}), r)
	if rec.Body.String() != prefix+body {
		t.Fatalf("got %q, want %q", rec.Body.String(), prefix+body)
	}
}

func TestCompressCopyKeepsFinalReadError(t *testing.T) {
	want := errors.New("source failed with final bytes")
	for _, ct := range []string{"text/plain", "application/octet-stream", ""} {
		for _, ae := range []string{"", "gzip", "gzip;q=0"} {
			for _, sz := range []int{1, 7, sniffLen} {
				for _, pfx := range []string{"", "prefix"} {
					runFinalReadErrorCase(t, ct, ae, sz, pfx, want)
				}
			}
		}
	}
}

func TestCompressServeContentDirect(t *testing.T) {
	body := strings.Repeat("file contents\n", 4096)
	rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	Compress()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "file.txt", time.Time{}, strings.NewReader(body))
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/file.txt", nil))
	if !rec.readFrom || rec.Body.String() != body {
		t.Fatalf("readFrom=%v len=%d", rec.readFrom, rec.Body.Len())
	}
}

func TestCompressReadFromAfterHijack(t *testing.T) {
	copied, err := (&compressWriter{hijacked: true}).ReadFrom(strings.NewReader("unused"))
	if copied != 0 || !errors.Is(err, http.ErrHijacked) {
		t.Fatalf("got %d, %v", copied, err)
	}
}

func TestCompressStreamKeepsNoBuffer(t *testing.T) {
	for _, ct := range []string{"text/event-stream", "text/plain"} {
		t.Run(ct, func(t *testing.T) {
			event := "data: " + strings.Repeat("x", 4096) + "\n\n"
			rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", ct)
				_, _ = w.Write([]byte(event[:100]))
				_, _ = w.Write([]byte(event[100:]))
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Fatal(err)
				}
				if held := w.(*compressWriter).buf.Cap(); held != 0 {
					t.Errorf("buffer still holds %d bytes", held)
				}
			}), gzipReq("/"))
			if rec.Body.Len() == 0 {
				t.Error("empty body")
			}
		})
	}
}

// --- CORS helpers & tests ---

func preflightReq(origin, method, headers string) *http.Request {
	r := httptest.NewRequest(http.MethodOptions, "/api/things", nil)
	r.Header.Set("Origin", origin)
	r.Header.Set("Access-Control-Request-Method", method)
	if headers != "" {
		r.Header.Set("Access-Control-Request-Headers", headers)
	}
	return r
}

func originReq(method, origin string) *http.Request {
	r := httptest.NewRequest(method, "/", nil)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	return r
}

func wildcardACAO(t *testing.T, method string, h http.HandlerFunc) (string, string) {
	t.Helper()
	srv := httptest.NewServer(CORS(CORSConfig{AllowedOrigins: []string{"*"}})(h))
	defer srv.Close()
	req, _ := http.NewRequest(method, srv.URL+"/thing", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	return resp.Header.Get("Access-Control-Allow-Origin"), resp.Header.Get("Access-Control-Allow-Credentials")
}

func TestCORSAllowAnyHeaderEchoesRequestedHeaders(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"http://localhost:5173"}, AllowAnyHeader: true, AllowAnyMethod: true})(noopHandler)
	rec := serveReq(h, preflightReq("http://localhost:5173", "PURGE", "X-Request-Tag, content-type"))
	if rec.Code != http.StatusNoContent ||
		rec.Header().Get("Access-Control-Allow-Headers") != "x-request-tag, content-type" ||
		rec.Header().Get("Access-Control-Allow-Methods") != "PURGE" {
		t.Fatalf("code=%d headers=%v", rec.Code, rec.Header())
	}
	vary := strings.Join(rec.Header().Values("Vary"), ",")
	for _, v := range []string{"Origin", "Access-Control-Request-Headers", "Access-Control-Request-Method"} {
		if !strings.Contains(vary, v) {
			t.Fatalf("Vary = %q; want %s", vary, v)
		}
	}
}

func TestCORSWithoutAllowAnyHeaderKeepsList(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"http://localhost:5173"}})(noopHandler)
	rec := serveReq(h, preflightReq("http://localhost:5173", "POST", "X-Request-Tag"))
	if got := rec.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, Authorization" {
		t.Fatalf("Allow-Headers = %q; want default", got)
	}
}

func TestCORSAllowAnyHeaderRejectedOriginGetsNothing(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"http://localhost:5173"}, AllowAnyHeader: true, AllowAnyMethod: true})(noopHandler)
	rec := serveReq(h, preflightReq("https://evil.example", "POST", "X-Request-Tag"))
	if rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Headers") != "" || rec.Header().Get("Access-Control-Allow-Methods") != "" {
		t.Fatalf("rejected origin = %d, headers %v", rec.Code, rec.Header())
	}
}

func TestCORSAllowAnyHeaderEchoesOnlyTokens(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"*"}, AllowAnyHeader: true, AllowAnyMethod: true})(noopHandler)
	r := preflightReq("http://a.example", "GET\x7f", "")
	many := make([]string, 200)
	for i := range many {
		many[i] = fmt.Sprintf("x-h%d", i)
	}
	r.Header["Access-Control-Request-Headers"] = []string{"x-ok, bad header, x\"q, x-ok, " + strings.Join(many, ",")}
	rec := serveReq(h, r)
	got := rec.Header().Get("Access-Control-Allow-Headers")
	if strings.Contains(got, "bad header") || strings.Contains(got, `"`) || strings.Count(got, "x-ok") != 1 || len(strings.Split(got, ",")) > maxEchoedHeaders {
		t.Fatalf("Allow-Headers = %q", got)
	}
	if m := rec.Header().Get("Access-Control-Allow-Methods"); strings.ContainsRune(m, 0x7f) || m != "GET, POST, PUT, DELETE, PATCH, OPTIONS" {
		t.Fatalf("Allow-Methods = %q", m)
	}
}

func TestCORS_SanitizesConfigTokens(t *testing.T) {
	h := CORS(CORSConfig{
		AllowedOrigins: []string{"https://good.example"},
		AllowedMethods: []string{"GET", "POST\r\nX-Forged: 1"},
		AllowedHeaders: []string{"Content-Type", "X-Bad\nSet-Cookie: x=1"},
	})(noopHandler)
	rec := serveReq(h, preflightReq("https://good.example", "POST", ""))
	for _, name := range []string{"Access-Control-Allow-Methods", "Access-Control-Allow-Headers"} {
		if got := rec.Header().Get(name); strings.ContainsAny(got, "\r\n\x00\x7f") || rec.Header().Get("X-Forged") != "" {
			t.Fatalf("CORS %s unsanitized: %q", name, got)
		}
	}
}

func TestCORS_RejectedOriginOmitsAllowMetadata(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://good.example"}})(okHandler)
	rec := serveReq(h, originReq(http.MethodGet, "https://evil.example"))
	for _, hdr := range []string{"Access-Control-Allow-Methods", "Access-Control-Allow-Headers"} {
		if got := rec.Header().Get(hdr); got != "" {
			t.Fatalf("rejected origin received %s=%q", hdr, got)
		}
	}
}

func TestCORS_RejectedOriginPreflightReturnsForbidden(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://good.example"}})(okHandler)
	if rec := serveReq(h, preflightReq("https://evil.example", "POST", "")); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func TestCORS_EmptyAllowedOriginsDenyAllWithoutExtraHeaders(t *testing.T) {
	rec := serveReq(CORS(CORSConfig{})(okHandler), originReq(http.MethodGet, "https://any.example"))
	for _, k := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers"} {
		if rec.Header().Get(k) != "" {
			t.Fatalf("empty AllowedOrigins emitted %s", k)
		}
	}
}

func TestCORS_WildcardStripsCredentialsHeader(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"*"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.WriteHeader(http.StatusOK)
	}))
	if got := serveReq(h, originReq(http.MethodGet, "https://evil.example")).Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("wildcard kept credentials: %q", got)
	}
}

func TestCORS_PreservesFlusherAndHijacker(t *testing.T) {
	var sawF, sawH bool
	h := CORS(CORSConfig{AllowedOrigins: []string{"*"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, sawF = w.(http.Flusher)
		_, sawH = w.(http.Hijacker)
	}))
	h.ServeHTTP(&hijackRecorder{ResponseRecorder: httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/", nil))
	if !sawF || !sawH {
		t.Fatalf("flusher=%v hijacker=%v", sawF, sawH)
	}
}

func TestCORS_WildcardStillStripsCredentials(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"*"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Header().Get("Access-Control-Allow-Credentials") != "" || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func TestCORS_WildcardStripsCredentialsOnFlush(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"*"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	if got := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)).Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("credentials survived Flush: %q", got)
	}
}

func TestCORS_AppendsVaryInsteadOfClobbering(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://ok.example"}})(okHandler)
	rec := httptest.NewRecorder()
	rec.Header().Set("Vary", "Accept-Encoding")
	h.ServeHTTP(rec, originReq(http.MethodGet, "https://ok.example"))
	vary := strings.Join(rec.Header().Values("Vary"), ",")
	if !strings.Contains(vary, "Accept-Encoding") || !strings.Contains(vary, "Origin") {
		t.Fatalf("Vary = %q", vary)
	}
}

func TestCORS_OriginMatchIsExactNotSubstring(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://good.example"}})(okHandler)
	for _, bad := range []string{
		"https://good.example.evil.com", "https://evil.com/good.example", "https://good.example.",
		"https://good.example ", "HTTPS://GOOD.EXAMPLE", "https://good.example\x00.evil.com", "null",
	} {
		if got := serveReq(h, originReq(http.MethodGet, bad)).Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("origin %q echoed as %q", bad, got)
		}
	}
	rec := serveReq(h, originReq(http.MethodGet, "https://good.example"))
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://good.example" || !slices.Contains(rec.Header().Values("Vary"), "Origin") {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func TestCORS_PlainOptionsReachesHandler(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, OPTIONS")
		w.WriteHeader(http.StatusOK)
	})
	for _, origins := range [][]string{{"https://good.example"}, {"*"}} {
		for _, origin := range []string{"", "https://good.example"} {
			rec := serveReq(CORS(CORSConfig{AllowedOrigins: origins})(inner), originReq(http.MethodOptions, origin))
			if rec.Code != http.StatusOK || rec.Header().Get("Allow") == "" {
				t.Errorf("origins=%v origin=%q: got %d", origins, origin, rec.Code)
			}
		}
	}
}

func TestCORS_VaryOriginOnEveryResponse(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://good.example"}})(okHandler)
	for _, origin := range []string{"", "https://evil.example", "https://good.example"} {
		if got := serveReq(h, originReq(http.MethodGet, origin)).Header().Values("Vary"); !slices.Equal(got, []string{"Origin"}) {
			t.Errorf("origin %q: Vary = %q", origin, got)
		}
	}
}

func TestStripCredsCoversEmptyResponse(t *testing.T) {
	acao, acac := wildcardACAO(t, http.MethodDelete, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	})
	if acao == "*" && acac != "" {
		t.Fatalf("wildcard ACAO shipped with credentials: %q", acac)
	}
}

func TestStripCredsCoversWrittenResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   http.HandlerFunc
	}{
		{"write", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			_, _ = w.Write([]byte("ok"))
		}},
		{"write string", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			_, _ = io.WriteString(w, bigHTML)
		}},
		{"precompressed block", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			flateBytes, rawCRC := deflateSyncOnce(bigHTML)
			_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, bigHTML)
		}},
		{"writeheader", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.WriteHeader(http.StatusAccepted)
		}},
		{"flush", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if acao, acac := wildcardACAO(t, http.MethodPost, tc.fn); acao == "*" && acac != "" {
				t.Fatalf("wildcard ACAO shipped with credentials: %q", acac)
			}
		})
	}
}

func TestCORSStripsCredsAfterPanic(t *testing.T) {
	h := RecoveryFn(discardLogger)(CORS(CORSConfig{AllowedOrigins: []string{"*"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		panic("boom")
	})))
	if got := serveReq(h, originReq(http.MethodPost, "https://app.example")).Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("credentials survived panic: %q", got)
	}
}

func TestCORSStripsHandlerWildcard(t *testing.T) {
	h := CORS(CORSConfig{AllowedOrigins: []string{"https://app.example"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.WriteHeader(http.StatusOK)
	}))
	if got := serveReq(h, originReq(http.MethodGet, "https://app.example")).Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("credentials survived handler wildcard: %q", got)
	}
}

// --- SecurityHeaders, CSP, HSTS, TrustedTypes ---

func secResp(cfg SecurityHeadersConfig, mutate func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "http://app.example/", nil)
	if mutate != nil {
		mutate(r)
	}
	return serveReq(SecurityHeaders(cfg)(okHandler), r)
}

func cspOf(cfg SecurityHeadersConfig) string {
	return secResp(cfg, nil).Header().Get("Content-Security-Policy")
}

func hstsVal(cfg SecurityHeadersConfig, mutate func(*http.Request)) string {
	return secResp(cfg, mutate).Header().Get("Strict-Transport-Security")
}

func TestSecurityHeaders_CSPNoUnsafeDirectives(t *testing.T) {
	csp := cspOf(SecurityHeadersConfig{})
	if csp == "" {
		t.Fatal("missing CSP")
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "default-src *"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP contains %q: %s", bad, csp)
		}
	}
}

func TestSecurityHeaders_HSTSOnHTTPSConfig(t *testing.T) {
	if got := hstsVal(SecurityHeadersConfig{Secure: true, HSTSMaxAge: 31536000}, nil); !strings.Contains(got, "max-age=31536000") {
		t.Fatalf("HSTS = %q", got)
	}
}

func TestSecurityHeaders_FrameOptionsDenyOrSameorigin(t *testing.T) {
	if got := secResp(SecurityHeadersConfig{}, nil).Header().Get("X-Frame-Options"); got != "DENY" && got != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
}

func TestSecurityHeaders_CORPPresent(t *testing.T) {
	if secResp(SecurityHeadersConfig{}, nil).Header().Get("Cross-Origin-Resource-Policy") == "" {
		t.Fatal("missing CORP")
	}
}

func TestSecurityHeaders_COOPPresent(t *testing.T) {
	if secResp(SecurityHeadersConfig{}, nil).Header().Get("Cross-Origin-Opener-Policy") == "" {
		t.Fatal("missing COOP")
	}
}

func TestDefaultCSPBoundsFormAndObject(t *testing.T) {
	csp := cspOf(SecurityHeadersConfig{})
	for _, want := range []string{"form-action 'self'", "object-src 'none'", "default-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "worker-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("default CSP missing %q: %q", want, csp)
		}
	}
	if got := cspOf(SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'none'"}); got != "default-src 'none'" {
		t.Errorf("host CSP altered: %q", got)
	}
}

func TestHSTSDefaultOnTLS(t *testing.T) {
	if got := hstsVal(SecurityHeadersConfig{}, func(r *http.Request) { r.TLS = &tls.ConnectionState{} }); got != "max-age=31536000" {
		t.Fatalf("TLS HSTS = %q", got)
	}
}

func TestHSTSHonorsForwardedProto(t *testing.T) {
	setXFP := func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }
	if got := hstsVal(SecurityHeadersConfig{TrustedProxies: []string{"192.0.2.1"}}, setXFP); got != "max-age=31536000" {
		t.Fatalf("trusted proxy HSTS = %q", got)
	}
	if got := hstsVal(SecurityHeadersConfig{}, setXFP); got != "" {
		t.Fatalf("untrusted proxy HSTS = %q", got)
	}
}

func TestHSTSAbsentOnPlainHTTP(t *testing.T) {
	if got := hstsVal(SecurityHeadersConfig{}, nil); got != "" {
		t.Fatalf("plain HTTP HSTS = %q", got)
	}
}

func TestHSTSExplicitOptOut(t *testing.T) {
	if got := hstsVal(SecurityHeadersConfig{HSTSMaxAge: -1}, func(r *http.Request) { r.TLS = &tls.ConnectionState{} }); got != "" {
		t.Fatalf("disabled HSTS = %q", got)
	}
}

func TestHSTSForwardedProtoCaseInsensitive(t *testing.T) {
	if got := hstsVal(SecurityHeadersConfig{TrustedProxies: []string{"192.0.2.1"}}, func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "HTTPS") }); got != "max-age=31536000" {
		t.Fatalf("uppercase XFP HSTS = %q", got)
	}
}

func TestHSTSForwardedProtoExactValueOnly(t *testing.T) {
	cfg := SecurityHeadersConfig{TrustedProxies: []string{"192.0.2.1"}}
	for _, v := range []string{"https,http", "https://", "httpsx", "https ", "http", "http\u017f", ""} {
		if got := hstsVal(cfg, func(r *http.Request) {
			if v != "" {
				r.Header.Set("X-Forwarded-Proto", v)
			}
		}); got != "" {
			t.Fatalf("X-Forwarded-Proto %q minted HSTS %q", v, got)
		}
	}
}

func TestSecureDocumentsHSTSOverride(t *testing.T) {
	source, err := os.ReadFile("security.go")
	if err != nil {
		t.Fatal(err)
	}
	_, comment, found := strings.Cut(string(source), "// Secure ")
	comment, _, _ = strings.Cut(comment, "Secure bool")
	if !found || !strings.Contains(comment, "auto-detect") || !strings.Contains(comment, "HSTSMaxAge: -1") {
		t.Fatalf("Secure doc missing contract: %s", comment)
	}
	for _, tc := range []struct {
		name      string
		cfg       SecurityHeadersConfig
		tls       bool
		forwarded string
		want      bool
	}{
		{name: "plain"},
		{name: "tls", tls: true, want: true},
		{name: "trusted proxy", cfg: SecurityHeadersConfig{TrustedProxies: []string{"192.0.2.1"}}, forwarded: "https", want: true},
		{name: "untrusted proxy", forwarded: "https"},
		{name: "forced", cfg: SecurityHeadersConfig{Secure: true}, want: true},
		{name: "disabled tls", cfg: SecurityHeadersConfig{HSTSMaxAge: -1}, tls: true},
		{name: "disabled forced", cfg: SecurityHeadersConfig{Secure: true, HSTSMaxAge: -1}},
	} {
		got := hstsVal(tc.cfg, func(r *http.Request) {
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if tc.forwarded != "" {
				r.Header.Set("X-Forwarded-Proto", tc.forwarded)
			}
		})
		if (got != "") != tc.want {
			t.Errorf("%s: HSTS=%q want present=%v", tc.name, got, tc.want)
		}
	}
}

func TestSecurityHeadersAndCSRFAgreeOnHTTPS(t *testing.T) {
	ctxTrusted := clientip.ParseProxies([]string{"192.0.2.1"})
	for _, c := range []struct {
		name, proto           string
		tls, ctx, force, want bool
		trusted               []string
	}{
		{name: "plain"},
		{name: "tls", tls: true, want: true},
		{name: "untrusted", proto: "https"},
		{name: "trusted https", proto: "https", trusted: []string{"192.0.2.1"}, want: true},
		{name: "trusted HTTPS", proto: "HTTPS", trusted: []string{"192.0.2.1"}, want: true},
		{name: "ctx trusted", proto: "https", ctx: true, want: true},
		{name: "homoglyph", proto: "http\u017f", trusted: []string{"192.0.2.1"}},
		{name: "http", proto: "http", trusted: []string{"192.0.2.1"}},
		{name: "list", proto: "https, http", trusted: []string{"192.0.2.1"}},
		{name: "forced", force: true, want: true},
	} {
		mkReq := func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if c.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if c.proto != "" {
				r.Header.Set("X-Forwarded-Proto", c.proto)
			}
			if c.ctx {
				r = r.WithContext(clientip.WithTrusted(r.Context(), ctxTrusted))
			}
			return r
		}
		hsts := serveReq(SecurityHeaders(SecurityHeadersConfig{Secure: c.force, TrustedProxies: c.trusted})(noopHandler), mkReq()).Header().Get("Strict-Transport-Security") != ""
		cookies := serveReq(CSRF(CSRFConfig{CookieSecure: c.force, TrustedProxies: c.trusted, SecretKey: testKey32})(noopHandler), mkReq()).Result().Cookies()
		if len(cookies) != 1 || hsts != c.want || cookies[0].Secure != c.want {
			t.Errorf("%s: hsts=%v cookies=%v want=%v", c.name, hsts, cookies, c.want)
		}
	}
}

func TestCSPReportingHeaders(t *testing.T) {
	rec := secResp(SecurityHeadersConfig{CSPReportURI: CSPReportPath}, nil)
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self' 'report-sample';", "; report-to " + CSPReportEndpoint, "; report-uri " + CSPReportPath} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if got, want := rec.Header().Get("Reporting-Endpoints"), CSPReportEndpoint+`="`+CSPReportPath+`"`; got != want {
		t.Errorf("Reporting-Endpoints = %q, want %q", got, want)
	}
	plain := secResp(SecurityHeadersConfig{}, nil)
	if strings.Contains(plain.Header().Get("Content-Security-Policy"), "report") || plain.Header().Get("Reporting-Endpoints") != "" {
		t.Fatal("reporting emitted without CSPReportURI")
	}
}

func TestCSPReportingKeepsHostDirectives(t *testing.T) {
	got := cspOf(SecurityHeadersConfig{
		ContentSecurityPolicy: "default-src 'self'; report-uri https://r.example/a, script-src 'self'; report-to mine, img-src 'self';",
		CSPReportURI:          "https://r.example/b",
	})
	want := "default-src 'self'; report-uri https://r.example/a, script-src 'self'; report-to mine, img-src 'self'; report-to " + CSPReportEndpoint + "; report-uri https://r.example/b"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestCSPReportingSeesTabSeparatedDirectives(t *testing.T) {
	own := "default-src 'self'; report-uri\thttps://r.example/a"
	if got := cspOf(SecurityHeadersConfig{ContentSecurityPolicy: own, CSPReportURI: "https://r.example/b"}); got != own {
		t.Fatalf("tab report-uri missed: %q", got)
	}
	if got := cspOf(SecurityHeadersConfig{ContentSecurityPolicy: "default-src\t'self'", CSPReportURI: "https://r.example/b"}); !strings.HasSuffix(got, "; report-to "+CSPReportEndpoint+"; report-uri https://r.example/b") {
		t.Fatalf("missing reporting: %q", got)
	}
}

func TestReportingEndpointsKeepsOuterEndpoints(t *testing.T) {
	ours := CSPReportEndpoint + `="` + CSPReportPath + `"`
	for _, tc := range []struct{ outer, want string }{
		{"", ours},
		{" \t ", ours},
		{`nel="https://r.example/nel"`, `nel="https://r.example/nel", ` + ours},
		{CSPReportEndpoint + `="https://r.example/csp"`, CSPReportEndpoint + `="https://r.example/csp"`},
		{`nel="https://r.example/a,` + CSPReportEndpoint + `=x"`, `nel="https://r.example/a,` + CSPReportEndpoint + `=x", ` + ours},
	} {
		w := httptest.NewRecorder()
		if tc.outer != "" {
			w.Header().Set("Reporting-Endpoints", tc.outer)
		}
		SecurityHeaders(SecurityHeadersConfig{CSPReportURI: CSPReportPath})(noopHandler).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := w.Header().Get("Reporting-Endpoints"); got != tc.want {
			t.Errorf("outer %q: got %q, want %q", tc.outer, got, tc.want)
		}
	}
}

func TestReportingEndpointsKeepsLines(t *testing.T) {
	const header, first = "Reporting-Endpoints", `nel="https://r.example/nel"`
	ours := CSPReportEndpoint + `="` + CSPReportPath + `"`
	for _, tc := range []struct {
		name        string
		lines, want []string
	}{
		{"append", []string{first, `extra="https://r.example/a,csp-endpoint=x"`}, []string{first, `extra="https://r.example/a,csp-endpoint=x"`, ours}},
		{"keep later", []string{first, `extra="/extra", csp-endpoint="/custom"`}, []string{first, `extra="/extra", csp-endpoint="/custom"`}},
		{"skip blank", []string{"", first}, []string{first + ", " + ours}},
		{"all blank", []string{" ", ""}, []string{ours}},
		{"blank with existing", []string{`csp-endpoint="/custom"`, " "}, []string{`csp-endpoint="/custom"`}},
	} {
		w := httptest.NewRecorder()
		for _, l := range tc.lines {
			w.Header().Add(header, l)
		}
		SecurityHeaders(SecurityHeadersConfig{CSPReportURI: CSPReportPath})(noContentH).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := w.Result().Header.Values(header); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestCSPReportURIRefusesHeaderBreakers(t *testing.T) {
	for _, bad := range []string{"/r;script-src *", "/r, default-src *", "/r\nX: y", `/r"`, "/a b"} {
		assertPanics(t, "", func() { SecurityHeaders(SecurityHeadersConfig{CSPReportURI: bad}) })
	}
}

func TestDefaultCSPAllowsMediaSources(t *testing.T) {
	if strings.Contains(cspOf(SecurityHeadersConfig{}), "media-src") {
		t.Fatal("default CSP unexpectedly has media-src")
	}
	const cdn = "https://media.example.com/tracks/"
	csp := cspOf(SecurityHeadersConfig{MediaSources: []string{cdn, "https://b.example", cdn}})
	if !strings.Contains(csp, "; media-src 'self' "+cdn+" https://b.example;") || !strings.HasPrefix(csp, "default-src 'self'; ") || !strings.HasSuffix(csp, "trusted-types "+TrustedTypesPolicy) {
		t.Fatalf("unexpected CSP: %q", csp)
	}
	if reported := cspOf(SecurityHeadersConfig{MediaSources: []string{cdn}, CSPReportURI: "/csp", NoTrustedTypes: true}); !strings.Contains(reported, "; media-src 'self' "+cdn+"; report-to ") {
		t.Fatalf("media-src lost beside reporting: %q", reported)
	}
	preview := secResp(SecurityHeadersConfig{MediaSources: []string{cdn}}, func(r *http.Request) { r.Header.Set("User-Agent", "facebookexternalhit/1.1") }).Header().Get("Content-Security-Policy")
	if !strings.Contains(preview, "; media-src 'self' "+cdn+";") || !strings.Contains(preview, "'allow-duplicates'") {
		t.Fatalf("preview policy lost media-src: %q", preview)
	}
}

func TestMediaSourcesRefusesHeaderBreakers(t *testing.T) {
	for _, bad := range []string{"", "https://a.example b", "https://a;script-src *", "https://a, default-src *", "https://a\nX: y", `https://a"`, "'unsafe-inline'", `https://a\b`} {
		assertPanics(t, "", func() { SecurityHeaders(SecurityHeadersConfig{MediaSources: []string{bad}}) })
	}
}

func TestMediaSourcesRefusedBesideHostPolicy(t *testing.T) {
	assertPanics(t, "MediaSources", func() {
		SecurityHeaders(SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'", MediaSources: []string{"https://a.example"}})
	})
}

func TestDefaultCSPAllowsConnectSources(t *testing.T) {
	if strings.Contains(cspOf(SecurityHeadersConfig{}), "connect-src") {
		t.Fatal("default CSP unexpectedly has connect-src")
	}
	const api, ws = "https://api.github.com", "wss://stream.example.com"
	csp := cspOf(SecurityHeadersConfig{MediaSources: []string{"https://cdn.example.com"}, ConnectSources: []string{api, ws, api}})
	if !strings.Contains(csp, "; media-src 'self' https://cdn.example.com; connect-src 'self' "+api+" "+ws+";") || !strings.HasSuffix(csp, "trusted-types "+TrustedTypesPolicy) {
		t.Fatalf("unexpected CSP: %q", csp)
	}
	if reported := cspOf(SecurityHeadersConfig{ConnectSources: []string{api}, CSPReportURI: "/csp", NoTrustedTypes: true}); !strings.Contains(reported, "; connect-src 'self' "+api+"; report-to ") {
		t.Fatalf("connect-src lost: %q", reported)
	}
	preview := secResp(SecurityHeadersConfig{ConnectSources: []string{api}}, func(r *http.Request) { r.Header.Set("User-Agent", "Twitterbot/1.0") }).Header().Get("Content-Security-Policy")
	if !strings.Contains(preview, "; connect-src 'self' "+api+";") || !strings.Contains(preview, "'allow-duplicates'") {
		t.Fatalf("preview policy missing connect-src: %q", preview)
	}
}

func TestConnectSourcesRejectsMalformedAndHostPolicyConflict(t *testing.T) {
	for _, bad := range []string{"", "https://a.example b", "https://a;script-src *", "https://a, default-src *", "https://a\r\nX-Inject: 1", `https://a"`, "'unsafe-inline'", `https://a\b`} {
		assertPanics(t, "connect source", func() { SecurityHeaders(SecurityHeadersConfig{ConnectSources: []string{bad}}) })
	}
	assertPanics(t, "ConnectSources", func() {
		SecurityHeaders(SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'", ConnectSources: []string{"https://api.github.com"}})
	})
}

func TestDefaultCSPEnforcesTrustedTypes(t *testing.T) {
	if csp := cspOf(SecurityHeadersConfig{}); !strings.HasSuffix(csp, "; require-trusted-types-for 'script'; trusted-types "+TrustedTypesPolicy) {
		t.Fatalf("missing default TT: %q", csp)
	}
	if csp := cspOf(SecurityHeadersConfig{TrustedTypesPolicies: []string{"charts", "default", "charts", TrustedTypesPolicy}}); !strings.HasSuffix(csp, "trusted-types gofastr charts default") {
		t.Fatalf("extra TT: %q", csp)
	}
	if csp := cspOf(SecurityHeadersConfig{NoTrustedTypes: true}); strings.Contains(csp, "trusted-types") {
		t.Fatalf("NoTrustedTypes kept TT: %q", csp)
	}
	if csp := cspOf(SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'", TrustedTypesPolicies: []string{"x"}}); csp != "default-src 'self'" {
		t.Fatalf("host CSP altered: %q", csp)
	}
}

func TestTrustedTypesPolicyNameIsChecked(t *testing.T) {
	for _, bad := range []string{"", "a b", "x;script-src *", "'none'", "*", "a,b"} {
		assertPanics(t, "", func() { SecurityHeaders(SecurityHeadersConfig{TrustedTypesPolicies: []string{bad}}) })
	}
	if got := TrustedTypesDirectives("a-b_c/d@e.f%g#h=i"); !strings.HasSuffix(got, "trusted-types gofastr a-b_c/d@e.f%g#h=i") {
		t.Fatalf("valid name rejected: %q", got)
	}
}

func TestPreviewFetcherGetsAnyPolicyName(t *testing.T) {
	const apple = "Mozilla/5.0 facebookexternalhit/1.1 Facebot Twitterbot/1.0"
	uaHdr := func(cfg SecurityHeadersConfig, ua string) http.Header {
		return secResp(cfg, func(r *http.Request) { r.Header.Set("User-Agent", ua) }).Header()
	}
	for _, ua := range []string{"facebookexternalhit/1.1", "Twitterbot/1.0"} {
		if h := uaHdr(SecurityHeadersConfig{}, ua); !strings.Contains(h.Get("Content-Security-Policy"), "trusted-types * 'allow-duplicates'") {
			t.Errorf("%s got %q", ua, h.Get("Content-Security-Policy"))
		}
	}
	browser := uaHdr(SecurityHeadersConfig{}, "Mozilla/5.0 Safari/604.1")
	bot := uaHdr(SecurityHeadersConfig{CSPReportURI: "/csp"}, apple)
	if !strings.HasSuffix(browser.Get("Content-Security-Policy"), "trusted-types "+TrustedTypesPolicy) || browser.Get("Vary") != "" {
		t.Errorf("browser: %v", browser)
	}
	if !strings.Contains(bot.Get("Content-Security-Policy"), "; require-trusted-types-for 'script'; trusted-types * 'allow-duplicates'; report-to ") || bot.Get("Vary") != "User-Agent" {
		t.Errorf("bot: %v", bot)
	}
	if strings.Contains(uaHdr(SecurityHeadersConfig{NoTrustedTypes: true}, apple).Get("Content-Security-Policy"), "trusted-types") {
		t.Error("NoTrustedTypes gave preview fetcher TT")
	}
	own := "default-src 'self'; trusted-types gofastr"
	if h := uaHdr(SecurityHeadersConfig{ContentSecurityPolicy: own}, apple); h.Get("Content-Security-Policy") != own || h.Get("Vary") != "" {
		t.Errorf("host CSP rewritten for bot: %v", h)
	}
}

func TestNoTrustedTypesSkipsPolicyNames(t *testing.T) {
	SecurityHeaders(SecurityHeadersConfig{NoTrustedTypes: true, TrustedTypesPolicies: []string{"legacy policy"}})
}

// --- CSRF helpers & tests ---

func primeCSRFCookie(t *testing.T, mw Middleware) *http.Cookie {
	t.Helper()
	cs := serveReq(mw(noopHandler), httptest.NewRequest(http.MethodGet, "/", nil)).Result().Cookies()
	if len(cs) == 0 {
		t.Fatal("no CSRF cookie issued")
	}
	return cs[0]
}

func postCSRF(h http.Handler, c *http.Cookie, headerVal string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if c != nil {
		r.AddCookie(c)
	}
	if headerVal != "" {
		r.Header.Set("X-CSRF-Token", headerVal)
	}
	return serveReq(h, r)
}

func postCSRFForm(h http.Handler, c *http.Cookie, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c != nil {
		r.AddCookie(c)
	}
	return serveReq(h, r)
}

func csrfCookieSetName(t *testing.T, cfg CSRFConfig, secure bool) string {
	t.Helper()
	if secure && len(cfg.TrustedProxies) == 0 {
		cfg.TrustedProxies = []string{"192.0.2.1"}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if secure {
		r.Header.Set("X-Forwarded-Proto", "https")
	}
	cs := serveReq(CSRF(cfg)(noopHandler), r).Result().Cookies()
	if len(cs) != 1 {
		t.Fatalf("cookies = %v, want 1", cs)
	}
	if strings.HasPrefix(cs[0].Name, "__Host-") && (cs[0].Path != "/" || !cs[0].Secure) {
		t.Fatalf("__Host- cookie needs Path=/ and Secure: %+v", cs[0])
	}
	return cs[0].Name
}

func TestCSRF_GetSetsCookie(t *testing.T) {
	rec := serveReq(CSRF(CSRFConfig{})(okHandler), httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Set-Cookie"), "csrf_token=") {
		t.Fatalf("code=%d set-cookie=%q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
}

func TestCSRF_PostBlockedWithoutToken(t *testing.T) {
	if rec := postCSRF(CSRF(CSRFConfig{})(okHandler), nil, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func TestCSRF_PostAllowedWithMatchingHeader(t *testing.T) {
	tok, err := generateSignedCSRFToken(testKey32)
	if err != nil {
		t.Fatal(err)
	}
	rec := postCSRF(CSRF(CSRFConfig{SecretKey: testKey32})(okHandler), &http.Cookie{Name: "csrf_token", Value: tok}, tok)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCSRF_VerifiedPostExposesToken(t *testing.T) {
	var seen string
	h := CSRF(CSRFConfig{SecretKey: testKey32, CookieName: "my_csrf"})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = TokenFromContext(r.Context())
	}))
	tok, _ := generateSignedCSRFToken(testKey32)
	postCSRF(h, &http.Cookie{Name: "my_csrf", Value: tok}, tok)
	if seen != tok {
		t.Errorf("seen %q, want %q", seen, tok)
	}
}

func TestCSRF_PostBlockedOnMismatch(t *testing.T) {
	if rec := postCSRF(CSRF(CSRFConfig{})(okHandler), &http.Cookie{Name: "csrf_token", Value: "a"}, "b"); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func TestCSRF_SkipPredicateBypasses(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer xyz")
	if rec := serveReq(CSRF(CSRFConfig{Skip: SkipBearerAuth()})(okHandler), r); rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
}

func TestSkipBearerAuthOnlyBearerScheme(t *testing.T) {
	skip := SkipBearerAuth()
	for hdr, want := range map[string]bool{
		"Bearer xyz": true, "bearer xyz": true, "  Bearer xyz": true,
		"Basic dXNlcjpwYXNz": false, "Negotiate YIIGhgYJKo": false, "NTLM TlRMTVNTUAAB": false,
		`Digest username="a"`: false, "Bearer": false, "BearerX y": false,
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Authorization", hdr)
		if skip(r) != want {
			t.Errorf("%q: got %v, want %v", hdr, !want, want)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-API-Key", "k")
	if !skip(r) {
		t.Error("X-API-Key not skipped")
	}
}

func TestSkipBearerAuthKeepsCSRFForAmbientSchemes(t *testing.T) {
	var reached atomic.Int32
	h := CSRF(CSRFConfig{SecretKey: testKey32, Skip: SkipBearerAuth()})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	post := func(authz string) (int, int32) {
		reached.Store(0)
		r := httptest.NewRequest(http.MethodPost, "/transfer", strings.NewReader("amount=1000"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Authorization", authz)
		r.AddCookie(&http.Cookie{Name: "session_id", Value: "victim"})
		return serveReq(h, r).Code, reached.Load()
	}
	for _, bad := range []string{"Basic YWxpY2U6c2VjcmV0", "basic YWxpY2U6c2VjcmV0", "Negotiate YIIG", "NTLM TlRM", `Digest username="a"`, "DIGEST\tusername=\"a\"", "Token abc", "AWS4-HMAC-SHA256 Credential=x"} {
		if code, n := post(bad); code != http.StatusForbidden || n != 0 {
			t.Errorf("%q: code=%d reached=%d", bad, code, n)
		}
	}
	for _, ok := range []string{"Bearer eyJhbGciOi", "bearer abc"} {
		if code, n := post(ok); code != http.StatusOK || n != 1 {
			t.Errorf("%q: code=%d reached=%d", ok, code, n)
		}
	}
}

func TestCSRFCookieHostPrefixedBehindProxy(t *testing.T) {
	for _, tc := range []struct {
		hdr  string
		want bool
	}{{"https", true}, {"", false}, {"http", false}} {
		h := CSRF(CSRFConfig{CookieName: "auth_csrf", TrustedProxies: []string{"192.0.2.1"}})(noopHandler)
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.hdr != "" {
			r.Header.Set("X-Forwarded-Proto", tc.hdr)
		}
		got := findCookieSuffix(serveReq(h, r).Result().Cookies(), "auth_csrf")
		if got == nil || strings.HasPrefix(got.Name, "__Host-") != tc.want || got.Secure != tc.want {
			t.Fatalf("hdr=%q cookie=%+v want=%v", tc.hdr, got, tc.want)
		}
	}
}

func TestCSRFLetsCSPReportsThrough(t *testing.T) {
	var reached bool
	h := CSRF(CSRFConfig{SecretKey: testKey32})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, ct := range []string{"application/reports+json", "application/csp-report; charset=utf-8"} {
		reached = false
		r := httptest.NewRequest(http.MethodPost, "/internal/csp", strings.NewReader("[]"))
		r.Header.Set("Content-Type", ct)
		if serveReq(h, r); !reached {
			t.Fatalf("CSP report %s blocked", ct)
		}
	}
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		reached = false
		r := httptest.NewRequest(m, CSPReportPath, strings.NewReader("[]"))
		r.Header.Set("Content-Type", "application/reports+json")
		if rec := serveReq(h, r); reached || rec.Code != http.StatusForbidden {
			t.Fatalf("method %s bypassed CSRF", m)
		}
	}
	for _, ct := range []string{"application/x-www-form-urlencoded", "text/plain", ""} {
		reached = false
		r := httptest.NewRequest(http.MethodPost, CSPReportPath, strings.NewReader("a=b"))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if serveReq(h, r); reached {
			t.Fatalf("type %q bypassed CSRF", ct)
		}
	}
}

func TestCSRF_MaxInt64FormCapKeepsToken(t *testing.T) {
	tok, _ := generateSignedCSRFToken(testKey32)
	h := CSRF(CSRFConfig{SecretKey: testKey32, MaxFormBytes: math.MaxInt64})(okHandler)
	form := url.Values{"_csrf": {tok}, "x": {"1"}}.Encode()
	if rec := postCSRFForm(h, &http.Cookie{Name: "csrf_token", Value: tok}, form); rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
}

func TestCSRF_FormBodyHasMaxSize(t *testing.T) {
	mw := CSRF(CSRFConfig{FormField: "_csrf", MaxFormBytes: 1024})
	ck := primeCSRFCookie(t, mw)
	called := false
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusOK) }))
	if rec := postCSRFForm(h, ck, strings.Repeat("a=b&", 2500)); called || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("called=%v code=%d", called, rec.Code)
	}
}

func TestCSRF_FormBodyDownstreamCanRead(t *testing.T) {
	mw := CSRF(CSRFConfig{FormField: "_csrf", MaxFormBytes: 1 << 20})
	ck := primeCSRFCookie(t, mw)
	var seen string
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	if rec := postCSRFForm(h, ck, "name=alice&_csrf="+ck.Value); rec.Code != http.StatusOK || !strings.Contains(seen, "name=alice") {
		t.Fatalf("code=%d seen=%q", rec.Code, seen)
	}
}

func TestCSRF_MultipartBodyHasMaxSize(t *testing.T) {
	mw := CSRF(CSRFConfig{FormField: "_csrf", MaxFormBytes: 1024})
	ck := primeCSRFCookie(t, mw)
	const boundary = "X-BOUNDARY"
	body := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"field\"\r\n\r\n" + strings.Repeat("a", 10*1024) + "\r\n--" + boundary + "--\r\n"
	r := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(body))
	r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	r.AddCookie(ck)
	if rec := serveReq(mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("handler invoked") })), r); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code=%d, want 413", rec.Code)
	}
}

func TestCSRF_FormBodyMaxSizeDefault(t *testing.T) {
	mw := CSRF(CSRFConfig{FormField: "_csrf"})
	ck := primeCSRFCookie(t, mw)
	big := make([]byte, 9<<20)
	_, _ = rand.Read(big)
	r := httptest.NewRequest(http.MethodPost, "/save", bytes.NewReader(big))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(ck)
	if rec := serveReq(mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("handler invoked") })), r); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code=%d, want 413", rec.Code)
	}
}

func TestCSRFConfigCarries(t *testing.T) {
	const token = "signed.token" // not-a-secret: test fixture
	form := func(v string) string { return "a=1&_csrf=" + v }
	large := "a=" + strings.Repeat("x", 1<<20) + "&_csrf=" + token
	var cfg CSRFConfig
	for name, c := range map[string]struct {
		hdr, ct, body, tok string
		want               bool
	}{
		"header":          {hdr: token, tok: token, want: true},
		"both masked":     {hdr: MaskCSRFToken(token), tok: MaskCSRFToken(token), want: true},
		"other header":    {hdr: "other", tok: token},
		"form":            {ct: "application/x-www-form-urlencoded", body: form(token), tok: token, want: true},
		"header and form": {hdr: "other", ct: "application/x-www-form-urlencoded", body: form(token), tok: token},
		"non-form":        {ct: "application/json", body: form(token), tok: token},
		"none asked":      {},
		"none sent":       {ct: "application/x-www-form-urlencoded", body: form("")},
		"nonsense":        {hdr: maskedPrefix, tok: maskedPrefix},
		"too large":       {ct: "application/x-www-form-urlencoded", body: large, tok: token},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
		r.Header.Set("X-CSRF-Token", c.hdr)
		r.Header.Set("Content-Type", c.ct)
		if cfg.Carries(r, c.tok) != c.want {
			t.Errorf("%s: mismatch", name)
		}
		if left, err := io.ReadAll(r.Body); err != nil || string(left) != c.body {
			t.Errorf("%s: body not preserved", name)
		}
	}
	if cfg.Carries(httptest.NewRequest(http.MethodGet, "/", nil), token) {
		t.Error("empty GET carried token")
	}
}

func TestDevCSRFKeyFromFile_GeneratesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "subdir", "dev-csrf.key")
	first, err := DevCSRFKeyFromFile(path)
	if err != nil || len(first) != 32 {
		t.Fatalf("first: len=%d err=%v", len(first), err)
	}
	filepermtest.AssertOwnerOnly(t, path, 0o600)
	if second, err := DevCSRFKeyFromFile(path); err != nil || !bytes.Equal(first, second) {
		t.Fatalf("second: err=%v equal=%v", err, bytes.Equal(first, second))
	}
}

func TestDevCSRFKeyFromFile_RejectsWrongLength(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.key")
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DevCSRFKeyFromFile(path); err == nil {
		t.Fatal("expected error for wrong-length key")
	}
}

func TestDevCSRFKeyFromFile_IntegratesWithCSRFMiddleware(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	k1, err := DevCSRFKeyFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := generateSignedCSRFToken(k1)
	k2, err := DevCSRFKeyFromFile(path)
	if err != nil || !verifySignedCSRFToken(tok, k2) {
		t.Fatalf("reloaded key verify failed: err=%v", err)
	}
}

func TestCustomCSRFNameGetsHostPrefix(t *testing.T) {
	if got := csrfCookieSetName(t, CSRFConfig{CookieName: "fui_csrf"}, true); got != "__Host-fui_csrf" {
		t.Fatalf("secure got %q", got)
	}
	if got := csrfCookieSetName(t, CSRFConfig{CookieName: "fui_csrf"}, false); got != "fui_csrf" {
		t.Fatalf("plain got %q", got)
	}
	if got := csrfCookieSetName(t, CSRFConfig{CookieName: "__Host-x"}, true); got != "__Host-x" {
		t.Fatalf("already prefixed got %q", got)
	}
}

func TestNoHostPrefixKeepsName(t *testing.T) {
	if got := csrfCookieSetName(t, CSRFConfig{CookieName: "fui_csrf", NoHostPrefix: true}, true); got != "fui_csrf" {
		t.Fatalf("got %q", got)
	}
	if got := csrfCookieSetName(t, CSRFConfig{NoHostPrefix: true}, true); got != "csrf_token" {
		t.Fatalf("got %q", got)
	}
}

func TestPlantedPlainCookieRefused(t *testing.T) {
	cfg := CSRFConfig{CookieName: "fui_csrf", SecretKey: testKey32, TrustedProxies: []string{"192.0.2.1"}}
	tok, _ := generateSignedCSRFToken(cfg.SecretKey)
	reached := false
	h := CSRF(cfg)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("X-CSRF-Token", tok)
	r.AddCookie(&http.Cookie{Name: "fui_csrf", Value: tok})
	if rec := serveReq(h, r); reached || rec.Code != http.StatusForbidden {
		t.Fatalf("planted plain cookie passed: %d", rec.Code)
	}
}

func TestHostPrefixNeedsRootPath(t *testing.T) {
	for _, cfg := range []CSRFConfig{{CookiePath: "/app"}, {CookieName: "fui_csrf", CookiePath: "/app"}, {CookieName: "__Host-x", CookiePath: "/app", NoHostPrefix: true}} {
		assertPanics(t, "", func() { _ = CSRF(cfg) })
	}
	_ = CSRF(CSRFConfig{CookiePath: "/app", NoHostPrefix: true})
}

func TestCSRFHiddenInputEscapesToken(t *testing.T) {
	if CSRFHiddenInput("") != "" {
		t.Fatal("empty token rendered markup")
	}
	for _, tok := range []string{`" onclick="alert(1)`, `'><script>alert(2)</script>&`, "m1.abc"} {
		p := html.NewTokenizer(strings.NewReader(CSRFHiddenInput(tok)))
		if p.Next() != html.StartTagToken {
			t.Fatalf("expected start tag for %q", tok)
		}
		input, attrs := p.Token(), map[string]string{}
		for _, a := range input.Attr {
			attrs[a.Key] = a.Val
		}
		if input.Data != "input" || len(input.Attr) != 3 || attrs["type"] != "hidden" || attrs["name"] != CSRFFormField || attrs["value"] != tok {
			t.Fatalf("escaped attrs mismatch: %+v", input)
		}
		if p.Next() != html.ErrorToken || p.Err() != io.EOF {
			t.Fatal("trailing markup")
		}
	}
}

func TestMaskedCSRFTokenIsAccepted(t *testing.T) {
	mw := CSRF(CSRFConfig{SecretKey: testKey32})
	c := primeCSRFCookie(t, mw)
	for _, tok := range []string{MaskCSRFToken(c.Value), c.Value} {
		if rec := postCSRF(mw(noContentH), c, tok); rec.Code != http.StatusNoContent {
			t.Fatalf("code=%d, want 204", rec.Code)
		}
	}
}

func TestMaskedCSRFTokenNeverRepeats(t *testing.T) {
	const tok = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG.signature"
	a, b := MaskCSRFToken(tok), MaskCSRFToken(tok)
	if a == b || strings.Contains(a, tok[:16]) || unmaskCSRFToken(a) != tok {
		t.Fatalf("masking failed: a=%q b=%q", a, b)
	}
}

func TestTamperedMaskedTokenRejected(t *testing.T) {
	mw := CSRF(CSRFConfig{SecretKey: testKey32})
	c := primeCSRFCookie(t, mw)
	m := []byte(MaskCSRFToken(c.Value))
	m[len(m)-1] ^= 0x01
	if m[len(m)-1] == '.' || m[len(m)-1] == '=' {
		m[len(m)-1] = 'A'
	}
	for _, bad := range []string{string(m), maskedPrefix, maskedPrefix + "!!", maskedPrefix + "QUJD"} {
		if rec := postCSRF(mw(noContentH), c, bad); rec.Code != http.StatusForbidden {
			t.Fatalf("bad mask %q got %d", bad, rec.Code)
		}
	}
}

func TestMaskOfEmptyTokenIsEmpty(t *testing.T) {
	if MaskCSRFToken("") != "" {
		t.Fatal("expected empty mask")
	}
}

func TestCSRFCookieSecureBehindProxy(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://app.example/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	c := findCookieSuffix(serveReq(CSRF(CSRFConfig{TrustedProxies: []string{"192.0.2.1"}})(okHandler), r).Result().Cookies(), "csrf")
	if c == nil || !c.Secure || !strings.HasPrefix(c.Name, "__Host-") {
		t.Fatalf("cookie=%+v", c)
	}
}

func TestCSRFCookieSecureUppercaseProto(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://app.example/", nil)
	r.Header.Set("X-Forwarded-Proto", "HTTPS")
	c := findCookieSuffix(serveReq(CSRF(CSRFConfig{TrustedProxies: []string{"192.0.2.1"}})(okHandler), r).Result().Cookies(), "csrf")
	if c == nil || !c.Secure {
		t.Fatalf("cookie=%+v", c)
	}
}

func TestCSRFCookieIgnoresUntrustedForwardedProto(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://app.example/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	cs := serveReq(CSRF(CSRFConfig{})(okHandler), r).Result().Cookies()
	if len(cs) != 1 || cs[0].Secure || strings.HasPrefix(cs[0].Name, "__Host-") {
		t.Fatalf("untrusted cookie=%+v", cs)
	}
}

func TestCSRF_KeyRotationAcceptsAdditionalKeys(t *testing.T) {
	oldKey, newKey := mustRandomKey(), mustRandomKey()
	ck := primeCSRFCookie(t, CSRF(CSRFConfig{SecretKey: oldKey, FormField: "_csrf"}))
	mw := CSRF(CSRFConfig{SecretKey: newKey, AdditionalKeys: [][]byte{oldKey}, FormField: "_csrf"})
	if rec := postCSRFForm(mw(okHandler), ck, "_csrf="+ck.Value); rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestCSRF_KeyRotationRemintsWithPrimary(t *testing.T) {
	oldKey, newKey := mustRandomKey(), mustRandomKey()
	ck := primeCSRFCookie(t, CSRF(CSRFConfig{SecretKey: newKey, AdditionalKeys: [][]byte{oldKey}, FormField: "_csrf"}))
	if !verifySignedCSRFToken(ck.Value, newKey) || verifySignedCSRFToken(ck.Value, oldKey) {
		t.Fatal("fresh token not signed exclusively by newKey")
	}
}

func TestCSRF_KeyRotationMultipleAdditionalKeys(t *testing.T) {
	keyA, keyB, newKey := mustRandomKey(), mustRandomKey(), mustRandomKey()
	ckA := primeCSRFCookie(t, CSRF(CSRFConfig{SecretKey: keyA, FormField: "_csrf"}))
	mw := CSRF(CSRFConfig{SecretKey: newKey, AdditionalKeys: [][]byte{keyA, keyB}, FormField: "_csrf"})
	if rec := postCSRFForm(mw(okHandler), ckA, "_csrf="+ckA.Value); rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestCSRF_EmptySecretLogsWarning(t *testing.T) {
	var sink strings.Builder
	WarnIfCSRFUnconfigured(CSRFConfig{}, slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if out := sink.String(); !strings.Contains(out, "SecretKey") || !strings.Contains(strings.ToLower(out), "warn") {
		t.Errorf("missing warning: %q", out)
	}
}

func TestWarnIfCSRFUnconfigured_NilSlogLogger(t *testing.T) {
	var sink strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&sink, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	var lg *slog.Logger
	WarnIfCSRFUnconfigured(CSRFConfig{}, lg)
	if !strings.Contains(sink.String(), "SecretKey") {
		t.Fatalf("warning missing: %q", sink.String())
	}
}

func TestCSRF_SecretRequiresHostPrefix(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
	r.TLS = &tls.ConnectionState{}
	cs := serveReq(CSRF(CSRFConfig{SecretKey: testKey32, CookieSecure: true})(noContentH), r).Result().Cookies()
	if len(cs) == 0 || !strings.HasPrefix(cs[0].Name, "__Host-") {
		t.Fatalf("cookies=%v", cs)
	}
}

func TestCSRF_UnsignedHeaderRejected(t *testing.T) {
	mw := CSRF(CSRFConfig{SecretKey: testKey32})
	c := primeCSRFCookie(t, mw)
	random, _, ok := strings.Cut(c.Value, ".")
	if !ok {
		t.Fatalf("cookie missing dot: %q", c.Value)
	}
	if rec := postCSRF(mw(noContentH), &http.Cookie{Name: c.Name, Value: random}, random); rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned got %d, want 403", rec.Code)
	}
}

func TestCSRF_ForgedSignatureRejected(t *testing.T) {
	mw := CSRF(CSRFConfig{SecretKey: testKey32})
	c := primeCSRFCookie(t, mw)
	random, _, _ := strings.Cut(c.Value, ".")
	forged := random + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if rec := postCSRF(mw(noContentH), &http.Cookie{Name: c.Name, Value: forged}, forged); rec.Code != http.StatusForbidden {
		t.Fatalf("forged got %d, want 403", rec.Code)
	}
}

func TestCSRF_GenuineSignedTokenAccepted(t *testing.T) {
	mw := CSRF(CSRFConfig{SecretKey: testKey32})
	c := primeCSRFCookie(t, mw)
	if rec := postCSRF(mw(noContentH), c, c.Value); rec.Code != http.StatusNoContent {
		t.Fatalf("genuine got %d, want 204", rec.Code)
	}
}

func TestCSRFSkipper_PathPrefix_SkipsConfiguredPrefixes(t *testing.T) {
	s := NewCSRFSkipper()
	s.Add("/webhooks/")
	h := CSRF(CSRFConfig{SecretKey: mustRandomKey(), Skip: s.Skip})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	if rec := serveReq(h, httptest.NewRequest(http.MethodPost, "/webhooks/stripe", nil)); rec.Code != http.StatusTeapot {
		t.Errorf("webhook got %d", rec.Code)
	}
	if rec := serveReq(h, httptest.NewRequest(http.MethodPost, "/save", nil)); rec.Code != http.StatusForbidden {
		t.Errorf("/save got %d", rec.Code)
	}
}

func TestCSRFSkipper_AddMultiple(t *testing.T) {
	s := NewCSRFSkipper()
	s.Add("/webhooks/", "/health", "/api/v1/")
	for _, p := range []string{"/webhooks/x", "/health", "/api/v1/users"} {
		if !s.Skip(httptest.NewRequest(http.MethodPost, p, nil)) {
			t.Errorf("%q not skipped", p)
		}
	}
	for _, p := range []string{"/", "/api/v2/users", "/foo"} {
		if s.Skip(httptest.NewRequest(http.MethodPost, p, nil)) {
			t.Errorf("%q skipped", p)
		}
	}
}

func TestSkipAny_ComposesPredicates(t *testing.T) {
	s := NewCSRFSkipper()
	s.Add("/webhooks/")
	combined := SkipAny(SkipBearerAuth(), s.Skip)
	r := httptest.NewRequest(http.MethodPost, "/api/users", nil)
	r.Header.Set("Authorization", "Bearer xxx")
	if !combined(r) || !combined(httptest.NewRequest(http.MethodPost, "/webhooks/stripe", nil)) || combined(httptest.NewRequest(http.MethodPost, "/save", nil)) {
		t.Fatal("SkipAny composition failed")
	}
}

func TestSkipAny_EmptyReturnsAlwaysFalse(t *testing.T) {
	if pred := SkipAny(); pred == nil || pred(httptest.NewRequest(http.MethodPost, "/", nil)) {
		t.Fatal("empty SkipAny should return always-false")
	}
}

func TestCSRFSkipper_ConcurrentAddAndSkip(t *testing.T) {
	s, done := NewCSRFSkipper(), make(chan struct{})
	go func() {
		for i := range 1000 {
			s.Add("/p" + string(rune('0'+(i%10))) + "/")
		}
		close(done)
	}()
	for range 1000 {
		s.Skip(httptest.NewRequest(http.MethodPost, "/p3/foo", nil))
	}
	<-done
}

func TestSkipMatchesEncodedPathLiterally(t *testing.T) {
	s := NewCSRFSkipper()
	s.Add("/api/", "/health")
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/api/orders", true}, {"/api/foo%20bar", true}, {"/health", true},
		{"/admin/wipe", false}, {"/api%2f..%2f..%2fadmin/wipe", false}, {"/%61pi/orders", false},
	} {
		if got := s.Skip(httptest.NewRequest(http.MethodPost, tc.path, nil)); got != tc.want {
			t.Errorf("Skip(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func checkStaleCookieReplaced(t *testing.T, mw Middleware, key []byte, inVal string) *http.Cookie {
	t.Helper()
	var ctxTok string
	r := httptest.NewRequest(http.MethodGet, "/form", nil)
	r.AddCookie(&http.Cookie{Name: "csrf_token", Value: inVal})
	rec := serveReq(mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctxTok = TokenFromContext(r.Context()) })), r)
	set := findCookie(rec.Result().Cookies(), "csrf_token")
	if set == nil || set.Value == inVal || !verifySignedCSRFToken(set.Value, key) || ctxTok != set.Value {
		t.Fatalf("cookie %q not cleanly replaced: set=%+v ctx=%q", inVal, set, ctxTok)
	}
	return set
}

func TestCSRF_GetReplacesStaleCookie(t *testing.T) {
	oldKey, newKey := mustRandomKey(), mustRandomKey()
	stale := primeCSRFCookie(t, CSRF(CSRFConfig{SecretKey: oldKey, FormField: "_csrf"}))
	mwNew := CSRF(CSRFConfig{SecretKey: newKey, FormField: "_csrf"})
	set := checkStaleCookieReplaced(t, mwNew, newKey, stale.Value)
	if rec := postCSRFForm(mwNew(okHandler), set, "_csrf="+set.Value); rec.Code != http.StatusOK {
		t.Fatalf("post-restart submit got %d", rec.Code)
	}
}

func TestCSRF_GetReplacesMalformedCookie(t *testing.T) {
	key := mustRandomKey()
	mw := CSRF(CSRFConfig{SecretKey: key, FormField: "_csrf"})
	for _, val := range []string{"", "not-a-token", "abc.def", strings.Repeat("a", 64) + ".sig", "."} {
		checkStaleCookieReplaced(t, mw, key, val)
	}
}

func TestCSRF_GetPreservesValidCookie(t *testing.T) {
	oldKey, newKey := mustRandomKey(), mustRandomKey()
	valid := primeCSRFCookie(t, CSRF(CSRFConfig{SecretKey: oldKey, FormField: "_csrf"}))
	mwNew := CSRF(CSRFConfig{SecretKey: newKey, AdditionalKeys: [][]byte{oldKey}, FormField: "_csrf"})
	var ctxTok string
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(valid)
	rec := serveReq(mwNew(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctxTok = TokenFromContext(r.Context()) })), r)
	if findCookie(rec.Result().Cookies(), "csrf_token") != nil || ctxTok != valid.Value {
		t.Fatalf("valid cookie churned or ctx diverged: cookies=%v ctx=%q", rec.Result().Cookies(), ctxTok)
	}
}

func TestCSRF_GetNestedCtxStillShortCircuits(t *testing.T) {
	mw := CSRF(CSRFConfig{SecretKey: mustRandomKey(), FormField: "_csrf"})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), csrfTokenCtxKey{}, "outer-token"))
	r.AddCookie(&http.Cookie{Name: "csrf_token", Value: "stale-and-bogus"})
	if findCookie(serveReq(mw(noopHandler), r).Result().Cookies(), "csrf_token") != nil {
		t.Fatal("nested CSRF re-minted cookie")
	}
}

func TestVerifiedCSRFSubmission(t *testing.T) {
	type seen struct {
		header, token string
		ok            bool
	}
	var got seen
	skip := false
	h := CSRF(CSRFConfig{
		HeaderName: "X-Check", SecretKey: testKey32,
		Skip: func(*http.Request) bool { return skip },
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.header, got.token, got.ok = VerifiedCSRFSubmission(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	cs := serveReq(h, httptest.NewRequest(http.MethodGet, "/", nil)).Result().Cookies()
	if len(cs) == 0 || got.ok {
		t.Fatalf("GET: cookies=%v got=%+v", cs, got)
	}
	post := func() int {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.AddCookie(cs[0])
		r.Header.Set("X-Check", MaskCSRFToken(cs[0].Value))
		return serveReq(h, r).Code
	}
	if post() != http.StatusNoContent || got != (seen{"X-Check", cs[0].Value, true}) {
		t.Fatalf("verified POST: got=%+v", got)
	}
	got, skip = seen{}, true
	if post() != http.StatusNoContent || got.ok {
		t.Fatalf("skipped POST: got=%+v", got)
	}
	if _, _, ok := VerifiedCSRFSubmission(context.Background()); ok {
		t.Fatal("empty context reported verified")
	}
}

func TestNewSQLIdempotencyStore_TransientDialectProbeFailsClosed(t *testing.T) {
	t.Run("transient probe fails closed", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLIdempotencyStore(db)
			return err
		})
	})
	t.Run("pinned dialect skips probe", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("ALTER TABLE").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE INDEX IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyDialect("postgres"))
		if err != nil || s == nil {
			t.Fatalf("NewSQLIdempotencyStore(pinned) = (%v, %v), want store", s, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDevCSRFKeyFromFileReportsAnUnreadablePath(t *testing.T) {
	dir := t.TempDir()
	if key, err := DevCSRFKeyFromFile(dir); key != nil || err == nil || !strings.Contains(err.Error(), "reading dev CSRF key") {
		t.Fatalf("DevCSRFKeyFromFile(directory) = %v, %v", key, err)
	}
}

func TestParseFormFieldReadsOnlyFormBodies(t *testing.T) {
	multipartBody := "--b\r\nContent-Disposition: form-data; name=\"csrf\"\r\n\r\ntok\r\n--b--\r\n"
	for _, tc := range []struct{ name, body, contentType, want string }{
		{"urlencoded", "a=1&csrf=tok", "application/x-www-form-urlencoded; charset=utf-8", "tok"},
		{"urlencoded without the field", "a=1", "application/x-www-form-urlencoded", ""},
		{"urlencoded that does not parse", "csrf=%zz", "application/x-www-form-urlencoded", ""},
		{"multipart", multipartBody, "multipart/form-data; boundary=b", "tok"},
		{"multipart without the field", strings.Replace(multipartBody, "csrf", "other", 1), "multipart/form-data; boundary=b", ""},
		{"multipart without a boundary", multipartBody, "multipart/form-data", ""},
		{"multipart cut short", multipartBody[:20], "multipart/form-data; boundary=b", ""},
		{"json", `{"csrf":"tok"}`, "application/json", ""},
		{"unparseable content type", "csrf=tok", "application/x-www-form-urlencoded; =", ""},
	} {
		if got := parseFormField([]byte(tc.body), tc.contentType, "csrf"); got != tc.want {
			t.Errorf("%s: parseFormField = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCompressWritePrecompressedDeflateStrongETagAndMiddlewareChain(t *testing.T) {
	body := bigHTML
	flateBytes, rawCRC := deflateSyncOnce(body)
	h := Chain(
		Compress(),
		MetricsMiddleware(NewMetrics()),
		LoggingWithWriter(io.Discard),
		Timeout(2*time.Second),
	)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"shared-v1"`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		pw, ok := w.(precompressedFlateWriter)
		if !ok {
			t.Error("middleware chain stripped precompressedFlateWriter")
			return
		}
		if _, err := pw.WritePrecompressedDeflate(flateBytes, rawCRC, body); err != nil {
			t.Errorf("WritePrecompressedDeflate: %v", err)
		}
	}))
	rec := serveReq(h, gzipReq("/"))
	if rec.Header().Get("ETag") != `"shared-v1-gzip"` {
		t.Fatalf("ETag = %q, want %q", rec.Header().Get("ETag"), `"shared-v1-gzip"`)
	}
	if rec.Header().Get("Content-Length") != strconv.Itoa(rec.Body.Len()) {
		t.Fatalf("Content-Length = %q, body len = %d", rec.Header().Get("Content-Length"), rec.Body.Len())
	}
	assertSingleMemberGzip(t, rec, flateBytes, body)

	// Flush after precompressed write under strong ETag weakens the tag and decodes cleanly.
	flushRec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"flush-v1"`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, body)
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "<!--tail-->")
	}), gzipReq("/"))
	if flushRec.Header().Get("ETag") != `W/"flush-v1-gzip"` {
		t.Fatalf("flushed ETag = %q, want weak gzip ETag", flushRec.Header().Get("ETag"))
	}
	assertSingleMemberGzip(t, flushRec, flateBytes, body+"<!--tail-->")

	// Trailing write without flush under strong ETag materializes held body cleanly.
	tailRec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"tail-v1"`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, body)
		_, _ = io.WriteString(w, "<!--more-->")
	}), gzipReq("/"))
	if tailRec.Header().Get("ETag") != `"tail-v1-gzip"` || gunzip(t, tailRec.Body.Bytes()) != body+"<!--more-->" {
		t.Fatalf("trailing write under strong ETag mismatch: etag=%q", tailRec.Header().Get("ETag"))
	}
}

// checkV1Page checks what a client makes of a page sent with ETag "v1".
func checkV1Page(t *testing.T, rec *httptest.ResponseRecorder, want string, gzipped bool) {
	t.Helper()
	body, etag, encoding := rec.Body.String(), `"v1"`, ""
	if gzipped {
		body, etag, encoding = gunzip(t, rec.Body.Bytes()), `"v1-gzip"`, "gzip"
	}
	if h := rec.Header(); body != want || h.Get("ETag") != etag || h.Get("Content-Encoding") != encoding {
		t.Fatalf("client got %d bytes with ETag %q and encoding %q; want %d, %q and %q", len(body), h.Get("ETag"), h.Get("Content-Encoding"), len(want), etag, encoding)
	}
	if n := rec.Header().Get("Content-Length"); n != "" && n != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("Content-Length = %s for %d bytes", n, rec.Body.Len())
	}
}

func TestCompressPrecompressedStrongETagKeepsTheWholeBody(t *testing.T) {
	flateBytes, rawCRC := deflateSyncOnce(bigHTML)
	small := "<p>small page</p>"
	smallFlate, smallCRC := deflateSyncOnce(small)
	block := func(w http.ResponseWriter) {
		_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, bigHTML)
	}
	for _, tc := range []struct {
		name, contentType, want string
		gzipped                 bool
		write                   func(http.ResponseWriter)
	}{
		{"below the size gzip pays for", "text/html", small, false, func(w http.ResponseWriter) {
			_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(smallFlate, smallCRC, small)
		}},
		{"type that is not compressed", "image/png", bigHTML, false, block},
		{"type left to sniffing", "", bigHTML, true, block},
		{"after an earlier write", "text/html", "<!--before-->" + bigHTML, true, func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, "<!--before-->")
			block(w)
		}},
		{"before several writes", "text/html", bigHTML + "<!--one--><!--two-->", true, func(w http.ResponseWriter) {
			block(w)
			_, _ = io.WriteString(w, "<!--one-->")
			_, _ = io.WriteString(w, "<!--two-->")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveCompress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", `"v1"`)
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				tc.write(w)
			}), gzipReq("/"))
			checkV1Page(t, rec, tc.want, tc.gzipped)
		})
	}
}

// A handler that learns its client is gone stops; one that does not would send
// a body with its start missing.
func TestCompressPrecompressedReportsALostClient(t *testing.T) {
	errGone := errors.New("client gone")
	flateBytes, rawCRC := deflateSyncOnce(bigHTML)
	for _, tc := range []struct {
		name, accept, etag string
		write              func(w http.ResponseWriter, block func() error) error
	}{
		{"uncompressed start", "", "", func(w http.ResponseWriter, block func() error) error {
			_, _ = io.WriteString(w, "<!--before-->")
			return block()
		}},
		{"flush of a held block", "gzip", `"v1"`, func(w http.ResponseWriter, block func() error) error {
			if err := block(); err != nil {
				t.Errorf("holding the block: %v", err)
			}
			return http.NewResponseController(w).Flush()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &failNthWriteRW{header: http.Header{}, failAt: 1, err: errGone}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Accept-Encoding", tc.accept)
			var got error
			Compress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				if tc.etag != "" {
					w.Header().Set("ETag", tc.etag)
				}
				got = tc.write(w, func() error {
					_, err := w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, bigHTML)
					return err
				})
			})).ServeHTTP(client, req)
			if !errors.Is(got, errGone) || client.buf.Len() != 0 {
				t.Fatalf("handler got %v and %d bytes followed the failed write; want %v and none", got, client.buf.Len(), errGone)
			}
		})
	}
}

// The block was compressed when the page was rendered. A wrapper that passes
// on its plain text instead makes every request compress it again.
func TestWrappersForwardThePrecompressedBlock(t *testing.T) {
	flateBytes, rawCRC := deflateSyncOnce(bigHTML)
	for name, wrap := range map[string]Middleware{
		"cors":        CORS(CORSConfig{AllowedOrigins: []string{"*"}}),
		"idempotency": Idempotency(IdempotencyConfig{Principal: testPrincipal}),
		"logging":     LoggingWithWriter(io.Discard),
		"metrics":     MetricsMiddleware(NewMetrics()),
	} {
		t.Run(name, func(t *testing.T) {
			req := idemPostReq("/", "key", "{}")
			req.Header.Set("Accept-Encoding", "gzip")
			assertSingleMemberGzip(t, serveReq(Chain(Compress(), wrap)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.(precompressedFlateWriter).WritePrecompressedDeflate(flateBytes, rawCRC, bigHTML)
			})), req), flateBytes, bigHTML)
		})
	}
}

func BenchmarkCompressSharedPagePipeline(b *testing.B) {
	body := "<!DOCTYPE html><html><head><title>Shared</title></head><body>" + strings.Repeat("<section><h2>Article</h2><p>Fast shared page content rendered once and served from memory.</p></section>", 350) + "</body></html>"
	flateBytes, rawCRC := deflateSyncOnce(body)
	h := Chain(
		Compress(),
		MetricsMiddleware(NewMetrics()),
		LoggingWithWriter(io.Discard),
		Timeout(5*time.Second),
	)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"shared-v1"`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if pw, ok := w.(precompressedFlateWriter); ok {
			_, _ = pw.WritePrecompressedDeflate(flateBytes, rawCRC, body)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
}
