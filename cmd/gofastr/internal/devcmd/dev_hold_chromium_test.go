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
	"github.com/chromedp/chromedp"
)

// An app started with GOFASTR_DEV_LIVERELOAD=0 has no stream to name its
// build, so the hold page takes the refusal for the news.
func TestDevHoldGivesWayToAnAppWithoutLiveReload(t *testing.T) {
	path := chromedptest.BrowserPath(t)
	h := newTestHold(t)
	h.show("build-failed", "boom.go:3:1")
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx, chromedp.Navigate("http://"+h.addr+"/"), chromedp.WaitReady(chromedp.CSS("pre")),
		chromedp.Poll[chromedp.Void](`performance.getEntriesByType('resource').length > 0`))
	h.release()
	ln, err := net.Listen("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	var up atomic.Bool
	var refused atomic.Int32
	app := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			refused.Add(1)
			http.NotFound(w, r)
			return
		}
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>App</title><p id="app">app</p>`)
	}))
	_ = app.Listener.Close()
	app.Listener = ln
	app.Start()
	t.Cleanup(func() { app.CloseClientConnections(); app.Close() })
	// Until the app answers, the report stays.
	for refused.Load() < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	var kept bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!document.querySelector('pre')`, &kept))
	if !kept {
		t.Error("the hold page left before the app answered")
	}
	up.Store(true)
	chromedptest.MustDo(t, ctx, chromedp.WaitReady(chromedp.CSS("#app")))
}
