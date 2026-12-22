//go:build chromium

package devcmd

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// An app started with GOFASTR_DEV_LIVERELOAD=0 has no stream to name its
// build, so the hold page takes the refusal for the news.
func TestDevHoldGivesWayToAnAppWithoutLiveReload(t *testing.T) {
	path := chromedptest.BrowserPath(t)
	h := newTestHold(t)
	h.show("build-failed", "boom.go:3:1")
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
			window.EventSource = class extends window.EventSource {
				constructor(...args) { super(...args); this.addEventListener('open', () => { window.__open = true; }); }
			};`}),
		chromedp.Navigate("http://"+h.addr+"/"), chromedp.WaitReady(chromedp.CSS("pre")), chromedp.Poll[chromedp.Void](`window.__open`))
	h.release()
	ln, err := net.Listen("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	var up atomic.Bool
	var refused, pages atomic.Int32
	app := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			if refused.Add(1) > 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
			} else { // the hold of the next build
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
	// Until the app answers, the report stays.
	for deadline := time.Now().Add(15 * time.Second); refused.Load() < 6; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the hold page asked the new server %d times in 15 seconds, want 6", refused.Load())
		}
	}
	var kept bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!document.querySelector('pre')`, &kept))
	if !kept {
		t.Error("the hold page left before the app answered")
	}
	up.Store(true)
	chromedptest.MustDo(t, ctx, chromedp.WaitReady(chromedp.CSS("#app")))
	// A page can spend a one-time token, so only the reload asks for it.
	if n := pages.Load(); n != 1 {
		t.Errorf("the app served its page %d times, want once", n)
	}
}

// The browser tools read the page once it no longer waits.
func TestDevHoldSaysWhenItWaits(t *testing.T) {
	path := chromedptest.BrowserPath(t)
	h := newTestHold(t)
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	waits := func(when string, want bool) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.__gofastrLiveReload?.waiting === %t`, want), chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			t.Errorf("%s: waiting is not %t: %v", when, want, err)
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate("http://"+h.addr+"/"))
	waits("while it builds", true)
	h.show(holdBuildFailed, "boom.go:3:1")
	chromedptest.MustDo(t, ctx, chromedp.WaitReady(chromedp.CSS("pre")))
	waits("with the build error on show", false)
	h.release()
	waits("while the fixed app starts", true)
}
