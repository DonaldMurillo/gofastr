package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func TestPaneDeclinedLinkKeepsForwardTransition(t *testing.T) {
	chromedptest.Parallel(t)
	const first = "transition"
	ready := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(ready) }) }
	t.Cleanup(unblock)
	server := paneDeclinedServer(t, first, ready)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: server.URL})
		return err
	}), chromedp.WaitReady(chromedp.CSS("main")), chromedp.Poll[chromedp.Void](fmt.Sprintf(`!!window.__gofastr?.loadedModules?.[%q]`, first))); err != nil {
		unblock()
		t.Fatal(err)
	}
	unblock()
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.intercept && !!window.__gofastr.loadedModules.transition`),
		chromedp.Click(chromedp.ID("to-list")),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/list' && !document.documentElement.hasAttribute('aria-busy')`),
		chromedp.Click(chromedp.ID("to-record")),
		chromedp.WaitVisible(chromedp.ID("record")),
	)
	var underPath string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr._pushURL('?p=2');window.__gofastr.currentPath`, &underPath))
	if underPath != "/list" {
		t.Fatalf("pane URL write changed under-page path to %q", underPath)
	}
	readTypes := captureTypes(ctx)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("to-plain")), chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/plain' && !document.documentElement.hasAttribute('aria-busy')`))
	if types := readTypes(); len(types) != 1 || strings.Join(types[0], ",") != "forward,fade" {
		t.Fatalf("ordinary link transition = %v, want forward,fade", types)
	}
}

// paneDeclinedServer serves a list whose records open in a drawer pane;
// the transition and intercept modules, all but first, wait for ready.
func paneDeclinedServer(t *testing.T, first string, ready <-chan struct{}) *httptest.Server {
	t.Helper()
	kernel, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, kernel)
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		if name != first && (name == "transition" || name == "intercept") {
			select {
			case <-ready:
			case <-req.Context().Done():
				return
			}
		}
		if source, ok := Module(name); ok {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, source)
			return
		}
		http.NotFound(w, req)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if req.Header.Get("X-Gofastr-Intercept") != "" {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="record">Record</p><a id="to-plain" href="/plain">Plain</a>`)
			return
		}
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Transition", map[string]string{"/list": "slide", "/plain": "fade"}[req.URL.Path])
			fmt.Fprintf(w, `<p id="page">%s</p><a id="to-record" href="/rec/a">Record</a>`, req.URL.Path)
			return
		}
		fmt.Fprint(w, `<!doctype html><html data-cui-vt-kinds="slide fade"><head><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/list"},{"path":"/plain"},{"path":"/rec/:id","intercept":{"from":"/list","as":"drawer"}}]</script></head><body><main>Home<a id="to-list" href="/list">List</a></main><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}
