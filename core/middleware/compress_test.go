package middleware

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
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
	body := []byte(bigHTML + "<!-- one-off -->")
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
