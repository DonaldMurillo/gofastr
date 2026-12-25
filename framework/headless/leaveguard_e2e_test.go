package headless

// Leave guard e2e (admin rebuild P0, worker C): a form marked
// data-hui-leave-guard becomes dirty on input/change and clean again
// after a successful submit or a reset. While dirty, link navigation
// (through gofastr:beforenavigate), closing an intercept layer (Esc,
// Back), a reload (beforeunload) and the browser's own Back all ask
// first. These fixtures carry no kit dialog template, so the ask is the
// window.confirm fallback; leaveguard_dialog_e2e_test.go covers the
// kit's dialog.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/chromedp"
)

// leaveGuardStub installs a counting window.confirm whose return value
// is window.__confirmRet, and returns the asked messages.
const leaveGuardStub = `window.__confirms = window.__confirms || [];
window.confirm = function (msg) { window.__confirms.push(String(msg)); return !!window.__confirmRet; };`

// These scenarios exercise an armed guard. Layer HTML can arrive before
// its marker-loaded module, so await both before sending the edit.
func leaveGuardEdit(selector, value string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Poll[chromedp.Void](fmt.Sprintf(`!!document.querySelector(%q) && typeof window.__gofastr?._leaveGuard?.ok === 'function'`, selector), chromedp.WithPollingTimeout(4*time.Second)),
		chromedp.SetValue(chromedp.ID(selector), value),
	)
}

// leaveGuardRoutes lets the router intercept the away link, so
// gofastr:beforenavigate fires for it; /rec/:id declares an intercept
// for the layer tests.
const leaveGuardRoutes = `[{"path":"/"},{"path":"/away"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]`

func leaveGuardBody(form string) string {
	return `<script type="application/json" id="gofastr-routes">` + leaveGuardRoutes + `</script>` +
		form + `<a id="go" href="/away">away</a>`
}

// TestLeaveGuardDirtyLinkAsksAndStays: typing into a guarded form arms
// the guard; the away link asks and, declined, the URL stays; a reset
// cleans the form and the same link navigates with no further ask.
func TestLeaveGuardDirtyLinkAsksAndStays(t *testing.T) {
	t.Parallel()
	body := leaveGuardBody(`<form id="gf" data-hui-leave-guard data-hui-leave-guard-message="Custom guard words">
		<input id="gf-name" name="name"><input id="gf-reset" type="reset"></form>`)
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	var path string
	var confirms string
	var lenAfterReset int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`JSON.stringify(window.__confirms)`, &confirms),
		chromedp.Click(chromedp.ID(`gf-reset`)),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`window.__confirms.length`, &lenAfterReset),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if path != "/away" {
		t.Errorf("declined guard must keep the URL, reset + accepted must navigate; at %q", path)
	}
	if confirms != `["Custom guard words"]` {
		t.Errorf("confirm messages = %s, want exactly the form's own message once", confirms)
	}
	if lenAfterReset != 1 {
		t.Errorf("a clean form must navigate with no new ask (1 earlier ask), got %d", lenAfterReset)
	}
}

// TestLeaveGuardSubmitClearsFailedRPCRedirties: a successful RPC submit
// cleans the form (the save IS the change), a refused one puts it back
// dirty — the 422 means the words never reached the server.
func TestLeaveGuardSubmitClearsFailedRPCRedirties(t *testing.T) {
	t.Parallel()
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"}]</script>` +
		`<form id="gf" data-hui-leave-guard data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST">` +
		`<input id="gf-name" name="name"><button id="gf-save" type="submit">Save</button></form>` +
		`<form id="bf" data-hui-leave-guard data-cui-rpc="/__hui/fail" data-cui-rpc-method="POST">` +
		`<input id="bf-name" name="name"><button id="bf-save" type="submit">Save</button></form>` +
		`<a id="go" href="/away">away</a>`
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	var asks int
	var path string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		// The refused save: still dirty afterwards, the away link asks.
		chromedp.SetValue(chromedp.ID(`bf-name`), "typed"),
		chromedp.Click(chromedp.ID(`bf-save`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
		// The accepted save: clean, the away link goes without asking.
		// (bf stays dirty from its refusal, so it is reset out of the
		// way first — its ask is phase 1's assertion, not phase 2's.)
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bf').reset()`),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Click(chromedp.ID(`gf-save`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("after a refused 422 save the form must still be dirty (1 ask), got %d", asks)
	}
	if path != "/away" {
		t.Errorf("a successful save must clean the form and let the link navigate, at %q", path)
	}
}

// TestLeaveGuardReflectsDirty: the dirty state shows as data-hui-dirty
// on the form and on a control outside it that names it by form=, so a
// header Save can look idle until there is something to save; a save
// clears both.
func TestLeaveGuardReflectsDirty(t *testing.T) {
	t.Parallel()
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>` +
		`<button id="out-save" type="submit" form="gf">Save</button>` +
		`<form id="gf" data-hui-leave-guard data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST">` +
		`<input id="gf-name" name="name"></form>`
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	const probe = `['gf','out-save'].map(id => document.getElementById(id).hasAttribute('data-hui-dirty')).join()`
	var clean, typed, saved string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(probe, &clean),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(probe, &typed),
		chromedp.Click(chromedp.ID(`out-save`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(probe, &saved),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if clean != "false,false" {
		t.Errorf("a clean form reads dirty: %s", clean)
	}
	if typed != "true,true" {
		t.Errorf("an edit is not reflected on the form and its outside Save: %s", typed)
	}
	if saved != "false,false" {
		t.Errorf("a save leaves the dirty mark: %s", saved)
	}
}

// TestLeaveGuardBeforeunloadFollowsDirty: while any guarded form is
// dirty, a beforeunload is cancelled (the browser's own reload prompt);
// clean, it is not.
func TestLeaveGuardBeforeunloadFollowsDirty(t *testing.T) {
	t.Parallel()
	body := leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`)
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	var cleanPrevented, dirtyPrevented, recleanedPrevented string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`(function(){var e=new Event('beforeunload',{cancelable:true});window.dispatchEvent(e);return String(e.defaultPrevented);})()`, &cleanPrevented),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedptest.EvalInto(`(function(){var e=new Event('beforeunload',{cancelable:true});window.dispatchEvent(e);return String(e.defaultPrevented);})()`, &dirtyPrevented),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf').reset()`),
		chromedptest.EvalInto(`(function(){var e=new Event('beforeunload',{cancelable:true});window.dispatchEvent(e);return String(e.defaultPrevented);})()`, &recleanedPrevented),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if cleanPrevented != "false" {
		t.Error("a clean page must not cancel beforeunload")
	}
	if dirtyPrevented != "true" {
		t.Error("a dirty guarded form must cancel beforeunload (the browser reload prompt)")
	}
	if recleanedPrevented != "false" {
		t.Error("a reset form must release beforeunload")
	}
}

// leaveGuardLayerServer adds the intercepted /rec/1 overlay to the
// behavior server: the overlay carries a guarded form, so closing the
// layer with edits in flight has to ask first.
func leaveGuardLayerServer(t *testing.T, extra ...string) *behaviorServer {
	t.Helper()
	body := `<script type="application/json" id="gofastr-routes">` + leaveGuardRoutes + `</script>` +
		`<a id="open" href="/rec/1">open</a>`
	for _, x := range extra {
		body += x
	}
	b := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Intercept") == "" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprint(w, `<!doctype html><html><head><title>rec</title></head><body><main>plain record</main></body></html>`)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<div id="rec-layer"><form id="gf" data-hui-leave-guard>`+
				`<input id="gf-name" name="name"></form>`+
				`<button id="layer-close" type="button" data-cui-intercept-close>Close</button></div>`)
		})
	})
	return b
}

// TestLeaveGuardInterceptCloseAsksFirst: Esc and the close control ask
// while the layer's form is dirty; declined, the layer stays; accepted,
// it closes through the same history path as ever.
func TestLeaveGuardInterceptCloseAsksFirst(t *testing.T) {
	t.Parallel()
	b := leaveGuardLayerServer(t)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	var url string
	var asks int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		// Esc, declined: the layer stays.
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + ':' + (document.getElementById('cui-intercept') ? 'open' : 'closed')`, &url),
		// The close control, accepted: the layer closes.
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`),
		chromedp.Click(chromedp.ID(`layer-close`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + ':' + (document.getElementById('cui-intercept') ? 'open' : 'closed')`, &url),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if url != "/:closed" {
		t.Errorf("declined Esc must keep the layer open at /rec/1, accepted close must land on / closed; at %q", url)
	}
	if asks != 2 {
		t.Errorf("want one ask for Esc and one for the close control, got %d", asks)
	}
}

// TestLeaveGuardBackDeclineRepairsHistory: Back cannot be cancelled, so
// a declined guard re-pushes the layer's entry — the URL, the layer and
// history.length all come back to where they were.
func TestLeaveGuardBackDeclineRepairsHistory(t *testing.T) {
	t.Parallel()
	b := leaveGuardLayerServer(t)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	var url string
	var lenBefore, lenAfter int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + ':' + (document.getElementById('cui-intercept') ? 'open' : 'closed')`, &url),
		chromedptest.EvalInto(`history.length`, &lenAfter),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if url != "/rec/1:open" {
		t.Errorf("a declined Back must leave the layer open at /rec/1, at %q", url)
	}
	if lenAfter != lenBefore {
		t.Errorf("a declined Back must restore history.length (before %d, after %d)", lenBefore, lenAfter)
	}
}

// TestLeaveGuardQueryChangeInPaneAsks: a pane query change replaces the
// pane's content, so a dirty guarded form in it asks before the pane
// moves on — the click path guards through gofastr:beforenavigate.
func TestLeaveGuardQueryChangeInPaneAsks(t *testing.T) {
	t.Parallel()
	body := `<script type="application/json" id="gofastr-routes">` +
		`[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]</script>` +
		`<a id="open" href="/rec/1">open</a>`
	b := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Intercept") != "" {
				w.Header().Set("X-Gofastr-Overlay", "drawer")
			}
			if r.URL.RawQuery == "sort=name" {
				fmt.Fprint(w, `<div id="rec-sorted">sorted</div>`)
				return
			}
			fmt.Fprint(w, `<div id="rec-layer"><form id="gf" data-hui-leave-guard>`+
				`<input id="gf-name" name="name"></form>`+
				`<a id="sort" href="/rec/1?sort=name">sort</a></div>`)
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	var content string
	var asks int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Click(chromedp.ID(`sort`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`(document.getElementById('rec-sorted') ? 'sorted' : 'kept')`, &content),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("a dirty pane's query change must ask once, got %d", asks)
	}
	if content != "kept" {
		t.Errorf("a declined query change must keep the pane's content, got %q", content)
	}
}

// leaveGuardStackServer serves /rec/1 as a layer holding a guarded form,
// a link to the related /rel/1 (an intercept from /rec/:id, so it stacks
// over the record) and a query link on the record's own URL.
func leaveGuardStackServer(t *testing.T, page string) *behaviorServer {
	t.Helper()
	body := `<script type="application/json" id="gofastr-routes">` +
		`[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}},` +
		`{"path":"/rel/:id","intercept":{"from":"/rec/:id","as":"drawer"}}]</script>` +
		page + `<a id="open" href="/rec/1">open</a>`
	return startBehaviorServer(t, body, func(mux *http.ServeMux) {
		layer := func(html string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				if r.Header.Get("X-Gofastr-Intercept") != "" {
					w.Header().Set("X-Gofastr-Overlay", "drawer")
				}
				fmt.Fprint(w, html)
			}
		}
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery == "tab=history" {
				layer(`<div id="rec-history">history</div>`)(w, r)
				return
			}
			layer(`<div id="rec-layer"><form id="gf" data-hui-leave-guard>`+
				`<input id="gf-name" name="name"></form>`+
				`<a id="rel" href="/rel/1">related</a>`+
				`<a id="tab" href="/rec/1?tab=history">history</a></div>`)(w, r)
		})
		mux.HandleFunc("/rel/1", layer(`<div id="rel-layer">related</div>`))
	})
}

// TestLeaveGuardStackOpenKeepsEdits: opening a related record over a
// dirty one discards nothing (the lower layer keeps its DOM), so it
// opens without asking and the edit is still there underneath.
func TestLeaveGuardStackOpenKeepsEdits(t *testing.T) {
	t.Parallel()
	b := leaveGuardStackServer(t, "")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)),
	); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('gf-name')`) {
		t.Fatal("the record layer never mounted")
	}
	if err := chromedp.Do(ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Click(chromedp.ID(`rel`)),
	); err != nil {
		t.Fatalf("stack: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('rel-layer')`) {
		t.Fatal("the related layer never mounted over the dirty record")
	}
	var asks int
	var note string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
	); err != nil {
		t.Fatalf("read: %v", err)
	}
	if asks != 0 {
		t.Errorf("a stacked open discards nothing and must not ask, got %d asks", asks)
	}
	if note != "edited" {
		t.Errorf("the record under the stack lost its edit: %q", note)
	}
}

// TestLeaveGuardPaneQueryIgnoresPageDirt: a query move re-renders only
// the top pane, so dirt on the page under the stack does not ask.
func TestLeaveGuardPaneQueryIgnoresPageDirt(t *testing.T) {
	t.Parallel()
	b := leaveGuardStackServer(t, `<form id="pf" data-hui-leave-guard><input id="pf-name" name="name"></form>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#pf-name`, "edited"),
		chromedp.Click(chromedp.ID(`open`)),
	); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('tab')`) {
		t.Fatal("the record layer never mounted over the dirty page")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`tab`))); err != nil {
		t.Fatalf("tab: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('rec-history')`) {
		t.Fatal("the clean pane's query move never re-rendered it")
	}
	var asks int
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__confirms.length`, &asks)); err != nil {
		t.Fatalf("read: %v", err)
	}
	if asks != 0 {
		t.Errorf("dirt on the page under the stack must not ask for a pane query move, got %d asks", asks)
	}
}

// TestLeaveGuardPageBackAsks: Back from a page whose guarded form is
// dirty asks first; declined, the URL and the edit stay, and the page
// is not reloaded.
func TestLeaveGuardPageBackAsks(t *testing.T) {
	t.Parallel()
	body := leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`)
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__navs = 0; window.addEventListener("gofastr:navigate", function () { window.__navs++; })`),
		chromedp.Click(chromedp.ID(`go`)),
	); err != nil {
		t.Fatalf("go: %v", err)
	}
	if !pollTrue(ctx, `window.__navs > 0 && location.pathname === '/away'`) {
		t.Fatal("the clean page never navigated to /away")
	}
	var path, note string
	var asks int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("Back from a dirty page must ask once, got %d", asks)
	}
	if path != "/away" || note != "typed" {
		t.Errorf("a declined Back must keep the page and its edit: at %q, note %q", path, note)
	}
}

// TestLeaveGuardStackBackPastPageAsks: a history move from an open
// stack to a page other than the one under it replaces that page too,
// so dirt on the page under the stack asks; declined, the stack stays.
func TestLeaveGuardStackBackPastPageAsks(t *testing.T) {
	t.Parallel()
	body := `<script type="application/json" id="gofastr-routes">` +
		`[{"path":"/"},{"path":"/away"},{"path":"/rec/:id","intercept":{"from":"/away","as":"drawer"}}]</script>` +
		`<form id="pf" data-hui-leave-guard><input id="pf-name" name="name"></form>` +
		`<a id="go" href="/away">away</a><a id="open" href="/rec/1">open</a>`
	b := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Intercept") != "" {
				w.Header().Set("X-Gofastr-Overlay", "drawer")
			}
			fmt.Fprint(w, `<div id="rec-layer">record</div>`)
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__navs = 0; window.addEventListener("gofastr:navigate", function () { window.__navs++; })`),
		chromedp.Click(chromedp.ID(`go`)),
	); err != nil {
		t.Fatalf("go: %v", err)
	}
	if !pollTrue(ctx, `window.__navs > 0 && location.pathname === '/away'`) {
		t.Fatal("the clean page never navigated to /away")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#pf-name`, "typed"),
		chromedp.Click(chromedp.ID(`open`)),
	); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('rec-layer')`) {
		t.Fatal("the record layer never mounted")
	}
	var url string
	var asks int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + ':' + (document.getElementById('cui-intercept') ? 'open' : 'closed')`, &url),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("leaving the page under a stack with a dirty form must ask once, got %d", asks)
	}
	if url != "/rec/1:open" {
		t.Errorf("a declined move must keep the stack, at %q", url)
	}
}

// unloadPrevented dispatches a synthetic beforeunload and reports
// whether the guard cancelled it (the browser's reload prompt).
const unloadPrevented = `(function(){var e=new Event('beforeunload',{cancelable:true});window.dispatchEvent(e);return String(e.defaultPrevented);})()`

// TestLeaveGuardConfirmCancelKeepsDirty: a submit the user cancels at
// its data-cui-confirm prompt commits nothing, so the form stays dirty.
func TestLeaveGuardConfirmCancelKeepsDirty(t *testing.T) {
	t.Parallel()
	body := leaveGuardBody(`<form id="gf" data-hui-leave-guard data-cui-confirm="Save it?" data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST">` +
		`<input id="gf-name" name="name"><button id="gf-save" type="submit">Save</button></form>`)
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	var prevented, confirms string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Click(chromedp.ID(`gf-save`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__confirms)`, &confirms),
		chromedptest.EvalInto(unloadPrevented, &prevented),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if confirms != `["Save it?"]` {
		t.Fatalf("the save never reached its confirm prompt: %s", confirms)
	}
	if prevented != "true" {
		t.Error("a submit cancelled at its confirm prompt must leave the form dirty")
	}
}

// TestLeaveGuardClosedLayerReleasesUnload: once a dirty layer closes
// (the user accepted the loss), a reload no longer prompts.
func TestLeaveGuardClosedLayerReleasesUnload(t *testing.T) {
	t.Parallel()
	b := leaveGuardLayerServer(t)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	var dirty, closed string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`),
		chromedp.Click(chromedp.ID(`open`)),
	); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('gf-name')`) {
		t.Fatal("the record layer never mounted")
	}
	if err := chromedp.Do(ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(unloadPrevented, &dirty),
		chromedp.Click(chromedp.ID(`layer-close`)),
	); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !pollTrue(ctx, `!document.getElementById('cui-intercept') && location.pathname === '/'`) {
		t.Fatal("the accepted close never closed the layer")
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(unloadPrevented, &closed)); err != nil {
		t.Fatalf("read: %v", err)
	}
	if dirty != "true" {
		t.Fatal("the dirty layer never armed beforeunload")
	}
	if closed != "false" {
		t.Error("a closed layer's form is gone; a reload must not prompt for it")
	}
}

// TestLeaveGuardBackAfterPushURLAsks: a URL the router pushed without a
// navigation (an RPC's X-Gofastr-Push-State) is the page Back leaves,
// so Back from it with a dirty form asks.
func TestLeaveGuardBackAfterPushURLAsks(t *testing.T) {
	t.Parallel()
	body := leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`)
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	var path, note string
	var asks int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/?tab=2')`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &path),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("Back from a pushed URL with a dirty form must ask once, got %d", asks)
	}
	if path != "/?tab=2" || note != "typed" {
		t.Errorf("a declined Back must keep the page and its edit: at %q, note %q", path, note)
	}
}

// TestLeaveGuardDeclinedBackKeepsForward: a declined Back on a page
// returns to the entry it left instead of pushing a copy of it, so the
// entries ahead survive and Forward still reaches them.
func TestLeaveGuardDeclinedBackKeepsForward(t *testing.T) {
	t.Parallel()
	body := leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`)
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	var lenBefore, lenAfter, asks int
	var path string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/?tab=2')`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/?tab=3')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &path),
		chromedptest.EvalInto(`history.length`, &lenAfter),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 || path != "/?tab=2" {
		t.Fatalf("a declined Back must ask once and stay: %d asks, at %q", asks, path)
	}
	if lenAfter != lenBefore {
		t.Errorf("a declined Back must leave history.length alone (before %d, after %d)", lenBefore, lenAfter)
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__confirmRet = true; history.forward()`),
	); err != nil {
		t.Fatalf("forward: %v", err)
	}
	if !pollTrue(ctx, `location.search === '?tab=3'`) {
		t.Error("after a declined Back, Forward must still reach the entry ahead")
	}
}

// TestLeaveGuardDeclinedForwardKeepsHistory: Forward onto a pane state
// that would replace a dirty form asks; declined, the move is undone
// without adding or dropping a history entry.
func TestLeaveGuardDeclinedForwardKeepsHistory(t *testing.T) {
	t.Parallel()
	b := leaveGuardStackServer(t, "")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)),
	); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('tab')`) {
		t.Fatal("the record layer never mounted")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`tab`))); err != nil {
		t.Fatalf("tab: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('rec-history')`) {
		t.Fatal("the tab never re-rendered the pane")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`history.back()`)); err != nil {
		t.Fatalf("back: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('gf-name') && location.search === ''`) {
		t.Fatal("Back never re-rendered the record in the pane")
	}
	var lenBefore, lenAfter, asks int
	var url, note string
	if err := chromedp.Do(ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Sleep(900*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &url),
		chromedptest.EvalInto(`history.length`, &lenAfter),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("Forward over a dirty pane must ask once, got %d", asks)
	}
	if url != "/rec/1" || note != "edited" {
		t.Errorf("a declined Forward must keep the pane and its edit: at %q, note %q", url, note)
	}
	if lenAfter != lenBefore {
		t.Errorf("a declined Forward must leave history.length alone (before %d, after %d)", lenBefore, lenAfter)
	}
}

// TestLeaveGuardDeclinedBackTwoKeepsStack: Back two entries, past the
// whole stack, with a dirty lower layer asks; declined, the stack and
// every history entry stay, and Back still walks the stack afterwards.
func TestLeaveGuardDeclinedBackTwoKeepsStack(t *testing.T) {
	t.Parallel()
	b := leaveGuardStackServer(t, "")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules.intercept)`) {
		t.Fatal("the intercept route never loaded the intercept module")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)),
	); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('gf-name')`) {
		t.Fatal("the record layer never mounted")
	}
	if err := chromedp.Do(ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Click(chromedp.ID(`rel`)),
	); err != nil {
		t.Fatalf("stack: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('rel-layer')`) {
		t.Fatal("the related layer never mounted")
	}
	var lenBefore, lenAfter, asks, layers int
	var url string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`),
		chromedp.Sleep(900*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &url),
		chromedptest.EvalInto(`history.length`, &lenAfter),
		chromedptest.EvalInto(`document.querySelectorAll('#cui-intercept > *').length`, &layers),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asks != 1 {
		t.Errorf("Back past a dirty stack must ask once, got %d", asks)
	}
	if url != "/rel/1" || layers != 2 {
		t.Errorf("a declined Back must keep both layers: at %q with %d layers", url, layers)
	}
	if lenAfter != lenBefore {
		t.Errorf("a declined Back must leave history.length alone (before %d, after %d)", lenBefore, lenAfter)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`history.back()`)); err != nil {
		t.Fatalf("back: %v", err)
	}
	if !pollTrue(ctx, `location.pathname === '/rec/1' && document.querySelectorAll('#cui-intercept > *').length === 1`) {
		t.Error("after the declined move, Back must close just the related layer")
	}
}

func TestLeaveGuardUsesRuntimePhrase(t *testing.T) {
	t.Parallel()
	cat := i18n.NewMapCatalog()
	cat.Set("es", "headless.leave_guard", i18n.Message{Text: "Cambios sin guardar."})
	reader := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	body := `<script type="application/json" id="gofastr-strings">` + string(runtime.StringsJSON(reader)) + `</script>` +
		leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`)
	ctx := behaviorPage(t, startBehaviorServer(t, body))
	var got string
	if err := chromedp.Do(ctx,
		leaveGuardEdit(`#gf-name`, "changed"),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__gofastr._leaveGuard.ok(document); window.__asked = window.__confirms[0];`),
		chromedptest.EvalInto(`window.__asked`, &got),
	); err != nil {
		t.Fatal(err)
	}
	if got != "Cambios sin guardar." {
		t.Fatalf("question = %q, want translated fallback", got)
	}
}

func TestLeaveDialogUsesRuntimePhrase(t *testing.T) {
	t.Parallel()
	body := `<script type="application/json" id="gofastr-strings">{"headless.leave_guard":"Cambios sin guardar."}</script>` +
		leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`) + leaveDialogTemplate
	ctx := behaviorPage(t, startBehaviorServer(t, body))
	if err := chromedp.Do(ctx, leaveGuardEdit(`#gf-name`, "changed"), chromedp.Click(chromedp.ID(`go`))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('body > dialog[open] [data-cui-confirm-part="message"]')?.textContent === 'Cambios sin guardar.'`) {
		t.Fatal("dialog did not ask translated fallback")
	}
}
