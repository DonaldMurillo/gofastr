package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestTransitionFailureRestoresURL(t *testing.T) {
	chromedptest.Parallel(t)
	for _, navigator := range []string{"plain", "envelope", "envelope after primary"} {
		t.Run(navigator, func(t *testing.T) { transitionFailureRestoresURL(t, navigator) })
	}
}

// transitionFailureRestoresURL makes the navigator's apply throw inside
// a view transition and checks the URL and content are restored.
func transitionFailureRestoresURL(t *testing.T, navigator string) {
	server := transitionFailureServer(t, navigator)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL))
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules?.transition`) {
		t.Fatal("transition module did not load")
	}
	failureTarget := "main"
	if navigator == "envelope after primary" {
		failureTarget = "aside"
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
		if (!document.startViewTransition) throw new Error('view transitions unavailable');
		const descriptor = Object.getOwnPropertyDescriptor(Element.prototype, 'innerHTML');
		Object.defineProperty(document.getElementById(%q), 'innerHTML', {
			get() { return descriptor.get.call(this); },
			set() { window.__applyThrew = true; throw new Error('apply failed'); }
		});
	})()`, failureTarget)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`window.__applyThrew === true`, chromedp.WithPollingTimeout(3*time.Second)))
	chromedptest.MustDof(t, ctx, "failed transition did not restore URL and show failure", chromedp.Poll[chromedp.Void](`location.pathname === '/' && !!document.getElementById('cui-nav-toast') && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(3*time.Second)))
	var displayed string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &displayed))
	want := "HOME"
	if failureTarget == "aside" {
		want = "NEXT"
	}
	if !strings.Contains(displayed, want) {
		t.Fatalf("primary content after failure = %q, want %s under the restored prior URL", displayed, want)
	}
}

// transitionFailureServer serves a home page with a view transition cell
// and its /next page, through envelopes and an aside outlet unless
// navigator is plain.
func transitionFailureServer(t *testing.T, navigator string) *httptest.Server {
	t.Helper()
	script, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, script)
	})
	mux.HandleFunc("/next", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		if navigator != "plain" {
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprint(w, `<template data-cui-fill="l:site"><p>NEXT</p></template><template data-cui-fill="l:site#aside">Updated aside</template>`)
			return
		}
		fmt.Fprint(w, `<p>NEXT</p>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		outlet := ""
		if navigator != "plain" {
			outlet = `<aside id="aside" data-cui-outlet="l:site#aside">Old aside</aside>`
		}
		fmt.Fprintf(w, `<!doctype html><html><head><title>Home</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/next","layouts":["l:site"]}]</script></head><body><div data-cui-layout-key="l:site"><main id="main" data-cui-layout-slot="l:site" data-cui-vt="main"><p>HOME</p><a href="/next" id="go">Next</a></main>%s</div><script src="/__gofastr/runtime.js"></script></body></html>`, outlet)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}
