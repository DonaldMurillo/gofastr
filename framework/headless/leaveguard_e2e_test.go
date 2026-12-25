package headless

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	leaveGuardStub   = `window.__confirms = window.__confirms || []; window.confirm = function (msg) { window.__confirms.push(String(msg)); return !!window.__confirmRet; };`
	leaveGuardYes    = `window.__confirms = []; window.confirm = function (m) { window.__confirms.push(String(m)); return true; };`
	leaveGuardRoutes = `[{"path":"/"},{"path":"/away"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]`
	unloadPrevented  = `(function(){var e=new Event('beforeunload',{cancelable:true});window.dispatchEvent(e);return String(e.defaultPrevented);})()`
	layerStateExpr   = `location.pathname + ':' + (document.getElementById('cui-intercept') ? 'open' : 'closed')`
	leaveNavCount    = `window.__navs = 0; window.addEventListener('gofastr:navigate', function () { window.__navs++; })`
	leaveDialogForm  = `<form id="gf" data-hui-leave-guard data-hui-leave-guard-message="Your edits will be lost."` +
		` data-hui-leave-guard-title="Discard changes?" data-hui-leave-guard-accept="Discard" data-hui-leave-guard-cancel="Keep writing">` +
		`<input id="gf-name" name="name"></form>`
	leaveDialogTemplate = `<template data-cui-confirm-dialog><dialog>` +
		`<h2 data-cui-confirm-part="title">Are you sure?</h2><p data-cui-confirm-part="message"></p>` +
		`<button type="button" data-cui-confirm-part="cancel">Cancel</button>` +
		`<button type="button" data-cui-confirm-part="accept">Confirm</button>` +
		`<button type="button" data-cui-confirm-part="accept-danger">Confirm</button></dialog></template>`
	leaveDialogState = `(() => { const d = document.querySelector('body > dialog'); if (!d || !d.open) return 'closed'; const p = (n) => d.querySelector('[data-cui-confirm-part="' + n + '"]'); return [p('title').textContent, p('message').textContent, p('accept') ? 'plain' : p('accept-danger').textContent].join('|'); })()`
	carryPage        = `<form id="save" action="/save" method="POST" data-cui-spa data-hui-leave-guard><input id="save-name" name="name"><button id="go" type="submit">Save</button></form>` +
		`<details><summary>More</summary><form id="other" action="/other" method="POST" data-cui-spa data-hui-leave-guard data-hui-carry>` +
		`<input type="hidden" name="was" value="new" data-hui-carry><input type="hidden" name="return" value="new" data-hui-carry="new"><input type="hidden" name="id" value="7">` +
		`<textarea id="words" name="words"></textarea><select id="pick" name="pick"><option>a</option><option>b</option></select><input type="checkbox" id="box" name="box" value="1">%FILE%</form></details>`
	carryType = `for (const [id, v] of [['words', 'half written'], ['pick', 'b'], ['box', true], ['save-name', 'x']]) { const e = document.getElementById(id); typeof v === 'boolean' ? e.checked = v : e.value = v; e.dispatchEvent(new Event('input', {bubbles: true})); } document.querySelector('[name=was]').value = 'old'; document.querySelector('[name=return]').value = 'old';`
	carryNow  = `window.__gofastr._carry({url: location.href, text: async () => '<form data-hui-leave-guard>'})`
	saveForm  = `<form action="/save" method="POST" data-cui-spa><button id="go" type="submit">Save</button></form>`
	noteWords = `<textarea class="words" name="words"></textarea>`
)

func leaveGuardEdit(selector, value string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Poll[chromedp.Void](fmt.Sprintf(`!!document.querySelector(%q) && typeof window.__gofastr?._leaveGuard?.ok === 'function'`, selector), chromedp.WithPollingTimeout(4*time.Second)),
		chromedp.SetValue(chromedp.ID(selector), value),
	)
}

func leaveGuardBody(form string) string {
	return `<script type="application/json" id="gofastr-routes">` + leaveGuardRoutes + `</script>` + form + `<a id="go" href="/away">away</a>`
}

func leaveDialogClick(part string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`document.querySelector('body > dialog [data-cui-confirm-part="` + part + `"]').click()`)
}

func drawerLayer(html string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Intercept") != "" {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
		}
		fmt.Fprint(w, html)
	}
}

func openLeaveGuardLayer(t *testing.T, extra ...string) context.Context {
	t.Helper()
	body := `<script type="application/json" id="gofastr-routes">` + leaveGuardRoutes + `</script><a id="open" href="/rec/1">open</a>` + strings.Join(extra, "")
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Intercept") == "" {
				fmt.Fprint(w, `<!doctype html><html><head><title>rec</title></head><body><main>plain record</main></body></html>`)
				return
			}
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<div id="rec-layer"><form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form><button id="layer-close" type="button" data-cui-intercept-close>Close</button></div>`)
		})
	}, "intercept")
	return ctx
}

func openLeaveGuardStack(t *testing.T, page string) context.Context {
	t.Helper()
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}},{"path":"/rel/:id","intercept":{"from":"/rec/:id","as":"drawer"}}]</script>` + page + `<a id="open" href="/rec/1">open</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery == "tab=history" {
				drawerLayer(`<div id="rec-history">history</div>`)(w, r)
				return
			}
			drawerLayer(`<div id="rec-layer"><form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form><a id="rel" href="/rel/1">related</a><a id="tab" href="/rec/1?tab=history">history</a></div>`)(w, r)
		})
		mux.HandleFunc("/rel/1", drawerLayer(`<div id="rel-layer">related</div>`))
	}, "intercept")
	return ctx
}

func TestLeaveGuardDirtyLinkAsksAndStays(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard data-hui-leave-guard-message="Custom guard words"><input id="gf-name" name="name"><input id="gf-reset" type="reset"></form>`), "headless-leaveguard")
	var path, confirms string
	var lenAfterReset int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`JSON.stringify(window.__confirms)`, &confirms),
		chromedp.Click(chromedp.ID(`gf-reset`)),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`),
		chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`window.__confirms.length`, &lenAfterReset),
	)
	if path != "/away" || confirms != `["Custom guard words"]` || lenAfterReset != 1 {
		t.Fatalf("path=%q confirms=%s lenAfterReset=%d", path, confirms, lenAfterReset)
	}
}

func TestLeaveGuardSubmitClearsFailedRPCRedirties(t *testing.T) {
	body := awayRoutes +
		`<form id="gf" data-hui-leave-guard data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST"><input id="gf-name" name="name"><button id="gf-save" type="submit">Save</button></form>` +
		`<form id="bf" data-hui-leave-guard data-cui-rpc="/__hui/fail" data-cui-rpc-method="POST"><input id="bf-name" name="name"><button id="bf-save" type="submit">Save</button></form><a id="go" href="/away">away</a>`
	ctx := openBehavior(t, body, "headless-leaveguard")
	var asks int
	var path string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.SetValue(chromedp.ID(`bf-name`), "typed"), chromedp.Click(chromedp.ID(`bf-save`)), chromedp.Sleep(400*time.Millisecond),
		chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bf').reset()`),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"), chromedp.Click(chromedp.ID(`gf-save`)), chromedp.Sleep(400*time.Millisecond),
		chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
	)
	if asks != 1 || path != "/away" {
		t.Fatalf("asks=%d path=%q, want 1 /away", asks, path)
	}
}

func TestLeaveGuardReflectsDirty(t *testing.T) {
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>` +
		`<button id="out-save" type="submit" form="gf">Save</button>` +
		`<form id="gf" data-hui-leave-guard data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST"><input id="gf-name" name="name"></form>`
	ctx := openBehavior(t, body, "headless-leaveguard")
	const probe = `['gf','out-save'].map(id => document.getElementById(id).hasAttribute('data-hui-dirty')).join()`
	var clean, typed, saved string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(probe, &clean),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(probe, &typed),
		chromedp.Click(chromedp.ID(`out-save`)), chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(probe, &saved),
	)
	if clean != "false,false" || typed != "true,true" || saved != "false,false" {
		t.Fatalf("dirty states = %s / %s / %s", clean, typed, saved)
	}
}

func TestLeaveGuardBeforeunloadFollowsDirty(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`), "headless-leaveguard")
	var clean, dirty, reset string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(unloadPrevented, &clean),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedptest.EvalInto(unloadPrevented, &dirty),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf').reset()`),
		chromedptest.EvalInto(unloadPrevented, &reset),
	)
	if clean != "false" || dirty != "true" || reset != "false" {
		t.Fatalf("beforeunload = %s / %s / %s", clean, dirty, reset)
	}
}

func TestLeaveGuardInterceptCloseAsksFirst(t *testing.T) {
	ctx := openLeaveGuardLayer(t)
	var url string
	var asks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(layerStateExpr, &url),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`),
		chromedp.Click(chromedp.ID(`layer-close`)), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(layerStateExpr, &url),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if url != "/:closed" || asks != 2 {
		t.Fatalf("url=%q asks=%d, want /:closed and 2", url, asks)
	}
}

func TestLeaveGuardBackDeclineRepairsHistory(t *testing.T) {
	ctx := openLeaveGuardLayer(t)
	var url string
	var lenBefore, lenAfter int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(layerStateExpr, &url),
		chromedptest.EvalInto(`history.length`, &lenAfter),
	)
	if url != "/rec/1:open" || lenAfter != lenBefore {
		t.Fatalf("url=%q len=%d->%d", url, lenBefore, lenAfter)
	}
}

func TestLeaveGuardQueryChangeInPaneAsks(t *testing.T) {
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]</script><a id="open" href="/rec/1">open</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery == "sort=name" {
				drawerLayer(`<div id="rec-sorted">sorted</div>`)(w, r)
				return
			}
			drawerLayer(`<div id="rec-layer"><form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form><a id="sort" href="/rec/1?sort=name">sort</a></div>`)(w, r)
		})
	}, "intercept")
	var content string
	var asks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Click(chromedp.ID(`sort`)), chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('rec-sorted') ? 'sorted' : 'kept'`, &content),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || content != "kept" {
		t.Fatalf("asks=%d content=%q, want 1 kept", asks, content)
	}
}

func TestLeaveGuardStackOpenKeepsEdits(t *testing.T) {
	ctx := openLeaveGuardStack(t, "")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('gf-name')`, "record layer never mounted")
	chromedptest.MustDo(t, ctx, leaveGuardEdit(`#gf-name`, "edited"), chromedp.Click(chromedp.ID(`rel`)))
	mustPoll(t, ctx, `!!document.getElementById('rel-layer')`, "related layer never mounted")
	if asks, note := evalInt(t, ctx, `window.__confirms.length`), evalString(t, ctx, `document.getElementById('gf-name').value`); asks != 0 || note != "edited" {
		t.Fatalf("asks=%d note=%q, want 0 edited", asks, note)
	}
}

func TestLeaveGuardPaneQueryIgnoresPageDirt(t *testing.T) {
	ctx := openLeaveGuardStack(t, `<form id="pf" data-hui-leave-guard><input id="pf-name" name="name"></form>`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`), leaveGuardEdit(`#pf-name`, "edited"), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('tab')`, "record layer never mounted")
	mustClick(t, ctx, `#tab`)
	mustPoll(t, ctx, `!!document.getElementById('rec-history')`, "pane query never re-rendered")
	if asks := evalInt(t, ctx, `window.__confirms.length`); asks != 0 {
		t.Errorf("page dirt asked %d times for pane query", asks)
	}
}

func TestLeaveGuardPageBackAsks(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`), "headless-leaveguard")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveNavCount), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `window.__navs > 0 && location.pathname === '/away'`, "clean page never navigated")
	var path, note string
	var asks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || path != "/away" || note != "typed" {
		t.Fatalf("asks=%d path=%q note=%q", asks, path, note)
	}
}

func TestLeaveGuardStackBackPastPageAsks(t *testing.T) {
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"},{"path":"/rec/:id","intercept":{"from":"/away","as":"drawer"}}]</script>` +
		`<form id="pf" data-hui-leave-guard><input id="pf-name" name="name"></form><a id="go" href="/away">away</a><a id="open" href="/rec/1">open</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) { mux.HandleFunc("/rec/1", drawerLayer(`<div id="rec-layer">record</div>`)) }, "intercept")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveNavCount), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `window.__navs > 0 && location.pathname === '/away'`, "clean page never navigated")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`), leaveGuardEdit(`#pf-name`, "typed"), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('rec-layer')`, "record layer never mounted")
	var url string
	var asks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(layerStateExpr, &url),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || url != "/rec/1:open" {
		t.Fatalf("asks=%d url=%q, want 1 /rec/1:open", asks, url)
	}
}

func TestLeaveGuardConfirmCancelKeepsDirty(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard data-cui-confirm="Save it?" data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST"><input id="gf-name" name="name"><button id="gf-save" type="submit">Save</button></form>`), "headless-leaveguard")
	var prevented, confirms string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Click(chromedp.ID(`gf-save`)), chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__confirms)`, &confirms),
		chromedptest.EvalInto(unloadPrevented, &prevented),
	)
	if confirms != `["Save it?"]` || prevented != "true" {
		t.Fatalf("confirms=%s prevented=%s", confirms, prevented)
	}
}

func TestLeaveGuardClosedLayerReleasesUnload(t *testing.T) {
	ctx := openLeaveGuardLayer(t)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('gf-name')`, "record layer never mounted")
	var dirty string
	chromedptest.MustDo(t, ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(unloadPrevented, &dirty),
		chromedp.Click(chromedp.ID(`layer-close`)),
	)
	mustPoll(t, ctx, `!document.getElementById('cui-intercept') && location.pathname === '/'`, "accepted close never closed layer")
	if dirty != "true" || evalString(t, ctx, unloadPrevented) != "false" {
		t.Fatalf("dirty=%s closed=%s", dirty, evalString(t, ctx, unloadPrevented))
	}
}

func TestLeaveGuardBackAfterPushURLAsks(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`), "headless-leaveguard")
	var path, note string
	var asks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/?tab=2')`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &path),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || path != "/?tab=2" || note != "typed" {
		t.Fatalf("asks=%d path=%q note=%q", asks, path, note)
	}
}

func TestLeaveGuardDeclinedBackKeepsForward(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`), "headless-leaveguard")
	var lenBefore, lenAfter, asks int
	var path string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/?tab=2')`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/?tab=3')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &path),
		chromedptest.EvalInto(`history.length`, &lenAfter),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || path != "/?tab=2" || lenAfter != lenBefore {
		t.Fatalf("asks=%d path=%q len=%d->%d", asks, path, lenBefore, lenAfter)
	}
	mustEval(t, ctx, `window.__confirmRet = true; history.forward()`)
	mustPoll(t, ctx, `location.search === '?tab=3'`, "Forward did not reach entry ahead")
}

func TestLeaveGuardDeclinedForwardKeepsHistory(t *testing.T) {
	ctx := openLeaveGuardStack(t, "")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('tab')`, "record layer never mounted")
	mustClick(t, ctx, `#tab`)
	mustPoll(t, ctx, `!!document.getElementById('rec-history')`, "tab never re-rendered pane")
	mustEval(t, ctx, `history.back()`)
	mustPoll(t, ctx, `!!document.getElementById('gf-name') && location.search === ''`, "Back never re-rendered record")
	var lenBefore, lenAfter, asks int
	var url, note string
	chromedptest.MustDo(t, ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Sleep(900*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &url),
		chromedptest.EvalInto(`history.length`, &lenAfter),
		chromedptest.EvalInto(`document.getElementById('gf-name').value`, &note),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || url != "/rec/1" || note != "edited" || lenAfter != lenBefore {
		t.Fatalf("asks=%d url=%q note=%q len=%d->%d", asks, url, note, lenBefore, lenAfter)
	}
}

func TestLeaveGuardDeclinedBackTwoKeepsStack(t *testing.T) {
	ctx := openLeaveGuardStack(t, "")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = false;`), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('gf-name')`, "record layer never mounted")
	chromedptest.MustDo(t, ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Click(chromedp.ID(`rel`)),
	)
	mustPoll(t, ctx, `!!document.getElementById('rel-layer')`, "related layer never mounted")
	var lenBefore, lenAfter, asks, layers int
	var url string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`), chromedp.Sleep(900*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &url),
		chromedptest.EvalInto(`history.length`, &lenAfter),
		chromedptest.EvalInto(`document.querySelectorAll('#cui-intercept > *').length`, &layers),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if asks != 1 || url != "/rel/1" || layers != 2 || lenAfter != lenBefore {
		t.Fatalf("asks=%d url=%q layers=%d len=%d->%d", asks, url, layers, lenBefore, lenAfter)
	}
	mustEval(t, ctx, `history.back()`)
	mustPoll(t, ctx, `location.pathname === '/rec/1' && document.querySelectorAll('#cui-intercept > *').length === 1`, "Back did not close just related layer")
}

func TestLeaveGuardUsesRuntimePhrase(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "headless.leave_guard", i18n.Message{Text: "Cambios sin guardar."})
	reader := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	body := `<script type="application/json" id="gofastr-strings">` + string(runtime.StringsJSON(reader)) + `</script>` + leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`)
	ctx := behaviorPage(t, startBehaviorServer(t, body))
	var got string
	chromedptest.MustDo(t, ctx,
		leaveGuardEdit(`#gf-name`, "changed"),
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__gofastr._leaveGuard.ok(document); window.__asked = window.__confirms[0];`),
		chromedptest.EvalInto(`window.__asked`, &got),
	)
	if got != "Cambios sin guardar." {
		t.Fatalf("question = %q, want translated fallback", got)
	}
}

func TestLeaveDialogUsesRuntimePhrase(t *testing.T) {
	body := `<script type="application/json" id="gofastr-strings">{"headless.leave_guard":"Cambios sin guardar."}</script>` +
		leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`) + leaveDialogTemplate
	ctx := behaviorPage(t, startBehaviorServer(t, body))
	chromedptest.MustDo(t, ctx, leaveGuardEdit(`#gf-name`, "changed"), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `document.querySelector('body > dialog[open] [data-cui-confirm-part="message"]')?.textContent === 'Cambios sin guardar.'`, "dialog did not ask translated fallback")
}

func TestLeaveGuardLinkAsksInKitDialog(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(leaveDialogForm)+leaveDialogTemplate, "headless-leaveguard")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardYes), leaveGuardEdit(`#gf-name`, "typed"), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]')`, "dirty link never opened kit dialog")
	if st, path := evalString(t, ctx, leaveDialogState), evalString(t, ctx, `location.pathname`); st != "Discard changes?|Your edits will be lost.|Discard" || path != "/" {
		t.Fatalf("dialog=%q path=%q", st, path)
	}
	var state, dirty string
	chromedptest.MustDo(t, ctx,
		leaveDialogClick("cancel"), chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(leaveDialogState, &state),
		chromedptest.EvalInto(`location.pathname + '|' + document.getElementById('gf-name').value + '|' + document.getElementById('gf').hasAttribute('data-hui-dirty')`, &dirty),
	)
	if state != "closed" || dirty != "/|typed|true" {
		t.Fatalf("after Cancel: dialog=%q page=%q", state, dirty)
	}
	mustClick(t, ctx, `#go`)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]')`, "second click never opened dialog")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `location.pathname === '/away'`, "Discard did not navigate")
	if asks := evalInt(t, ctx, `window.__confirms.length`); asks != 0 {
		t.Errorf("fell back to window.confirm %d times", asks)
	}
}

func TestLeaveGuardDialogSaysTheFormsCancel(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(leaveDialogForm)+leaveDialogTemplate, "headless-leaveguard")
	chromedptest.MustDo(t, ctx, leaveGuardEdit(`#gf-name`, "typed"), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `document.querySelector('body > dialog[open] [data-cui-confirm-part="cancel"]')?.textContent === 'Keep writing'`, "cancel button missing form words")
}

func TestLeaveGuardPageBackDiscardReplays(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(leaveDialogForm)+leaveDialogTemplate, "headless-leaveguard")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveNavCount), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `window.__navs > 0 && location.pathname === '/away'`, "clean page never navigated")
	var lenBefore int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardYes),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
	)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]') && location.pathname === '/away'`, "Back never opened dialog")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `location.pathname === '/'`, "Discard did not replay Back")
	if lenAfter, asks := evalInt(t, ctx, `history.length`), evalInt(t, ctx, `window.__confirms.length`); lenAfter != lenBefore || asks != 0 {
		t.Fatalf("len=%d->%d asks=%d", lenBefore, lenAfter, asks)
	}
}

func TestLeaveGuardLayerCloseDiscardCloses(t *testing.T) {
	ctx := openLeaveGuardLayer(t, leaveDialogTemplate)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardYes),
		chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Click(chromedp.ID(`layer-close`)),
	)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]')`, "close control never opened dialog")
	var dialogs int
	var at string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('layer-close').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.querySelectorAll('body > dialog').length`, &dialogs),
		chromedptest.EvalInto(layerStateExpr, &at),
	)
	if dialogs != 1 || at != "/rec/1:open" {
		t.Fatalf("dialogs=%d at=%q", dialogs, at)
	}
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, layerStateExpr+` === '/:closed'`, "Discard must close layer back to /")
}

func TestLeaveGuardLayerBackDiscardCloses(t *testing.T) {
	ctx := openLeaveGuardLayer(t, leaveDialogTemplate)
	var lenBefore int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardYes),
		chromedptest.EvalInto(`history.length`, &lenBefore),
		chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(500*time.Millisecond),
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
	)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]') && location.pathname === '/rec/1'`, "Back never opened dialog over layer")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, layerStateExpr+` === '/:closed'`, "Discard must close layer")
	if lenAfter := evalInt(t, ctx, `history.length`); lenAfter != lenBefore+1 {
		t.Errorf("history.length = %d, want %d", lenAfter, lenBefore+1)
	}
}

func TestLeaveGuardLayerForwardDiscardReplays(t *testing.T) {
	ctx := openLeaveGuardStack(t, leaveDialogTemplate)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardYes), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('gf-name')`, "record layer never mounted")
	mustClick(t, ctx, `#tab`)
	mustPoll(t, ctx, `!!document.getElementById('rec-history')`, "history tab never rendered")
	mustEval(t, ctx, `history.back()`)
	mustPoll(t, ctx, `!!document.getElementById('gf-name')`, "Back never brought form back")
	chromedptest.MustDo(t, ctx,
		leaveGuardEdit(`#gf-name`, "edited"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
	)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]') && location.search === '' && !!document.getElementById('gf-name')`, "Forward never opened dialog")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `location.search === '?tab=history' && !!document.getElementById('rec-history')`, "Discard did not go forward to history tab")
}

func TestLeaveGuardSaveReturnDiscardReturns(t *testing.T) {
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}},{"path":"/new","intercept":{"from":"/rec/:id","as":"drawer"}}]</script>` + leaveDialogTemplate + `<a id="open" href="/rec/1">open</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true}`)
		})
		mux.HandleFunc("/rec/1", drawerLayer(`<div id="rec-layer">`+leaveDialogForm+`<a id="new" href="/new">new</a></div>`))
		mux.HandleFunc("/new", drawerLayer(`<div id="new-pane"><form id="new-form" data-cui-rpc="/save" data-cui-rpc-method="POST" data-cui-rpc-navigate="/rec/1"><button id="new-save" type="submit">Create</button></form></div>`))
	}, "intercept")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveGuardYes), chromedp.Click(chromedp.ID(`open`)))
	mustPoll(t, ctx, `!!document.getElementById('gf-name') && !!window.__gofastr.loadedModules['headless-leaveguard']`, "record layer never ready")
	chromedptest.MustDo(t, ctx, leaveGuardEdit(`#gf-name`, "edited"), chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`))
	mustPoll(t, ctx, `document.getElementById('gf').hasAttribute('data-hui-dirty')`, "edit never armed leave guard")
	mustClick(t, ctx, `#new`)
	mustPoll(t, ctx, `!!document.getElementById('new-save') && !!window.__gofastr.loadedModules.rpc`, "create layer never stacked")
	mustClick(t, ctx, `#new-save`)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]') && !!document.getElementById('new-pane')`, "save return never opened dialog")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `!document.getElementById('new-pane') && location.pathname === '/rec/1' && document.getElementById('gf-name') && document.getElementById('gf-name').value === ''`, "Discard did not close create layer and re-render record")
}

func TestLeaveGuardUntaggedBackDiscardNavigates(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(leaveDialogForm)+leaveDialogTemplate, "headless-leaveguard")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveNavCount), chromedp.Evaluate[chromedp.Void](`history.replaceState(null, '', location.href)`), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `window.__navs > 0 && location.pathname === '/away'`, "clean page never navigated")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardYes),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
	)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]') && location.pathname === '/away'`, "untagged Back never opened dialog")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `location.pathname === '/'`, "Discard did not navigate to Back target")
}

func carryServer(t *testing.T, page, back string) *behaviorServer {
	return startBehaviorServer(t, page, func(mux *http.ServeMux) {
		mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, back, http.StatusSeeOther) })
	})
}

func replaceFile(page, input string) string { return strings.Replace(page, "%FILE%", input, 1) }

func TestLeaveGuardCarriesTheOtherForm(t *testing.T) {
	ctx := behaviorPage(t, carryServer(t, replaceFile(carryPage, ""), "/?notice=saved"))
	mustPoll(t, ctx, `!!window.__gofastr._carry`, "leave guard never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType), chromedp.Click(chromedp.ID(`go`)))
	back := false
	for end := time.Now().Add(6 * time.Second); !back && time.Now().Before(end); {
		back = pollTrue(ctx, `location.search === '?notice=saved' && !!document.getElementById('other')?.hasAttribute('data-hui-dirty')`)
	}
	if !back {
		t.Fatal("save did not bring page back with other form's edit")
	}
	got := evalString(t, ctx, `[words.value, pick.value, box.checked, document.querySelector('[name=was]').value, document.querySelector('[name=return]').value, document.querySelector('details').open, document.getElementById('save-name').value, document.getElementById('save').hasAttribute('data-hui-dirty')].join('|')`)
	left := evalString(t, ctx, `sessionStorage.getItem('gofastr:carry') || ''`)
	if got != "half written|b|true|old|new|true||false" || left != "" {
		t.Errorf("got=%q left=%q", got, left)
	}
}

func TestLeaveGuardCarriesNothingElsewhere(t *testing.T) {
	for name, c := range map[string]struct{ back, script string }{
		"another page": {back: "/away"},
		"a file":       {back: "/", script: `document.getElementById('file').dispatchEvent(new Event('change', {bubbles: true}));`},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := behaviorPage(t, carryServer(t, replaceFile(carryPage, `<input type="file" id="file" name="file">`), c.back))
			mustPoll(t, ctx, `!!window.__gofastr._carry`, "leave guard never loaded")
			var kept string
			var dirty bool
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](carryType+c.script+`window.__gofastr._carry({url: new URL(`+"`"+c.back+"`"+`, location.href).href, text: async () => '<form data-hui-leave-guard>'});`, chromedp.EvalAwaitPromise),
				chromedptest.EvalInto(`sessionStorage.getItem('gofastr:carry') || ''`, &kept),
				chromedptest.EvalInto(`document.getElementById('other').hasAttribute('data-hui-dirty')`, &dirty),
			)
			if kept != "" || !dirty {
				t.Errorf("kept=%q dirty=%v", kept, dirty)
			}
		})
	}
}

func TestLeaveGuardShowsWordsWhoseFormIsGone(t *testing.T) {
	ctx := behaviorPage(t, carryServer(t, replaceFile(carryPage, ""), "/"))
	mustPoll(t, ctx, `!!window.__gofastr._carry`, "leave guard never loaded")
	mustEval(t, ctx, carryType+carryNow+`.then(() => { const kept = JSON.parse(sessionStorage.getItem('gofastr:carry')); kept.forms.find((f) => f.said.startsWith('half written')).at[0] = '/no-such-form'; sessionStorage.setItem('gofastr:carry', JSON.stringify(kept)); location.reload(); })`)
	mustPoll(t, ctx, `/What you wrote was not sent\.[\s\S]*half written/.test(document.body.innerText)`, "words of gone form nowhere on page")
}

func itemServer(t *testing.T, back string, page func(q url.Values, saves int32) string) *behaviorServer {
	var saves atomic.Int32
	return startBehaviorServer(t, "@@ITEM@@", func(mux *http.ServeMux) {
		mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
			saves.Add(1)
			http.Redirect(w, r, back, http.StatusSeeOther)
		})
		mux.HandleFunc("/item", func(w http.ResponseWriter, r *http.Request) {
			shell := httptest.NewRecorder()
			mux.ServeHTTP(shell, httptest.NewRequest(http.MethodGet, "/", nil))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, strings.Replace(shell.Body.String(), "@@ITEM@@", page(r.URL.Query(), saves.Load()), 1))
		})
	})
}

func noteForm(id, attrs, fields string) string {
	return `<form id="note` + id + `" action="/note" method="POST" data-cui-spa data-hui-leave-guard ` + attrs + `>` + fields + `<button type="submit">Note</button></form>`
}

func postsTo(id string) string { return `<button formaction="/note/` + id + `">Post</button>` }
func noteRow(id string) string {
	return noteForm(id, "", `<input type="hidden" name="id" value="`+id+`">`+noteWords)
}

type carryCase struct {
	back, in, from, lands string
	page                  func(q url.Values, saves int32) string
}

func (c carryCase) run(t *testing.T) {
	t.Helper()
	b := itemServer(t, c.back, func(q url.Values, saves int32) string {
		return saveForm + fmt.Sprintf(`<i id="saves">%d</i>`, saves) + c.page(q, saves)
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"+cmp.Or(c.from, "?id=1")))
	mustPoll(t, ctx, `!!window.__gofastr?._carry`, "leave guard never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const w = document.querySelector('#`+c.in+` .words'); w.value = 'half written'; w.dispatchEvent(new Event('input', {bubbles: true})); }`), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `document.getElementById('saves')?.textContent === '1' && !!window.__gofastr?._carry`, "save did not bring page back")
	shown, want := `/What you wrote was not sent\.[\s\S]*half written/.test(document.body.innerText)`, ""
	if c.lands != "" {
		shown, want = "!"+shown, c.lands+":half written"
	}
	mustPoll(t, ctx, shown, "want true: "+shown)
	got := evalString(t, ctx, `[...document.querySelectorAll('.words')].filter((w) => w.value).map((w) => w.form.getAttribute('id') + ':' + w.value).join()`)
	left := evalString(t, ctx, `sessionStorage.getItem('gofastr:carry') || ''`)
	if got != want || left != "" {
		t.Errorf("got=%q want=%q left=%q", got, want, left)
	}
}

func TestLeaveGuardNeverCarriesToAnotherRecord(t *testing.T) {
	token := func(saves int32) string {
		return fmt.Sprintf(`<input type="hidden" name="_csrf" value="t%d"><input type="hidden" name="visit" value="v%d" data-hui-carry="new">`, saves, saves)
	}
	rows := func(before, after string) func(url.Values, int32) string {
		return func(_ url.Values, saves int32) string {
			if saves > 0 {
				return after
			}
			return before
		}
	}
	for name, c := range map[string]carryCase{
		"an earlier row is gone":             {back: "/item?id=1", in: "note2", lands: "note2", page: rows(noteRow("1")+noteRow("2")+noteRow("3"), noteRow("2")+noteRow("3"))},
		"its own row is gone":                {back: "/item?id=1", in: "note2", page: rows(noteRow("1")+noteRow("2")+noteRow("3"), noteRow("1")+noteRow("3"))},
		"rows nothing tells apart, one gone": {back: "/item?id=1", in: "noteb", page: rows(noteForm("a", "", noteWords)+noteForm("b", "", noteWords)+noteForm("c", "", noteWords), noteForm("b", "", noteWords)+noteForm("c", "", noteWords))},
		"the next record by query":           {back: "/item?id=2", in: "note", page: func(url.Values, int32) string { return noteForm("", "", noteWords) }},
		"the query is gone":                  {back: "/item", in: "note", page: func(url.Values, int32) string { return noteForm("", "", noteWords) }},
		"the next record by hidden input": {back: "/item?id=1", in: "note", page: func(_ url.Values, saves int32) string {
			return noteForm("", "data-hui-carry", fmt.Sprintf(`<input type="hidden" name="record" value="%d">`, saves)+noteWords)
		}},
		"the next record by button": {back: "/item?id=1", in: "note", page: func(_ url.Values, saves int32) string {
			return noteForm("", "", noteWords+fmt.Sprintf(`<button name="record" value="%d">Close</button>`, saves))
		}},
		"other fields":             {back: "/item?id=1", in: "note", page: rows(noteForm("", "", noteWords), noteForm("", "", `<textarea class="words" name="reason"></textarea>`))},
		"the same query":           {back: "/item?id=1", in: "note", lands: "note", page: func(_ url.Values, saves int32) string { return noteForm("", "", token(saves)+noteWords) }},
		"a record joins the query": {from: "?", back: "/item?id=2", in: "note", page: func(url.Values, int32) string { return noteForm("", "", noteWords) }},
		"rows sorted again, told apart by where a button posts": {back: "/item?id=1", in: "notea", lands: "noteb", page: rows(noteForm("a", "", noteWords+postsTo("1"))+noteForm("b", "", noteWords+postsTo("2")), noteForm("a", "", noteWords+postsTo("2"))+noteForm("b", "", noteWords+postsTo("1")))},
		"a form that says the query is not about it":            {back: "/item?notice=saved", in: "note", lands: "note", page: func(_ url.Values, saves int32) string { return noteForm("", "data-hui-carry", token(saves)+noteWords) }},
	} {
		t.Run(name, func(t *testing.T) { c.run(t) })
	}
}

func TestLeaveGuardAsksWhenTheAnswerCannotTakeTheWords(t *testing.T) {
	for name, c := range map[string]struct{ fields, field, after string }{
		"no guarded form comes back": {noteWords, ".words", ""},
		"a typed password":           {`<input id="pw" type="password" name="pw">`, "#pw", noteRow("1")},
		"a password being shown":     {`<input id="pw" type="text" autocomplete="new-password" name="pw">`, "#pw", noteRow("1")},
		"the kit's password shown":   {`<input id="pw" type="text" data-hui-password name="pw">`, "#pw", noteRow("1")},
	} {
		t.Run(name, func(t *testing.T) {
			b := itemServer(t, "/item", func(_ url.Values, saves int32) string {
				if saves > 0 {
					return saveForm + `<i id="saved"></i>` + c.after
				}
				return saveForm + noteForm("", "", c.fields)
			})
			ctx := behaviorPage(t, b)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
			mustPoll(t, ctx, `!!window.__gofastr?._carry`, "leave guard never loaded")
			mustEval(t, ctx, `{ const w = document.querySelector('`+c.field+`'); w.value = 's3cret'; w.dispatchEvent(new Event('input', {bubbles: true})); addEventListener('beforeunload', (e) => sessionStorage.setItem('seen', e.defaultPrevented + '|' + sessionStorage.getItem('gofastr:carry'))); document.getElementById('go').click(); }`)
			mustPoll(t, ctx, `sessionStorage.getItem('seen') !== null`, "page was never left")
			if got := evalString(t, ctx, `sessionStorage.getItem('seen')`); got != "true|null" {
				t.Errorf("asked|put aside = %s, want true|null", got)
			}
		})
	}
}

func TestLeaveGuardPutsNoPasswordAside(t *testing.T) {
	b := itemServer(t, "/item", func(url.Values, int32) string {
		return noteForm("", "", noteWords+`<input id="pw" type="password" name="pw"><input id="shown" type="text" autocomplete="current-password" name="shown"><input id="kit" type="text" data-hui-password name="kit">`)
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
	mustPoll(t, ctx, `!!window.__gofastr?._carry`, "leave guard never loaded")
	var kept string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { document.getElementById('pw').value = document.getElementById('shown').value = document.getElementById('kit').value = 's3cret'; const w = document.querySelector('.words'); w.value = 'half written'; w.dispatchEvent(new Event('input', {bubbles: true})); return `+carryNow+`.then(() => sessionStorage.getItem('gofastr:carry')); })()`, &kept, chromedp.EvalAwaitPromise))
	if !strings.Contains(kept, "half written") || strings.Contains(kept, "s3cret") {
		t.Fatalf("put aside: %s", kept)
	}
	mustEval(t, ctx, `location.reload()`)
	mustPoll(t, ctx, `document.querySelector('.words')?.value === 'half written' && document.getElementById('pw').value === ''`, "words did not come back beside empty password")
}

func TestLeaveGuardCarriesToItsOwnPathOnly(t *testing.T) {
	b := itemServer(t, "/item", func(url.Values, int32) string { return replaceFile(carryPage, "") })
	b2 := `sessionStorage.setItem('gofastr:carry', sessionStorage.getItem('gofastr:carry').replace('"path":"/item"', '"path":"/elsewhere"'))`
	for name, c := range map[string]struct {
		move string
		want bool
	}{"its own path": {"", true}, "another path": {b2, false}} {
		t.Run(name, func(t *testing.T) {
			ctx := behaviorPage(t, b)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
			mustPoll(t, ctx, `!!window.__gofastr?._carry`, "leave guard never loaded")
			mustEval(t, ctx, carryType+carryNow+`.then(() => { `+c.move+`; window.name = 'left'; location.reload(); })`)
			mustPoll(t, ctx, `window.name === 'left' && !!window.__gofastr?._carry && !sessionStorage.getItem('gofastr:carry')`, "page did not reload")
			if got := evalString(t, ctx, `document.getElementById('words').value`); (got == "half written") != c.want {
				t.Errorf("form holds %q, want words=%v", got, c.want)
			}
		})
	}
}

func noteAnd(t *testing.T, edit string, page func(saves int32) string) context.Context {
	t.Helper()
	b := itemServer(t, "/item", func(_ url.Values, saves int32) string {
		return saveForm + fmt.Sprintf(`<i id="saves">%d</i>`, saves) + page(saves)
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
	mustPoll(t, ctx, `!!window.__gofastr?._carry`, "leave guard never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const c = document.getElementById('c'); `+edit+`; c.dispatchEvent(new Event('input', {bubbles: true})); }`), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `document.getElementById('saves')?.textContent === '1' && !!window.__gofastr?._carry`, "save did not bring page back")
	return ctx
}

func TestLeaveGuardBringsBackOnlyWhatChanged(t *testing.T) {
	ctx := noteAnd(t, `c.value = 'half written'`, func(saves int32) string {
		if saves > 0 {
			return noteForm("", "", `<textarea id="c" name="words"></textarea><input name="status" value="closed"><select name="who"><option>Ann</option><option selected>Bo</option></select><input type="checkbox" name="done" value="1" checked>`)
		}
		return noteForm("", "", `<textarea id="c" name="words"></textarea><input name="status" value="open"><select name="who"><option selected>Ann</option><option>Bo</option></select><input type="checkbox" name="done" value="1">`)
	})
	if got := evalString(t, ctx, `new URLSearchParams(new FormData(document.getElementById('note'))).toString()`); got != "words=half+written&status=closed&who=Bo&done=1" {
		t.Errorf("form sends %q", got)
	}
}

func TestLeaveGuardSaysAChoiceWasNotSent(t *testing.T) {
	for name, c := range map[string]struct{ field, edit, says string }{
		"an option": {`<select id="c" name="pick"><option>Ann</option><option>Bo</option></select>`, `c.value = 'Bo'`, `Bo`},
		"a tick":    {`<label><input type="checkbox" id="c" name="pick" value="1">Send a copy</label>`, `c.checked = true`, `Send a copy`},
		"no tick":   {`<label><input type="checkbox" id="c" name="pick" value="1" checked>Send a copy</label>`, `c.checked = false`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := noteAnd(t, c.edit, func(saves int32) string {
				if saves > 0 {
					return noteRow("2")
				}
				return noteForm("", "", c.field)
			})
			mustPoll(t, ctx, `/What you wrote was not sent\.[\s\S]*`+c.says+`/.test(document.body.innerText)`, "page says nothing about choice")
		})
	}
}

func TestLeaveGuardDeclineRestoresInflightNavigation(t *testing.T) {
	for _, envelope := range []bool{false, true} {
		for _, themed := range []bool{false, true} {
			t.Run(fmt.Sprintf("envelope=%t/dialog=%t", envelope, themed), func(t *testing.T) {
				leaveGuardDeclineRestoresInflight(t, envelope, themed)
			})
		}
	}
}

func leaveGuardDeclineRestoresInflight(t *testing.T, envelope, themed bool) {
	started, release := make(chan struct{}), make(chan struct{})
	var startOnce, once sync.Once
	markStarted := func() { startOnce.Do(func() { close(started) }) }
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	_, ctx := openBehaviorMux(t, inflightGuardPage(envelope, themed), func(mux *http.ServeMux) {
		for _, path := range []string{"/slow", "/next"} {
			mux.HandleFunc(path, serveInflightPartial(markStarted, release, envelope))
		}
	}, "headless-leaveguard")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet=false;`),
		chromedp.Click(chromedp.ID("slow")),
		chromedp.Poll[chromedp.Void](`window.__gofastr.currentPath==='/slow' && document.documentElement.getAttribute('aria-busy')==='true'`),
	)
	waitSignal(t, started, 5*time.Second, "timed out waiting for /slow request")
	chromedptest.MustDo(t, ctx, leaveGuardEdit("#gf-name", "typed"), chromedp.Click(chromedp.ID("next")))
	if themed {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`), leaveDialogClick("cancel"))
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

func inflightGuardPage(envelope, themed bool) string {
	layouts := ""
	if envelope {
		layouts = `,"layouts":["l:site"]`
	}
	body := fmt.Sprintf(`<script type="application/json" id="gofastr-routes">[{"path":"/"%s},{"path":"/slow"%s},{"path":"/next"%s}]</script>`, layouts, layouts, layouts) +
		`<script>const originalFetch=window.fetch;window.fetch=(...args)=>originalFetch(...args).then(response=>{ if(new URL(args[0],location.href).pathname==='/slow')response.clone().text().then(()=>setTimeout(()=>setTimeout(()=>window.__slowSettled=true,0),0)); return response;});</script>` +
		leaveDialogForm + `<a id="slow" href="/slow">Slow</a><a id="next" href="/next">Next</a>`
	if themed {
		body += leaveDialogTemplate
	}
	if envelope {
		body = `<div data-cui-layout-key="l:site"><section id="slot" data-cui-layout-slot="l:site">` + body + `</section><aside data-cui-outlet="l:site#aside">Inline aside</aside></div>`
	}
	return body
}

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

func checkDeclinedNavigation(t *testing.T, ctx context.Context, stage string) {
	t.Helper()
	st := evalInto[struct {
		Path, Current, Value string
		Busy                 bool
	}](t, ctx, `({Path:location.pathname,Current:window.__gofastr.currentPath,Value:document.getElementById('gf-name')?.value || '',Busy:!!document.querySelector('[aria-busy]')})`)
	if st.Path != "/" || st.Current != "/" || st.Value != "typed" || st.Busy {
		t.Errorf("%s: cancelled navigation state = %+v", stage, st)
	}
}

func TestGuardStopsPendingPaneMount(t *testing.T) {
	for _, accept := range []bool{false, true} {
		t.Run(fmt.Sprint(accept), func(t *testing.T) { guardStopsPendingPaneMount(t, accept) })
	}
}

func guardStopsPendingPaneMount(t *testing.T, accept bool) {
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(finish)
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}},{"path":"/new","intercept":{"from":"/rec/:id","as":"drawer"}}]</script>` + leaveDialogTemplate + `<a id="open" href="/rec/1">open</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", serveRecordPane)
		mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
			close(started)
			if !awaitRelease(r, release) {
				return
			}
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<div id="pending-pane">New pane</div>`)
		})
	}, "intercept")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`open`)), leaveGuardEdit(`#gf-name`, "edited"), chromedp.Evaluate[chromedp.Void](`
		document.getElementById('gf-name').dispatchEvent(new Event('input',{bubbles:true}));
		const original = window.__gofastr.fetch;
		window.__gofastr.fetch = async (...args) => { const response = await original(...args); if(args[0] === '/new') window.__overlayAnswered = true; return response; };
		document.getElementById('new').click();`))
	waitSignal(t, started, 4*time.Second, "pending pane request never started")
	mustClick(t, ctx, `#page`)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]')`, "query move did not open dialog")
	finish()
	mustPoll(t, ctx, `!!window.__overlayAnswered`, "pending pane response never arrived")
	var mounted bool
	chromedptest.MustDo(t, ctx, chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`!!document.getElementById('pending-pane')`, &mounted))
	if mounted {
		t.Fatal("pending overlay mounted behind discard dialog")
	}
	part, want := "cancel", `location.pathname === '/rec/1' && !location.search && document.getElementById('gf').hasAttribute('data-hui-dirty')`
	if accept {
		part, want = "accept-danger", `location.search === '?page=2' && !!document.getElementById('next-page') && document.querySelectorAll('#cui-intercept > *').length === 1`
	}
	chromedptest.MustDo(t, ctx, leaveDialogClick(part))
	mustPoll(t, ctx, want, "dialog replay lost pane scope")
}

func serveRecordPane(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("X-Gofastr-Overlay", "drawer")
	if r.URL.RawQuery != "" {
		fmt.Fprint(w, `<div id="next-page">Page two</div>`)
		return
	}
	fmt.Fprint(w, `<div id="record-pane">`+leaveDialogForm+`<a id="new" href="/new">new</a><a id="page" href="/rec/1?page=2">two</a></div>`)
}

func TestPaneDeclineDropsPendingReply(t *testing.T) {
	for _, action := range []string{"close", "return"} {
		for _, reply := range []string{"layer", "query"} {
			t.Run(action+"/"+reply, func(t *testing.T) { paneDeclineDropsPendingReply(t, action, reply) })
		}
	}
}

func paneDeclineDropsPendingReply(t *testing.T, action, reply string) {
	started, release := make(chan struct{}), make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	hold := func(request *http.Request) bool {
		startedOnce.Do(func() { close(started) })
		return awaitRelease(request, release)
	}
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}},{"path":"/rel/:id","intercept":{"from":"/rec/:id","as":"drawer"}}]</script><a id="open" href="/rec/1">Open</a>` + leaveDialogTemplate
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", serveGuardedPane(reply, hold))
		mux.HandleFunc("/rel/1", func(w http.ResponseWriter, request *http.Request) {
			if !hold(request) {
				return
			}
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="late-pane">Late layer</p>`)
		})
	}, "intercept")
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('gf-name') && !!window.__gofastr.loadedModules['headless-leaveguard']`),
		chromedp.Evaluate[chromedp.Void](`const cssReady = window.__gofastr._cssReady.bind(window.__gofastr); window.__gofastr._cssReady = async html => { await cssReady(html); if (html.includes('late-pane')) window.replySeen = true; };`),
		chromedp.Click(chromedp.ID(`pending`)),
	)
	waitSignal(t, started, 5*time.Second, "pending pane request did not start")
	gesture := `document.getElementById('close').click()`
	if action == "return" {
		gesture = `window.__gofastr._interceptReturn('/', document.getElementById('gf-name'))`
	}
	chromedptest.MustDo(t, ctx, leaveGuardEdit(`#gf-name`, "unsaved"), chromedp.Evaluate[chromedp.Void](gesture), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`))
	unblock()
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`window.replySeen === true`))
	if !evalBool(t, ctx, `!document.getElementById('late-pane') && !!document.getElementById('gf-name') && document.getElementById('gf-name').value === 'unsaved'`) {
		t.Error("pending reply covered guarded pane while dialog open")
	}
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `location.pathname === '/' && !document.getElementById('cui-intercept')`, "Discard did not close captured pane")
}

func serveGuardedPane(reply string, hold func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, request *http.Request) {
		if request.URL.RawQuery != "" {
			if !hold(request) {
				return
			}
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="late-pane">Late query</p>`)
			return
		}
		w.Header().Set("X-Gofastr-Overlay", "drawer")
		fmt.Fprint(w, `<div id="guarded-pane">`+leaveDialogForm+`<a id="pending" href="`+map[string]string{"layer": "/rel/1", "query": "/rec/1?tab=slow"}[reply]+`">Pending</a><button id="close" data-cui-intercept-close>Close</button></div>`)
	}
}

func TestPaneRetryKeepsNewLayer(t *testing.T) {
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]</script>` + leaveDialogTemplate + `<a id="open" href="/rec/1">Open</a><a id="next" href="/rec/2">Next</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", drawerLayer(leaveDialogForm+`<button id="close" data-cui-intercept-close>Close</button>`))
		mux.HandleFunc("/rec/2", drawerLayer(`<p id="new-pane">New pane</p>`))
	}, "intercept")
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.ID(`open`)),
		leaveGuardEdit(`#gf-name`, "unsaved"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('close').click()`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`),
		chromedp.Evaluate[chromedp.Void](`history.replaceState(null, '', '/'); window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: document } })); document.getElementById('next').click();`),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('new-pane')`),
		leaveDialogClick("accept-danger"),
		chromedp.Poll[chromedp.Void](`!document.querySelector('body > dialog[open]')`),
		chromedp.Evaluate[chromedp.Void](`requestAnimationFrame(() => requestAnimationFrame(() => window.retrySettled = true))`),
		chromedp.Poll[chromedp.Void](`window.retrySettled === true`),
	)
	if !evalBool(t, ctx, `!!document.getElementById('new-pane') && location.pathname === '/rec/2'`) {
		t.Fatal("Discard closed replacement instead of captured pane")
	}
}

func TestLeaveGuardForgetsAnEditTakenBack(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST">`+
		`<textarea id="gf-text" name="text">first</textarea>`+
		`<select id="gf-pick" name="pick"><option>a</option><option selected>b</option></select>`+
		`<input type="checkbox" id="gf-box" name="box">`+
		`<label><input type="radio" id="gf-r1" name="r" value="1" checked>1</label><label><input type="radio" id="gf-r2" name="r" value="2">2</label>`+
		`<input type="hidden" id="gf-hidden" name="h" value="x"><button id="gf-save" type="submit">Save</button></form>`), "headless-leaveguard")
	set := `(id, v) => { const e = document.getElementById(id); typeof v === 'boolean' ? e.checked = v : e.value = v; e.dispatchEvent(new Event('change', {bubbles: true})); return document.getElementById('gf').hasAttribute('data-hui-dirty'); }`
	check := func(name, call string, want bool) {
		t.Helper()
		if got := evalBool(t, ctx, `(`+set+`)`+call); got != want {
			t.Errorf("%s: dirty = %v, want %v", name, got, want)
		}
	}
	for _, s := range []struct {
		name, call string
		dirty      bool
	}{
		{"typed", `('gf-text', 'second')`, true}, {"typed back", `('gf-text', 'first')`, false},
		{"picked", `('gf-pick', 'a')`, true}, {"ticked too", `('gf-box', true)`, true},
		{"picked back, still ticked", `('gf-pick', 'b')`, true}, {"unticked", `('gf-box', false)`, false},
		{"other radio", `('gf-r2', true)`, true}, {"first radio again", `('gf-r1', true)`, false},
	} {
		check(s.name, s.call, s.dirty)
	}
	check("before the save", `('gf-text', 'second')`, true)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`gf-save`)),
		chromedp.Poll[chromedp.Void](`!document.getElementById('gf').hasAttribute('data-hui-dirty')`, chromedp.WithPollingTimeout(5*time.Second)))
	check("back to rendered words", `('gf-text', 'first')`, true)
	check("the saved words", `('gf-text', 'second')`, false)
	check("hidden", `('gf-hidden', 'y')`, true)
	check("another control taken back", `('gf-text', 'second')`, true)
}
