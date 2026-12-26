package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPaneCloseDismissesOwnedModals(t *testing.T) {
	chromedptest.Parallel(t)
	for _, action := range []string{"back", "direct", "return", "refresh", "pending", "pending-refresh", "pending-nested-refresh", "pending-links-refresh"} {
		t.Run(action, func(t *testing.T) { paneCloseDismissesOwnedModals(t, action) })
	}
}

func paneCloseDismissesOwnedModals(t *testing.T, action string) {
	pending := action == "pending" || action == "pending-refresh" || action == "pending-nested-refresh" || action == "pending-links-refresh"
	pendingName := "owned"
	if action == "pending-nested-refresh" {
		pendingName = "nested"
	}
	site := ownedModalSite(t, action, pending, pendingName)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(site.URL+"/list"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend','<button id="outside" data-cui-open="unrelated">Outside</button>'); true`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgetCatalog?.owned`),
		chromedp.Click(chromedp.ID(`to-a`)),
		chromedp.WaitVisible(chromedp.ID(`rec-a`)),
	)
	owner := "a-close"
	if action == "return" {
		returnClick(t, ctx, "a-to-rel", `!!document.getElementById('rel-r1')`)
		owner = "r-to-deep"
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('unrelated', {btn: document.getElementById('outside')})`, chromedp.EvalAsValue),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`window.__oldPane = document.getElementById('rec-a'); window.__gofastr.openWidget('owned', {btn: document.getElementById(%q), pushUrl: %t, params: {record: 'obsolete'}}); true`, owner, pending)),
	)
	settleOwnedOpen(t, ctx, action, pending, pendingName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('record', 'current')`))
	closeJS, closed := ownedModalClose(action)
	var open string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](closeJS),
		chromedp.Poll[chromedp.Void](closed),
		chromedp.Sleep(600*time.Millisecond),
		chromedptest.EvalInto(`window.__gofastr._modalStack.slice().sort().join(',')`, &open),
	)
	if open != "unrelated" {
		t.Fatalf("modals after %s = %q, want unrelated only", action, open)
	}
	assertOwnedModalGone(t, ctx, pending)
}

// ownedModalSite serves the intercept stack with three backdrop widgets:
// owned (deep-linked to a record), nested and unrelated. The pending
// widget's chrome, or the widgetlinks module for pending-links-refresh,
// answers late.
func ownedModalSite(t *testing.T, action string, pending bool, pendingName string) *httptest.Server {
	t.Helper()
	base := startInterceptStackServer(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__gofastr/widgets":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"owned","chromePath":"/chrome/owned","backdrop":true,"deepLinkKey":"dialog","deepLinkValue":"owned","deepLinkParams":["record"]}},{"hidden":true,"cfg":{"name":"nested","chromePath":"/chrome/nested","backdrop":true}},{"hidden":true,"cfg":{"name":"unrelated","chromePath":"/chrome/unrelated","backdrop":true}}]`)
		case "/__gofastr/runtime/widgetlinks.js":
			if action == "pending-links-refresh" {
				time.Sleep(400 * time.Millisecond)
			}
			base.srv.Config.Handler.ServeHTTP(w, r)
		case "/chrome/owned", "/chrome/nested", "/chrome/unrelated":
			if pending && action != "pending-links-refresh" && r.URL.Path == "/chrome/"+pendingName {
				time.Sleep(400 * time.Millisecond)
			}
			name := r.URL.Path[len("/chrome/"):]
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<div data-cui-widget="%s" role="dialog"><button id="%s-action">Action</button></div>`, name, name)
		default:
			base.srv.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(site.Close)
	return site
}

// settleOwnedOpen opens the nested widget from the owned one where the
// owned open is not stale, and waits for the widgets the action expects
// to have mounted.
func settleOwnedOpen(t *testing.T, ctx context.Context, action string, pending bool, pendingName string) {
	t.Helper()
	if !pending || pendingName == "nested" {
		// Here the owned open is not stale: it mounts, then loads
		// widgetlinks and writes its record. Wait for that write,
		// or the record set below can land before it and be
		// overwritten on a slow runner.
		chromedptest.MustDo(t, ctx,
			chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.owned && window.__gofastr.getSignal('record') === 'obsolete'`),
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('nested', {btn: document.getElementById('owned-action')})`, chromedp.EvalAsValue),
		)
		if !pending {
			chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.nested`))
		}
	}
	if action == "pending-links-refresh" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.owned`))
	}
}

// ownedModalClose returns the script that closes the pane for action
// and the expression that holds once it has closed.
func ownedModalClose(action string) (closeJS, closed string) {
	closeJS = `history.back(); true`
	closed = `!document.getElementById('cui-intercept')`
	if action == "direct" {
		closeJS = `document.getElementById('a-close').click(); true`
	} else if action == "return" {
		closeJS = `window.__gofastr._interceptReturn('/rec/a', document.getElementById('r-to-deep')); true`
		closed = `!document.getElementById('rel-r1')`
	} else if action == "refresh" || action == "pending-refresh" || action == "pending-nested-refresh" || action == "pending-links-refresh" {
		closeJS = `window.__gofastr._interceptReturn('/rec/a', document.getElementById('a-close')); true`
		closed = `document.getElementById('rec-a') !== window.__oldPane`
	}
	return closeJS, closed
}

// assertOwnedModalGone checks the closed pane left one backdrop, no
// widget URL and, for a pending open, the current record.
func assertOwnedModalGone(t *testing.T, ctx context.Context, pending bool) {
	t.Helper()
	var backdrops int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelectorAll('[data-cui-backdrop]').length`, &backdrops))
	if backdrops != 1 {
		t.Fatalf("backdrops = %d, want unrelated only", backdrops)
	}
	var query string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`location.search`, &query))
	if query != "" {
		t.Fatalf("closed layer wrote widget URL %q", query)
	}
	if pending {
		var record string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr.getSignal('record')`, &record))
		if record != "current" {
			t.Fatalf("stale open applied deep-link record %q", record)
		}
	}
}
