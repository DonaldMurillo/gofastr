package ui_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const offlineForms = `<main><h1>Page</h1><a id="away" href="/other">Other</a>
<form id="plain" method="post" action="/save" data-cui-spa><input id="words" name="words"><button id="send">Send</button></form>
<form id="asks" method="post" action="/save" data-cui-spa data-cui-confirm="Approve it?"><button id="approve">Approve</button></form>
<form id="kept" method="post" action="/save" data-cui-spa data-hui-leave-guard><input id="draft" name="draft"><button>Save</button></form></main>`

// A page has what its forms need before the connection goes: nothing was
// pressed yet, and sending, asking first and leaving an edit still answer.
func TestFormsAnswerOffline(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	site := app.NewApp("Offline forms")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(render.HTML(offlineForms))), nil)
	site.RegisterScreen(app.NewScreen("/other", app.NewStaticComponent(render.HTML(`<main><h1>Other</h1></main>`))), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	if err := fw.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	host.ValidateBoot()
	srv := httptest.NewServer(fw.Router())
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	poll := func(what, js string) {
		t.Helper()
		if err := chromedptest.Poll(ctx, js, 15*time.Second); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run := func(js string) { t.Helper(); chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](js)) }
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("main")))
	poll("the scripts forms need", `['rpc', 'confirm', 'headless-leaveguard'].every((m) => window.__gofastr?.loadedModules?.[m])`)
	chromedptest.MustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, network.EmulateNetworkConditionsByRule, network.EmulateNetworkConditionsByRuleParams{MatchedNetworkConditions: []*network.Conditions{{URLPattern: "", Offline: true}}})
		return err
	}))
	run(`Object.defineProperty(navigator, 'onLine', { configurable: true, get: () => false })`)

	const said = `[...document.querySelectorAll('[data-cui-toast-stack] [data-hui-toast-id]')].some((n) => n.textContent.includes('You are offline, so nothing was sent.'))`
	run(`document.getElementById('words').value = 'mine'; document.getElementById('send').click()`)
	poll("the send says it did not go", said)

	const dialog = `document.querySelector('dialog[open]')`
	const says = `(document.querySelector('dialog[open]')?.textContent || '')`
	run(`document.querySelectorAll('[data-hui-toast-dismiss]').forEach((b) => b.click()); document.getElementById('approve').click()`)
	poll("the approval is asked about", says+`.includes('Approve it?')`)
	poll("the first message is gone", `!`+said)
	run(dialog + `.querySelector('[data-cui-confirm-part="accept"]').click()`)
	poll("the approval says it did not go", said)

	run(`const d = document.getElementById('draft'); d.value = 'half'; d.dispatchEvent(new Event('input', { bubbles: true })); document.getElementById('away').click()`)
	poll("leaving an edit is asked about", says+`.includes('You have unsaved changes.')`)

	var state string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`[location.pathname, document.getElementById('words').value, document.getElementById('draft').value].join()`, &state))
	if !strings.HasSuffix(state, "/,mine,half") {
		t.Errorf("path and words = %q; the page and what was typed must stay", state)
	}
}
