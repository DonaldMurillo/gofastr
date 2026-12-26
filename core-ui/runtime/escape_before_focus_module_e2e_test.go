package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// heldFocusServer serves the runtime with widgetfocus.js held back until free is called.
func heldFocusServer(t *testing.T, widgets string) (url string, free func()) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mod, ok := Module("widgetfocus")
	if !ok {
		t.Fatal("widgetfocus module not embedded")
	}
	release := make(chan struct{})
	var once sync.Once
	free = func() { once.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime/widgetfocus.js", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, mod)
	})
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, widgets)
	})
	mux.HandleFunc("/chrome/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/chrome/")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div class="cui-widget" data-cui-widget="%s" role="dialog" aria-label="%s"><button>ok</button></div>`, name, name)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>esc</title></head><body><main>home</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	return srv.URL, free
}

func modalCfg(name string) string {
	return `{"hidden":true,"cfg":{"name":"` + name + `","chromePath":"/chrome/` + name + `","backdrop":true,"closeOnEscape":true}}`
}

// Escape pressed while widgetfocus.js is still in flight closes the modal once it lands.
func TestEscapeBeforeFocusModuleLoadsClosesModal(t *testing.T) {
	chromedptest.Parallel(t)
	url, free := heldFocusServer(t, "["+modalCfg("dlg")+"]")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var loadedAtEsc, open bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="dlg"] button`)),
		chromedp.Poll[chromedp.Void](`document.activeElement === document.querySelector('[data-cui-widget="dlg"] button')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules.widgetfocus`, &loadedAtEsc),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Func(func(context.Context, *chromedp.Target) error { free(); return nil }),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]:not([hidden])')`, &open),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if loadedAtEsc {
		t.Fatal("setup: widgetfocus loaded before Escape; the held response did not hold")
	}
	if open {
		t.Fatal("modal still open: the Escape pressed before widgetfocus loaded was lost")
	}
}

// A held Escape meant for modal a does not close modal b, opened after a closed.
func TestHeldEscapeSkipsALaterLayer(t *testing.T) {
	chromedptest.Parallel(t)
	url, free := heldFocusServer(t, "["+modalCfg("a")+","+modalCfg("b")+"]")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var loadedAtEsc, open bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('a')`, chromedp.EvalAsValue),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="a"] button`)),
		chromedp.Poll[chromedp.Void](`document.activeElement === document.querySelector('[data-cui-widget="a"] button')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules.widgetfocus`, &loadedAtEsc),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('a')`, chromedp.EvalAsValue),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('b')`, chromedp.EvalAsValue),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="b"] button`)),
		chromedp.Func(func(context.Context, *chromedp.Target) error { free(); return nil }),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="b"]:not([hidden])')`, &open),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if loadedAtEsc {
		t.Fatal("setup: widgetfocus loaded before Escape; the held response did not hold")
	}
	if !open {
		t.Fatal("modal b closed: the Escape pressed on modal a reached it")
	}
}
