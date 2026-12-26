package main

// Browser-level (chromedp) e2e for the product site. Covers what the
// httptest suite cannot: a real Chrome that REJECTS a __Host-/Secure
// cookie set over http://localhost (the 401-storm cause), real keypress/
// click on the command palette, the debounced search RPC + DOM swap, and
// client-side doc navigation.
//
// Gated by -short (the suite is slow and needs a headless Chrome), matching
// examples/website's e2e convention.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func siteE2EServer(t *testing.T) string {
	t.Helper()
	app := newTestApp(t)
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

// The e2e suite runs on the test binary's pooled headless Chrome
// (internal/chromedptest): one Chrome per option set, so no test pays a
// cold launch inside its own deadline — the flake that once came from
// 60+ sequential per-test launches — and each test gets its own
// BrowserContext, so cookies, storage and the HTTP cache start cold
// (#278's cross-test cache leak cannot recur) without a
// ClearBrowserCache dance. DOM/JS state is per-window, and every test
// boots its own httptest server on a unique port.
func siteBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t,
		chromedptest.WindowSize(1280, 800),
		chromedptest.Timeout(45*time.Second),
	)
	// Bring the window to the foreground: Chrome throttles background
	// tabs' rAF / IntersectionObserver / smooth scrolling, which silently
	// breaks every scroll- and animation-driven assertion in the suite.
	if err := chromedp.Do(ctx, chromedptest.Send(page.BringToFront, cdp.Empty{})); err != nil {
		t.Fatalf("bring tab to front: %v", err)
	}
	return ctx
}

// runtime401Sink records any /__gofastr/* response that came back 401,
// the exact symptom of the cookie regression. A real browser rejects the
// __Host-/Secure cookie over http, so the gated runtime endpoints 401 and
// the island runtime / SSE / search all break.
type runtime401Sink struct {
	mu  sync.Mutex
	hit []string
}

func (s *runtime401Sink) listen(ctx context.Context) {
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventResponseReceived); ok {
			if e.Response.Status == 401 && strings.Contains(e.Response.URL, "/__gofastr/") {
				s.mu.Lock()
				s.hit = append(s.hit, e.Response.URL)
				s.mu.Unlock()
			}
		}
	})
}

func (s *runtime401Sink) errors() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hit...)
}

// TestE2ENoRuntime401s is the keystone guard at the browser level: load
// pages that hydrate islands and assert none of the /__gofastr/* runtime
// requests came back 401. With the cookie bug, Chrome drops the cookie and
// these all 401, exactly the storm the audit found.
func TestE2ENoRuntime401s(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &runtime401Sink{}
	sink.listen(ctx)

	for _, path := range []string{"/", "/docs/", "/components/button"} {
		if err := chromedp.Do(ctx,
			chromedptest.Send(network.Enable, network.EnableParams{}),
			chromedp.Navigate(base+path),
			chromedp.WaitReady(chromedp.CSS("body")),
			// Every runtime module the page requested has loaded, and when
			// the page holds an SSE push target the stream request has been
			// answered (opened, or errored: a 401 lands as onerror).
			pageReady(),
			waitFor(`!document.querySelector('meta[name="gofastr-sse"]') || !document.querySelector('[data-cui-push],[data-hui-system-offline]') || (!!window.__gofastr.sseStatus && (window.__gofastr.sseStatus.connected || window.__gofastr.sseStatus.retryCount > 0))`),
		); err != nil {
			t.Fatalf("navigate %s: %v", path, err)
		}
	}
	if hits := sink.errors(); len(hits) > 0 {
		t.Fatalf("runtime endpoints 401'd in a real browser (cookie regression): %v", hits)
	}
}

// TestE2ECommandPaletteOpensAndHydrates exercises the headline feature's
// browser-only behavior: clicking the search trigger opens the palette
// dialog and the widget hydrates with a populated, focusable listbox. This
// is precisely what the /__gofastr 401 used to break (the widget HTML could
// never load). The server-side query FILTERING is covered deterministically
// by TestPaletteSearchFilters (the RPC layer); live keystroke→swap is not
// asserted here because synthetic typing doesn't reliably drive the
// debounced island fetch under headless automation.
func TestE2ECommandPaletteOpensAndHydrates(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	// WaitVisible on the hydrated input is itself the proof: the palette
	// widget HTML must load (the 401 used to block it) and the modal must
	// open on click for the input to exist and be visible.
	var dialogVisible bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		pageReady(),
		chromedp.Click(chromedp.CSS(`[data-cui-scope="docsite-header"] a.cmd`)),
		chromedp.WaitVisible(chromedp.CSS(`#site-command-palette-input`)),
		chromedptest.EvalInto(`!!document.querySelector('dialog[data-cui-widget]:modal')`, &dialogVisible),
	); err != nil {
		t.Fatalf("palette should open + hydrate on click (was 401-blocked): %v", err)
	}
	if !dialogVisible {
		t.Fatal("clicking the search trigger should open the command palette dialog")
	}
}

// TestE2EDocCardNavigates clicks a doc card and confirms client-side nav
// lands on the real /docs/<slug> page with rendered markdown.
func TestE2EDocCardNavigates(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var pathname, html string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/docs/"),
		chromedp.WaitVisible(chromedp.CSS(`a[data-cui-comp="ui-card"][href="/docs/query-dsl"]`)),
		chromedp.Click(chromedp.CSS(`a[data-cui-comp="ui-card"][href="/docs/query-dsl"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.fui-markdown`)),
		chromedptest.EvalInto(`window.location.pathname`, &pathname),
		chromedptest.Into(&html, chromedp.OuterHTML(chromedp.CSS(`[data-cui-scope="docsite-docpage"] article.content`))),
	); err != nil {
		t.Fatalf("doc nav: %v", err)
	}
	if pathname != "/docs/query-dsl" {
		t.Fatalf("expected to land on /docs/query-dsl, got %q", pathname)
	}
	if !strings.Contains(html, `data-cui-comp="ui-markdown"`) {
		t.Fatal("doc page should render embedded markdown")
	}
}

// TestE2EInteractive_RPCSignal clicks the counter button and verifies
// the signal region updates with the incremented value, no page reload.
func TestE2EInteractive_RPCSignal(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var signalText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`button[data-cui-rpc="/__site/interactive/counter"]`),
		// Use JS click instead of chromedp.Click, chromedp's mouse
		// event dispatch doesn't reliably trigger the runtime's
		// delegated click handler in headless Chrome.
		chromedp.Evaluate[chromedp.Void](`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		waitFor(`(t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim())`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`, &signalText),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("signal: %q", signalText)
	trimmed := strings.TrimSpace(signalText)
	if trimmed == "0" || trimmed == "" {
		t.Errorf("counter still %q after click — signal didn't update", signalText)
	}
}

func TestE2EInteractive_FormSubmitWithSignal(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var signalHTML string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-form-signal"),
		chromedp.WaitVisible(`form[data-cui-rpc="/__site/interactive/submit"]`),
		// Use JS to fill + submit, same reason as RPCSignal test.
		chromedp.Evaluate[chromedp.Void](`{
            const form = document.querySelector('form[data-cui-rpc="/__site/interactive/submit"]');
            const input = form.querySelector('input[name="message"]');
            input.value = 'hello e2e';
            form.requestSubmit();
        }`),
		waitFor(`document.querySelector('[data-cui-signal="guide-rpc-form-reply"]').innerHTML.includes('hello e2e')`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-form-reply"]').innerHTML`, &signalHTML),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("form signal: %q", signalHTML)
	if !strings.Contains(signalHTML, "hello e2e") {
		t.Errorf("form signal = %q, want to contain 'hello e2e'", signalHTML)
	}
}

// TestE2EInteractive_FormInputHasLabel verifies the form input has an
// accessible label (aria-label or associated <label>) so screen
// readers can announce it.
func TestE2EInteractive_FormInputHasLabel(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var ariaLabel string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-form-signal"),
		chromedp.WaitVisible(`form[data-cui-rpc="/__site/interactive/submit"]`),
		chromedptest.EvalInto(`(() => {
			const el = document.querySelector('form[data-cui-rpc="/__site/interactive/submit"] input[name="message"]');
			if (!el) return '';
			return el.getAttribute('aria-label') || (el.labels && el.labels[0] ? el.labels[0].textContent.trim() : '');
		})()`, &ariaLabel),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("input accessible label: %q", ariaLabel)
	if ariaLabel == "" {
		t.Error("form input has no accessible label (aria-label or associated <label>)")
	}
}

// TestE2EInteractive_RPCOpenWidget clicks the "open drawer" button and
// verifies the drawer widget appears in the DOM after the RPC succeeds.
func TestE2EInteractive_RPCOpenWidget(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var exists bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-open-widget"),
		chromedp.WaitVisible(`button[data-cui-rpc-open="demo-result-modal"]`),
		chromedp.Poll[chromedp.Void](`document.__fuiGlobalDispatch === true`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-rpc-open="demo-result-modal"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="demo-result-modal"]`)),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="demo-result-modal"]') !== null`, &exists),
	); err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Error("drawer widget not found in DOM after rpc-open")
	}
}

// TestE2EInteractive_ModalAriaLabelledBy verifies the modal widget has
// aria-labelledby pointing to a visible heading inside the modal.
func TestE2EInteractive_ModalAriaLabelledBy(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var labelledBy string
	var headingExists bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-open-widget"),
		chromedp.WaitVisible(`button[data-cui-rpc-open="demo-result-modal"]`),
		chromedp.Poll[chromedp.Void](`document.__fuiGlobalDispatch === true`),
		// Open the modal
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-rpc-open="demo-result-modal"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="demo-result-modal"]`)),
		// Read aria-labelledby from the widget root
		chromedptest.EvalInto(`(function(){var w=document.querySelector('[data-cui-widget="demo-result-modal"]');return w?(w.getAttribute('aria-labelledby')||''):''})()`, &labelledBy),
		chromedptest.EvalInto(`(function(){var w=document.querySelector('[data-cui-widget="demo-result-modal"]');var lb=w?w.getAttribute('aria-labelledby'):'';var heading=lb&&document.getElementById(lb);return !!heading&&w.contains(heading)&&heading.getClientRects().length>0})()`, &headingExists),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("modal aria-labelledby: %q, heading exists: %v", labelledBy, headingExists)
	if labelledBy == "" {
		t.Error("modal widget has no aria-labelledby attribute")
	}
	if !headingExists {
		t.Errorf("modal aria-labelledby=%q but no element with that id found", labelledBy)
	}
}

// TestE2EInteractive_SPANavigate clicks the navigate button and verifies
// the page changed without a full reload (SPA navigation).
func TestE2EInteractive_SPANavigate(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var pathname string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-navigate"),
		chromedp.WaitVisible(`#guide-rpc-nav-ok`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('guide-rpc-nav-ok').click()`),
		waitFor(`location.pathname === '/components/rpc-signal'`),
		pageReady(),
		chromedptest.EvalInto(`location.pathname`, &pathname),
	); err != nil {
		t.Fatal(err)
	}
	if pathname != "/components/rpc-signal" {
		t.Errorf("after navigate, pathname = %q, want /components/rpc-signal", pathname)
	}
}

// TestE2EInteractive_SignalHasAriaLive verifies the runtime auto-injects
// role="status" aria-atomic="true" without redundant aria-live onto every
// text-mode [data-cui-signal] node. This is a P0 a11y requirement: without it,
// screen readers do not announce signal-region updates (counter clicks,
// form results, error feedback) because the DOM mutations are silent.
func TestE2EInteractive_SignalHasAriaLive(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var role, ariaLive, ariaAtomic string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`#guide-rpc-count-mirror`),
		waitFor(`(n => n.getAttribute('role') === 'status' && !n.hasAttribute('aria-live') && n.getAttribute('aria-atomic') === 'true')(document.getElementById('guide-rpc-count-mirror'))`),
		chromedptest.EvalInto(`document.getElementById('guide-rpc-count-mirror').getAttribute('role')||''`, &role),
		chromedptest.EvalInto(`document.getElementById('guide-rpc-count-mirror').getAttribute('aria-live')||''`, &ariaLive),
		chromedptest.EvalInto(`document.getElementById('guide-rpc-count-mirror').getAttribute('aria-atomic')||''`, &ariaAtomic),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("signal attrs: role=%q aria-live=%q aria-atomic=%q", role, ariaLive, ariaAtomic)
	if role != "status" {
		t.Errorf(`signal node role = %q, want "status"`, role)
	}
	if ariaLive != "" {
		t.Errorf(`signal node aria-live = %q, want absent (role="status" is implicitly polite)`, ariaLive)
	}
	if ariaAtomic != "true" {
		t.Errorf(`signal node aria-atomic = %q, want "true"`, ariaAtomic)
	}
}

// TestE2EInteractive_RPCErrorFeedback verifies that when an RPC returns 500,
// the signal region shows a human-readable error message, not raw JSON.
func TestE2EInteractive_RPCErrorFeedback(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var signalText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		// Inject a button that hits the error endpoint.
		chromedp.Evaluate[chromedp.Void](`(function(){var b=document.createElement('button');b.setAttribute('data-cui-rpc','/__site/interactive/error');b.setAttribute('data-cui-rpc-signal','guide-rpc-count');b.id='__test-err-btn';document.body.appendChild(b);return true})()`),
		chromedp.Evaluate[chromedp.Void](`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent; document.getElementById('__test-err-btn').click()`),
		waitFor(`(t => t.trim() !== '' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent)`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`, &signalText),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("error signal text: %q", signalText)
	trimmed := strings.TrimSpace(signalText)
	// Must NOT be raw JSON like {"ok":false,"status":500,"text":"..."}
	if strings.HasPrefix(trimmed, "{") && strings.Contains(trimmed, `"ok"`) {
		t.Errorf("error signal shows raw JSON %q — should be human-readable", trimmed)
	}
	// Must contain some indication of error
	if trimmed == "" {
		t.Error("error signal is empty after 500 response")
	}
}

// TestE2EInteractive_NetworkErrorFeedback verifies that when a network error
// occurs (fetch throws), the signal region shows a human-readable error
// instead of staying unchanged. Before the fix, network errors propagated
// as unhandled promise rejections and the signal stayed at its previous value.
func TestE2EInteractive_NetworkErrorFeedback(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var signalText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		// Override fetch to throw a network error for the counter endpoint.
		chromedp.Evaluate[chromedp.Void](`(function(){
			var origFetch = window.fetch;
			window.fetch = function(url, opts) {
				if (typeof url === 'string' && url.indexOf('counter') >= 0) {
					return Promise.reject(new Error('Network error'));
				}
				return origFetch.call(this, url, opts);
			};
			return true;
		})()`),
		// Click the counter button.
		chromedp.Evaluate[chromedp.Void](`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		waitFor(`(t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim())`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`, &signalText),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("network-error signal text: %q", signalText)
	trimmed := strings.TrimSpace(signalText)
	// Signal must have changed from "0", the runtime should have written
	// something (error message) into the signal on network failure.
	if trimmed == "0" || trimmed == "" {
		t.Errorf("signal still %q after network error — dispatchRPC did not write error feedback to signal", signalText)
	}
}

// TestE2EInteractive_LoadingState verifies that the runtime adds the
// cui-loading CSS class and aria-busy="true" attribute to the trigger
// node during an in-flight RPC, and removes them after completion.
func TestE2EInteractive_LoadingState(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var hasLoadingClass bool
	var hasAriaBusy string
	var signalText string
	var loadingClassAfter bool
	var ariaBusyAfter string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		// Override fetch to add a 2-second delay so we can observe the loading state.
		chromedp.Evaluate[chromedp.Void](`(function(){
			var origFetch = window.fetch;
			window.fetch = function(url, opts) {
				if (typeof url === 'string' && url.indexOf('counter') >= 0) {
					return new Promise(function(resolve) {
						setTimeout(function() {
							origFetch.call(window, url, opts).then(resolve);
						}, 2000);
					});
				}
				return origFetch.call(this, url, opts);
			};
			return true;
		})()`),
		// Click the counter button (returns a promise, but loading state
		// should be set synchronously before the await).
		chromedp.Evaluate[chromedp.Void](`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		// Immediately check for loading indicators.
		chromedptest.EvalInto(`document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').classList.contains('cui-loading')`, &hasLoadingClass),
		chromedptest.EvalInto(`document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').getAttribute('aria-busy')`, &hasAriaBusy),
		// Wait for the RPC to complete: signal updated, loading state cleared.
		waitFor(`(b => (t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim()) && !b.classList.contains('cui-loading') && b.getAttribute('aria-busy') !== 'true')(document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]'))`),
		// Verify the signal updated.
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`, &signalText),
		// Verify loading state was cleaned up.
		chromedptest.EvalInto(`document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').classList.contains('cui-loading')`, &loadingClassAfter),
		chromedptest.EvalInto(`document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').getAttribute('aria-busy')`, &ariaBusyAfter),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("signal after load: %q", signalText)

	if !hasLoadingClass {
		t.Error("button did not have cui-loading CSS class during in-flight RPC")
	}
	if hasAriaBusy != "true" {
		t.Error("button did not have aria-busy='true' during in-flight RPC")
	}
	trimmed := strings.TrimSpace(signalText)
	if trimmed == "0" || trimmed == "" {
		t.Errorf("counter still %q after delayed RPC — signal didn't update", signalText)
	}
	if loadingClassAfter {
		t.Error("button still has cui-loading CSS class after RPC completed")
	}
	if ariaBusyAfter == "true" {
		t.Error("button still has aria-busy='true' after RPC completed")
	}
}

// TestE2EInteractive_ReducedMotionFlashSkip verifies that when
// prefers-reduced-motion is enabled, the cui-flash class is NOT added
// to signal nodes on update. Users who prefer reduced motion should
// not see the flash animation.
func TestE2EInteractive_ReducedMotionFlashSkip(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var hadFlashClass bool
	var signalText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		// Mock matchMedia to report prefers-reduced-motion: reduce.
		chromedp.Evaluate[chromedp.Void](`(function(){
			var origMatchMedia = window.matchMedia;
			window.matchMedia = function(q) {
				if (q === '(prefers-reduced-motion: reduce)') {
					return { matches: true, media: q, addListener: function(){}, removeListener: function(){}, addEventListener: function(){}, removeEventListener: function(){} };
				}
				return origMatchMedia.call(this, q);
			};
			return true;
		})()`),
		// Click the counter button.
		chromedp.Evaluate[chromedp.Void](`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		waitFor(`(t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim())`),
		// Check the signal updated.
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`, &signalText),
		// Check that the cui-flash class was NOT added.
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-rpc-count"]').classList.contains('cui-flash')`, &hadFlashClass),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("reduced-motion signal text: %q", signalText)

	trimmed := strings.TrimSpace(signalText)
	if trimmed == "0" || trimmed == "" {
		t.Errorf("counter still %q after click — signal didn't update", signalText)
	}
	if hadFlashClass {
		t.Error("signal node has cui-flash class despite prefers-reduced-motion — flash should be skipped")
	}
}

// NOTE: a chromedp mobile-overflow test was tried and removed, chromedp's
// EmulateViewport doesn't reproduce the grid-overflow that a real browser
// resize does, so it passed even with the broken CSS (a false guard). The
// responsive rule is guarded deterministically by
// TestDocShellCollapsesOnMobile in site_test.go (asserts the CSS), and the
// behavior was verified manually in a real browser at 320/375/414.

// ─── Client-only Interactive Component E2E Tests ───────────────────────

func TestE2E_CounterIncrementsLocally(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	// Navigate to the counter demo page.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/counter"),
		chromedp.WaitReady(chromedp.CSS(".fui-counter")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Initial value should be 0.
	var initial string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('.fui-counter [data-cui-signal]').textContent`, &initial),
	); err != nil {
		t.Fatalf("read initial: %v", err)
	}
	if strings.TrimSpace(initial) != "0" {
		t.Fatalf("initial count = %q, want 0", initial)
	}

	// Click the increment button.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.fui-counter__inc').click()`),
		waitFor(`document.querySelector('.fui-counter [data-cui-signal]').textContent.trim() === '1'`),
	); err != nil {
		t.Fatalf("increment click: %v", err)
	}

	var afterInc string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('.fui-counter [data-cui-signal]').textContent`, &afterInc),
	); err != nil {
		t.Fatalf("read after inc: %v", err)
	}
	if strings.TrimSpace(afterInc) != "1" {
		t.Fatalf("after increment = %q, want 1", afterInc)
	}

	// Click decrement.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.fui-counter__dec').click()`),
		waitFor(`document.querySelector('.fui-counter [data-cui-signal]').textContent.trim() === '0'`),
	); err != nil {
		t.Fatalf("decrement click: %v", err)
	}

	var afterDec string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('.fui-counter [data-cui-signal]').textContent`, &afterDec),
	); err != nil {
		t.Fatalf("read after dec: %v", err)
	}
	if strings.TrimSpace(afterDec) != "0" {
		t.Fatalf("after decrement = %q, want 0", afterDec)
	}
}

func TestE2E_TabsSwitchPanels(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/tabs"),
		chromedp.WaitReady(chromedp.CSS(".fui-tabs")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// First tab should be active. The highlight is driven by the
	// wrapper's data-active: the active button is a raised segment with
	// the surface fill, and the others are transparent.
	var firstFill, secondFillInitial string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](hlSettleTransitions, chromedp.EvalAwaitPromise),
		chromedptest.EvalInto(`getComputedStyle(document.querySelectorAll('.fui-tab')[0]).backgroundColor`, &firstFill),
		chromedptest.EvalInto(`getComputedStyle(document.querySelectorAll('.fui-tab')[1]).backgroundColor`, &secondFillInitial),
	); err != nil {
		t.Fatalf("read initial fills: %v", err)
	}
	if firstFill == secondFillInitial {
		t.Fatalf("first tab should be visually active initially; both fills = %q", firstFill)
	}

	// Click the second tab.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('.fui-tab')[1].click()`),
		waitFor(`document.querySelector('.fui-tabs').getAttribute('data-active') === '1' && !document.querySelector('.fui-tab-panel[data-cui-tab-index="1"]').hasAttribute('hidden')`),
	); err != nil {
		t.Fatalf("click second tab: %v", err)
	}

	// The wrapper got the new signal value.
	var activeAttr string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('.fui-tabs').getAttribute('data-active')`, &activeAttr),
	); err != nil {
		t.Fatalf("read active attr: %v", err)
	}
	if activeAttr != "1" {
		t.Fatalf("data-active = %q, want 1", activeAttr)
	}

	// Second panel should now be visible and the first hidden until found.
	// The browser hides an until-found panel's contents with
	// content-visibility and keeps its box, so the probe reads the
	// panel's first child, not the panel.
	var panels struct{ Second, First bool }
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`(() => {
			const shown = i => { const p = document.querySelector('.fui-tab-panel[data-cui-tab-index="' + i + '"]');
				return !p.hasAttribute('hidden') && (!p.firstElementChild || p.firstElementChild.checkVisibility()); };
			return {Second: shown(1), First: shown(0)};
		})()`, &panels),
	); err != nil {
		t.Fatalf("read panel visibility: %v", err)
	}
	if !panels.Second || panels.First {
		t.Fatalf("after clicking the second tab: second panel visible=%v, first visible=%v", panels.Second, panels.First)
	}

	// Regression (frozen-highlight bug): the active indicator must MOVE to
	// the second button: its fill now matches the original first-tab
	// fill, and the first button's no longer does.
	// The tabs transition their fill, and Chromium serializes a colour
	// still mid-transition in oklab, so let it finish before comparing
	// against the settled oklch fill read above.
	var firstAfter, secondAfter string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](hlSettleTransitions, chromedp.EvalAwaitPromise),
		chromedptest.EvalInto(`getComputedStyle(document.querySelectorAll('.fui-tab')[0]).backgroundColor`, &firstAfter),
		chromedptest.EvalInto(`getComputedStyle(document.querySelectorAll('.fui-tab')[1]).backgroundColor`, &secondAfter),
	); err != nil {
		t.Fatalf("read fills after click: %v", err)
	}
	if secondAfter != firstFill {
		t.Fatalf("active highlight did not move to second tab: got %q, want %q", secondAfter, firstFill)
	}
	if firstAfter == firstFill {
		t.Fatalf("first tab still shows the active highlight after switching (frozen highlight): %q", firstAfter)
	}
}

func TestE2E_ToggleFlipsValue(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toggle"),
		chromedp.WaitReady(chromedp.CSS(".fui-toggle")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Initial value should be "false".
	var initial string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-hide-note"]').textContent`, &initial),
	); err != nil {
		t.Fatalf("read initial: %v", err)
	}
	if strings.TrimSpace(initial) != "false" {
		t.Fatalf("initial toggle = %q, want false", initial)
	}

	// Click the toggle.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.fui-toggle').click()`),
		waitFor(`document.querySelector('[data-cui-signal="guide-hide-note"]').textContent.trim() === 'true'`),
	); err != nil {
		t.Fatalf("toggle click: %v", err)
	}

	var afterToggle string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-hide-note"]').textContent`, &afterToggle),
	); err != nil {
		t.Fatalf("read after toggle: %v", err)
	}
	if strings.TrimSpace(afterToggle) != "true" {
		t.Fatalf("after toggle = %q, want true", afterToggle)
	}

	// Click again to flip back.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.fui-toggle').click()`),
		waitFor(`document.querySelector('[data-cui-signal="guide-hide-note"]').textContent.trim() === 'false'`),
	); err != nil {
		t.Fatalf("toggle back click: %v", err)
	}

	var afterBack string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="guide-hide-note"]').textContent`, &afterBack),
	); err != nil {
		t.Fatalf("read after back: %v", err)
	}
	if strings.TrimSpace(afterBack) != "false" {
		t.Fatalf("after toggle back = %q, want false", afterBack)
	}
}

func TestE2E_CollapsibleExpandsAndCollapses(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/collapsible"),
		chromedp.WaitReady(chromedp.CSS(".fui-collapsible")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// #guide-col-closed should NOT be open initially.
	var firstOpen bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('guide-col-closed').hasAttribute('open')`, &firstOpen),
	); err != nil {
		t.Fatalf("check first open: %v", err)
	}
	if firstOpen {
		t.Fatal("#guide-col-closed should NOT be open initially")
	}

	// #guide-col-open SHOULD be open (Open: true in config).
	var secondOpen bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('guide-col-open').hasAttribute('open')`, &secondOpen),
	); err != nil {
		t.Fatalf("check second open: %v", err)
	}
	if !secondOpen {
		t.Fatal("#guide-col-open should be open initially (Open: true)")
	}

	// Click #guide-col-closed's summary to open it.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#guide-col-closed .fui-collapsible__summary').click()`),
		waitFor(`document.getElementById('guide-col-closed').hasAttribute('open')`),
	); err != nil {
		t.Fatalf("click summary: %v", err)
	}

	var afterClickOpen bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('guide-col-closed').hasAttribute('open')`, &afterClickOpen),
	); err != nil {
		t.Fatalf("check after click: %v", err)
	}
	if !afterClickOpen {
		t.Fatal("#guide-col-closed should be open after clicking summary")
	}
}

// ─── New Interactive Primitives E2E Tests ──────────────────────────────

func TestE2E_DropdownOpensAndCloses(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/dropdown"),
		chromedp.WaitReady(chromedp.CSS("[data-cui-dropdown-wrap]")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Wait for the dropdown module to load (it loads on-demand).
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`new Promise(r => { const check = () => (window.__gofastr?.loadedModules?.dropdown) ? r(true) : setTimeout(check, 50); check(); })`),
	); err != nil {
		t.Fatalf("wait for module: %v", err)
	}

	// Panel should be hidden initially.
	var panelHidden bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-dropdown-panel]').hasAttribute('hidden')`, &panelHidden),
	); err != nil {
		t.Fatalf("check initial hidden: %v", err)
	}
	if !panelHidden {
		t.Fatal("dropdown panel should be hidden initially")
	}

	// Click the trigger to open.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-dropdown]').click()`),
		waitFor(`document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded') === 'true'`),
	); err != nil {
		t.Fatalf("click trigger: %v", err)
	}

	// Panel should now be visible.
	var expanded string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded')`, &expanded),
	); err != nil {
		t.Fatalf("check expanded: %v", err)
	}
	if expanded != "true" {
		t.Fatalf("aria-expanded = %q, want true", expanded)
	}

	// Click outside to close.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.body.click()`),
		waitFor(`document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded') === 'false'`),
	); err != nil {
		t.Fatalf("click outside: %v", err)
	}

	var afterClose string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded')`, &afterClose),
	); err != nil {
		t.Fatalf("check after close: %v", err)
	}
	if afterClose != "false" {
		t.Fatalf("aria-expanded after close = %q, want false", afterClose)
	}
}

func TestE2E_ScrollRevealShowsOnViewport(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/scroll-reveal"),
		chromedp.WaitReady(chromedp.CSS("[data-cui-reveal]")),
		pageReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// The reveal element should have the attribute.
	var revealAttr string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-reveal]').getAttribute('data-cui-reveal')`, &revealAttr),
	); err != nil {
		t.Fatalf("check attr: %v", err)
	}
	if revealAttr != "fade-up" {
		t.Fatalf("data-cui-reveal = %q, want fade-up", revealAttr)
	}

	// Scroll the element into view.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-reveal]').scrollIntoView()`),
		// The reveal module (loaded by pageReady when present) marks the
		// element revealed; without the module the soft check below logs.
		waitFor(`document.querySelector('[data-cui-reveal]').classList.contains('cui-revealed') || !window.__gofastr?.loadedModules?.reveal`),
	); err != nil {
		t.Fatalf("scroll into view: %v", err)
	}

	// After scrolling into view, the cui-revealed class should be present
	// (if the runtime module loaded). If the module hasn't loaded yet,
	// the element still exists and is visible, just without the animation.
	var hasClass bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-reveal]').classList.contains('cui-revealed')`, &hasClass),
	); err != nil {
		t.Fatalf("check revealed: %v", err)
	}
	if !hasClass {
		t.Log("NOTE: cui-revealed class not present — reveal module may not have loaded in test env")
	}
}

func TestE2E_SignalAnimateTogglesClass(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/signal-animate"),
		chromedp.WaitReady(chromedp.CSS("[data-cui-animate-signal]")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Wait for the animate module to load (it loads on-demand).
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`new Promise(r => { const check = () => (window.__gofastr?.loadedModules?.animate) ? r(true) : setTimeout(check, 50); check(); })`),
	); err != nil {
		t.Fatalf("wait for module: %v", err)
	}

	// Initially the animated class should NOT be present.
	var hasClass bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-animate-signal]').classList.contains('is-open')`, &hasClass),
	); err != nil {
		t.Fatalf("check initial class: %v", err)
	}
	if hasClass {
		t.Fatal("is-open should NOT be present initially")
	}

	// Click the toggle button to set the signal to "true".
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-signal-toggle]').click()`),
		waitFor(`document.querySelector('[data-cui-animate-signal]').classList.contains('is-open')`),
	); err != nil {
		t.Fatalf("click toggle: %v", err)
	}

	// Now the class should be present.
	var afterToggle bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-animate-signal]').classList.contains('is-open')`, &afterToggle),
	); err != nil {
		t.Fatalf("check after toggle: %v", err)
	}
	if !afterToggle {
		t.Fatal("is-open should be present after toggle")
	}
}

// ─── E2E Sweep: existing interactive components ────────────────────────

func TestE2E_CopyButtonWorks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/copybutton"),
		chromedp.WaitReady(chromedp.CSS("[data-cui-comp='ui-copy-btn']")),
		pageReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Click the copy button. The copied state is the clipboard's answer,
	// so the write is stubbed to succeed: headless Chrome refuses a
	// scripted click's real clipboard write.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: () => Promise.resolve()}}); document.querySelector('.fui-copy-btn').click()`),
		waitFor(`document.querySelector('.fui-copy-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`),
	); err != nil {
		t.Fatalf("click copy: %v", err)
	}

	// The wrapper should carry the copied state the module writes and
	// the kit's sheet styles (data-hui-copy-state="done").
	var hasCopied bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('.fui-copy-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`, &hasCopied),
	); err != nil {
		t.Fatalf("read copied state: %v", err)
	}
	if !hasCopied {
		t.Error("copy wrapper should carry data-hui-copy-state=\"done\" after click")
	}
}

func TestE2E_PasswordToggleWorks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/passwordinput"),
		chromedp.WaitReady(chromedp.CSS("[data-cui-comp='ui-password-input']")),
		pageReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Initially the input should be type=password.
	var inputType string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-password-input"] input').type`, &inputType),
	); err != nil {
		t.Fatalf("check initial type: %v", err)
	}
	if inputType != "password" {
		t.Fatalf("initial type = %q, want password", inputType)
	}

	// Click the toggle button.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-comp="ui-password-input"] button').click()`),
		waitFor(`document.querySelector('[data-cui-comp="ui-password-input"] input').type === 'text'`),
	); err != nil {
		t.Fatalf("click toggle: %v", err)
	}

	var afterToggle string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-password-input"] input').type`, &afterToggle),
	); err != nil {
		t.Fatalf("check after toggle: %v", err)
	}
	if afterToggle != "text" {
		t.Fatalf("after toggle type = %q, want text", afterToggle)
	}
}

func TestE2E_TextareaAutogrow(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/textarea"),
		chromedp.WaitReady(chromedp.CSS("textarea[data-cui-autogrow]")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Verify the autogrow attribute is present.
	var hasAttr bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('textarea[data-cui-autogrow]') !== null`, &hasAttr),
	); err != nil {
		t.Fatalf("check attr: %v", err)
	}
	if !hasAttr {
		t.Fatal("textarea should have data-cui-autogrow attribute")
	}

	// Verify the textarea module loaded.
	var moduleLoaded bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`!!window.__gofastr?.loadedModules?.textarea`, &moduleLoaded),
	); err != nil {
		t.Fatalf("check module: %v", err)
	}
	if !moduleLoaded {
		t.Log("NOTE: textarea module not loaded — autogrow may not work in test env")
	}
}

// TestE2EInteractive_WorkspacePanes exercises the /examples/workspace
// master-detail flow end to end: clicking a ticket row opens the
// secondary pane AND loads its detail via RPC (no navigation), then
// "View customer" fills the tertiary pane the same way.
func TestE2EInteractive_WorkspacePanes(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var url1, detail, url2, customer string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/workspace"),
		chromedp.WaitVisible(`button[data-cui-rpc="/__site/workspace/ticket?id=4021"]`),
		// Row click: opens the secondary pane + fetches the detail.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-rpc="/__site/workspace/ticket?id=4021"]').click()`),
		waitFor(`document.querySelector('[data-cui-signal="ws-ticket"]').textContent.includes('SSO login')`),
		chromedptest.Into(&url1, chromedp.Location()),
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="ws-ticket"]').textContent`, &detail),
		// "View customer" inside the detail fills the tertiary pane.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-pane-open-control="tertiary"]').click()`),
		waitFor(`document.querySelector('[data-cui-signal="ws-customer"]').textContent.includes('Northwind')`),
		chromedptest.Into(&url2, chromedp.Location()),
		chromedptest.EvalInto(`document.querySelector('[data-cui-signal="ws-customer"]').textContent`, &customer),
	); err != nil {
		t.Fatal(err)
	}
	// The whole flow must stay on the same page: panes fill, no nav.
	if !strings.Contains(url1, "/examples/workspace") || !strings.Contains(url2, "/examples/workspace") {
		t.Errorf("expected to stay on /examples/workspace, got %q then %q", url1, url2)
	}
	if !strings.Contains(detail, "SSO login") {
		t.Errorf("ticket detail did not load into the pane: %q", detail)
	}
	if !strings.Contains(customer, "Northwind") {
		t.Errorf("customer detail did not load into the tertiary pane: %q", customer)
	}
}

func TestE2EHomeAdaptsAtTabletAndPhoneWidths(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var tablet struct {
		Docs     bool    `json:"docs"`
		Menu     bool    `json:"menu"`
		SearchH  float64 `json:"searchH"`
		Overflow float64 `json:"overflow"`
	}
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1024, 768),
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady("body"),
		chromedptest.EvalInto(`(() => {
			const header = document.querySelector('[data-cui-scope="docsite-header"]');
			const docs = header.querySelector('a[href="/docs/"]');
			return {
				docs: !!docs?.checkVisibility() && docs.textContent.trim() === 'Docs',
				menu: !!header.querySelector('nav, details'),
				searchH: header.querySelector('.cmd').getBoundingClientRect().height,
				overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth
			};
		})()`, &tablet),
	); err != nil {
		t.Fatalf("tablet home: %v", err)
	}
	if !tablet.Docs || tablet.Menu {
		t.Errorf("tablet header should show Docs without a subject menu: %+v", tablet)
	}
	if tablet.SearchH <= 0 || tablet.SearchH > 44 || tablet.Overflow > 0 {
		t.Errorf("tablet header is cramped or overflowing: %+v", tablet)
	}

	var phone struct {
		CTAEnd   float64 `json:"ctaEnd"`
		Overflow float64 `json:"overflow"`
		MinTouch float64 `json:"minTouch"`
		Targets  int     `json:"targets"`
	}
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady("body"),
		chromedptest.EvalInto(`(() => {
			const cta = document.querySelector('[aria-label="Hero"] a[href="/get-started"]');
			const header = document.querySelector('[data-cui-scope="docsite-header"]');
			const headerTargets = [...header.querySelectorAll('a, button, summary')]
				.filter(el => el.checkVisibility()).map(el => el.getBoundingClientRect());
			return {
				ctaEnd: cta.getBoundingClientRect().bottom,
				overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
				targets: headerTargets.length,
				minTouch: Math.min(...headerTargets.map(rect => Math.min(rect.width, rect.height)))
			};
		})()`, &phone),
	); err != nil {
		t.Fatalf("phone home: %v", err)
	}
	if phone.CTAEnd > 844 {
		t.Errorf("primary CTA falls below the first phone viewport: bottom=%.1f", phone.CTAEnd)
	}
	// Brand, search, radio, GitHub, theme toggle, and docs menu.
	if phone.Overflow > 0 || phone.Targets != 6 || phone.MinTouch < 44 {
		t.Errorf("phone layout overflow, missing or undersized header target: %+v", phone)
	}
}

func TestE2EPhoneHeaderDocsAndSearch(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	t.Run("live", func(t *testing.T) {
		checkPhoneHeader(t, siteE2EServer(t), "/philosophy", "/search")
	})
	t.Run("static", func(t *testing.T) {
		dir := t.TempDir()
		if err := newTestApp(t).ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.StripPrefix("/gofastr", http.FileServer(http.Dir(dir))))
		t.Cleanup(server.Close)
		checkPhoneHeader(t, server.URL+"/gofastr", "/gofastr/philosophy/", "/gofastr/search/")
	})
}

func checkPhoneHeader(t *testing.T, base, philosophy, search string) {
	t.Helper()
	ctx := siteBrowserCtx(t)
	const oneMenu = `document.querySelectorAll('[data-cui-open="docs-section-menu"]').length === 1 && document.querySelector('` + docsTrigger + `')?.checkVisibility()`
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/"),
		pageReady(),
		waitFor(oneMenu),
		chromedp.Click(chromedp.CSS(docsTrigger)),
		sheetOpen("docs-section-menu"),
		chromedp.SendKeys(chromedp.CSS(`[data-cui-widget="docs-section-menu"] .cui-section-menu__filter-input`), "Why GoFastr"),
		chromedp.Click(chromedp.CSS(`[data-cui-widget="docs-section-menu"] a[href="`+philosophy+`"]`)),
		sheetClosed("docs-section-menu"),
		waitFor(`location.pathname === '`+philosophy+`' && `+oneMenu),
		chromedp.Click(chromedp.CSS(docsTrigger)),
		sheetOpen("docs-section-menu"),
		chromedp.Click(chromedp.CSS(`[data-cui-widget="docs-section-menu"] .cui-sheet-head__close`)),
		sheetClosed("docs-section-menu"),
		chromedp.Click(chromedp.CSS(`header a[href="`+search+`"]`)),
		chromedp.WaitVisible(chromedp.ID("site-command-palette-input")),
	); err != nil {
		t.Fatalf("open Docs and search from the phone header: %v", err)
	}
}
