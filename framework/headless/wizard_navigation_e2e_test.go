package headless

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestWizardNavDropsPendingFocus(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{true, false} {
		t.Run(fmt.Sprint("pending=", pending), func(t *testing.T) {
			wizardNavDropsPendingFocus(t, pending)
		})
	}
}

func wizardNavDropsPendingFocus(t *testing.T, pending bool) {
	received := make(chan struct{}, 1)
	release := make(chan struct{})
	browser := startBehaviorServer(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/setup", wizardSetupFails(received, release, pending))
		destination := wizardIslandPage(t, 1, "")
		mux.HandleFunc("/other", func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "text/html")
			fmt.Fprint(writer, `<main><div id="other">`+destination+`</div></main>`)
		})
	})
	t.Cleanup(func() { close(release) })
	ctx := behaviorPage(t, browser)
	if !pollTrue(ctx, controlsLoadedExpr(WizardBehaviorName)) || !pollTrue(ctx, controlsLoadedExpr("rpc")) {
		t.Fatal("wizard or RPC module did not load")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`Promise.all(['rpc', 'headless-wizard'].map(name => window.__gofastr.loadModule(name)))`, chromedp.EvalAwaitPromise))
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.__answered = false;
		const send = window.__gofastr.fetch;
		window.__gofastr.fetch = (...args) => send(...args).finally(() => { window.__answered = true; });
		document.querySelector('[data-hui-step-wizard-action="next"]').click();`))
	waitSignal(t, received, 5*time.Second, "wizard did not submit")
	if !pending && !pollTrue(ctx, `window.__answered`) {
		t.Fatal("failed request did not finish")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/other')`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/other' && document.getElementById('other') !== null`),
		chromedp.Evaluate[chromedp.Void](`new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))`, chromedp.EvalAwaitPromise),
	)
	var focused bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.activeElement.matches('h2')`, &focused))
	if focused {
		t.Fatal("unrelated navigation focused the wizard heading")
	}
}

// wizardSetupFails answers the wizard's submit with a 503 after telling
// received, held until release or the request ends when pending.
func wizardSetupFails(received chan<- struct{}, release <-chan struct{}, pending bool) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		received <- struct{}{}
		if pending {
			awaitRelease(request, release)
		}
		writer.WriteHeader(http.StatusServiceUnavailable)
	}
}
