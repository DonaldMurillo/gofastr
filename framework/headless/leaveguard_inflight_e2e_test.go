package headless

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestLeaveGuardDeclineRestoresInflightNavigation(t *testing.T) {
	t.Parallel()
	for _, envelope := range []bool{false, true} {
		for _, themed := range []bool{false, true} {
			t.Run(fmt.Sprintf("envelope=%t/dialog=%t", envelope, themed), func(t *testing.T) {
				leaveGuardDeclineRestoresInflight(t, envelope, themed)
			})
		}
	}
}

func leaveGuardDeclineRestoresInflight(t *testing.T, envelope, themed bool) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, once sync.Once
	markStarted := func() { startOnce.Do(func() { close(started) }) }
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	body := inflightGuardPage(envelope, themed)
	server := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		for _, path := range []string{"/slow", "/next"} {
			mux.HandleFunc(path, serveInflightPartial(markStarted, release, envelope))
		}
	})
	ctx := behaviorPage(t, server)
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['headless-leaveguard']`),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet=false;`),
		chromedp.Click(chromedp.ID("slow")),
		chromedp.Poll[chromedp.Void](`window.__gofastr.currentPath==='/slow' && document.documentElement.getAttribute('aria-busy')==='true'`),
	); err != nil {
		unblock()
		t.Fatal(err)
	}
	awaitInflightStart(t, ctx, started, unblock)
	if err := chromedp.Do(ctx,
		leaveGuardEdit("#gf-name", "typed"),
		chromedp.Click(chromedp.ID("next")),
	); err != nil {
		unblock()
		t.Fatal(err)
	}
	if themed {
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`), leaveDialogClick("cancel")); err != nil {
			unblock()
			t.Fatal(err)
		}
	}
	checkDeclinedNavigation(t, ctx, "declined")
	unblock()
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__slowSettled`))
	checkDeclinedNavigation(t, ctx, "request settled")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf').reset()`),
		chromedp.Click(chromedp.ID("next")),
		chromedp.Poll[chromedp.Void](`document.getElementById('arrived')?.textContent==='/next' && !document.querySelector('[aria-busy]')`),
	)
}

// inflightGuardPage is the guarded form with a slow and a fast link,
// wrapped in a layout envelope when envelope, with the themed leave
// dialog when themed.
func inflightGuardPage(envelope, themed bool) string {
	layouts := ""
	if envelope {
		layouts = `,"layouts":["l:site"]`
	}
	body := fmt.Sprintf(`<script type="application/json" id="gofastr-routes">[{"path":"/"%s},{"path":"/slow"%s},{"path":"/next"%s}]</script>`, layouts, layouts, layouts) +
		`<script>const originalFetch=window.fetch;window.fetch=(...args)=>originalFetch(...args).then(response=>{
if(new URL(args[0],location.href).pathname==='/slow')response.clone().text().then(()=>setTimeout(()=>setTimeout(()=>window.__slowSettled=true,0),0));
return response;});</script>` + leaveDialogForm + `<a id="slow" href="/slow">Slow</a><a id="next" href="/next">Next</a>`
	if themed {
		body += leaveDialogTemplate
	}
	if envelope {
		body = `<div data-cui-layout-key="l:site"><section id="slot" data-cui-layout-slot="l:site">` + body + `</section><aside data-cui-outlet="l:site#aside">Inline aside</aside></div>`
	}
	return body
}

func awaitInflightStart(t *testing.T, ctx context.Context, started <-chan struct{}, unblock func()) {
	t.Helper()
	select {
	case <-started:
	case <-ctx.Done():
		unblock()
		t.Fatal("timed out waiting for /slow request to reach server")
	}
}

// serveInflightPartial answers a partial navigation, as an envelope
// fill when envelope, holding /slow until release closes.
func serveInflightPartial(markStarted func(), release <-chan struct{}, envelope bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/slow" {
			markStarted()
			if !awaitRelease(req, release) {
				return
			}
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Gofastr-Partial", "true")
		if envelope {
			w.Header().Set("X-Gofastr-Swap", "l:site")
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprintf(w, `<template data-cui-fill="l:site"><p id="arrived">%s</p></template><template data-cui-fill="l:site#aside">Updated aside</template>`, req.URL.Path)
			return
		}
		fmt.Fprintf(w, `<p id="arrived">%s</p>`, req.URL.Path)
	}
}

// checkDeclinedNavigation checks, at stage, that the declined
// navigation left the prior URL, the edits and no busy flag.
func checkDeclinedNavigation(t *testing.T, ctx context.Context, stage string) {
	t.Helper()
	var state struct {
		Path, Current, Value string
		Busy                 bool
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({Path:location.pathname,Current:window.__gofastr.currentPath,Value:document.getElementById('gf-name')?.value || '',Busy:!!document.querySelector('[aria-busy]')})`, &state))
	if state.Path != "/" || state.Current != "/" || state.Value != "typed" || state.Busy {
		t.Errorf("%s: cancelled navigation state = %+v, want prior URL, edits, and no busy flag", stage, state)
	}
}
