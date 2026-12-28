package dev

//gofastr:test-reads framework/dev/layoutlayer.js framework/dev/livereload.js

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func noErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func req(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func chk(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func injectedReq(t *testing.T, r *http.Request, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	LiveReloadHTMLInjector()(h).ServeHTTP(rec, r)
	return rec
}

func injected(t *testing.T, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	return injectedReq(t, httptest.NewRequest(http.MethodGet, "/", nil), h)
}

func injectHTML(t *testing.T, body string, hdrs ...string) *httptest.ResponseRecorder {
	t.Helper()
	return injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		for i := 0; i+1 < len(hdrs); i += 2 {
			w.Header().Set(hdrs[i], hdrs[i+1])
		}
		_, _ = io.WriteString(w, body)
	})
}

func getRoute(r *router.Router, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func mountPage(r *router.Router, body string) {
	r.Get("/page", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, body)
	}))
}

func TestInjectorMixedCaseHTML(t *testing.T) {
	for _, tt := range []struct {
		name, ct string
		want     bool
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
			rec := injectHTML(t, "<html><body>page</body></html>", "Content-Type", tt.ct)
			got := strings.Contains(rec.Body.String(), `<script src="`+LiveReloadScriptURL+`"`)
			req(t, got == tt.want, "injected = %v, want %v: %s", got, tt.want, rec.Body)
		})
	}
}

func TestInjectorAddsScriptBeforeBodyClose(t *testing.T) {
	rec := injectHTML(t, "<html><body><h1>raw file</h1></body></html>", "Content-Type", "text/html; charset=utf-8")
	body := rec.Body.String()
	req(t, strings.Contains(body, `<script src="`+LiveReloadScriptURL+`"`), "script not injected:\n%s", body)
	req(t, strings.Contains(body, `</script></body></html>`), "script must land before </body>:\n%s", body)
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		n, _ := strconv.Atoi(cl)
		req(t, n == len(body), "Content-Length %s != body %d", cl, len(body))
	}
}

func TestInjectorRewritesContentLength(t *testing.T) {
	page := "<html><body><h1>static</h1></body></html>"
	rec := injectHTML(t, page, "Content-Type", "text/html; charset=utf-8", "Content-Length", strconv.Itoa(len(page)))
	body := rec.Body.String()
	req(t, len(body) != len(page), "script not injected:\n%s", body)
	req(t, rec.Header().Get("Content-Length") == strconv.Itoa(len(body)), "Content-Length %q != %d", rec.Header().Get("Content-Length"), len(body))
}

func TestInjectorLeavesFragmentsAlone(t *testing.T) {
	rec := injectHTML(t, "<h1>fragment</h1></body>", "X-Gofastr-Partial", "true")
	req(t, !strings.Contains(rec.Body.String(), LiveReloadScriptURL) && rec.Body.String() == "<h1>fragment</h1></body>", "fragment modified:\n%s", rec.Body)
}

func TestInjectorSkipsPagesThatAlreadyHaveTheClient(t *testing.T) {
	rec := injectHTML(t, `<html><body><script src="`+LiveReloadScriptURL+`" defer></script></body></html>`)
	req(t, strings.Count(rec.Body.String(), LiveReloadScriptURL) == 1, "double-injected:\n%s", rec.Body)
}

func TestInjectorGuardMatchesScriptTagNotProse(t *testing.T) {
	rec := injectHTML(t, `<html><body><p>The client lives at `+LiveReloadScriptURL+`.</p></body></html>`)
	req(t, strings.Contains(rec.Body.String(), `<script src="`+LiveReloadScriptURL+`"`), "prose suppressed injection:\n%s", rec.Body)
}

func TestInjectorPassesThroughNonHTMLUntouched(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	req(t, rec.Code == http.StatusCreated && rec.Body.String() == `{"ok":true}`, "code=%d body=%q", rec.Code, rec.Body)
}

func TestInjectorSkipsEncodedBodies(t *testing.T) {
	rec := injectHTML(t, "\x1f\x8bfake-gzip-bytes</body>", "Content-Encoding", "gzip")
	req(t, rec.Body.String() == "\x1f\x8bfake-gzip-bytes</body>", "encoded body modified:\n%q", rec.Body)
}

func TestInjectorLeavesHeadAndRangeAlone(t *testing.T) {
	head := injectedReq(t, httptest.NewRequest(http.MethodHead, "/page.html", nil), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "12345")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html><body></body></html>")
	})
	req(t, head.Header().Get("Content-Length") == "12345", "HEAD Content-Length: %q", head.Header().Get("Content-Length"))
	req(t, !strings.Contains(head.Body.String(), LiveReloadScriptURL), "HEAD spliced: %q", head.Body)

	rangeReq := httptest.NewRequest(http.MethodGet, "/page.html", nil)
	rangeReq.Header.Set("Range", "bytes=93-99")
	ranged := injectedReq(t, rangeReq, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Range", "bytes 93-99/100")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "</body>")
	})
	req(t, ranged.Body.String() == "</body>" && ranged.Code == http.StatusPartialContent, "ranged: %d %q", ranged.Code, ranged.Body)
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
		LiveReloadHTMLInjector()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusCreated)
			_, err := io.WriteString(w, "first")
			noErr(t, err)
			chk(t, errors.Is(http.NewResponseController(w).Flush(), want), "flush err want %v", want)
			chk(t, rec.Code == http.StatusCreated && (rec.writeErr != nil || rec.Body.String() == "first"), "at flush = %d %q", rec.Code, rec.Body)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	}
}

func TestInjectorStreamsSSEWithFlush(t *testing.T) {
	flushes := 0
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, ok := w.(http.Flusher)
		req(t, ok, "missing Flusher")
		for _, chunk := range []string{"data: one\n\n", "data: two\n\n"} {
			_, _ = io.WriteString(w, chunk)
			f.Flush()
			flushes++
		}
	})
	req(t, flushes == 2 && rec.Flushed, "flushes=%d flushed=%v", flushes, rec.Flushed)
	req(t, !strings.Contains(rec.Body.String(), LiveReloadScriptURL), "SSE injected:\n%s", rec.Body)
}

func TestInjectorFlushSwitchesHTMLToStreaming(t *testing.T) {
	rec := httptest.NewRecorder()
	LiveReloadHTMLInjector()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><p>first paint</p>")
		w.(http.Flusher).Flush()
		req(t, rec.Flushed && rec.Body.String() == "<html><body><p>first paint</p>", "prefix: flushed=%v %q", rec.Flushed, rec.Body)
		_, _ = io.WriteString(w, "<p>second paint</p></body></html>")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	req(t, !strings.Contains(body, LiveReloadScriptURL) && strings.HasSuffix(body, "</body></html>"), "body:\n%s", body)
}

func TestInjectorPreservesHTMLStatusCode(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<html><body>not found</body></html>")
	})
	req(t, rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), LiveReloadScriptURL), "code=%d body=%s", rec.Code, rec.Body)
}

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
	LiveReloadHTMLInjector()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		req(t, ok, "missing http.Hijacker")
		_, _, _ = hj.Hijack()
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	req(t, rec.hijacked && rec.Body.Len() == 0, "hijacked=%v body=%q", rec.hijacked, rec.Body)
}

func TestInjectorFlushAfterHijack(t *testing.T) {
	rec := httptest.NewRecorder()
	err := http.NewResponseController(&injectWriter{rw: rec, hijacked: true}).Flush()
	chk(t, errors.Is(err, http.ErrHijacked) && !rec.Flushed, "err=%v flushed=%v", err, rec.Flushed)
}

func TestInjectorKeepsFirstFinalStatus(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html><body>missing</body></html>")
	})
	req(t, rec.Code == http.StatusNotFound, "status=%d", rec.Code)
}

func TestInjectorMatchesHTMLMediaType(t *testing.T) {
	for _, tc := range []struct {
		ct     string
		inject bool
	}{{"Text/HTML; charset=utf-8", true}, {"text/html-other", false}} {
		rec := injectHTML(t, "<html><body>page</body></html>", "Content-Type", tc.ct)
		chk(t, strings.Contains(rec.Body.String(), LiveReloadScriptURL) == tc.inject, "ct=%q", tc.ct)
	}
}

func TestInjectorRecognizesCaseInsensitiveBodyClose(t *testing.T) {
	rec := injectHTML(t, "<HTML><BODY>page</BODY></HTML>")
	req(t, strings.Contains(rec.Body.String(), "</script></BODY>"), "body=%s", rec.Body)
}

func TestInjectorOnlyDeduplicatesRealScriptTags(t *testing.T) {
	t.Run("attribute in a non-script tag", func(t *testing.T) {
		rec := injectHTML(t, `<html><body><img src="`+LiveReloadScriptURL+`"></body></html>`)
		req(t, strings.Contains(rec.Body.String(), "<script "), "body=%s", rec.Body)
	})
	t.Run("existing script with single quotes", func(t *testing.T) {
		rec := injectHTML(t, `<html><body><script src='`+LiveReloadScriptURL+`'></script></body></html>`)
		req(t, strings.Count(rec.Body.String(), LiveReloadScriptURL) == 1, "body=%s", rec.Body)
	})
}

func TestInjectorPreservesImplicitContentSniffing(t *testing.T) {
	rec := injected(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plain text") })
	req(t, rec.Result().Header.Get("Content-Type") == "text/plain; charset=utf-8", "ct=%q", rec.Result().Header.Get("Content-Type"))
}

func TestInjectorKeepsPageAfterHints(t *testing.T) {
	srv := httptest.NewServer(LiveReloadHTMLInjector()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</app.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "<html><body>made</body></html>")
	})))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/")
	noErr(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	noErr(t, err)
	req(t, resp.StatusCode == http.StatusCreated && strings.Contains(string(body), LiveReloadScriptURL), "status=%d body=%s", resp.StatusCode, body)
}

func TestInjectorIdentityEncodingAndLastBody(t *testing.T) {
	rec := injectHTML(t, "<body><pre>&lt;/body&gt; </body></pre></body>", "Content-Encoding", "identity")
	req(t, strings.HasSuffix(rec.Body.String(), `defer></script></body>`), "body:\n%s", rec.Body)
}

// --- Layout layer & script registration ---

func setDevEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range []string{"GOFASTR_ENV", "GOFASTR_DEV", "GOFASTR_DEV_LIVERELOAD", "GOFASTR_DEV_MCP", "GOFASTR_DEV_LAYOUT"} {
		t.Setenv(k, kv[k])
	}
}

func TestLayoutLayerGate(t *testing.T) {
	for _, c := range []struct {
		name, dev, env, optOut string
		want                   bool
	}{
		{"off without gofastr dev", "", "", "", false},
		{"on under gofastr dev", "1", "", "", true},
		{"opt-out wins", "1", "", "0", false},
		{"production wins", "1", "production", "", false},
		{"unparseable opt-out keeps it on", "1", "", "maybe", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			setDevEnv(t, map[string]string{"GOFASTR_DEV": c.dev, "GOFASTR_ENV": c.env, "GOFASTR_DEV_LAYOUT": c.optOut})
			req(t, LayoutLayerEnabled() == c.want, "got %v want %v", LayoutLayerEnabled(), c.want)
		})
	}
}

func TestLayoutLayerServesScript(t *testing.T) {
	r := router.New()
	RegisterLayoutLayer(r)
	rec := getRoute(r, LayoutLayerScriptURL)
	req(t, rec.Code == http.StatusOK && rec.Header().Get("Content-Type") == "application/javascript; charset=utf-8" && rec.Header().Get("Cache-Control") == "no-store" && strings.Contains(rec.Body.String(), "data-cui-layout"), "code=%d ct=%q cc=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
}

func TestDevScriptsSplicedOnce(t *testing.T) {
	r := router.New()
	RegisterLayoutLayer(r)
	RegisterLiveReload(r)
	RegisterLayoutLayer(r)
	mountPage(r, "<html><body><p>hi</p></body></html>")
	body := getRoute(r, "/page").Body.String()
	for _, url := range []string{LiveReloadScriptURL, LayoutLayerScriptURL} {
		req(t, strings.Count(body, `src="`+url+`"`) == 1, "%s count=%d", url, strings.Count(body, `src="`+url+`"`))
	}
}

func TestLayoutLayerNotSplicedTwice(t *testing.T) {
	r := router.New()
	RegisterLayoutLayer(r)
	page := `<html><body><script defer src="` + LayoutLayerScriptURL + `"></script></body></html>`
	mountPage(r, page)
	req(t, getRoute(r, "/page").Body.String() == page, "modified")
}

func TestAddDevScriptDedupesURL(t *testing.T) {
	r := router.New()
	addDevScript(r, LayoutLayerScriptURL)
	addDevScript(r, LayoutLayerScriptURL)
	mountPage(r, "<html><body></body></html>")
	body := getRoute(r, "/page").Body.String()
	req(t, strings.Count(body, `src="`+LayoutLayerScriptURL+`"`) == 1, "body=%s", body)
}

func TestLayoutLayerYieldsToHostRoute(t *testing.T) {
	r := router.New()
	r.Get(LayoutLayerScriptURL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "host") }))
	RegisterLayoutLayer(r)
	mountPage(r, "<html><body></body></html>")
	req(t, getRoute(r, LayoutLayerScriptURL).Body.String() == "host", "host replaced")
	req(t, !strings.Contains(getRoute(r, "/page").Body.String(), LayoutLayerScriptURL), "spliced into host")
}

func TestMaybeRegisterLayoutLayerOff(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	r := router.New()
	MaybeRegisterLayoutLayer(r)
	req(t, getRoute(r, LayoutLayerScriptURL).Code != http.StatusOK, "served outside dev")
}

func TestDevScriptsGzipParity(t *testing.T) {
	for _, tc := range []struct {
		file string
		got  []byte
	}{{"layoutlayer.js", layoutLayerJS()}, {"livereload.js", []byte(liveReloadJS())}} {
		want, err := os.ReadFile(tc.file)
		noErr(t, err)
		chk(t, bytes.Equal(tc.got, want), "%s.gz differs (%d vs %d); run `go generate ./framework/dev`", tc.file, len(tc.got), len(want))
	}
}

func TestEnabledRefusesProductionEnv(t *testing.T) {
	setDevEnv(t, map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "Prod"})
	req(t, !Enabled(), "Enabled true with Prod")
	setDevEnv(t, map[string]string{"GOFASTR_DEV": "1"})
	req(t, Enabled(), "Enabled false with DEV=1")
}

func TestDevMCPHasItsOwnOptOut(t *testing.T) {
	setDevEnv(t, map[string]string{"GOFASTR_DEV": "1", "GOFASTR_DEV_LIVERELOAD": "0"})
	chk(t, DevMCPEnabled(), "LIVERELOAD=0 turned MCP off")
	setDevEnv(t, map[string]string{"GOFASTR_DEV": "1", "GOFASTR_DEV_MCP": "0"})
	chk(t, !DevMCPEnabled(), "MCP=0 left MCP on")
}

func readyData(t *testing.T, r *router.Router) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, LiveReloadStreamURL, nil).WithContext(ctx))
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if d, ok := strings.CutPrefix(line, "data: "); ok {
			return d
		}
	}
	return ""
}

func TestReadyCarriesBuildID(t *testing.T) {
	a, b := router.New(), router.New()
	RegisterLiveReload(a)
	time.Sleep(time.Millisecond)
	RegisterLiveReload(b)
	ida, idb := readyData(t, a), readyData(t, b)
	req(t, ida != "" && idb != "" && ida != idb, "ids %q %q", ida, idb)
}

// --- Layout layer E2E ---

const (
	layoutPage = `<!doctype html><html><head><meta name="viewport" content="width=device-width"><link rel="stylesheet" href="/page.css"></head><body>
<div data-cui-layout="app" data-cui-layout-key="l:app"><main data-cui-layout-slot="l:app">
<div class="wide"><p class="wide-child">too wide</p></div>
<div class="scroller"><div class="track">scrolls</div></div>
<div class="clip"><div class="track">clipped on purpose</div></div>
</main></div><aside class="drawer">off-canvas drawer</aside></body></html>`
	layoutPageCSS = `body { margin: 0 } .wide { width: 700px } .wide-child { width: 900px } .scroller { overflow-x: auto; width: 200px } .track { width: 800px } .clip { overflow: hidden; width: 200px } .drawer { position: fixed; top: 0; left: 100vw; width: 300px }`
	topLayerPage  = `<!doctype html><html><head><meta name="viewport" content="width=device-width"><link rel="stylesheet" href="/page.css"></head><body><div id="sheet" popover="auto"><div data-island="in-sheet" class="box">sheet</div></div><dialog id="modal"><div data-island="in-modal" class="box">modal</div></dialog></body></html>`
	topLayerCSS   = `body { margin: 0 } #sheet, #modal { margin: 0; padding: 0; border: 0; inset: 0; width: 100vw; height: 100vh; max-width: none; max-height: none; background: rgb(255, 255, 255) } .box { position: absolute; left: 50px; top: 100px; width: 200px; height: 100px }`
)

func startLayoutBrowser(t *testing.T, htmlBody, cssBody string) (context.Context, string) {
	t.Helper()
	path := chromedptest.BrowserPath(t)
	r := router.New()
	RegisterLayoutLayer(r)
	r.Get("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, htmlBody)
	}))
	r.Get("/page.css", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = io.WriteString(w, cssBody)
	}))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(400, 800), chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	return ctx, srv.URL
}

func TestLayoutLayerDrawsAndFlags(t *testing.T) {
	t.Parallel()
	ctx, url := startLayoutBrowser(t, layoutPage, layoutPageCSS)
	press := chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		mods := int64(chromedp.ModifierAlt | chromedp.ModifierShift)
		if err := chromedp.Do(ctx, chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeRawKeyDown, Code: "KeyL", Key: "L", Modifiers: mods})); err != nil {
			return err
		}
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Code: "KeyL", Key: "L", Modifiers: mods}))
	})
	const layer = `document.querySelector('fui-dev-layout')`
	var on, afterReload, afterHide, afterSecondReload bool
	var labels, findings []string
	var border string
	noErr(t, chromedp.Do(ctx,
		chromedp.Navigate(url+"/"), chromedp.WaitReady(chromedp.CSS(`.drawer`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastrDevLayout`), press,
		chromedp.Poll[chromedp.Void](`!!`+layer),
		chromedptest.EvalInto(`window.__gofastrDevLayout.on`, &on),
		chromedptest.EvalInto(`[...`+layer+`.shadowRoot.children].map(e => e.textContent).filter(Boolean)`, &labels),
		chromedptest.EvalInto(`window.__gofastrDevLayout.findings`, &findings),
		chromedptest.EvalInto(`getComputedStyle(`+layer+`.shadowRoot.firstElementChild).borderTopColor`, &border),
	))
	req(t, on, "Alt+Shift+L did not show the layer")
	for _, want := range []string{"layout app · l:app", "slot l:app", "scrolls x"} {
		chk(t, slices.Contains(labels, want), "no %q in %q", want, labels)
	}
	chk(t, len(findings) == 1 && strings.HasPrefix(findings[0], "overflows +"), "findings=%q", findings)
	chk(t, slices.ContainsFunc(labels, func(s string) bool { return strings.Contains(s, "page scrolls sideways") }), "labels=%q", labels)
	chk(t, border == "rgb(139, 92, 246)", "border=%q", border)

	noErr(t, chromedp.Do(ctx,
		chromedp.Reload(), chromedp.Poll[chromedp.Void](`!!window.__gofastrDevLayout`),
		chromedptest.EvalInto(`window.__gofastrDevLayout.on`, &afterReload), press,
		chromedptest.EvalInto(`!!`+layer, &afterHide),
		chromedp.Reload(), chromedp.Poll[chromedp.Void](`!!window.__gofastrDevLayout`),
		chromedptest.EvalInto(`window.__gofastrDevLayout.on`, &afterSecondReload),
	))
	chk(t, afterReload && !afterHide && !afterSecondReload, "reload=%v hide=%v second=%v", afterReload, afterHide, afterSecondReload)
}

func checkLayoutGreenLabel(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	var shot []byte
	var labelled bool
	var vw float64
	noErr(t, chromedp.Do(ctx,
		chromedptest.PollInto(`[...document.querySelector('fui-dev-layout').shadowRoot.children].some(e => e.textContent === 'island `+name+`')`, &labelled),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`innerWidth`, &vw),
		chromedptest.Into(&shot, chromedp.CaptureScreenshot()),
	))
	img, err := png.Decode(bytes.NewReader(shot))
	noErr(t, err)
	scale := float64(img.Bounds().Dx()) / vw
	cr, cg, cb, _ := img.At(int(52*scale), int(103*scale)).RGBA()
	got := [3]uint32{cr >> 8, cg >> 8, cb >> 8}
	chk(t, got[1] >= 120 && got[0] <= 80 && got[2] <= 120, "%s: pixel rgb%v", name, got)
}

func TestLayoutLayerPaintsOverTopLayer(t *testing.T) {
	t.Parallel()
	ctx, url := startLayoutBrowser(t, topLayerPage, topLayerCSS)
	noErr(t, chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastrDevLayout`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastrDevLayout.show()`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').showPopover()`),
	))
	checkLayoutGreenLabel(t, ctx, "in-sheet")
	var sheetOpen bool
	noErr(t, chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('sheet').matches(':popover-open')`, &sheetOpen),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').hidePopover()`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('modal').showModal()`),
	))
	chk(t, sheetOpen, "raising the layer closed the sheet")
	checkLayoutGreenLabel(t, ctx, "in-modal")

	noErr(t, chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('modal').close()`),
		chromedp.Poll[chromedp.Void](`![...document.querySelector('fui-dev-layout').shadowRoot.children].some(e => e.textContent === 'island in-modal')`),
		chromedp.Evaluate[chromedp.Void](`addEventListener('toggle', (e) => { if (e.target.localName === 'dialog') e.stopImmediatePropagation(); }, true)`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('modal').showModal()`),
	))
	checkLayoutGreenLabel(t, ctx, "in-modal")
}
