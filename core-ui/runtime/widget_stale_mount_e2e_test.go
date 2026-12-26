package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A widget opened on /a whose chrome is still loading when the reader
// navigates to /b must not open on /b. The chrome fetch carries on
// after the navigate swaps the client cache; mounting its answer there
// shows a panel the reader walked away from, its deep link writes
// ?panel=late onto the new page's URL, and its params land as signals.
// The deep-link module load is a second wait the reader can navigate
// during (2026-11-01 review), so each wait is held in turn.
func TestStaleChromeSkipsNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("chrome held", func(t *testing.T) { staleOpenCase(t, "/chrome/late") })
	t.Run("modal stylesheet held", func(t *testing.T) { staleOpenCase(t, "/late.css") })
	t.Run("widgetlinks held", func(t *testing.T) { staleOpenCase(t, "/__gofastr/runtime/widgetlinks.js") })
}

func staleWidgetServer(t *testing.T, held string, release <-chan struct{}) *httptest.Server {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	var modalConfig string
	if held == "/late.css" {
		modalConfig = `"backdrop":true,"stylePath":"/late.css",`
	}
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"hidden":true,"cfg":{`+modalConfig+`"name":"late","chromePath":"/chrome/late","deepLinkKey":"panel","deepLinkValue":"late","deepLinkParams":["who"]}}]`)
	})
	hold := func(r *http.Request) bool {
		if r.URL.Path != held {
			return true
		}
		select {
		case <-release:
			return true
		case <-r.Context().Done():
			return false
		}
	}
	mux.HandleFunc("/late.css", func(w http.ResponseWriter, r *http.Request) {
		if hold(r) {
			w.Header().Set("Content-Type", "text/css")
		}
	})
	mux.HandleFunc("/chrome/late", func(w http.ResponseWriter, r *http.Request) {
		if !hold(r) {
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<div class="cui-widget" data-cui-widget="late" role="dialog" aria-label="late">late</div>`)
	})
	mux.HandleFunc("/__gofastr/runtime/widgetlinks.js", func(w http.ResponseWriter, r *http.Request) {
		if !hold(r) {
			return
		}
		src, _ := Module("widgetlinks")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	serveTwoScreens(mux, "/b")
	return httptest.NewServer(mux)
}

// staleOpenCase opens the widget on /a with the request at held hanging,
// navigates to /b, then lets the request finish.
func staleOpenCase(t *testing.T, held string) {
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	srv := staleWidgetServer(t, held, release)
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	waitForRequest := chromedp.Sleep(300 * time.Millisecond)
	if held == "/late.css" {
		waitForRequest = chromedp.Poll[chromedp.Void](`document.querySelector('link[data-cui-style="late"]') && performance.getEntriesByName(location.origin + '/chrome/late').length > 0`)
	}

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var openedEarly, mounted bool
	var search, who string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.late)`, chromedp.WithPollingTimeout(10*time.Second)),
		// Not awaited: the chrome request hangs until release.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('late', {pushUrl: true, params: {who: 'stale'}}); true`),
		waitForRequest,
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]')`, &openedEarly),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Func(func(context.Context, *chromedp.Target) error { free(); return nil }),
		chromedp.Sleep(800*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]') || !!window.__gofastr._widgets.late`, &mounted),
		chromedptest.EvalInto(`location.search`, &search),
		chromedptest.EvalInto(`String(window.__gofastr.getSignal('who') ?? '')`, &who),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if held == "/chrome/late" || held == "/late.css" {
		if openedEarly {
			t.Errorf("widget mounted before %s was ready", held)
		}
		if mounted {
			t.Errorf("widget opened on /a mounted on /b after %s arrived late", held)
		}
	}
	if who != "" {
		t.Errorf("signal who = %q on /b, want unset (the stale open applied its deep-link params)", who)
	}
	if search != "" {
		t.Errorf("location.search = %q on /b, want empty (the stale open pushed its deep link)", search)
	}
}

// serveTwoScreens registers the pages /a and /b on mux: each is a full
// document on a plain load and its body alone on a client navigation,
// with a link (#to-b) to toB.
func serveTwoScreens(mux *http.ServeMux, toB string) {
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	for path, screen := range map[string]string{"/a": "screen-a", "/b": "screen-b"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			body := `<h1 id="` + screen + `">` + screen + `</h1><a id="to-b" href="` + toB + `">B</a>`
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				fmt.Fprint(w, body)
				return
			}
			fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
				`<main role="main" tabindex="-1">`+body+`</main>`+
				`<script src="/__gofastr/runtime.js"></script></body></html>`)
		})
	}
}
