//go:build chromium

package devcmd

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func startReplacementApp(t *testing.T, addr string, up *atomic.Bool, refused, pages *atomic.Int32) {
	t.Helper()
	ln := must(net.Listen("tcp", addr))(t)
	app := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			if refused.Add(1) > 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
			} else {
				w.Header().Set("X-Gofastr-Dev", "script")
			}
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		pages.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>App</title><p id="app">app</p>`)
	}))
	_ = app.Listener.Close()
	app.Listener = ln
	app.Start()
	t.Cleanup(func() { app.CloseClientConnections(); app.Close() })
}

func TestDevHoldGivesWayToAnAppWithoutLiveReload(t *testing.T) {
	h := newTestHold(t)
	h.show("build-failed", "boom.go:3:1")
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
			window.EventSource = class extends window.EventSource {
				constructor(...args) { super(...args); this.addEventListener('open', () => { window.__open = true; }); }
			};`}),
		chromedp.Navigate("http://"+h.addr+"/"), chromedp.WaitReady(chromedp.CSS("pre")), chromedp.Poll[chromedp.Void](`window.__open`))
	h.release()
	var up atomic.Bool
	var refused, pages atomic.Int32
	startReplacementApp(t, h.addr, &up, &refused, &pages)
	for deadline := time.Now().Add(15 * time.Second); refused.Load() < 6; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("hold asked new server %d times, want 6", refused.Load())
		}
	}
	var kept bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!document.querySelector('pre')`, &kept))
	if !kept {
		t.Error("hold page left before app answered")
	}
	up.Store(true)
	chromedptest.MustDo(t, ctx, chromedp.WaitReady(chromedp.CSS("#app")))
	if n := pages.Load(); n != 1 {
		t.Errorf("app served page %d times, want 1", n)
	}
}

func TestDevHoldSaysWhenItWaits(t *testing.T) {
	h := newTestHold(t)
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
	waits := func(when string, want bool) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.__gofastrLiveReload?.waiting === %t`, want), chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			t.Errorf("%s: waiting not %t: %v", when, want, err)
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate("http://"+h.addr+"/"))
	waits("while it builds", true)
	h.show(holdBuildFailed, "boom.go:3:1")
	chromedptest.MustDo(t, ctx, chromedp.WaitReady(chromedp.CSS("pre")))
	waits("with build error", false)
	h.release()
	waits("while fixed app starts", true)
}

func TestPreviewNativeBrowserPairing(t *testing.T) {
	browserPath := chromedptest.BrowserPath(t)
	g := testPreview(t, "/login,/private", middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(http.HandlerFunc(browserPreviewApp)))
	edge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	g.public.Store(&previewPublic{host: strings.TrimPrefix(edge.URL, "https://"), expires: time.Now().Add(time.Minute)})
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(browserPath), chromedp.Flag("ignore-certificate-errors", true)))
	assertMobilePreviewForm(t, ctx, edge.URL)
	assertBrowserPreviewForm(t, ctx, edge.URL, "code", "test-invalid", http.StatusUnauthorized, "That code didn’t match.")
	assertBrowserPreviewForm(t, ctx, edge.URL, "code", "test-pair", http.StatusOK, "Local preview app reached")
	assertPreviewAppSignIn(t, ctx, edge.URL)
}

func assertMobilePreviewForm(t *testing.T, ctx context.Context, address string) {
	t.Helper()
	var got struct {
		FontSize, InputHeight    float64
		PageWidth, ViewportWidth int
	}
	noErr(t, chromedp.Do(ctx, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile), chromedp.Navigate(address), chromedp.WaitVisible("input[name=code]"),
		chromedptest.EvalInto(`(() => { const f = document.querySelector('input[name=code]'); return {FontSize:parseFloat(getComputedStyle(f).fontSize), InputHeight:f.getBoundingClientRect().height, PageWidth:document.documentElement.scrollWidth, ViewportWidth:document.documentElement.clientWidth}; })()`, &got)))
	if got.FontSize < 16 || got.InputHeight < 44 || got.PageWidth > got.ViewportWidth {
		t.Fatalf("pairing form too small or overflows: %+v", got)
	}
	if file := os.Getenv("GOFASTR_PREVIEW_TEST_SCREENSHOT"); file != "" {
		var png []byte
		noErr(t, chromedp.Do(ctx, chromedptest.Into(&png, chromedp.CaptureScreenshot())))
		noErr(t, os.WriteFile(file, png, 0o600))
	}
}

func browserPreviewApp(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch r.URL.Path {
	case "/login":
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprint(w, `<form method="post"><input name="password" type="password" required><button>Sign in</button></form>`)
			return
		}
		if r.Method != http.MethodPost || r.FormValue("password") != "test-app-password" {
			http.Error(w, "App sign-in failed", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "app-session", Value: "test-authenticated", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/private", http.StatusSeeOther)
	case "/private":
		if c, err := r.Cookie("app-session"); err != nil || c.Value != "test-authenticated" {
			http.Error(w, "App login required", http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, "<h1>Signed-in page reached</h1>")
	default:
		_, _ = fmt.Fprint(w, "<h1>Local preview app reached</h1>")
	}
}

func assertPreviewAppSignIn(t *testing.T, ctx context.Context, edgeURL string) {
	t.Helper()
	denied := must(chromedp.RunResponse(ctx, chromedp.Navigate(edgeURL+"/private")))(t)
	if denied == nil || int(denied.Status) != http.StatusUnauthorized {
		t.Fatalf("pairing replaced app auth: %v", denied)
	}
	assertBrowserPreviewForm(t, ctx, edgeURL+"/login", "password", "test-app-password", http.StatusOK, "Signed-in page reached")
}

func assertBrowserPreviewForm(t *testing.T, ctx context.Context, address, field, value string, wantStatus int, wantBody string) {
	t.Helper()
	sel := "input[name=" + field + "]"
	noErr(t, chromedp.Do(ctx, chromedp.Navigate(address), chromedp.WaitVisible(sel), chromedp.SetValue(sel, value)))
	response := must(chromedp.RunResponse(ctx, chromedp.Click("form button")))(t)
	if response == nil {
		t.Fatalf("submit %s form returned nil response", field)
	}
	var body string
	noErr(t, chromedp.Do(ctx, chromedptest.Into(&body, chromedp.Text("body"))))
	if int(response.Status) != wantStatus || !strings.Contains(body, wantBody) {
		t.Fatalf("%s form: HTTP %d body %q, want %d containing %q", field, int(response.Status), body, wantStatus, wantBody)
	}
}
