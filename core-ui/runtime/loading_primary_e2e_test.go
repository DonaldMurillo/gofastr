package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestBarePrimaryLoading(t *testing.T) {
	chromedptest.Parallel(t)
	for _, scenario := range []string{"swap", "supersede", "no-loading"} {
		t.Run(scenario, func(t *testing.T) { barePrimaryLoading(t, scenario) })
	}
}

// barePrimaryLoading holds a navigation from a bare-primary layout and
// checks its loading content, then the winner: the held page, or for
// supersede a later one.
func barePrimaryLoading(t *testing.T, scenario string) {
	loading := `<template data-cui-loading="l:x" data-cui-after="10" data-cui-min="300"><p id="primary-loading">Loading primary</p></template>`
	if scenario == "no-loading" {
		loading = ""
	}
	gate := make(chan struct{})
	started := make(chan struct{})
	finished := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	base := barePrimaryServer(t, loading, gate, started, finished)
	t.Cleanup(release)
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(base),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`),
		chromedp.Evaluate[chromedp.Void](`window.__originalPrimary = document.getElementById('original')`),
	)
	var bootModules bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!window.__gofastr.loadedModules.envelope || !!window.__gofastr.loadedModules.loading`, &bootModules))
	if bootModules {
		t.Fatal("bare-primary layout fetched navigation modules before navigation")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`slow`)))
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("navigation never reached its held request")
	}
	if scenario != "no-loading" {
		barePrimaryShowsLoading(t, ctx, scenario)
	}
	winner := "slow-result"
	if scenario == "supersede" {
		winner = "fast-result"
		chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`fast`)))
	} else {
		release()
	}
	chromedptest.MustDof(t, ctx, "navigation did not replace loading content and discard its park",
		chromedp.WaitVisible(chromedp.ID(`#`+winner)),
		chromedp.Poll[chromedp.Void](`!document.getElementById('primary-loading') && !document.querySelector('[data-cui-loadstate],[aria-busy="true"]') && !window.__originalPrimary.isConnected`),
	)
	release()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("held response did not finish")
	}
	chromedptest.MustDof(t, ctx, "the superseded response changed the winning page",
		chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.WaitVisible(chromedp.ID(`#`+winner)),
	)
	if scenario == "no-loading" {
		var fetched bool
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`performance.getEntriesByType('resource').some(entry => /\/runtime\/(loading|envelope)\.js(?:\?|$)/.test(entry.name)) || !!document.querySelector('script[src*="/runtime/loading.js"],script[src*="/runtime/envelope.js"]')`, &fetched))
		if fetched {
			t.Fatal("a layout without Loading fetched a loading or envelope module")
		}
	}
}

// barePrimaryServer serves a bare-primary layout with loading, /slow
// held until gate closes (started and finished mark its request), and
// /fast.
func barePrimaryServer(t *testing.T, loading string, gate, started, finished chan struct{}) string {
	t.Helper()
	page := `<!doctype html><html><head><title>Primary loading</title>
<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:x"]},{"path":"/slow","layouts":["l:x"]},{"path":"/fast","layouts":["l:x"]}]</script>
</head><body><div data-cui-layout="x" data-cui-layout-key="l:x"><nav><a id="slow" href="/slow">Slow</a><a id="fast" href="/fast">Fast</a></nav>
<main data-cui-layout-slot="l:x"><p id="original">Original primary</p></main>` + loading + `</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	send := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:x")
		fmt.Fprint(w, body)
	}
	return startPollServer(t, page, map[string]http.HandlerFunc{
		"/slow": func(w http.ResponseWriter, request *http.Request) {
			close(started)
			defer close(finished)
			select {
			case <-gate:
				send(w, `<p id="slow-result">Slow result</p>`)
			case <-request.Context().Done():
			}
		},
		"/fast": func(w http.ResponseWriter, _ *http.Request) {
			send(w, `<p id="fast-result">Fast result</p>`)
		},
	})
}

// barePrimaryShowsLoading checks the held navigation shows the loading
// content, and saves a screenshot when GOFASTR_PRIMARY_VISUAL_DIR is set.
func barePrimaryShowsLoading(t *testing.T, ctx context.Context, scenario string) {
	t.Helper()
	chromedptest.MustDof(t, ctx, "held bare-primary navigation never showed its loading content",
		chromedp.Poll[chromedp.Void](`document.getElementById('primary-loading') !== null`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.WaitVisible(chromedp.ID(`primary-loading`)),
	)
	if directory := os.Getenv("GOFASTR_PRIMARY_VISUAL_DIR"); directory != "" {
		var screenshot []byte
		chromedptest.MustDo(t, ctx, chromedptest.Into(&screenshot, chromedp.FullScreenshot(90)))
		if err := os.WriteFile(filepath.Join(directory, "primary-"+scenario+".png"), screenshot, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
