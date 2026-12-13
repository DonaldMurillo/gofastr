package dev

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func injectedReq(t *testing.T, req *http.Request, handler http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	LiveReloadHTMLInjector()(handler).ServeHTTP(rec, req)
	return rec
}

func injected(t *testing.T, handler http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	return injectedReq(t, httptest.NewRequest(http.MethodGet, "/", nil), handler)
}

func TestInjectorMixedCaseHTML(t *testing.T) {
	for _, tt := range []struct {
		name, contentType string
		want              bool
	}{
		{"mixed_case", "tExT/HtMl", true},
		{"parameters", "Text/HTML; charset=utf-8", true},
		{"missing_semicolon", "text/html charset=utf-8", true},
		{"whitespace", " text/html ; charset=utf-8", true},
		{"trailing_whitespace", "text/html \t", true},
		{"malformed_parameter", "text/html; charset", true},
		{"mixed_case_malformed_parameter", "Text/HTML; charset", true},
		{"suffix", "text/htmlish", false},
		{"empty", "", false},
		{"json", "application/json", false},
		{"xhtml", "application/xhtml+xml", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = w.Write([]byte("<html><body>page</body></html>"))
			})
			got := strings.Contains(rec.Body.String(), `<script src="`+LiveReloadScriptURL+`"`)
			if got != tt.want {
				t.Fatalf("injected = %v, want %v: %s", got, tt.want, rec.Body.String())
			}
		})
	}
}

func TestInjectorAddsScriptBeforeBodyClose(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body><h1>raw file</h1></body></html>"))
	})
	body := rec.Body.String()
	if !strings.Contains(body, `<script src="`+LiveReloadScriptURL+`"`) {
		t.Fatalf("script not injected:\n%s", body)
	}
	if !strings.Contains(body, `</script></body></html>`) {
		t.Fatalf("script must land before </body>:\n%s", body)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		if n, _ := strconv.Atoi(cl); n != len(body) {
			t.Fatalf("Content-Length %s does not match injected body %d", cl, len(body))
		}
	}
}

// static.Handler and http.ServeContent set Content-Length before the body.
// A splice that left it stale would make the browser cut the page short.
func TestInjectorRewritesContentLength(t *testing.T) {
	page := "<html><body><h1>static</h1></body></html>"
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		_, _ = w.Write([]byte(page))
	})
	body := rec.Body.String()
	if len(body) == len(page) {
		t.Fatalf("script not injected:\n%s", body)
	}
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length %q, injected body is %d bytes", cl, len(body))
	}
}

// Fragments, island RPC responses, SPA-nav partials (X-Gofastr-Partial), any
// HTML without </body>, are swapped into a live DOM by the runtime; an
// appended script node would corrupt :last-child styling and the screen
// cache. No </body>, no injection.
func TestInjectorLeavesFragmentsAlone(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Gofastr-Partial", "true")
		// A partial swaps a whole layout slot, so it may carry </body>;
		// the header alone has to keep the script out.
		_, _ = w.Write([]byte("<h1>fragment</h1></body>"))
	})
	if strings.Contains(rec.Body.String(), LiveReloadScriptURL) {
		t.Fatalf("fragment was injected:\n%s", rec.Body.String())
	}
	if rec.Body.String() != "<h1>fragment</h1></body>" {
		t.Fatalf("fragment bytes modified:\n%s", rec.Body.String())
	}
}

func TestInjectorSkipsPagesThatAlreadyHaveTheClient(t *testing.T) {
	page := `<html><body><script src="` + LiveReloadScriptURL + `" defer></script></body></html>`
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(page))
	})
	if got := strings.Count(rec.Body.String(), LiveReloadScriptURL); got != 1 {
		t.Fatalf("uihost-style page double-injected (%d occurrences):\n%s", got, rec.Body.String())
	}
}

// A page that merely MENTIONS the livereload URL in prose or a code sample
// (the docs site rendering dev-livereload.md) still needs the real client.
func TestInjectorGuardMatchesScriptTagNotProse(t *testing.T) {
	page := `<html><body><p>The client lives at ` + LiveReloadScriptURL + `.</p></body></html>`
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(page))
	})
	if !strings.Contains(rec.Body.String(), `<script src="`+LiveReloadScriptURL+`"`) {
		t.Fatalf("prose mention suppressed injection:\n%s", rec.Body.String())
	}
}

func TestInjectorPassesThroughNonHTMLUntouched(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("non-HTML response modified: code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// Compressed bodies are opaque bytes even when labeled text/html. A host
// gzip middleware sitting inside the injector must pass through unmodified.
func TestInjectorSkipsEncodedBodies(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write([]byte("\x1f\x8bfake-gzip-bytes</body>"))
	})
	if rec.Body.String() != "\x1f\x8bfake-gzip-bytes</body>" {
		t.Fatalf("encoded body modified:\n%q", rec.Body.String())
	}
}

// HEAD responses (http.ServeFile sets the real file's Content-Length with no
// body) and Range requests must never be buffered or rewritten.
func TestInjectorLeavesHeadAndRangeAlone(t *testing.T) {
	head := injectedReq(t, httptest.NewRequest(http.MethodHead, "/page.html", nil), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "12345")
		w.WriteHeader(http.StatusOK)
		// net/http drops a HEAD body on the wire, but a handler may still
		// write one; it must not be spliced or re-measured.
		_, _ = w.Write([]byte("<html><body></body></html>"))
	})
	if got := head.Header().Get("Content-Length"); got != "12345" {
		t.Fatalf("HEAD Content-Length clobbered: %q", got)
	}
	if strings.Contains(head.Body.String(), LiveReloadScriptURL) {
		t.Fatalf("HEAD response was spliced: %q", head.Body.String())
	}

	rangeReq := httptest.NewRequest(http.MethodGet, "/page.html", nil)
	rangeReq.Header.Set("Range", "bytes=93-99")
	ranged := injectedReq(t, rangeReq, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Range", "bytes 93-99/100")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("</body>"))
	})
	if ranged.Body.String() != "</body>" || ranged.Code != http.StatusPartialContent {
		t.Fatalf("ranged response modified: code=%d body=%q", ranged.Code, ranged.Body.String())
	}
}

type injectorFlushRecorder struct {
	*httptest.ResponseRecorder
	writeErr error
}

func (r *injectorFlushRecorder) Write(p []byte) (int, error) {
	if r.writeErr != nil {
		return 0, r.writeErr
	}
	return r.ResponseRecorder.Write(p)
}

func (*injectorFlushRecorder) FlushError() error { return io.ErrClosedPipe }

func TestInjectorFlushReportsBufferedWriteAndFlushErrors(t *testing.T) {
	for _, want := range []error{io.ErrShortWrite, io.ErrClosedPipe} {
		rec := &injectorFlushRecorder{ResponseRecorder: httptest.NewRecorder()}
		if want == io.ErrShortWrite {
			rec.writeErr = want
		}
		h := LiveReloadHTMLInjector()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusCreated)
			if _, err := io.WriteString(w, "first"); err != nil {
				t.Fatal(err)
			}
			if err := http.NewResponseController(w).Flush(); !errors.Is(err, want) {
				t.Errorf("flush error = %v, want %v", err, want)
			}
			if rec.Code != http.StatusCreated || rec.writeErr == nil && rec.Body.String() != "first" {
				t.Errorf("response at flush = %d %q", rec.Code, rec.Body)
			}
		}))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	}
}

func TestInjectorStreamsSSEWithFlush(t *testing.T) {
	flushes := 0
	rec := httptest.NewRecorder()
	handler := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("injector must expose Flusher for non-HTML streams")
		}
		_, _ = w.Write([]byte("data: one\n\n"))
		f.Flush()
		flushes++
		_, _ = w.Write([]byte("data: two\n\n"))
		f.Flush()
		flushes++
	}
	LiveReloadHTMLInjector()(http.HandlerFunc(handler)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if flushes != 2 || !rec.Flushed {
		t.Fatalf("SSE stream not flushed through the injector (handler flushes=%d, recorder flushed=%v)", flushes, rec.Flushed)
	}
	if strings.Contains(rec.Body.String(), LiveReloadScriptURL) {
		t.Fatalf("SSE stream must never be injected:\n%s", rec.Body.String())
	}
}

// An explicit Flush on an HTML response is a streaming signal: the buffered
// prefix goes out raw, injection is abandoned, and later writes+flushes
// stream through. Progressive server-rendered pages keep painting in dev.
func TestInjectorFlushSwitchesHTMLToStreaming(t *testing.T) {
	rec := httptest.NewRecorder()
	handler := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><p>first paint</p>"))
		w.(http.Flusher).Flush()
		if !rec.Flushed {
			t.Fatal("flush did not reach the wire — progressive HTML stopped painting")
		}
		if got := rec.Body.String(); got != "<html><body><p>first paint</p>" {
			t.Fatalf("buffered prefix not released on flush: %q", got)
		}
		_, _ = w.Write([]byte("<p>second paint</p></body></html>"))
	}
	LiveReloadHTMLInjector()(http.HandlerFunc(handler)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if strings.Contains(body, LiveReloadScriptURL) {
		t.Fatalf("streamed HTML must not be spliced:\n%s", body)
	}
	if !strings.HasSuffix(body, "</body></html>") {
		t.Fatalf("streamed tail lost:\n%s", body)
	}
}

func TestInjectorPreservesHTMLStatusCode(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<html><body>not found</body></html>"))
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("HTML status rewritten: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), LiveReloadScriptURL) {
		t.Fatal("styled error pages are part of the dev loop too — inject them")
	}
}

// hijackableRecorder lets a WebSocket-style handler assert http.Hijacker
// through the wrapper (core/stream.Upgrade does exactly this).
type hijackableRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, errors.New("fake hijack: no real conn in tests")
}

func TestInjectorForwardsHijackForWebSockets(t *testing.T) {
	rec := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler := func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("injector hides http.Hijacker — WebSocket upgrades break under gofastr dev")
		}
		_, _, _ = hj.Hijack()
	}
	LiveReloadHTMLInjector()(http.HandlerFunc(handler)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if !rec.hijacked {
		t.Fatal("Hijack not forwarded to the underlying writer")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("injector wrote to a hijacked response: %q", rec.Body.String())
	}
}

func TestInjectorFlushAfterHijack(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &injectWriter{rw: rec, hijacked: true}
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrHijacked) {
		t.Errorf("flush after hijack = %v, want %v", err, http.ErrHijacked)
	}
	if rec.Flushed {
		t.Error("flushed a hijacked connection")
	}
}

func TestInjectorKeepsFirstFinalStatus(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body>missing</body></html>"))
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestInjectorMatchesHTMLMediaType(t *testing.T) {
	for _, tc := range []struct {
		ct     string
		inject bool
	}{
		{"Text/HTML; charset=utf-8", true},
		{"text/html-other", false},
	} {
		rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", tc.ct)
			_, _ = w.Write([]byte("<html><body>page</body></html>"))
		})
		if got := strings.Contains(rec.Body.String(), LiveReloadScriptURL); got != tc.inject {
			t.Errorf("Content-Type %q: injected = %v, want %v", tc.ct, got, tc.inject)
		}
	}
}

func TestInjectorRecognizesCaseInsensitiveBodyClose(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<HTML><BODY>page</BODY></HTML>"))
	})
	if !strings.Contains(rec.Body.String(), "</script></BODY>") {
		t.Fatalf("script missing before closing body: %s", rec.Body)
	}
}

func TestInjectorOnlyDeduplicatesRealScriptTags(t *testing.T) {
	t.Run("attribute in a non-script tag", func(t *testing.T) {
		rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body><img src="` + LiveReloadScriptURL + `"></body></html>`))
		})
		if !strings.Contains(rec.Body.String(), "<script ") {
			t.Fatalf("non-script tag suppressed injection: %s", rec.Body)
		}
	})
	t.Run("existing script with single quotes", func(t *testing.T) {
		rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body><script src='` + LiveReloadScriptURL + `'></script></body></html>`))
		})
		if strings.Count(rec.Body.String(), LiveReloadScriptURL) != 1 {
			t.Fatalf("script duplicated: %s", rec.Body)
		}
	})
}

func TestInjectorPreservesImplicitContentSniffing(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("plain text"))
	})
	if got := rec.Result().Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want net/http's implicit content type", got)
	}
}
