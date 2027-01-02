package headless

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func has(t *testing.T, got render.HTML, want, why string) {
	t.Helper()
	if !strings.Contains(string(got), want) {
		t.Errorf("%s\n  missing: %s\n  in: %s", why, want, got)
	}
}

// hasNoContract fails when got carries any framework runtime attribute
// (excluding data-cui-internal, which is the owned-style boundary).
func hasNoContract(t *testing.T, got render.HTML, why string) {
	t.Helper()
	hasNot(t, render.HTML(strings.ReplaceAll(string(got), ` data-cui-internal=""`, "")), "data-cui", why)
}

func hasNot(t *testing.T, got render.HTML, unwanted, why string) {
	t.Helper()
	if strings.Contains(string(got), unwanted) {
		t.Errorf("%s\n  present: %s\n  in: %s", why, unwanted, got)
	}
}

func count(got render.HTML, sub string) int { return strings.Count(string(got), sub) }

func hasAll[S ~string](t *testing.T, h S, subs ...string) {
	t.Helper()
	s := string(h)
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func hasNone[S ~string](t *testing.T, h S, subs ...string) {
	t.Helper()
	s := string(h)
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected %q in:\n%s", sub, s)
		}
	}
}

// mustRefuse asserts that fn panics.
func mustRefuse(t *testing.T, why string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s rendered anyway", why)
		}
	}()
	fn()
}

// mustPanic asserts that fn panics and, when sub is non-empty, that the panic
// message contains sub.
func mustPanic(t *testing.T, sub string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got none", sub)
		}
		if sub != "" && !strings.Contains(fmt.Sprint(r), sub) {
			t.Errorf("panic %q does not contain %q", r, sub)
		}
	}()
	fn()
}

// refuse asserts that fn panics with a "headless: " string naming prop.
func refuse(t *testing.T, prop string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("rendering without %s did not panic", prop)
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("panic is a %T, not string: %v", r, r)
		}
		if !strings.Contains(msg, prop) {
			t.Errorf("panic does not name %s: %s", prop, msg)
		}
		if !strings.HasPrefix(msg, "headless: ") {
			t.Errorf("panic not in package voice: %s", msg)
		}
	}()
	fn()
}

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

func TestLeaveGuardConfirmDiscardClearsDirty(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard><input id="gf-name" name="name"></form>`), "headless-leaveguard")
	var dirtyAfter, unloadAfter string
	var asks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardStub+`window.__confirmRet = true;`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`window.__ok1 = window.__gofastr._leaveGuard.ok(document); window.__ok2 = window.__gofastr._leaveGuard.ok(document);`),
		chromedptest.EvalInto(`String(document.getElementById('gf').hasAttribute('data-hui-dirty'))`, &dirtyAfter),
		chromedptest.EvalInto(unloadPrevented, &unloadAfter),
		chromedptest.EvalInto(`window.__confirms.length`, &asks),
	)
	if dirtyAfter != "false" || unloadAfter != "false" || asks != 1 {
		t.Fatalf("after window.confirm Discard: dirty=%s beforeunload=%s asks=%d, want false false 1", dirtyAfter, unloadAfter, asks)
	}
}

func TestLeaveGuardPopstateDiscardAfterPushBackNavigates(t *testing.T) {
	ctx := openBehavior(t, leaveGuardBody(leaveDialogForm)+leaveDialogTemplate, "headless-leaveguard")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](leaveNavCount), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `window.__navs > 0 && location.pathname === '/away'`, "clean page never navigated")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](leaveGuardYes+`history.replaceState(null, '', location.href);`),
		leaveGuardEdit(`#gf-name`, "typed"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('gf-name').dispatchEvent(new Event('input', {bubbles: true}))`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
	)
	mustPoll(t, ctx, `!!document.querySelector('body > dialog[open]') && location.pathname === '/away'`, "Back never opened dialog")
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	mustPoll(t, ctx, `location.pathname === '/'`, "Discard after pushBack did not navigate to /")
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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

const (
	menuLoaded       = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-menu'])`
	disclosureLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'])`
)

func menuE2EItems() []MenuItem {
	return []MenuItem{
		{Label: "Profile", Href: "/me"},
		{Label: "Palette", Children: []MenuItem{
			{Label: "Light", Radio: "theme"},
			{Label: "Dark", Radio: "theme", Checked: true, Icon: render.HTML(`<svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="5"/></svg>`)},
		}},
		{Separator: true},
		{Label: "Density", Children: []MenuItem{{Label: "Comfortable", Radio: "density"}, {Label: "Compact", Radio: "density"}}},
		{Label: "Locked", Disabled: true, Children: []MenuItem{{Label: "Unreachable"}}},
		{Label: "Sign out", Href: "/out"},
	}
}

func menuFocused(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalString(t, ctx, `(() => { const el = document.activeElement; if (!el) return ''; const l = el.querySelector(':scope > span:last-of-type'); return (l ? l.textContent : el.textContent).trim(); })()`)
}

func menuSteps(t *testing.T, ctx context.Context, keys ...string) {
	t.Helper()
	for _, k := range keys {
		dispatchKey(t, ctx, "", k)
	}
}

// --- Menu & Disclosure ---

func TestE2E_MenuSubmenuKeyboardContract(t *testing.T) {
	ctx := openBehavior(t, string(Menu(MenuProps{ID: "um", Label: "Account", Items: menuE2EItems()}, nil)), MenuBehaviorName, DisclosureBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="um"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.getAttribute('role') === 'menuitem'`, "open did not focus first row")
	if got := menuFocused(t, ctx); got != "Profile" {
		t.Fatalf("focus after open = %q", got)
	}
	for _, s := range []struct{ key, want string }{
		{"ArrowDown", "Palette"}, {"ArrowDown", "Density"}, {"End", "Sign out"}, {"Home", "Profile"},
	} {
		menuSteps(t, ctx, s.key)
		if got := menuFocused(t, ctx); got != s.want {
			t.Fatalf("%s = %q, want %q", s.key, got, s.want)
		}
	}
	menuSteps(t, ctx, "ArrowDown", "ArrowRight")
	if !evalBool(t, ctx, `document.querySelector('details[data-hui-menu="um-panel-sub-1"]').open`) || menuFocused(t, ctx) != "Light" {
		t.Fatal("ArrowRight did not open submenu and focus Light")
	}
	menuSteps(t, ctx, "ArrowUp")
	if menuFocused(t, ctx) != "Dark" {
		t.Fatal("ArrowUp did not wrap to Dark")
	}
	menuSteps(t, ctx, "ArrowLeft")
	if evalBool(t, ctx, `document.querySelector('details[data-hui-menu="um-panel-sub-1"]').open`) || menuFocused(t, ctx) != "Palette" {
		t.Fatal("ArrowLeft did not close submenu and return focus")
	}
	chain := func() []bool {
		return evalInto[[]bool](t, ctx, `[document.querySelector('details[data-hui-menu="um"]').open, document.querySelector('details[data-hui-menu="um-panel-sub-1"]').open]`)
	}
	menuSteps(t, ctx, "ArrowRight", "Escape")
	if p := chain(); !p[0] || p[1] {
		t.Fatalf("Escape closed %v, want [true false]", p)
	}
	menuSteps(t, ctx, "ArrowRight", "Tab")
	if p := chain(); p[0] || p[1] {
		t.Fatalf("Tab closed %v, want [false false]", p)
	}
}

func TestE2E_MenuTypeAheadMatchesLabelsOnly(t *testing.T) {
	menu := Menu(MenuProps{ID: "ta", Label: "Account", Items: []MenuItem{{Label: "Profile"}, {Label: "Palette", Icon: render.HTML("◐")}, {Label: "Sign out"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="ta"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.textContent.includes('Profile')`, "first row not focused")
	menuSteps(t, ctx, "p", "a")
	if got := menuFocused(t, ctx); got != "Palette" {
		t.Fatalf("type-ahead 'pa' = %q, want Palette", got)
	}
}

func TestE2E_MenuRadioArbitrationSpansSubmenus(t *testing.T) {
	menu := Menu(MenuProps{ID: "rd", Label: "View", Items: []MenuItem{
		{Label: "Palette", Children: []MenuItem{{Label: "Light", Radio: "theme"}, {Label: "Dark", Radio: "theme", Checked: true}}},
		{Label: "Density", Children: []MenuItem{{Label: "Comfortable", Radio: "density"}, {Label: "Compact", Radio: "density"}}},
		{Label: "Ungrouped", Radio: ""},
	}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `Array.from(document.querySelectorAll('[role="menuitemradio"]')).find(r => r.textContent.trim() === 'Light').click()`)
	got := readMenuRadioStates(t, ctx, `[data-hui-menu="rd"] [role="menuitemradio"]`)
	if got["Light"] != "true" || got["Dark"] != "false" || got["Comfortable"] != "false" || got["Compact"] != "false" {
		t.Fatalf("radio states = %v", got)
	}
}

func TestE2E_MenuDisabledParentUnreachable(t *testing.T) {
	menu := Menu(MenuProps{ID: "dp", Label: "View", Items: []MenuItem{
		{Label: "First"}, {Label: "Locked", Disabled: true, Children: []MenuItem{{Label: "Unreachable"}}}, {Label: "Last"},
	}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="dp"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.textContent.trim() === 'First'`, "First not focused")
	menuSteps(t, ctx, "End")
	if got := menuFocused(t, ctx); got != "Last" {
		t.Fatalf("End = %q, want Last", got)
	}
}

func TestE2E_MenuLazyPanelInflatesOnOpen(t *testing.T) {
	ctx := openBehavior(t, string(Menu(MenuProps{ID: "lz", Label: "View", LazyPanel: true, Items: []MenuItem{{Label: "Row one"}, {Label: "Row two"}}}, nil)), MenuBehaviorName)
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-menu="lz"] [role="menuitem"]').length`); n != 0 {
		t.Fatalf("closed lazy rows = %d", n)
	}
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="lz"] > summary').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-menu="lz"] [role="menuitem"]').length === 2 && document.activeElement?.textContent.trim() === 'Row one'`, "lazy rows did not inflate and focus")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-menu="lz"] > summary').click()`), chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-menu="lz"] > summary').click()`), chromedp.Sleep(100*time.Millisecond),
	)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-menu="lz"] [role="menuitem"]').length === 2 && document.querySelectorAll('[data-hui-menu="lz"] template').length === 0`, "reopen duplicated lazy rows")
	menuSteps(t, ctx, "ArrowDown")
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Row two'`, "ArrowDown did not walk mounted rows")
}

func TestE2E_MenuLazyRowsLoadTheirSheets(t *testing.T) {
	menu := Menu(MenuProps{ID: "lzs", Label: "View", LazyPanel: true, Items: []MenuItem{{Label: "Row one", Icon: render.HTML(`<span data-cui-comp="lazy-row-probe" id="lz-icon">*</span>`)}}}, nil)
	_, ctx := openBehaviorMux(t, `<script>window.__gofastr_catalog={"lazy-row-probe":{stylePath:"/css/lazy-row-probe.css"}};</script>`+string(menu), func(mux *http.ServeMux) {
		mux.HandleFunc("/css/lazy-row-probe.css", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte(`#lz-icon{outline:5px solid rgb(1, 2, 3)}`))
		})
	}, MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="lzs"] > summary').click()`)
	mustPoll(t, ctx, `!!document.getElementById('lz-icon') && getComputedStyle(document.getElementById('lz-icon')).outlineWidth === '5px'`, "lazy row sheet not loaded")
}

func TestE2E_MenuLazyTriggerPathAndPreloadedOpen(t *testing.T) {
	menu := Menu(MenuProps{ID: "lzt", TriggerElement: render.HTML(`<button type="button" id="lz-trigger">Open</button>`), LazyPanel: true, Items: []MenuItem{{Label: "Row one"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.getElementById('lz-trigger').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-menu="lzt"] [role="menuitem"]').length === 1 && document.querySelectorAll('[data-hui-menu="lzt"] template').length === 0`, "trigger lazy inflate failed")
	open := string(Menu(MenuProps{ID: "lzo", Label: "View", LazyPanel: true, Items: []MenuItem{{Label: "Mounted row"}}}, nil))
	page := `<span data-open-patch></span>` + strings.Replace(open, `<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="lzo">`, `<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="lzo" open>`, 1)
	ctx2 := openBehavior(t, page, MenuBehaviorName)
	mustPoll(t, ctx2, `document.querySelectorAll('[data-hui-menu="lzo"] [role="menuitem"]').length === 1 && document.querySelectorAll('[data-hui-menu="lzo"] template').length === 0`, "preloaded open lazy menu did not inflate")
}

func TestE2E_MenuCallerOwnedTriggerWiring(t *testing.T) {
	menu := Menu(MenuProps{ID: "tg", TriggerElement: render.HTML(`<button type="button" id="my-trigger">Open</button>`), Items: []MenuItem{{Label: "Row", Href: "/r"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	trio := evalInto[[]string](t, ctx, `[''+document.getElementById('my-trigger').getAttribute('aria-haspopup'), ''+document.getElementById('my-trigger').getAttribute('aria-controls'), ''+document.getElementById('my-trigger').getAttribute('aria-expanded')]`)
	if trio[0] != "menu" || trio[1] != "tg-panel" || trio[2] != "false" {
		t.Fatalf("trigger wiring = %v", trio)
	}
	mustEval(t, ctx, `document.getElementById('my-trigger').click()`)
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Row'`, "trigger click did not focus Row")
	menuSteps(t, ctx, "Escape")
	mustPoll(t, ctx, `document.activeElement === document.getElementById('my-trigger')`, "Escape did not return focus to trigger")
}

func TestE2E_DisclosureMirrorEscapeAndTrap(t *testing.T) {
	d := Disclosure(DisclosureProps{Summary: render.Text("Menu"), Trap: true, Content: render.HTML(`<a id="in-drawer" href="/x">item</a>`)}, nil)
	ctx := openBehavior(t, string(d)+`<a id="outside" href="/y">outside</a>`, DisclosureBehaviorName)
	if got := evalString(t, ctx, `document.querySelector('details[data-hui-disclosure] > summary').getAttribute('aria-expanded')`); got != "false" {
		t.Fatalf("aria-expanded=%q, want false", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-disclosure] > summary').click()`), chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('in-drawer').focus()`), pressKey("Tab"))
	mustPoll(t, ctx, `document.activeElement === document.querySelector('details[data-hui-disclosure] > summary') || document.activeElement === document.getElementById('in-drawer')`, "Tab escaped trap")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('in-drawer').focus()`), pressKey("Escape"))
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-disclosure]').open && document.activeElement === document.querySelector('details[data-hui-disclosure] > summary')`, "Escape did not close and restore")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus()`), pressKey("Tab"))
	mustPoll(t, ctx, `document.activeElement === document.getElementById('outside') || !document.querySelector('details[data-hui-disclosure]').contains(document.activeElement)`, "closed trap pulled focus back")
}

func TestE2E_DisclosureNavigateClosesAndRestores(t *testing.T) {
	ordinary := Disclosure(DisclosureProps{Summary: render.Text("Ordinary"), Open: true, Content: render.Text("c")}, nil)
	persistent := Disclosure(DisclosureProps{Summary: render.Text("Persistent"), PersistKey: "nav.faq", Content: render.Text("c")}, nil)
	ctx := openBehavior(t, string(ordinary)+string(persistent), DisclosureBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-disclosure-persist] > summary').click(); document.querySelector('details:not([data-hui-disclosure-persist]) > summary').click();`)
	mustPoll(t, ctx, `!document.querySelector('details:not([data-hui-disclosure-persist])').open && document.querySelector('details[data-hui-disclosure-persist]').open`, "clicks did not toggle")
	mustEval(t, ctx, `window.dispatchEvent(new Event('gofastr:navigate'))`)
	mustPoll(t, ctx, `document.querySelector('details[data-hui-disclosure-persist]').open`, "navigate did not restore persistent")
	mustEval(t, ctx, `document.querySelector('details:not([data-hui-disclosure-persist]) > summary').click(); window.dispatchEvent(new Event('gofastr:navigate'));`)
	mustPoll(t, ctx, `!document.querySelector('details:not([data-hui-disclosure-persist])').open`, "navigate left ordinary disclosure open")
}

func TestE2E_DisclosureKeepsWidgetLinkOpen(t *testing.T) {
	d := Disclosure(DisclosureProps{Summary: render.Text("Menu"), Open: true, Dismiss: true,
		Content: render.Raw(`<a id="w" href="#search" data-cui-open="palette">Search</a><a id="o" href="#docs">Docs</a>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	mustEval(t, ctx, `document.getElementById('w').click()`)
	time.Sleep(200 * time.Millisecond)
	mustPoll(t, ctx, `document.querySelector('details[data-hui-disclosure]').open`, "widget link closed disclosure")
	mustEval(t, ctx, `document.getElementById('o').click()`)
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-disclosure]').open`, "ordinary link left disclosure open")
}

func TestE2E_TrapInertContainmentAndReleaseOnDetach(t *testing.T) {
	d := Disclosure(DisclosureProps{Summary: render.Text("Menu"), Trap: true, Content: render.HTML(`<a id="in-drawer" href="/x">item</a>`), ID: "the-drawer"}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	const sib = `document.querySelector('body > script').hasAttribute('inert')`
	mustEval(t, ctx, `document.getElementById('the-drawer').setAttribute('open','')`)
	if !evalBool(t, ctx, sib) {
		t.Fatal("open did not inert siblings")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('the-drawer').removeAttribute('open')`), chromedp.Sleep(50*time.Millisecond))
	if evalBool(t, ctx, sib) {
		t.Fatal("close did not release inert")
	}
	mustEval(t, ctx, `document.getElementById('the-drawer').setAttribute('open','')`)
	if !evalBool(t, ctx, sib) {
		t.Fatal("reopen did not inert siblings")
	}
	mustEval(t, ctx, `document.getElementById('the-drawer').remove()`)
	mustPoll(t, ctx, `!`+sib, "detach left siblings inert")
}

func TestE2E_MenuCallerOwnedTriggerKeyboard(t *testing.T) {
	menu := Menu(MenuProps{ID: "tk", TriggerElement: render.HTML(`<button type="button" id="tk-trigger">Open</button>`), Items: []MenuItem{{Label: "Row one"}, {Label: "Sub", Children: []MenuItem{{Label: "Inner"}}}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#tk-trigger`)), chromedp.SendKeys(chromedp.CSS(`#tk-trigger`), "\r"))
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk"]').open && document.activeElement?.textContent.trim() === 'Row one'`, "Enter did not open and focus")
	menuSteps(t, ctx, "Tab")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="tk"]').open`, "Tab inside did not close")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#tk-trigger`)), chromedp.SendKeys(chromedp.CSS(`#tk-trigger`), " "))
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk"]').open`, "Space did not open")
	mustEval(t, ctx, `document.getElementById('tk-trigger').focus()`)
	menuSteps(t, ctx, "Tab")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="tk"]').open`, "Tab on trigger did not close")
	mustEval(t, ctx, `document.getElementById('tk-trigger').click()`)
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Row one'`, "click did not focus Row one")
	menuSteps(t, ctx, "ArrowDown", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk-panel-sub-1"]').open`, "submenu did not open")
	menuSteps(t, ctx, "Tab")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="tk"]').open && !document.querySelector('details[data-hui-menu="tk-panel-sub-1"]').open`, "Tab in submenu did not close chain")
	mustEval(t, ctx, `document.getElementById('tk-trigger').click()`)
	menuSteps(t, ctx, "ArrowDown", "ArrowRight")
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Inner'`, "Inner not focused")
	menuSteps(t, ctx, "Escape")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk"]').open && !document.querySelector('details[data-hui-menu="tk-panel-sub-1"]').open && document.activeElement?.getAttribute('role') === 'menuitem'`, "Escape in submenu wrong")
}

func TestE2E_MenuAnchorTriggerOpensOnSpace(t *testing.T) {
	menu := Menu(MenuProps{ID: "at", TriggerElement: render.HTML(`<a href="#nowhere" id="at-trigger">Open</a>`), Items: []MenuItem{{Label: "Row"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.getElementById('at-trigger').focus()`)
	menuSteps(t, ctx, " ")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="at"]').open && document.activeElement?.textContent.trim() === 'Row'`, "Space did not open anchor trigger")
	if hash := evalString(t, ctx, `location.hash`); hash != "" {
		t.Fatalf("anchor navigated on Space: %q", hash)
	}
}

func TestE2E_MenuSubmenuArrowKeysSwapInRTL(t *testing.T) {
	menu := Menu(MenuProps{ID: "rtl", Label: "Account", Items: []MenuItem{{Label: "Profile"}, {Label: "Palette", Children: []MenuItem{{Label: "Light"}, {Label: "Dark"}}}}}, nil)
	ctx := openBehavior(t, `<div dir="rtl">`+string(menu)+`</div>`, MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="rtl"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Profile'`, "Profile not focused")
	menuSteps(t, ctx, "ArrowDown", "ArrowLeft")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="rtl-panel-sub-1"]').open && document.activeElement?.textContent.trim() === 'Light'`, "RTL ArrowLeft failed")
	menuSteps(t, ctx, "ArrowRight")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="rtl-panel-sub-1"]').open && document.activeElement?.textContent.trim() === 'Palette'`, "RTL ArrowRight failed")
}

func TestE2E_MenuFocusOnOpenFirstRowIsSubmenu(t *testing.T) {
	menu := Menu(MenuProps{ID: "fs", Label: "Account", Items: []MenuItem{{Label: "Palette", Children: []MenuItem{{Label: "Light"}, {Label: "Dark"}}}, {Label: "Later"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="fs"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement === document.querySelector('details[data-hui-menu="fs-panel-sub-0"] > summary') && !document.querySelector('details[data-hui-menu="fs-panel-sub-0"]').open`, "first-row submenu focus/state wrong")
}

func TestE2E_MenuUngroupedRadioSelfChecks(t *testing.T) {
	body := `<details data-hui-disclosure="" data-hui-menu="ug"><summary aria-haspopup="menu" aria-controls="ug-panel">Pick</summary><div data-hui-menu-panel="" id="ug-panel" role="menu"><button aria-checked="true" data-hui-menu-radio="g1" role="menuitemradio" tabindex="-1" type="button"><span>A</span></button><button aria-checked="false" data-hui-menu-radio="g1" role="menuitemradio" tabindex="-1" type="button"><span>B</span></button><button aria-checked="false" role="menuitemradio" tabindex="-1" type="button"><span>U</span></button></div></details>`
	ctx := openBehavior(t, body, MenuBehaviorName)
	clickRow := func(l string) {
		mustEval(t, ctx, `Array.from(document.querySelectorAll('#ug-panel [role="menuitemradio"]')).find(r => r.textContent.trim() === '`+l+`').click()`)
	}
	clickRow("U")
	if got := readMenuRadioStates(t, ctx, `#ug-panel [role="menuitemradio"]`); got["U"] != "true" || got["A"] != "true" || got["B"] != "false" {
		t.Fatalf("after U: %v", got)
	}
	clickRow("B")
	if got := readMenuRadioStates(t, ctx, `#ug-panel [role="menuitemradio"]`); got["B"] != "true" || got["A"] != "false" || got["U"] != "true" {
		t.Fatalf("after B: %v", got)
	}
}

func TestE2E_MenuNestedTriggerButtonRealClick(t *testing.T) {
	menu := Menu(MenuProps{ID: "nb", TriggerHTML: render.HTML(`<button type="button" id="nested-btn">Open user menu</button>`), Items: []MenuItem{{Label: "Profile", Href: "/me"}}}, nil)
	ctx := openBehavior(t, string(menu), DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#nested-btn`)), chromedp.Sleep(150*time.Millisecond))
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="nb"]').open && document.activeElement?.textContent.trim() === 'Profile'`, "first click did not open")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#nested-btn`)), chromedp.Sleep(150*time.Millisecond))
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="nb"]').open`, "second click did not close")
}

func TestE2E_MenuCommandRowCloses(t *testing.T) {
	menu := Menu(MenuProps{ID: "cr", Label: "Record", Items: []MenuItem{
		{Label: "Archive", RPC: "/archive"}, {Label: "More", Children: []MenuItem{{Label: "Purge", RPC: "/purge"}}}, {Label: "Compact", Radio: "density"},
	}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	const root = `document.querySelector('details[data-hui-menu="cr"]')`
	row := func(l string) string {
		return `Array.from(document.querySelectorAll('[data-hui-menu="cr"] [role^="menuitem"]')).find(r => r.textContent.trim() === '` + l + `')`
	}
	open := func() {
		mustEval(t, ctx, root+`.querySelector(':scope > summary').click()`)
		mustPoll(t, ctx, root+`.open`, "menu did not open")
	}
	open()
	mustEval(t, ctx, row("Archive")+`.click()`)
	mustPoll(t, ctx, `!`+root+`.open && document.activeElement === `+root+`.querySelector(':scope > summary')`, "command row did not close and return focus")
	open()
	mustEval(t, ctx, row("More")+`.click()`)
	mustPoll(t, ctx, row("Purge")+`.closest('details').open`, "submenu did not open")
	mustEval(t, ctx, row("Purge")+`.click()`)
	mustPoll(t, ctx, `!`+root+`.open && !`+root+`.querySelector('details[open]')`, "submenu command left chain open")
	open()
	mustEval(t, ctx, row("Compact")+`.click()`)
	time.Sleep(200 * time.Millisecond)
	if !evalBool(t, ctx, root+`.open`) {
		t.Fatal("radio row closed menu")
	}
}

func TestMenuSpaceActivatesLink(t *testing.T) {
	menu := Menu(MenuProps{ID: "links", Label: "Account", Items: []MenuItem{{Label: "Profile", Href: "/profile"}, {Label: "Sign out", Href: "/out"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName, DisclosureBehaviorName)
	mustEval(t, ctx, `window.__linkClicks = 0; document.querySelectorAll('[data-hui-menu="links"] a[role="menuitem"]').forEach(l => l.addEventListener('click', e => { e.preventDefault(); window.__linkClicks++; })); document.querySelector('[data-hui-menu="links"] > summary').click();`)
	mustPoll(t, ctx, `document.activeElement.matches('[data-hui-menu="links"] a[role="menuitem"]')`, "first link not focused")
	prevented := evalBool(t, ctx, `(() => { const e = new KeyboardEvent('keydown', {key: ' ', bubbles: true, cancelable: true}); document.activeElement.dispatchEvent(e); return e.defaultPrevented; })()`)
	if evalInt(t, ctx, `window.__linkClicks`) != 1 || !prevented {
		t.Fatal("Space did not activate link or prevent scroll")
	}
	mustEval(t, ctx, `document.querySelector('[data-hui-menu="links"]').open = true; document.querySelector('[data-hui-menu="links"] a').focus();`)
	menuSteps(t, ctx, "s", "i", "g", "n", " ", "o")
	if evalInt(t, ctx, `window.__linkClicks`) != 1 || menuFocused(t, ctx) != "Sign out" {
		t.Fatal("Space in type-ahead activated link or failed to match Sign out")
	}
}

type menuTabCase struct {
	name      string
	disabled  bool
	trigger   render.HTML
	openFocus string
}

func TestMenuTabClosesFromEveryTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	btn := render.HTML(`<button type="button" id="cmds-trigger">Commands</button>`)
	for _, tc := range []menuTabCase{
		{name: "summary, rows disabled", disabled: true, openFocus: "summary"},
		{name: "summary, rows enabled", openFocus: "Publish"},
		{name: "button, rows disabled", disabled: true, trigger: btn, openFocus: "Commands"},
		{name: "button, rows enabled", trigger: btn, openFocus: "Publish"},
	} {
		for _, back := range []bool{false, true} {
			suffix := ", Tab"
			if back {
				suffix = ", Shift+Tab"
			}
			t.Run(tc.name+suffix, func(t *testing.T) { menuTabCloses(t, tc, back) })
		}
	}
}

func menuTabCloses(t *testing.T, tc menuTabCase, back bool) {
	items := []MenuItem{{Label: "Publish", Href: "/publish", Disabled: tc.disabled}, {Label: "Archive", Href: "/archive", Disabled: tc.disabled}}
	page := `<button type="button" id="before">Before</button>` + string(Menu(MenuProps{ID: "cmds", Label: "Commands", TriggerElement: tc.trigger, Items: items}, nil)) + `<button type="button" id="after">After</button>`
	ctx := openBehavior(t, page, MenuBehaviorName, DisclosureBehaviorName)
	trigger := `details[data-hui-menu="cmds"] > summary`
	if tc.trigger != "" {
		trigger = `#cmds-trigger`
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(trigger)), chromedptest.PressEnter())
	focused := `(() => { const el = document.activeElement; return !el ? '' : el.tagName === 'SUMMARY' ? 'summary' : el.textContent.trim(); })()`
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="cmds"]').open && `+focused+` === `+strconv.Quote(tc.openFocus), "Enter open/focus failed")
	tab := chromedp.KeyEvent(kb.Tab)
	if back {
		tab = chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(chromedp.ModifierShift))
	}
	chromedptest.MustDo(t, ctx, tab)
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="cmds"]').open`, "Tab left menu open")
	if tc.trigger != "" {
		return
	}
	want := "After"
	if back && tc.disabled {
		want = "Before"
	} else if back {
		want = "summary"
	}
	if got := evalString(t, ctx, focused); got != want {
		t.Fatalf("focus = %q, want %q", got, want)
	}
}

// --- Tree & RTL / Type-Ahead ---

func TestE2E_TreeKeyboardContract(t *testing.T) {
	tree := Tree(TreeProps{ID: "kt", Label: "Keyboard tree", Nodes: []TreeNode{
		{ID: "alpha", Label: "alpha", Expanded: true, Children: []TreeNode{{ID: "alpha-one", Label: "beta leaf"}, {ID: "alpha-two", Label: "gamma leaf"}}},
		{ID: "delta", Label: "delta", Children: []TreeNode{{ID: "delta-one", Label: "epsilon leaf"}}},
	}}, nil)
	ctx := openBehavior(t, string(tree), TreeBehaviorName)
	step := func(k, want string) {
		t.Helper()
		dispatchKey(t, ctx, "", k)
		if got := evalString(t, ctx, `document.activeElement?.id || ''`); got != want {
			t.Fatalf("after %s focus = %q, want %q", k, got, want)
		}
	}
	mustEval(t, ctx, `document.getElementById('alpha').focus()`)
	for _, s := range []struct{ k, w string }{
		{"ArrowDown", "alpha-one"}, {"ArrowDown", "alpha-two"}, {"ArrowDown", "delta"}, {"ArrowDown", "delta"},
		{"ArrowUp", "alpha-two"}, {"ArrowDown", "delta"}, {"ArrowRight", "delta"},
	} {
		step(s.k, s.w)
	}
	if evalString(t, ctx, `document.getElementById('delta').getAttribute('aria-expanded')`) != "true" {
		t.Fatal("ArrowRight did not expand delta")
	}
	for _, s := range []struct{ k, w string }{{"ArrowDown", "delta-one"}, {"Home", "alpha"}, {"End", "delta-one"}, {"ArrowLeft", "delta"}, {"ArrowLeft", "delta"}} {
		step(s.k, s.w)
	}
	if evalString(t, ctx, `document.getElementById('delta').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("ArrowLeft did not collapse delta")
	}
	mustEval(t, ctx, `document.getElementById('alpha').focus()`)
	step("d", "delta")
	step("ArrowRight", "delta")
	time.Sleep(900 * time.Millisecond)
	step("b", "alpha-one")
}

func TestE2E_TreeToggleClickAndRovingTabindex(t *testing.T) {
	tree := Tree(TreeProps{ID: "ct", Label: "Click tree", Nodes: []TreeNode{
		{ID: "one", Label: "one", Children: []TreeNode{{ID: "one-a", Label: "one-a"}}}, {ID: "two", Label: "two"},
	}}, nil)
	ctx := openBehavior(t, string(tree), TreeBehaviorName)
	mustEval(t, ctx, `document.querySelector('#one [data-hui-tree-toggle]').click()`)
	if !evalBool(t, ctx, `document.getElementById('one').getAttribute('aria-expanded') === 'true' && document.querySelector('#one > [role="group"]').getAttribute('hidden') === null && document.activeElement.id === 'one'`) {
		t.Fatal("toggle click failed")
	}
	mustEval(t, ctx, `document.getElementById('two').querySelector('span').dispatchEvent(new MouseEvent('click',{bubbles:true}))`)
	if evalString(t, ctx, `document.getElementById('two').getAttribute('tabindex')`) != "0" {
		t.Fatal("row click did not move roving tabindex")
	}
	mustEval(t, ctx, `document.querySelector('#one > div > span').dispatchEvent(new MouseEvent('click',{bubbles:true}))`)
	if evalString(t, ctx, `document.getElementById('one').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("branch label click did not collapse")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`#one > div > button[data-hui-tree-toggle]`)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#one > [role="group"]').click()`),
	)
	if evalString(t, ctx, `document.getElementById('one').getAttribute('aria-expanded')`) != "true" {
		t.Fatal("group gutter click collapsed parent")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`#one-a > div > span`)),
		chromedp.Click(chromedp.CSS(`#one > div > button[data-hui-tree-toggle]`)),
		chromedp.Evaluate[chromedp.Void](`(() => { const br = document.getElementById('one'), ch = document.getElementById('one-a'); br.setAttribute('aria-expanded', 'true'); br.querySelector(':scope > [role="group"]').removeAttribute('hidden'); br.setAttribute('tabindex', '-1'); ch.setAttribute('tabindex', '0'); window.__gofastr._moduleScanners['headless-tree'](document.getElementById('ct')); })()`),
	)
	if got := evalString(t, ctx, `document.querySelector('#ct [role="treeitem"][tabindex="0"]')?.id || ''`); got != "one" {
		t.Fatalf("restored tabindex=0 on %q, want one", got)
	}
}

func TestE2E_TreeLazyLoadFiresTheRpc(t *testing.T) {
	tree := Tree(TreeProps{ID: "lz", Label: "Lazy tree", LazySignalPrefix: "lz-tree", Nodes: []TreeNode{{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor"}}}, nil)
	var hits int
	_, ctx := openBehaviorMux(t, string(tree), func(mux *http.ServeMux) {
		mux.HandleFunc("/tree/vendor", func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<li id="vendor-a" role="treeitem" aria-level="2" aria-posinset="1" aria-setsize="1" tabindex="-1"><div><span>vendor-a.go</span></div></li>`)
		})
	}, TreeBehaviorName)
	mustEval(t, ctx, `document.getElementById('vendor').focus()`)
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelectorAll('#vendor > [role="group"] > [role="treeitem"]').length === 1`, "lazy RPC did not populate")
	if hits == 0 {
		t.Fatal("lazy endpoint never hit")
	}
	dispatchKey(t, ctx, "", "ArrowDown")
	if got := evalString(t, ctx, `document.activeElement.id`); got != "vendor-a" {
		t.Fatalf("ArrowDown focused %q, want vendor-a", got)
	}
}

func TestE2E_TreeSaysNothingInEnglishInTheDOM(t *testing.T) {
	ctx := openBehavior(t, string(Tree(TreeProps{ID: "quiet", Label: "Quiet", Nodes: []TreeNode{{ID: "a", Label: "a"}}}, nil)), TreeBehaviorName)
	hasNone(t, evalString(t, ctx, `document.body.innerText`), "Loading", "Expanded", "Collapsed")
}

func TestTreeBranchEnterFollowsLink(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		node := TreeNode{ID: "docs", Label: "Docs", Href: "/docs", Children: []TreeNode{{ID: "guide", Label: "Guide", Href: "/guide"}}}
		if lazy {
			node.Children, node.LazyPath = nil, "/__hui/ok"
		}
		ctx := openBehavior(t, string(Tree(TreeProps{ID: "nav", Label: "Documentation", LazySignalPrefix: "children", Nodes: []TreeNode{node}}, nil)), TreeBehaviorName)
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`window.__followed = 0; document.querySelector('#docs a').addEventListener('click', e => { e.preventDefault(); window.__followed++; });`),
			chromedp.Focus(chromedp.ID(`docs`)), chromedptest.PressEnter(),
		)
		if evalInt(t, ctx, `window.__followed`) != 1 || evalBool(t, ctx, `document.getElementById('docs').getAttribute('aria-expanded') === 'true'`) {
			t.Fatalf("lazy=%v Enter failed", lazy)
		}
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(" "))
		if evalInt(t, ctx, `window.__followed`) != 1 || !evalBool(t, ctx, `document.getElementById('docs').getAttribute('aria-expanded') === 'true'`) {
			t.Fatalf("lazy=%v Space failed", lazy)
		}
	}
}

func TestE2E_TreeArrowsFlipInRTL(t *testing.T) {
	tree := Tree(TreeProps{ID: "rt", Label: "Files", Nodes: []TreeNode{{ID: "r-branch", Label: "Branch", Children: []TreeNode{{ID: "r-leaf", Label: "Leaf"}}}, {ID: "r-other", Label: "Other"}}}, nil)
	ctx := openBehavior(t, `<div dir="rtl">`+string(tree)+`</div>`, TreeBehaviorName)
	mustFocus(t, ctx, `#r-branch`)
	for _, s := range []struct{ key, want string }{{kb.ArrowLeft, "r-branch:true"}, {kb.ArrowLeft, "r-leaf:true"}, {kb.ArrowRight, "r-branch:true"}, {kb.ArrowRight, "r-branch:false"}} {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(s.key))
		mustPollf(t, ctx, `document.activeElement.id + ':' + document.getElementById('r-branch').getAttribute('aria-expanded') === '`+s.want+`'`, "RTL tree step want %s", s.want)
	}
}

func TestE2E_TreeIsOneTabStop(t *testing.T) {
	tree := Tree(TreeProps{ID: "nav", Label: "Files", Nodes: []TreeNode{{ID: "a", Label: "A", Href: "/a"}, {ID: "b", Label: "B", Href: "/b"}}}, nil)
	ctx := openBehavior(t, string(tree)+`<button id="after">after</button>`, TreeBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`a`)), chromedp.KeyEvent("\t"))
	if got := evalString(t, ctx, `document.activeElement.id || document.activeElement.outerHTML.slice(0, 60)`); got != "after" {
		t.Fatalf("Tab landed on %q, want after", got)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#a a').addEventListener('click', (e) => { e.preventDefault(); window.__followed = true; })`),
		chromedp.Focus(chromedp.ID(`a`)), chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `window.__followed === true`, "Enter did not follow treeitem link")
}

func TestE2E_ThemeRadiosFlipInRTL(t *testing.T) {
	body := `<div dir="rtl"><div data-hui-theme-toggle role="radiogroup" aria-label="Theme"><button id="o-light" type="button" role="radio" data-hui-theme-option="light">L</button><button id="o-dark" type="button" role="radio" data-hui-theme-option="dark">D</button><button id="o-auto" type="button" role="radio" data-hui-theme-option="auto">A</button></div></div>`
	ctx := openBehavior(t, body, NavigationBehaviorName)
	mustFocus(t, ctx, `#o-light`)
	for _, s := range []struct{ key, want string }{{kb.ArrowLeft, "o-dark"}, {kb.ArrowRight, "o-light"}, {kb.ArrowDown, "o-dark"}} {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(s.key))
		if got := evalString(t, ctx, `document.activeElement.id`); got != s.want {
			t.Fatalf("got %q, want %q", got, s.want)
		}
	}
}

func TestE2E_MenuTypeaheadRepeatedLetterCycles(t *testing.T) {
	menu := Menu(MenuProps{ID: "ta", Label: "Go", Items: []MenuItem{{Label: "Alpha", Href: "/a"}, {Label: "Beta", Href: "/b"}, {Label: "Bravo", Href: "/c"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="ta"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement?.getAttribute('role') === 'menuitem'`, "open did not focus row")
	menuSteps(t, ctx, "b", "b")
	if got := menuFocused(t, ctx); got != "Bravo" {
		t.Fatalf("b,b = %q, want Bravo", got)
	}
	menuSteps(t, ctx, "b")
	if got := menuFocused(t, ctx); got != "Beta" {
		t.Fatalf("third b = %q, want Beta", got)
	}
}

func TestE2E_TreeTypeaheadRepeatedLetterCycles(t *testing.T) {
	tree := Tree(TreeProps{ID: "tt", Label: "Files", Nodes: []TreeNode{{ID: "n-alpha", Label: "Alpha"}, {ID: "n-beta", Label: "Beta"}, {ID: "n-bravo", Label: "Bravo"}}}, nil)
	ctx := openBehavior(t, string(tree), TreeBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`n-alpha`)), chromedp.KeyEvent("b"), chromedp.KeyEvent("b"))
	if got := evalString(t, ctx, `document.activeElement.id`); got != "n-bravo" {
		t.Fatalf("b,b = %q, want n-bravo", got)
	}
}

const (
	keptRoutes       = `<script type="application/json" id="gofastr-routes">[{"path":"/p1"},{"path":"/p2"}]</script>`
	pageScrollLocked = `document.documentElement.style.overflow === 'hidden'`
)

func tabsStrip(name string, labels ...string) render.HTML {
	tabs := make([]Tab, len(labels))
	for i, l := range labels {
		tabs[i] = Tab{Label: l, Panel: render.Text(l + " panel")}
	}
	return Tabs(TabsProps{Name: name, Tabs: tabs, StateAttrs: true}, nil)
}

func TestE2E_ThemeToggleArrivingAsASwapRootIsInitialised(t *testing.T) {
	toggleGroup := `<div data-hui-theme-toggle="" role="radiogroup" aria-label="Colour scheme">` +
		`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="light">Light</button>` +
		`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="auto">Auto</button>` +
		`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="dark">Dark</button></div>`
	body := `<a id="top" href="#main" data-hui-back-to-top="">Top</a><div id="isle" data-cui-signal="theme" data-cui-signal-mode="html"><p id="before">before</p></div><a id="swap" href="?theme=1" data-cui-rpc="/__hui/theme" data-cui-rpc-method="GET" data-cui-rpc-signal="theme">Swap</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/theme", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, toggleGroup)
		})
	}, NavigationBehaviorName)
	mustClick(t, ctx, `#swap`)
	mustPoll(t, ctx, `(() => { const opt = document.querySelector('[data-hui-theme-option="auto"]'); return !!opt && opt.getAttribute('aria-checked') === 'true'; })()`, "toggle group swap root never initialised")
}

func TestE2E_ChordSkipsRichTextEditors(t *testing.T) {
	page := `<div data-hui-shortcut-focus="/" data-hui-shortcut-target="#q"><input id="q" name="q"></div>` +
		`<button type="button" data-hui-shortcut-click="k" onclick="window.__k=(window.__k||0)+1">K</button>` +
		`<button type="button" data-hui-shortcut-click="?" onclick="window.__help=(window.__help||0)+1">Help</button>` +
		`<div id="ed" contenteditable="true">draft</div><div id="tb" role="textbox" tabindex="0">draft</div>`
	ctx := openBehavior(t, page, NavigationBehaviorName)
	press := func(target, init string) string {
		return `document.getElementById('` + target + `').focus(); document.getElementById('` + target + `').dispatchEvent(new KeyboardEvent('keydown',{` + init + `,bubbles:true,cancelable:true}));`
	}
	mustEval(t, ctx, press("ed", `key:'/'`)+`window.__ed = document.activeElement === document.getElementById('ed');`+
		press("tb", `key:'/'`)+`window.__tb = document.activeElement === document.getElementById('tb');`+
		`document.body.focus(); document.activeElement.blur && document.activeElement.blur();`+
		`document.dispatchEvent(new KeyboardEvent('keydown',{key:'K',shiftKey:true,bubbles:true,cancelable:true}));`+
		`document.dispatchEvent(new KeyboardEvent('keydown',{key:'?',shiftKey:true,bubbles:true,cancelable:true}));`)
	got := evalInto[struct {
		Ed, Tb  bool
		K, Help int
	}](t, ctx, `({ed: window.__ed, tb: window.__tb, k: window.__k||0, help: window.__help||0})`)
	if !got.Ed || !got.Tb || got.K != 0 || got.Help != 1 {
		t.Fatalf("chord results = %+v", got)
	}
}

func TestE2E_ChordMatchesAliasesAndMacOptionCode(t *testing.T) {
	page := `<button type="button" data-hui-shortcut-click="Alt+R" onclick="window.__altR=(window.__altR||0)+1">Refresh</button>` +
		`<button type="button" data-hui-shortcut-click="Opt+K" onclick="window.__optK=(window.__optK||0)+1">OptK</button>` +
		`<button type="button" data-hui-shortcut-click="Esc" onclick="window.__esc=(window.__esc||0)+1">Esc</button>` +
		`<button type="button" data-hui-shortcut-click="Space" onclick="window.__space=(window.__space||0)+1">Space</button>` +
		`<button type="button" data-hui-shortcut-click="Up" onclick="window.__up=(window.__up||0)+1">Up</button>`
	ctx := openBehavior(t, page, NavigationBehaviorName)
	mustEval(t, ctx,
		`document.dispatchEvent(new KeyboardEvent('keydown',{key:'®',code:'KeyR',altKey:true,bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'‰',code:'KeyR',altKey:true,shiftKey:true,bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'˚',code:'KeyK',altKey:true,bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',code:'Escape',bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:' ',code:'Space',bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowUp',code:'ArrowUp',bubbles:true,cancelable:true}));`)
	got := evalInto[struct{ AltR, OptK, Esc, Space, Up int }](t, ctx, `({altR: window.__altR||0, optK: window.__optK||0, esc: window.__esc||0, space: window.__space||0, up: window.__up||0})`)
	if got.AltR != 1 || got.OptK != 1 || got.Esc != 1 || got.Space != 1 || got.Up != 1 {
		t.Fatalf("alias chord counts = %+v, want all 1", got)
	}
}

func TestBackToTopThresholdTracksPage(t *testing.T) {
	page := func(threshold int) string {
		return fmt.Sprintf(`<a href="#" data-hui-back-to-top data-hui-back-to-top-threshold="%d">Top</a>`, threshold)
	}
	b := startBehaviorServer(t, page(950), func(mux *http.ServeMux) {
		mux.HandleFunc("/next", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<main>`+page(130)+page(370)+`</main>`)
		})
		mux.HandleFunc("/empty", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<main id="empty">No links</main>`)
		})
	})
	ctx := behaviorPage(t, b)
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel')?.style.height === '950px'`, "initial threshold not armed")
	for _, next := range []struct {
		path string
		want int
	}{{"/next", 370}, {"/empty", 0}} {
		mustEval(t, ctx, `window.__gofastr.navigate('`+next.path+`')`)
		mustPollf(t, ctx, fmt.Sprintf(`location.pathname === %q && document.getElementById('cui-backtotop-sentinel').style.height === '%dpx'`, next.path, next.want), "%s threshold != %d", next.path, next.want)
	}
}

func TestBackToTopRemovalLowersThreshold(t *testing.T) {
	chromedptest.Parallel(t)
	for _, thresholds := range [][2]int{{100, 800}, {170, 640}} {
		t.Run(fmt.Sprint(thresholds), func(t *testing.T) {
			page := fmt.Sprintf(`<a href="#" data-hui-back-to-top data-hui-back-to-top-threshold="%d">Top</a><div data-cui-signal="threshold" data-cui-signal-mode="html"><a href="#" data-hui-back-to-top data-hui-back-to-top-threshold="%d">Top</a></div>`, thresholds[0], thresholds[1])
			ctx := behaviorPage(t, startBehaviorServer(t, page))
			mustPoll(t, ctx, fmt.Sprintf(`document.getElementById('cui-backtotop-sentinel')?.style.height === '%dpx'`, thresholds[1]), "initial threshold not armed")
			mustEval(t, ctx, `window.__gofastr.setSignal('threshold', '')`)
			mustPollf(t, ctx, fmt.Sprintf(`document.getElementById('cui-backtotop-sentinel').style.height === '%dpx'`, thresholds[0]), "removal did not lower to %d", thresholds[0])
			mustEval(t, ctx, `document.querySelector('[data-hui-back-to-top]').remove()`)
			mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel').style.height === '0px'`, "final removal did not clear threshold")
		})
	}
}

func TestBackToTopReattachedLinkRearms(t *testing.T) {
	ctx := behaviorPage(t, startBehaviorServer(t, `<a id="low" href="#" data-hui-back-to-top data-hui-back-to-top-threshold="100">Low</a><a id="high" href="#" data-hui-back-to-top data-hui-back-to-top-threshold="800">High</a>`))
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel')?.style.height === '800px'`, "initial threshold not armed")
	mustEval(t, ctx, `window.detachedTop = document.getElementById('high'); window.detachedTop.remove()`)
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel').style.height === '100px'`, "removing 800px link did not lower threshold")
	mustEval(t, ctx, `document.querySelector('main').append(window.detachedTop)`)
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel').style.height === '800px'`, "reattached 800px link ignored")
}

func TestBackToTopUsesLatestIntersectionEntry(t *testing.T) {
	b := startBehaviorServer(t, `<a id="top" href="#" data-hui-back-to-top data-hui-back-to-top-threshold="200">Top</a>`)
	ctx := freshBehaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `(() => {
				const RealIO = window.IntersectionObserver;
				window.IntersectionObserver = class extends RealIO {
					constructor(cb, opts) { super(cb, opts); this.__cb = cb; }
					observe(target) {
						if (target && target.id === 'cui-backtotop-sentinel') {
							window.__bttFire = (entries) => this.__cb(entries, this);
						}
						return super.observe(target);
					}
				};
			})();`})
			return err
		}),
		chromedp.Navigate(b.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	mustPoll(t, ctx, `typeof window.__bttFire === 'function'`, "back-to-top observer never armed")
	mustEval(t, ctx, `window.__bttFire([{ isIntersecting: true }, { isIntersecting: false }])`)
	if !evalInto[bool](t, ctx, `document.getElementById('top').hasAttribute('data-hui-back-to-top-visible')`) {
		t.Fatal("back-to-top stayed hidden after a multi-entry callback ending in not-intersecting")
	}
	mustEval(t, ctx, `window.__bttFire([{ isIntersecting: false }, { isIntersecting: true }])`)
	if evalInto[bool](t, ctx, `document.getElementById('top').hasAttribute('data-hui-back-to-top-visible')`) {
		t.Fatal("back-to-top stayed visible after a multi-entry callback ending in intersecting")
	}
}

func TestE2E_TabsKeyboardContract(t *testing.T) {
	ctx := openBehavior(t, string(tabsStrip("kb", "General", "Secrets", "Advanced")), TabsBehaviorName)
	mustEval(t, ctx, `document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`)
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'Secrets' && document.activeElement.textContent === 'Secrets'`, "ArrowRight did not move selection and focus")
	dispatchKey(t, ctx, "", "End")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'Advanced'`, "End did not select last tab")
	dispatchKey(t, ctx, "", "Home")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'General'`, "Home did not select first tab")
	idx := evalInto[[]int](t, ctx, `Array.from(document.querySelectorAll('[data-hui-tabs] [role="tab"]')).map(t => t.tabIndex)`)
	if len(idx) != 3 || idx[0] != 0 || idx[1] != -1 || idx[2] != -1 {
		t.Fatalf("roving tabindex = %v, want [0 -1 -1]", idx)
	}
}

func dispatchModKeyPrevented(t *testing.T, ctx context.Context, selector, key, mod string) bool {
	t.Helper()
	target := `document.activeElement`
	if selector != "" {
		target = fmt.Sprintf(`document.querySelector(%q)`, selector)
	}
	return evalInto[bool](t, ctx, fmt.Sprintf(
		`(() => { const e = new KeyboardEvent('keydown', { key: %q, %s: true, bubbles: true, cancelable: true }); %s.dispatchEvent(e); return e.defaultPrevented; })()`,
		key, mod, target))
}

func assertModsIgnored(t *testing.T, ctx context.Context, selector string, keys ...string) {
	t.Helper()
	for _, mod := range []string{"altKey", "ctrlKey", "metaKey"} {
		for _, key := range keys {
			if dispatchModKeyPrevented(t, ctx, selector, key, mod) {
				t.Errorf("%s+%s was prevented", mod, key)
			}
		}
	}
}

func assertComboboxModifiedKeys(t *testing.T) {
	t.Helper()
	box := `<form id="cf" action="/nowhere" method="post">` +
		string(Combobox(ComboboxProps{ID: "mc", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}}}, nil)) +
		`</form>`
	ctx := openBehavior(t, box, ComboboxBehaviorName)
	mustEval(t, ctx, `window.__sub = 0; document.getElementById('cf').addEventListener('submit', e => { e.preventDefault(); window.__sub++; });`)
	mustClick(t, ctx, `#mc`)
	mustPoll(t, ctx, `document.getElementById('mc').getAttribute('aria-expanded') === 'true'`, "combobox did not open")

	// Alt+ArrowDown and Alt+ArrowUp open the listbox (ARIA Authoring Practices).
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	mustPoll(t, ctx, `document.getElementById('mc').getAttribute('aria-expanded') === 'false'`, "Escape did not close combobox")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown, chromedp.KeyModifiers(chromedp.ModifierAlt)))
	mustPoll(t, ctx, `document.getElementById('mc').getAttribute('aria-expanded') === 'true'`, "Alt+ArrowDown did not open combobox")
	if got := evalString(t, ctx, `document.getElementById(document.getElementById('mc').getAttribute('aria-activedescendant') || '')?.textContent || ''`); got != "Alpha" {
		t.Fatalf("Alt+ArrowDown active option = %q, want Alpha", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	mustPoll(t, ctx, `document.getElementById('mc').getAttribute('aria-expanded') === 'false'`, "second Escape did not close combobox")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowUp, chromedp.KeyModifiers(chromedp.ModifierAlt)))
	mustPoll(t, ctx, `document.getElementById('mc').getAttribute('aria-expanded') === 'true'`, "Alt+ArrowUp did not open combobox")
	if got := evalString(t, ctx, `document.getElementById(document.getElementById('mc').getAttribute('aria-activedescendant') || '')?.textContent || ''`); got != "Beta" {
		t.Fatalf("Alt+ArrowUp active option = %q, want Beta", got)
	}

	// Ctrl/Meta+ArrowUp/Down, Alt+Left/Right, and Alt/Ctrl/Meta+Home/End are ignored.
	assertModsIgnored(t, ctx, `#mc`, "ArrowLeft", "ArrowRight", "Home", "End")
	for _, mod := range []string{"ctrlKey", "metaKey"} {
		for _, key := range []string{"ArrowDown", "ArrowUp"} {
			if dispatchModKeyPrevented(t, ctx, `#mc`, key, mod) {
				t.Errorf("combobox prevented %s+%s", mod, key)
			}
		}
	}

	// Ctrl+Enter and Meta+Enter pick the active option without submitting the form.
	for _, tc := range []struct {
		name string
		mod  chromedp.Modifier
		want string
	}{
		{"Ctrl+Enter", chromedp.ModifierCtrl, "Alpha"},
		{"Meta+Enter", chromedp.ModifierMeta, "Beta"},
	} {
		mustEval(t, ctx, `(() => { const el = document.getElementById('mc'); el.value = ''; el.blur(); el.focus(); })()`)
		mustPoll(t, ctx, `document.getElementById('mc').getAttribute('aria-expanded') === 'true'`, tc.name+": combobox not open")
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown))
		if tc.want == "Beta" {
			chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown))
		}
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(tc.mod)))
		if got, subs := evalString(t, ctx, `document.getElementById('mc').value`), evalInt(t, ctx, `window.__sub`); got != tc.want || subs != 0 {
			t.Errorf("%s: value=%q submits=%d, want value=%q submits=0", tc.name, got, subs, tc.want)
		}
	}
}

func assertTagInputModifiedEnter(t *testing.T) {
	t.Helper()
	body := `<form id="tf" action="/nowhere" method="post">` +
		string(TagInput(TagInputProps{Name: "tags", Label: "Tags"}, nil)) +
		`</form>`
	ctx := openBehavior(t, body, CollectionsBehaviorName)
	mustEval(t, ctx, `window.__sub = 0; document.getElementById('tf').addEventListener('submit', e => { e.preventDefault(); window.__sub++; });`)
	for _, tc := range []struct {
		name, tag string
		mod       chromedp.Modifier
	}{
		{"Ctrl+Enter", "alpha", chromedp.ModifierCtrl},
		{"Meta+Enter", "beta", chromedp.ModifierMeta},
	} {
		chromedptest.MustDo(t, ctx,
			chromedp.Focus(`[data-hui-tag-input-field]`),
			chromedp.SendKeys(`[data-hui-tag-input-field]`, tc.tag),
			chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(tc.mod)),
		)
		got := evalString(t, ctx, `[...document.querySelectorAll('input[type="hidden"][name="tags"]')].map(i => i.value).join(',')`)
		if subs := evalInt(t, ctx, `window.__sub`); !strings.Contains(got, tc.tag) || subs != 0 {
			t.Errorf("%s: tags=%q submits=%d, want tag %q with submits=0", tc.name, got, subs, tc.tag)
		}
	}
}

func TestE2E_ModifiedArrowKeysIgnoredByControls(t *testing.T) {
	t.Run("tabs", func(t *testing.T) {
		ctx := openBehavior(t, string(tabsStrip("mod", "General", "Secrets", "Advanced")), TabsBehaviorName)
		mustEval(t, ctx, `document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`)
		assertModsIgnored(t, ctx, "", "ArrowLeft", "ArrowRight", "Home", "End")
		if got := evalString(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent`); got != "General" {
			t.Fatalf("modified arrow changed tab to %q", got)
		}
	})
	t.Run("tree", func(t *testing.T) {
		tree := Tree(TreeProps{ID: "mt", Label: "Tree", Nodes: []TreeNode{
			{ID: "a", Label: "alpha", Expanded: true, Children: []TreeNode{{ID: "a1", Label: "beta"}}},
			{ID: "b", Label: "delta"},
		}}, nil)
		ctx := openBehavior(t, string(tree), TreeBehaviorName)
		mustEval(t, ctx, `document.getElementById('a').focus()`)
		assertModsIgnored(t, ctx, "", "ArrowLeft", "ArrowRight", "ArrowDown", "ArrowUp", "Home", "End")
		if got := evalString(t, ctx, `document.activeElement.id + ':' + document.getElementById('a').getAttribute('aria-expanded')`); got != "a:true" {
			t.Fatalf("modified arrow changed tree state to %q", got)
		}
		// Non-navigation activation keys (Enter, Space) keep main behaviour under modifiers.
		if !dispatchModKeyPrevented(t, ctx, "", "Enter", "ctrlKey") || evalString(t, ctx, `document.getElementById('a').getAttribute('aria-expanded')`) != "false" {
			t.Fatalf("Ctrl+Enter did not toggle tree node")
		}
		if !dispatchModKeyPrevented(t, ctx, "", " ", "metaKey") || evalString(t, ctx, `document.getElementById('a').getAttribute('aria-expanded')`) != "true" {
			t.Fatalf("Meta+Space did not toggle tree node")
		}
	})
	t.Run("menu", func(t *testing.T) {
		ctx := openBehavior(t, string(Menu(MenuProps{ID: "mm", Label: "Account", Items: menuE2EItems()}, nil)), MenuBehaviorName, DisclosureBehaviorName)
		mustEval(t, ctx, `document.querySelector('details[data-hui-menu="mm"] > summary').click()`)
		mustPoll(t, ctx, `document.activeElement?.getAttribute('role') === 'menuitem'`, "menu did not focus first item")
		menuSteps(t, ctx, "ArrowDown", "ArrowRight")
		assertModsIgnored(t, ctx, "", "ArrowLeft", "ArrowRight", "ArrowDown", "ArrowUp", "Home", "End")
		if !evalBool(t, ctx, `document.querySelector('details[data-hui-menu="mm-panel-sub-1"]').open`) || menuFocused(t, ctx) != "Light" {
			t.Fatalf("modified arrow changed menu submenu state: focus=%q", menuFocused(t, ctx))
		}
		// Non-navigation Tab keeps main behaviour (closes menu chain without preventDefault).
		if dispatchModKeyPrevented(t, ctx, "", "Tab", "ctrlKey") {
			t.Fatalf("Ctrl+Tab should not preventDefault")
		}
		if evalBool(t, ctx, `document.querySelector('details[data-hui-menu="mm"]').open`) {
			t.Fatalf("Ctrl+Tab did not close menu chain")
		}
	})
	t.Run("resizable", func(t *testing.T) {
		ctx := openBehavior(t, resizableE2EMarkup(), "headless-resizable")
		mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px'`, "initial size != 780px")
		mustClick(t, ctx, `#rz [data-hui-resizable-preset="320"]`)
		mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '320px'`, "preset 320px failed")
		assertModsIgnored(t, ctx, `#rz [data-hui-resizable-handle]`, "ArrowLeft", "ArrowRight", "Home", "End")
		if got := evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]').textContent`); got != "320px" {
			t.Fatalf("modified arrow resized pane to %q", got)
		}
		if !dispatchModKeyPrevented(t, ctx, `#rz [data-hui-resizable-handle]`, "ArrowRight", "shiftKey") {
			t.Fatal("Shift+ArrowRight was not handled by resizable")
		}
		mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '480px'`, "Shift+ArrowRight did not resize by 4x step")
	})
	t.Run("sortablelist", func(t *testing.T) {
		body := string(SortableList(SortableListProps{ID: "ms", Label: "Order", Items: []SortableItem{
			{Key: "a", Label: "Alpha"}, {Key: "b", Label: "Beta"},
		}}, nil))
		ctx := openBehavior(t, body, SortableListBehaviorName)
		mustEval(t, ctx, `document.querySelector('[data-hui-sort-key="a"]').focus()`)
		dispatchKey(t, ctx, "", " ")
		mustPoll(t, ctx, `document.querySelector('[data-hui-sort-key="a"]').classList.contains('is-grabbed')`, "Space did not grab item")
		assertModsIgnored(t, ctx, "", "ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight")
		if got := evalString(t, ctx, `[...document.querySelectorAll('[data-hui-sortable-item]')].map(e => e.getAttribute('data-hui-sort-key')).join(',')`); got != "a,b" {
			t.Fatalf("modified arrow reordered list to %q", got)
		}
	})
	t.Run("combobox", assertComboboxModifiedKeys)
	t.Run("taginput", assertTagInputModifiedEnter)
}

func TestE2E_TabsArrowsSwapInRTL(t *testing.T) {
	ctx := openBehavior(t, `<div dir="rtl">`+string(tabsStrip("rtl", "One", "Two"))+`</div>`, TabsBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`), pressKey("ArrowLeft"))
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'Two'`, "ArrowLeft (RTL) failed")
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'One'`, "ArrowRight (RTL) failed")
}

func TestE2E_TabsInsertedStripArmedOnceSingleListener(t *testing.T) {
	ctx := openBehavior(t, string(tabsStrip("first", "A", "B")), TabsBehaviorName)
	mustEval(t, ctx, `(() => { window.__kdCount = 0; const orig = document.addEventListener.bind(document); document.addEventListener = function (t) { if (t === 'keydown') window.__kdCount++; return orig.apply(this, arguments); }; const d = document.createElement('div'); d.innerHTML = `+strconv.Quote(string(tabsStrip("second", "X", "Y")))+`; document.body.appendChild(d.firstElementChild); })()`)
	mustPoll(t, ctx, `!!document.querySelector('[data-hui-tabs] [aria-selected="true"][data-cui-signal-set^="second"]') || document.querySelectorAll('[data-hui-tabs]').length === 2`, "inserted strip never arrived")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('[data-hui-tabs]')[1].querySelector('[role="tab"][tabindex="0"]').focus()`), pressKey("ArrowRight"))
	mustPoll(t, ctx, `Array.from(document.querySelectorAll('[data-hui-tabs]')[1].querySelectorAll('[role="tab"]')).some(t => t.textContent === 'Y' && t.getAttribute('aria-selected') === 'true')`, "inserted strip never armed")
	if n := evalInt(t, ctx, `window.__kdCount`); n != 0 {
		t.Fatalf("%d document keydown listeners added on insertion, want 0", n)
	}
}

func TestE2E_TabsVacateRestoreOnShowRoundTrip(t *testing.T) {
	strip := Tabs(TabsProps{Name: "vac", VacateHidden: true, StateAttrs: true, Tabs: []Tab{
		{Label: "One", Panel: render.HTML(`<p id="vac-p1">First panel body</p>`)},
		{Label: "Two", Panel: render.HTML(`<p id="vac-p2">Second panel body</p>`)},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	mustPoll(t, ctx, `document.getElementById('vac-panel-1')?.children.length === 0 && document.querySelector('script[data-hui-tabs-stash]') !== null`, "hidden panel not vacated")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`), pressKey("ArrowRight"), chromedp.Sleep(200*time.Millisecond))
	mustPoll(t, ctx, `document.getElementById('vac-panel-1').querySelector('#vac-p2') !== null && document.querySelector('script[data-hui-tabs-stash]') === null`, "vacated panel not restored")
	chromedptest.MustDo(t, ctx, pressKey("ArrowLeft"), chromedp.Sleep(150*time.Millisecond), pressKey("ArrowRight"), chromedp.Sleep(150*time.Millisecond))
	if n := evalInt(t, ctx, `document.querySelectorAll('#vac-panel-1 #vac-p2').length`); n != 1 {
		t.Fatalf("restored panel carries %d copies, want 1", n)
	}
}

func TestE2E_TabsDisabledTabIgnoresClicks(t *testing.T) {
	strip := Tabs(TabsProps{Name: "dis", StateAttrs: true, Tabs: []Tab{
		{Label: "General", Panel: render.Text("General panel")},
		{Label: "Locked", Panel: render.Text("Locked panel"), Disabled: true},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`dis-tab-1`)), chromedp.Sleep(200*time.Millisecond))
	got := evalInto[struct{ Selected, Signal, Hash string }](t, ctx, `({selected: document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent, signal: String(window.__gofastr.getSignal('dis')), hash: location.hash})`)
	if got.Selected != "General" || got.Signal == "1" || got.Hash != "" {
		t.Fatalf("click on disabled tab acted: %+v", got)
	}
}

func TestDisabledTabArrowsKeepOrder(t *testing.T) {
	for _, dir := range []string{"ltr", "rtl"} {
		page := `<div dir="` + dir + `">` + string(Tabs(TabsProps{Name: "disabled", Active: 1,
			Tabs: []Tab{{Label: "First"}, {Label: "Blocked", Disabled: true}, {Label: "Next"}, {Label: "Last"}}}, nil)) + `</div>`
		ctx := openBehavior(t, page, TabsBehaviorName)
		for _, key := range []string{"ArrowLeft", "ArrowRight"} {
			want := "First"
			if (key == "ArrowRight") != (dir == "rtl") {
				want = "Next"
			}
			var got string
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[aria-disabled="true"]').focus()`), pressKey(key), chromedptest.EvalInto(`document.activeElement.textContent`, &got))
			if got != want {
				t.Errorf("%s %s: focused %q, want %q", dir, key, got, want)
			}
		}
	}
}

func TestE2E_TabsPanelsFollowSelection(t *testing.T) {
	strip := Tabs(TabsProps{Name: "pf", Tabs: []Tab{
		{Label: "General", Panel: render.Text("General panel")},
		{Label: "Secrets", Panel: render.Text("Secrets panel")},
		{Label: "Locked", Panel: render.Text("Locked panel"), Disabled: true},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	mustClick(t, ctx, `#pf-tab-1`)
	mustPoll(t, ctx, `(() => { const p = i => document.getElementById('pf-panel-' + i); return !p(1).hasAttribute('hidden') && p(1).tabIndex === 0 && !p(1).hasAttribute('aria-hidden') && p(0).getAttribute('hidden') === 'until-found' && p(0).tabIndex === -1 && p(0).getAttribute('aria-hidden') === 'true' && p(2).getAttribute('hidden') === ''; })()`, "panels did not follow selection")
}

func TestE2E_TabsFoundPanelSelectsItsTab(t *testing.T) {
	strip := Tabs(TabsProps{Name: "fs", Tabs: []Tab{
		{Label: "General", Panel: render.Text("General panel")},
		{Label: "Secrets", Panel: render.HTML(`<p id="needle">API key</p>`)},
		{Label: "Locked", Panel: render.HTML(`<p id="locked">Locked text</p>`), Disabled: true},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	mustEval(t, ctx, `location.hash = '#needle'`)
	mustPoll(t, ctx, `document.querySelector('#fs-tab-1').getAttribute('aria-selected') === 'true' && String(window.__gofastr.getSignal('fs')) === '1' && document.querySelector('#needle').checkVisibility() && document.querySelector('#fs-panel-0').getAttribute('hidden') === 'until-found'`, "revealing second panel failed")
	mustEval(t, ctx, `location.hash = '#locked'`)
	if !evalBool(t, ctx, `!document.querySelector('#locked').checkVisibility() && document.querySelector('#fs-tab-1').getAttribute('aria-selected') === 'true'`) {
		t.Fatal("fragment link opened disabled tab panel")
	}
}

func TestE2E_TabsFragmentOnLoadSelectsItsTab(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name, frag string
		vacate     bool
	}{{"text in the panel", "#needle", false}, {"the panel itself", "#ld-panel-1", false}, {"a vacated panel", "#ld-panel-1", true}} {
		t.Run(tc.name, func(t *testing.T) {
			strip := Tabs(TabsProps{Name: "ld", VacateHidden: tc.vacate, Tabs: []Tab{
				{Label: "General", Panel: render.Text("General panel")},
				{Label: "Secrets", Panel: render.HTML(`<p id="needle">API key</p>`)},
			}}, nil)
			b := startBehaviorServer(t, string(strip))
			ctx := behaviorBrowserCtx(t)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/"+tc.frag), chromedp.WaitVisible(chromedp.ID(`ready`)))
			mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "headless-tabs never loaded")
			mustPoll(t, ctx, `document.querySelector('#ld-tab-1').getAttribute('aria-selected') === 'true' && document.querySelector('[data-hui-tabs]').getAttribute('data-active') === '1' && !document.querySelector('#ld-panel-1').hasAttribute('hidden') && !!document.querySelector('#needle') && document.querySelector('#needle').checkVisibility() && document.querySelector('#ld-panel-0').getAttribute('hidden') === 'until-found'`, "loading fragment did not select second tab")
		})
	}
}

func TestTabsServerPaintsNoAriaHidden(t *testing.T) {
	t.Parallel()
	hasNot(t, Tabs(TabsProps{Name: "na", Tabs: []Tab{{Label: "One", Panel: render.Text("one")}, {Label: "Two", Panel: render.Text("two")}}}, nil), "aria-hidden", "no-script reveal would leave panel hidden from AT")
}

func TestE2E_TabsEarlyClickIsNotTakenForAReveal(t *testing.T) {
	ctx := openBehavior(t, string(tabsStrip("first", "A", "B")), TabsBehaviorName)
	strip := string(Tabs(TabsProps{Name: "early", Tabs: []Tab{{Label: "One", Panel: render.Text("one")}, {Label: "Two", Panel: render.Text("two")}}}, nil))
	mustEval(t, ctx, `(() => { const d = document.createElement('div'); d.innerHTML = `+strconv.Quote(strip)+`; d.firstElementChild.setAttribute('data-active', '1'); document.body.appendChild(d.firstElementChild); })()`)
	mustPoll(t, ctx, `(() => { const w = document.querySelector('[data-cui-signal="early"]'); return !!w && w.getAttribute('data-active') === '1' && document.getElementById('early-tab-1').getAttribute('aria-selected') === 'true' && !document.getElementById('early-panel-1').hasAttribute('hidden') && document.getElementById('early-panel-0').getAttribute('hidden') === 'until-found'; })()`, "early click was undone")
}

const (
	serverOwnedSidebar = `<div data-hui-sidebar id="srv" data-collapsed="true"><button type="button" id="srv-toggle" data-hui-sidebar-toggle aria-controls="srv-inline" aria-expanded="false" aria-label="Expand navigation" data-hui-sidebar-collapse-label="Collapse sidebar" data-hui-sidebar-expand-label="Expand sidebar"><span aria-hidden="true">&#8249;</span></button><nav aria-label="Primary"><ul id="srv-inline"><li><a href="/">Home</a></li></ul></nav></div>`
	autoSidebar        = `<div data-hui-sidebar id="auto" data-hui-sidebar-storage="test.sidebar.key"><button type="button" id="auto-toggle" data-hui-sidebar-toggle aria-controls="auto-inline" aria-expanded="true" aria-label="Collapse navigation" data-hui-sidebar-collapse-label="Collapse sidebar" data-hui-sidebar-expand-label="Expand sidebar"><span aria-hidden="true">&#8249;</span></button><nav aria-label="Primary"><ul id="auto-inline"><li><a href="/">Home</a></li></ul></nav></div>`
	groupsSidebar      = `<div data-hui-sidebar id="groups"><nav aria-label="Secondary"><ul><li><button type="button" id="grp" data-hui-sidebar-group-toggle aria-expanded="false" aria-controls="groups-inline-g1"><span>Settings</span></button><ul id="groups-inline-g1" hidden><li><a href="/settings/profile">Profile</a></li></ul></li></ul></nav></div>`
)

func TestE2E_SidebarServerOwnedCollapseIgnoresStorage(t *testing.T) {
	ctx := openBehavior(t, serverOwnedSidebar, SidebarBehaviorName)
	var before, after string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { localStorage.setItem('gofastr.sidebar.ui-sidebar-drawer.collapsed', 'false'); localStorage.setItem('gofastr.sidebar-collapse.' + encodeURIComponent('gofastr.sidebar.ui-sidebar-drawer.collapsed'), 'false'); })()`),
		chromedptest.EvalInto(`[document.getElementById('srv').getAttribute('data-collapsed'), document.getElementById('srv-toggle').getAttribute('aria-expanded'), document.getElementById('srv-toggle').getAttribute('aria-label')].join('|')`, &before),
		chromedp.Click(chromedp.ID(`srv-toggle`)),
		chromedptest.EvalInto(`[document.getElementById('srv').getAttribute('data-collapsed'), document.getElementById('srv-toggle').getAttribute('aria-expanded'), document.getElementById('srv-toggle').getAttribute('aria-label'), localStorage.length].join('|')`, &after),
	)
	if before != "true|false|Expand navigation" || after != "false|true|Collapse sidebar|2" {
		t.Fatalf("before=%q after=%q", before, after)
	}
}

func TestE2E_SidebarAutoRestoreAndGroupToggle(t *testing.T) {
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/auto", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head><script type="application/json" id="gofastr-behaviors">%s</script></head><body><span id="ready">ready</span>%s%s<script src="/__gofastr/runtime.js"></script></body></html>`, runtime.BehaviorsJSON(), autoSidebar, groupsSidebar)
		})
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`localStorage.setItem('gofastr.sidebar-collapse.' + encodeURIComponent('test.sidebar.key'), 'true')`), chromedp.Navigate(b.srv.URL+"/auto"))
	mustPoll(t, ctx, modLoadedExpr(SidebarBehaviorName), "sidebar never loaded")
	var before, after string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`[document.getElementById('auto').getAttribute('data-collapsed'), document.getElementById('auto-toggle').getAttribute('aria-label'), getComputedStyle(document.getElementById('groups-inline-g1')).display].join('|')`, &before),
		chromedp.Click(chromedp.ID(`auto-toggle`)),
		chromedp.Click(chromedp.ID(`grp`)),
		chromedptest.EvalInto(`[localStorage.getItem('gofastr.sidebar-collapse.' + encodeURIComponent('test.sidebar.key')), document.getElementById('grp').getAttribute('aria-expanded'), document.getElementById('groups-inline-g1').hasAttribute('hidden')].join('|')`, &after),
	)
	if before != "true|Expand sidebar|none" || after != "false|true|false" {
		t.Fatalf("before=%q after=%q", before, after)
	}
}

func TestE2E_SidebarStorageKeyIsEncoded(t *testing.T) {
	ctx := openBehavior(t, `<div data-hui-sidebar data-hui-sidebar-collapse="none"></div><div id="host"></div>`, SidebarBehaviorName)
	var foreign, namespaced string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = '<div data-hui-sidebar id="sbx" data-hui-sidebar-storage="gofastr.planted-by-attr"><button type="button" id="sbxc" data-hui-sidebar-toggle>Collapse</button></div>'`),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sbxc').click()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`String(localStorage.getItem('gofastr.planted-by-attr'))`, &foreign),
		chromedptest.EvalInto(`String(localStorage.getItem('gofastr.sidebar-collapse.' + encodeURIComponent('gofastr.planted-by-attr')))`, &namespaced),
	)
	if (foreign != "null" && foreign != "") || (namespaced != "true" && namespaced != "false") {
		t.Fatalf("foreign=%q namespaced=%q", foreign, namespaced)
	}
}

func TestE2E_SidebarLinkClickIsNavigationNotCollapse(t *testing.T) {
	sidebar := Sidebar(SidebarProps{Variant: "collapsible", Collapse: "auto", CollapseStorageKey: "k", Items: []SidebarItem{{Label: "Intro", Href: "#intro"}}, NavLabel: "Docs", ID: "sb"}, nil)
	ctx := openBehavior(t, string(sidebar), SidebarBehaviorName)
	var before, afterLink, afterToggle, flipped, labelAfter string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__prev = 'unset'; document.addEventListener('click', function (e) { window.__prev = e.defaultPrevented; });`),
		chromedptest.EvalInto(`String(document.getElementById('sb').getAttribute('data-collapsed'))`, &before),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#sb a[href="#intro"]').click()`), chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`String(window.__prev)`, &afterLink),
		chromedptest.EvalInto(`String(document.getElementById('sb').getAttribute('data-collapsed'))`, &afterToggle),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#sb [data-hui-sidebar-toggle]').click()`), chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`String(document.getElementById('sb').getAttribute('data-collapsed'))`, &flipped),
		chromedptest.EvalInto(`String(document.querySelector('#sb [data-hui-sidebar-toggle]').getAttribute('aria-label'))`, &labelAfter),
	)
	if afterLink != "false" || afterToggle != before || flipped == before || flipped == "" || labelAfter != "Docs" {
		t.Fatalf("before=%q afterLink=%q afterToggle=%q flipped=%q label=%q", before, afterLink, afterToggle, flipped, labelAfter)
	}
}

func TestE2E_BareRegionGroupToggleOpens(t *testing.T) {
	body := SidebarRegion(SidebarProps{NavLabel: "Sections", GroupMarkup: "button", GroupIDPrefix: "bare",
		Items: []SidebarItem{{Label: "Home", Href: "/"}, {Label: "Settings", Children: []SidebarItem{{Label: "Profile", Href: "/settings/profile"}}}}}, nil)
	ctx := openBehavior(t, string(body), SidebarBehaviorName)
	const toggle = `document.querySelector('[data-hui-sidebar-group-toggle]')`
	const panel = `document.getElementById(` + toggle + `.getAttribute('aria-controls'))`
	mustPoll(t, ctx, toggle+`.getAttribute('aria-expanded') === 'false' && `+panel+`.hidden`, "group did not ship closed")
	mustEval(t, ctx, toggle+`.click()`)
	mustPoll(t, ctx, toggle+`.getAttribute('aria-expanded') === 'true' && !`+panel+`.hidden`, "group toggle click did not open panel")
}

func railPage(nav render.HTML) string {
	return string(nav) + `<div id="region"><section id="one" style="min-height:120vh">Section one</section><section id="two" style="min-height:120vh">Section two</section><section id="three" style="min-height:120vh">Section three</section></div>`
}

func railActiveExpr(sel, id string) string {
	return `(() => { const a = document.querySelector('` + sel + ` a[href="#` + id + `"]'); return !!a && a.getAttribute('aria-current') === 'true' && a.classList.contains('is-active'); })()`
}

func threeItemRail(label string) render.HTML {
	return Rail(RailProps{Label: label, ObserveSelector: "#region", Items: []RailItem{{Anchor: "one", Text: "One"}, {Anchor: "two", Text: "Two"}, {Anchor: "three", Text: "Three"}}}, nil)
}

func twoItemTOC() render.HTML {
	return TableOfContents(TableOfContentsProps{TargetSelector: "#region", Items: []TOCItem{{ID: "one", Label: "One"}, {ID: "two", Label: "Two"}}}, nil)
}

func TestE2E_RailMarksTheAnchorWhoseSectionIsInView(t *testing.T) {
	ctx := openBehavior(t, railPage(threeItemRail("On this page")), RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "bootstrap did not mark one")
	mustEval(t, ctx, `document.getElementById('two').scrollIntoView()`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "two"), "scroll to two did not mark two")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-rail] a[aria-current]').length`); n != 1 {
		t.Fatalf("%d anchors marked, want 1", n)
	}
}

func TestE2E_RailStaticAndMalformedSelectorAreSafe(t *testing.T) {
	static := Rail(RailProps{Label: "Steps", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil)
	b, _ := openBehaviorMux(t, railPage(static), nil)
	for range 5 {
		if b.hits.Load() != 0 {
			t.Fatal("static rail loaded headless-rail")
		}
	}
	broken := Rail(RailProps{Label: "Steps", ObserveSelector: "#a:not(", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil)
	ctx2 := openBehavior(t, railPage(broken), RailBehaviorName)
	mustPoll(t, ctx2, `!!document.querySelector('[data-hui-rail] a[href="#one"]')`, "rail link lost")
}

func TestE2E_TOCListIsServerRenderedAndActiveStateMoves(t *testing.T) {
	ctx := openBehavior(t, railPage(twoItemTOC()), TOCBehaviorName, RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "toc did not mark one")
	mustEval(t, ctx, `document.getElementById('two').scrollIntoView()`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "toc did not move to two")
}

func TestE2E_RailSkipsSectionUnderStickyHeader(t *testing.T) {
	chromedptest.Parallel(t)
	for _, top := range []string{"--ui-sticky-top:100px", "--ui-sticky-top:calc(40px + calc(2 * 25px + 10px))", "--ui-sticky-top:40px;--ui-sheet-bar-offset:60px", "--ui-sheet-bar-offset:100px"} {
		t.Run(top, func(t *testing.T) {
			ctx := behaviorPage(t, startBehaviorServer(t, `<style>:root{`+top+`}</style>`+railPage(twoItemTOC())))
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
			mustEval(t, ctx, `(() => { const one = document.getElementById('one'); scrollTo(0, one.offsetTop + one.offsetHeight - 50); })()`)
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "section behind sticky header kept active")
		})
	}
}

func TestE2E_RailBandFollowsResize(t *testing.T) {
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>@media (max-width: 600px) { :root { --ui-sheet-bar-offset: 100px } }</style>`+railPage(twoItemTOC())))
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800))
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 800), chromedp.Evaluate[chromedp.Void](`(() => { const one = document.getElementById('one'); scrollTo(0, one.offsetTop + one.offsetHeight - 50); })()`))
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "after narrowing section behind bar kept active")
}

func TestE2E_RailReleasesRemovedNav(t *testing.T) {
	ctx := behaviorPage(t, startBehaviorServer(t, railPage(twoItemTOC())))
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
	mustEval(t, ctx, `(() => { const nav = document.querySelector('[data-hui-toc]'); window.__navRef = new WeakRef(nav); nav.remove(); window.__gofastr._moduleScanners['headless-rail'](document); })()`)
	for range 5 {
		var released bool
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`new Promise((done) => requestAnimationFrame(() => done()))`, chromedp.EvalAwaitPromise), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}), chromedptest.EvalInto(`window.__navRef.deref() === undefined`, &released))
		if released {
			return
		}
	}
	t.Fatal("removed nav still held after scan and GC")
}

func TestE2E_RailIgnoresSliverInBand(t *testing.T) {
	chromedptest.Parallel(t)
	for _, spacer := range []string{"0px", "100.4px"} {
		t.Run(spacer, func(t *testing.T) {
			page := `<style>body{margin:0}</style><div style="height:` + spacer + `"></div>` + string(twoItemTOC()) + `<div id="region"><section id="one" style="height:1000px">One</section><section id="two" style="height:2000px">Two</section></div>`
			ctx := behaviorPage(t, startBehaviorServer(t, page))
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
			mustEval(t, ctx, `document.getElementById('two').scrollIntoView()`)
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "section one sliver kept active")
		})
	}
}

func TestE2E_RailArmsInsertedMarkupWithoutDoubleBinding(t *testing.T) {
	first := Rail(RailProps{Label: "First", ObserveSelector: "#region", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil)
	ctx := openBehavior(t, railPage(first), RailBehaviorName)
	second := string(Rail(RailProps{Label: "Second", ObserveSelector: "#region", ID: "late-rail", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil))
	mustEval(t, ctx, `(() => { const d = document.createElement('div'); d.innerHTML = `+strconv.Quote(second)+`; document.body.appendChild(d.firstElementChild); })()`)
	mustPoll(t, ctx, railActiveExpr("#late-rail", "one"), "inserted rail never armed")
	if n := evalInt(t, ctx, `document.querySelectorAll('a[aria-current="true"]').length`); n != 2 {
		t.Fatalf("%d anchors marked, want 2", n)
	}
}

func TestE2E_RailMarksLastPassedAfterJump(t *testing.T) {
	page := string(threeItemRail("Steps")) + `<div style="height:150vh">Intro</div><div id="region"><section id="one" style="height:60vh">One</section><section id="two" style="height:60vh">Two</section><section id="three" style="height:60vh">Three</section></div><div style="height:300vh">After</div>`
	ctx := behaviorPage(t, startBehaviorServer(t, page))
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "bootstrap did not mark one")
	mustEval(t, ctx, `window.scrollTo(0, document.documentElement.scrollHeight)`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "three"), "jump past sections kept old mark")
}

func TestE2E_RailFollowsASwappedRegion(t *testing.T) {
	ctx := openBehavior(t, railPage(threeItemRail("On this page")), RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "bootstrap did not mark one")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('region').innerHTML = ['one','two','three'].map(id => '<section id="' + id + '" style="min-height:120vh">Swapped ' + id + '</section>').join(''); })()`),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('two').scrollIntoView()`),
	)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "two"), "swapped region did not mark two")
}

func TestE2E_RailScrollsToAndMarksAnEncodedFragment(t *testing.T) {
	nav := Rail(RailProps{Label: "Contents", ObserveSelector: "#region", Items: []RailItem{{Anchor: "start", Text: "Start"}, {Anchor: "chapter%20one", Text: "Chapter one"}}}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, string(nav)+`<div id="region"><section id="start" style="min-height:120vh">Start</section><section id="chapter%20one" style="min-height:120vh">Chapter one</section></div>`))
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "start"), "did not mark start")
	mustClick(t, ctx, `[data-hui-rail] a[href="#chapter%2520one"]`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "chapter%2520one"), "did not mark encoded fragment")
}

var railPaths = []struct{ name, prefix string }{{"native", ""}, {"fallback", `<script>delete Element.prototype.checkVisibility</script>`}}

func TestRailSkipsHiddenTargets(t *testing.T) {
	chromedptest.Parallel(t)
	for _, path := range railPaths {
		t.Run(path.name, func(t *testing.T) {
			for _, hidden := range []string{`<section id="concealed" hidden>Hidden</section>`, `<section id="concealed" style="display:none">Hidden</section>`, `<details><summary>More</summary><section id="concealed">Hidden</section></details>`} {
				t.Run(hidden, func(t *testing.T) {
					nav := Rail(RailProps{Label: "Sections", ObserveSelector: "#region", Items: []RailItem{{Anchor: "visible", Text: "Visible"}, {Anchor: "concealed", Text: "Hidden"}}}, nil)
					ctx := openBehavior(t, path.prefix+string(nav)+`<div style="height:120vh"></div><div id="region"><section id="visible" style="height:120vh">Visible</section>`+hidden+`</div><div style="height:200vh"></div>`, RailBehaviorName)
					if evalBool(t, ctx, railActiveExpr("[data-hui-rail]", "concealed")) {
						t.Error("hidden target active above sections")
					}
					chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => { const s = document.getElementById('visible'); scrollTo(0, s.offsetTop + s.offsetHeight + 100); })()`), chromedp.Poll[chromedp.Void](railActiveExpr("[data-hui-rail]", "visible"), chromedp.WithPollingTimeout(2*time.Second)))
				})
			}
		})
	}
}

func TestRailBootSkipsHiddenTargets(t *testing.T) {
	chromedptest.Parallel(t)
	for _, path := range railPaths {
		t.Run(path.name, func(t *testing.T) {
			for _, sc := range []struct{ name, body, active string }{
				{"hidden first", `<section id="concealed" hidden>Hidden</section><section id="visible">Visible</section>`, "visible"},
				{"hidden last", `<section id="visible">Visible</section><section id="concealed" hidden>Hidden</section>`, "visible"},
				{"closed details", `<details><summary>More</summary><section id="concealed">Hidden</section></details><section id="visible">Visible</section>`, "visible"},
				{"all hidden", `<section id="concealed" hidden>Hidden</section>`, ""},
			} {
				t.Run(sc.name, func(t *testing.T) {
					nav := Rail(RailProps{Label: "Sections", ObserveSelector: "#region", Items: []RailItem{{Anchor: "concealed", Text: "Hidden"}, {Anchor: "visible", Text: "Visible"}}}, nil)
					ctx := openBehavior(t, path.prefix+string(nav)+`<div style="height:120vh"></div><div id="region">`+sc.body+`</div>`, RailBehaviorName)
					var active string
					chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))`, chromedp.EvalAwaitPromise), chromedptest.EvalInto(`document.querySelector('[data-hui-rail] a.is-active')?.getAttribute('href').slice(1) || ''`, &active))
					if active != sc.active {
						t.Fatalf("active = %q, want %q", active, sc.active)
					}
				})
			}
		})
	}
}

func TestE2E_RailAtTheTopReplacesAStaleMark(t *testing.T) {
	stale := `<script>(() => { const a = document.querySelector('[data-hui-rail] a[href="#three"]'); a.classList.add('is-active'); a.setAttribute('aria-current', 'true'); })()</script>`
	ctx := openBehavior(t, string(threeItemRail("On this page"))+`<div style="height:60vh"></div>`+railPage("")+stale, RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "kept stale mark instead of one")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-rail] a[aria-current], [data-hui-rail] a.is-active').length`); n != 1 {
		t.Fatalf("%d anchors marked, want 1", n)
	}
}

func tbItem(id string) render.HTML {
	return render.Tag("div", html.Attrs{"id": id}, Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
}

func tbPinned(id string) render.HTML {
	return render.Tag("div", Merge(html.Attrs{"id": id}, ToolbarPinHooks()), Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
}

func tbOrderExpr(id string) string {
	return `(() => { const bar = document.getElementById('` + id + `'), menu = bar.querySelector('[data-hui-toolbar-overflow-menu]'); return [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(','); })()`
}

func TestE2E_ToolbarOverflowCollapsesPreservesStateAndRestores(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	bar := Toolbar(ToolbarProps{ID: "tb", Overflow: true}, nil,
		render.Tag("div", Merge(ToolbarPinHooks(), html.Attrs{"id": "grp-pin"}), Button(ButtonProps{ID: "btn-pin", Label: "PinnedPrimaryAction"}, nil)),
		render.Tag("div", html.Attrs{"id": "grp-mid"}, Button(ButtonProps{ID: "btn-mid", Label: "MiddleFormattingTools"}, nil)),
		render.Tag("div", html.Attrs{"id": "grp-end"}, Button(ButtonProps{ID: "btn-end", Label: "TrailingExportActions"}, nil)),
	)
	page := `<style>#wrap{width:900px}#tb{display:flex;flex-wrap:wrap;gap:8px}#tb[data-hui-toolbar-ready]{flex-wrap:nowrap}#tb>div{flex-shrink:0;white-space:nowrap}#tb button{min-width:180px}</style><div id="wrap">` + string(bar) + `</div>`
	ctx := openBehavior(t, page, ToolbarBehaviorName, DisclosureBehaviorName)
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').hidden === true && document.querySelector('#tb [data-hui-toolbar-overflow-panel]').childElementCount === 0`, "wide toolbar should hide overflow")
	mustEval(t, ctx, `document.getElementById('wrap').style.width = '300px'`)
	mustPoll(t, ctx, `(() => { const m = document.querySelector('#tb [data-hui-toolbar-overflow-menu]'), p = document.querySelector('#tb [data-hui-toolbar-overflow-panel]'); return !m.hidden && document.querySelector('#tb > #grp-pin') !== null && [...p.children].map(el => el.id).join(',') === 'grp-mid,grp-end'; })()`, "narrow toolbar collapse wrong")
	mustClick(t, ctx, `#tb [data-hui-toolbar-overflow-menu] > summary`)
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').open === true`, "overflow did not open")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('btn-mid').setAttribute('aria-pressed', 'true')`), chromedp.KeyEvent(kb.Escape))
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').open === false`, "Escape did not close overflow")
	mustEval(t, ctx, `document.getElementById('wrap').style.width = '900px'`)
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').hidden === true && `+tbOrderExpr("tb")+` === 'grp-pin,grp-mid,grp-end' && document.getElementById('btn-mid').getAttribute('aria-pressed') === 'true'`, "widening toolbar failed")
}

func TestE2E_ToolbarPinnedOrderAndFocus(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tools", Overflow: true}, nil, tbItem("a"), tbPinned("middle"), tbItem("b"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tools{display:flex;width:270px}#tools>div[id]{flex:none;width:100px}#tools details{flex:none;width:50px}#tools [data-hui-toolbar-overflow-panel]{position:absolute}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tools [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "toolbar didn't collapse")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS("#tools summary")), chromedptest.PressEnter(), chromedp.KeyEvent(kb.Tab))
	mustPoll(t, ctx, `document.activeElement.id==='btn-a'`, "Tab didn't enter overflow")
	resize := func(width, order, count, focus string) {
		t.Helper()
		mustEval(t, ctx, `document.getElementById('tools').style.width='`+width+`px'`)
		mustPollf(t, ctx, tbOrderExpr("tools")+`==='`+order+`' && document.querySelector('#tools [data-hui-toolbar-overflow-panel]').childElementCount===`+count+` && document.activeElement.id==='`+focus+`'`, "at %spx expected %s focus %s", width, order, focus)
	}
	resize("370", "a,middle,spacer,last", "1", "btn-a")
	resize("270", "middle,spacer,last", "2", "btn-a")
	resize("500", "a,middle,b,spacer,last", "0", "btn-a")
	resize("270", "middle,spacer,last", "2", "")
	mustPoll(t, ctx, `document.activeElement.matches('#tools summary')`, "closed overflow didn't receive focus")
	resize("500", "a,middle,b,spacer,last", "0", "btn-a")
}

func TestE2E_ToolbarSwapReplacesItemsCleanly(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tb-swap", Overflow: true}, nil, tbItem("a"), tbItem("b"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tb-swap{display:flex;width:270px}#tb-swap>div[id]{flex:none;width:100px}#tb-swap details{flex:none;width:50px}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tb-swap [data-hui-toolbar-overflow-panel]')?.childElementCount===1 && document.getElementById('b')?.parentElement?.matches('[data-hui-toolbar-overflow-panel]')`, "never collapsed b")
	mustEval(t, ctx, `(() => { const a2 = document.createElement('div'); a2.id = 'a2'; a2.textContent = 'A2'; document.getElementById('a').replaceWith(a2); document.getElementById('tb-swap').style.width = '500px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-swap")+` === 'a2,b,spacer,last' && !document.getElementById('a') && document.querySelector('#tb-swap [data-hui-toolbar-overflow-menu]').hidden === true`, "collapsed swap broke order")
	mustEval(t, ctx, `document.getElementById('tb-swap').style.width='270px'`)
	mustPoll(t, ctx, `document.getElementById('tb-swap').hasAttribute('data-hui-toolbar-collapsed')`, "did not re-collapse")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-swap'), menu = bar.querySelector('[data-hui-toolbar-overflow-menu]'), panel = menu.querySelector('[data-hui-toolbar-overflow-panel]'); for (const el of [...bar.children]) if (el !== menu) el.remove(); for (const el of [...panel.children]) el.remove(); window.__gofastr._moduleScanners['headless-toolbar'](bar.parentElement); })()`)
	mustPoll(t, ctx, `(() => { const bar = document.getElementById('tb-swap'); return bar.querySelector('[data-hui-toolbar-overflow-menu]').hidden === true && !bar.hasAttribute('data-hui-toolbar-collapsed') && !bar.hasAttribute('data-hui-toolbar-ready'); })()`, "empty swap left stale markers")
}

func TestE2E_ToolbarCollapsedPanelReplaceAndCachedWire(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tb-p", Overflow: true}, nil, tbItem("a"), tbItem("b"), tbItem("c"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tb-p{display:flex;width:270px}#tb-p>div[id]{flex:none;width:100px}#tb-p details{flex:none;width:50px}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tb-p [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "did not collapse b and c")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-p'); bar.querySelector('[data-hui-toolbar-overflow-menu]').open = true; document.getElementById('btn-c').focus(); const b2 = document.createElement('div'); b2.id = 'b2'; b2.textContent = 'B2'; document.getElementById('b').replaceWith(b2); bar.style.width = '271px'; })()`)
	mustPoll(t, ctx, `document.activeElement?.id==='btn-c'`, "self-heal dropped focus")
	mustEval(t, ctx, `document.getElementById('tb-p').style.width='600px'`)
	mustPoll(t, ctx, tbOrderExpr("tb-p")+` === 'a,b2,c,spacer,last'`, "replaced collapsed item wrong order")
	mustEval(t, ctx, `document.getElementById('tb-p').style.width = '270px'`)
	mustPoll(t, ctx, `document.querySelector('#tb-p [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "did not re-collapse")
	mustEval(t, ctx, `(() => { const old = document.getElementById('tb-p'), clone = old.cloneNode(true); old.replaceWith(clone); window.__gofastr._moduleScanners['headless-toolbar'](clone.parentElement); clone.style.width = '600px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-p")+` === 'a,b2,c,spacer,last' && !document.querySelector('#tb-p [data-hui-toolbar-overflow-menu]').hasAttribute('data-hui-toolbar-idx') && document.querySelector('#tb-p [data-hui-toolbar-overflow-menu]').hidden === true`, "cached collapsed toolbar failed to re-wire")
}

func TestE2E_ToolbarPanelMultiAppendAndFullReplaceFocus(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tb-m", Overflow: true}, nil, tbItem("a"), tbItem("b"), tbItem("c"), tbItem("d"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tb-m{display:flex;width:370px}#tb-m>div[id]{flex:none;width:100px}#tb-m details{flex:none;width:50px}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tb-m [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "did not collapse c and d")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-m'), panel = bar.querySelector('[data-hui-toolbar-overflow-panel]'); bar.querySelector('summary').focus(); for (const id of ['x', 'y']) { const el = document.createElement('div'); el.id = id; el.textContent = id; panel.appendChild(el); } bar.style.width = '900px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-m")+` === 'a,b,c,d,x,y,spacer,last' && document.activeElement?.id === 'btn-c'`, "multi-append order or focus restore failed")
	mustEval(t, ctx, `document.getElementById('tb-m').style.width='370px'`)
	mustPoll(t, ctx, `document.querySelector('#tb-m [data-hui-toolbar-overflow-panel]')?.childElementCount===4`, "did not collapse 4 items")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-m'), panel = bar.querySelector('[data-hui-toolbar-overflow-panel]'); document.getElementById('a').remove(); for (const child of [...panel.children]) { const repl = document.createElement('div'); repl.id = child.id + '2'; repl.textContent = repl.id; child.replaceWith(repl); } bar.style.width = '900px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-m")+` === 'b,c2,d2,x2,y2,spacer,last'`, "bar removal + full panel replacement broke order")
}

func TestE2E_PaneHostCraftedValueNoOp(t *testing.T) {
	ctx := openBehavior(t, string(PaneHost(PaneHostProps{Primary: render.Text("The list"), Secondary: render.Text("S"), Tertiary: render.Text("T")}, nil)), PaneHostBehaviorName)
	bad := evalInto[[]string](t, ctx, `(() => { window.__paneErr = ''; window.addEventListener('error', e => { window.__paneErr = e.message || String(e); }); var host = document.querySelector('[data-hui-panehost]'), ter = host.querySelector('[data-hui-pane="tertiary"]'), sec = host.querySelector('[data-hui-pane="secondary"]'), b1 = document.createElement('button'); b1.setAttribute('data-hui-pane-open-control', 'secondary"], [data-hui-pane="tertiary'); host.appendChild(b1); b1.click(); var bad = []; if (!ter.hasAttribute('hidden')) bad.push('wrong pane opened'); if (!sec.hasAttribute('hidden')) bad.push('secondary opened'); if (window.__paneErr) bad.push('threw: ' + window.__paneErr); return bad; })()`)
	if len(bad) > 0 {
		t.Errorf("SECURITY: crafted pane selector matched: %s", strings.Join(bad, "; "))
	}
}

func TestE2E_PaneHostDeepLinkRoundTrip(t *testing.T) {
	host := PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "keyed", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "k1"), render.Text("open k1")),
			render.Tag("button", kv("id", "unkeyed", "type", "button", "data-hui-pane-open-control", "tertiary"), render.Text("open tertiary")),
			render.Tag("button", kv("id", "close-ter", "type", "button", "data-hui-pane-close", "tertiary"), render.Text("close tertiary")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
	}, nil)
	ctx := openBehavior(t, string(host), PaneHostBehaviorName)
	const param = `new URL(location.href).searchParams.get('pane')`
	const secOpen = `!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`
	const terOpen = `!document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden')`
	var afterKeyed, afterUnkeyed, afterCloseTer, afterBack, afterFwd string
	var secAfterKeyed, terAfterUnkeyed, terAfterClose, secAfterBack, secAfterFwd bool
	var lenAfterKeyed, lenAfterFwd, clicks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__clicks = 0; document.getElementById('keyed').addEventListener('click', () => { window.__clicks++; });`),
		chromedp.Click(`#keyed`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(param, &afterKeyed), chromedptest.EvalInto(secOpen, &secAfterKeyed), chromedptest.EvalInto(`history.length`, &lenAfterKeyed),
		chromedp.Click(`#unkeyed`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(param, &afterUnkeyed), chromedptest.EvalInto(terOpen, &terAfterUnkeyed),
		chromedp.Click(`#close-ter`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(param, &afterCloseTer), chromedptest.EvalInto(terOpen, &terAfterClose),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(time.Second),
		chromedptest.EvalInto(param, &afterBack), chromedptest.EvalInto(secOpen, &secAfterBack),
		chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Sleep(time.Second),
		chromedptest.EvalInto(param, &afterFwd), chromedptest.EvalInto(secOpen, &secAfterFwd),
		chromedptest.EvalInto(`history.length`, &lenAfterFwd), chromedptest.EvalInto(`window.__clicks`, &clicks),
	)
	if afterKeyed != "secondary:k1" || !secAfterKeyed || afterUnkeyed != "secondary:k1" || !terAfterUnkeyed || afterCloseTer != "secondary:k1" || terAfterClose {
		t.Fatalf("open/close sequence wrong: keyed=%q/%v unkeyed=%q/%v close=%q/%v", afterKeyed, secAfterKeyed, afterUnkeyed, terAfterUnkeyed, afterCloseTer, terAfterClose)
	}
	if afterBack != "" || secAfterBack || afterFwd != "secondary:k1" || !secAfterFwd || clicks != 2 || lenAfterFwd != lenAfterKeyed {
		t.Fatalf("back/fwd wrong: back=%q/%v fwd=%q/%v clicks=%d len=%d->%d", afterBack, secAfterBack, afterFwd, secAfterFwd, clicks, lenAfterKeyed, lenAfterFwd)
	}
}

func TestE2E_PaneHostSwapIsOneHistoryEntry(t *testing.T) {
	host := PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "sec", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "a"), render.Text("a")),
			render.Tag("button", kv("id", "swap", "type", "button", "data-hui-pane-swap", "tertiary", "data-hui-pane-key", "b"), render.Text("b")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
	}, nil)
	ctx := openBehavior(t, string(host), PaneHostBehaviorName)
	var before, after int
	var param string
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#sec`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`history.length`, &before),
		chromedp.Click(`#swap`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`history.length`, &after),
		chromedptest.EvalInto(`new URL(location.href).searchParams.get('pane')`, &param),
	)
	if param != "tertiary:b" || after != before+1 {
		t.Fatalf("param=%q len=%d->%d", param, before, after)
	}
}

func TestE2E_PaneHostBareCloseClosesTopmost(t *testing.T) {
	host := PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "open-sec", "type", "button", "data-hui-pane-open-control", "secondary"), render.Text("sec")),
			render.Tag("button", kv("id", "open-ter", "type", "button", "data-hui-pane-open-control", "tertiary"), render.Text("ter")),
			render.Tag("button", map[string]string{"id": "bare", "type": "button", "data-hui-pane-close": ""}, render.Text("close")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"),
	}, nil)
	ctx := openBehavior(t, string(host), PaneHostBehaviorName)
	var secOpen, terHidden bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('open-sec').click(); document.getElementById('open-ter').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bare').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &secOpen),
		chromedptest.EvalInto(`document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden')`, &terHidden),
	)
	if !secOpen || !terHidden {
		t.Errorf("secondary open=%v tertiary hidden=%v", secOpen, terHidden)
	}
}

func TestE2E_PaneHostAPIAndEvents(t *testing.T) {
	page := string(PaneHost(PaneHostProps{ID: "host-a", Primary: render.Text("P"), Secondary: render.Text("S")}, nil)) +
		`<script>window.__evts = []; document.addEventListener('pane-host:open', e => window.__evts.push(['open', e.detail.pane, e.target.id])); document.addEventListener('pane-host:close', e => window.__evts.push(['close', e.detail.pane, e.target.id]));</script>`
	ctx := openBehavior(t, page, PaneHostBehaviorName)
	var open, closed bool
	var raw string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`__gofastr.openPane('host-a', 'secondary')`), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &open),
		chromedp.Evaluate[chromedp.Void](`__gofastr.closePane('host-a', 'secondary')`), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &closed),
		chromedptest.EvalInto(`JSON.stringify(window.__evts)`, &raw),
	)
	if !open || !closed || raw != `[["open","secondary","host-a"],["close","secondary","host-a"]]` {
		t.Fatalf("open=%v closed=%v evts=%s", open, closed, raw)
	}
}

func TestE2E_PaneHostOutsideTriggerTarget(t *testing.T) {
	mk := func(id string) string {
		return string(PaneHost(PaneHostProps{ID: id, Primary: render.Text("P " + id), Secondary: render.Text("S " + id)}, nil))
	}
	ctx := openBehavior(t, mk("first")+mk("second")+`<button type="button" id="outside" data-hui-pane-open-control="secondary" data-hui-pane-host-target="second">open</button>`, PaneHostBehaviorName)
	var firstClosed, secondOpen bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('first').querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &firstClosed),
		chromedptest.EvalInto(`!document.getElementById('second').querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &secondOpen),
	)
	if !secondOpen || !firstClosed {
		t.Errorf("second open=%v first closed=%v", secondOpen, firstClosed)
	}
}

func phonePaneHost(tag string) string {
	return string(PaneHost(PaneHostProps{
		ExtraAttrs: kv("data-test-host", tag),
		Primary: render.Join(
			render.Tag("button", kv("id", "open-"+tag, "type", "button", "data-hui-pane-open-control", "secondary"), render.Text("open")),
			render.Tag("button", map[string]string{"id": "close-" + tag, "type": "button", "data-hui-pane-close": ""}, render.Text("close")),
		),
		Secondary: render.Text("S"),
	}, nil))
}

func TestE2E_PaneLockFreedWhenHostSwappedOut(t *testing.T) {
	ctx := openBehavior(t, phonePaneHost("a"), PaneHostBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 800), chromedp.Evaluate[chromedp.Void](`document.getElementById('open-a').click()`))
	mustPoll(t, ctx, pageScrollLocked, "overlay drawer never took scroll lock")
	mustEval(t, ctx, `document.querySelector('[data-test-host="a"]').remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate'))`)
	mustPoll(t, ctx, `document.documentElement.style.overflow === ''`, "swapped-out host kept scroll lock")
}

func TestE2E_PaneLocksAreOwnedPerHost(t *testing.T) {
	ctx := openBehavior(t, phonePaneHost("a")+phonePaneHost("b"), PaneHostBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 800), chromedp.Evaluate[chromedp.Void](`document.getElementById('open-a').click(); document.getElementById('open-b').click()`))
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-pane-mode="overlay"]').length === 2 && `+pageScrollLocked, "both drawers should hold lock")
	var locked bool
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('close-a').click()`), chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(pageScrollLocked, &locked))
	if !locked {
		t.Fatal("closing one drawer released the other's lock")
	}
}

func openPhonePage(t *testing.T, b *behaviorServer, path string) context.Context {
	t.Helper()
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 400, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(b.srv.URL+path), chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	mustPoll(t, ctx, pageScrollLocked, "open pane never took scroll lock at phone width")
	return ctx
}

func islandDrawerPage(t *testing.T) context.Context {
	t.Helper()
	host := string(PaneHost(PaneHostProps{ID: "ph", Primary: render.Text("list"), Secondary: render.Text("detail"), SecondaryOpen: true}, nil))
	return openPhonePage(t, startBehaviorServer(t, `<div id="isl">`+host+`</div><template id="next">`+host+`</template>`), "/")
}

func TestE2E_PaneDrawerIslandSwapReleasesScrollLock(t *testing.T) {
	ctx := islandDrawerPage(t)
	mustEval(t, ctx, `window.__stay = 1; document.getElementById('isl').innerHTML = '<p id="swapped">fresh island</p>'`)
	mustPoll(t, ctx, `window.__stay === 1 && !!document.getElementById('swapped') && document.documentElement.style.overflow !== 'hidden'`, "island swap kept scroll lock")
}

func TestE2E_PaneDrawerIslandSwapWithTheHostKeepsTheLock(t *testing.T) {
	ctx := islandDrawerPage(t)
	mustEval(t, ctx, `window.__old = document.getElementById('ph'); document.getElementById('isl').innerHTML = document.getElementById('next').innerHTML`)
	mustPoll(t, ctx, `document.getElementById('ph') !== window.__old && document.getElementById('ph').getAttribute('data-hui-pane-mode') === 'overlay'`, "re-rendered host never became drawer")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.documentElement.style.overflow`); got != "hidden" {
		t.Fatalf("overflow = %q, want hidden", got)
	}
}

func TestE2E_PaneDrawerNavigationReleasesScrollLock(t *testing.T) {
	host := PaneHost(PaneHostProps{ID: "ph", Primary: render.Text("list"), Secondary: render.HTML(`<a id="away" href="/away">open full page</a>`), SecondaryOpen: true}, nil)
	b := startBehaviorServer(t, awayRoutes+string(host), func(mux *http.ServeMux) {
		mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
			shellPage(w, awayRoutes+`<p id="arrived">another page</p>`)
		})
	})
	ctx := openPhonePage(t, b, "/")
	mustPoll(t, ctx, `document.getElementById('ph').getAttribute('data-hui-pane-mode') === 'overlay'`, "not overlay mode")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__stay = 1`), chromedp.Click(chromedp.ID(`away`)))
	mustPoll(t, ctx, `location.pathname === "/away" && !!document.getElementById("arrived") && window.__stay === 1`, "client nav never landed")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.documentElement.style.overflow`); got == "hidden" {
		t.Fatal("new page still scroll-locked")
	}
}

func TestE2E_PaneDrawerInKeptChromeKeepsItsLock(t *testing.T) {
	host := string(PaneHost(PaneHostProps{ID: "ph", Primary: render.Text("list"), Secondary: render.Text("detail"), SecondaryOpen: true}, nil))
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/p1", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, host, keptRoutes+`<a id="go" href="/p2">next</a>`)
		})
		mux.HandleFunc("/p2", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, host, keptRoutes+`<p id="arrived">p2</p>`)
		})
	})
	ctx := openPhonePage(t, b, "/p1")
	mustEval(t, ctx, `window.__stay = 1; window.__ph = document.getElementById('ph'); window.__gofastr.navigate('/p2')`)
	mustPoll(t, ctx, `!!document.getElementById('arrived') && window.__stay === 1 && document.getElementById('ph') === window.__ph`, "kept chrome nav failed")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.documentElement.style.overflow + '|' + document.getElementById('ph').getAttribute('data-hui-pane-mode')`); got != "hidden|overlay" {
		t.Fatalf("kept drawer = %q, want hidden|overlay", got)
	}
}

func sharedKeyPaneHost() render.HTML {
	return PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "keyed", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "k1"), render.Text("open k1")),
			render.Tag("button", kv("id", "other", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "k2"), render.Text("open k2")),
			render.Tag("button", kv("id", "dup-ter", "type", "button", "data-hui-pane-open-control", "tertiary", "data-hui-pane-key", "dup"), render.Text("edit dup")),
			render.Tag("button", kv("id", "dup-sec", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "dup"), render.Text("view dup")),
			render.Tag("button", kv("id", "close-sec", "type", "button", "data-hui-pane-close", "secondary"), render.Text("close")),
			render.Tag("button", kv("id", "swap", "type", "button", "data-hui-pane-swap", "tertiary", "data-hui-pane-key", "sw"), render.Text("swap")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
	}, nil)
}

func TestE2E_PaneHostDeepLinkReload(t *testing.T) {
	b := startBehaviorServer(t, string(sharedKeyPaneHost()))
	ctx := behaviorPage(t, b)
	for _, c := range []struct{ name, value, trigger string }{
		{"keyed", "secondary:k1", "keyed"},
		{"unknown key", "secondary:nope", ""},
		{"crafted key", `secondary:k1"], [data-hui-pane-key="k2`, ""},
		{"key on both panes", "secondary:dup", "dup-sec"},
		{"keyed swap", "tertiary:sw", "swap"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var before int
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`history.length`, &before), chromedp.Navigate(b.srv.URL+"/?pane="+url.QueryEscape(c.value)), chromedp.WaitVisible(chromedp.ID(`ready`)))
			mustPoll(t, ctx, modLoadedExpr(PaneHostBehaviorName), "panehost never loaded")
			slot := strings.SplitN(c.value, ":", 2)[0]
			mustPoll(t, ctx, `!document.querySelector('[data-hui-pane="`+slot+`"]').hasAttribute('hidden')`, "deep-linked pane did not open")
			raw := evalString(t, ctx, `JSON.stringify({clicked: (() => { var m = document.querySelector('[data-hui-panehost]').__huiPaneTrigger; var el = m && m.get('`+slot+`'); return el ? el.id : ''; })(), param: new URL(location.href).searchParams.get('pane'), entries: history.length})`)
			var got struct {
				Clicked, Param string
				Entries        int
			}
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			if got.Clicked != c.trigger || got.Param != c.value || got.Entries != before+1 {
				t.Errorf("got=%+v want trigger=%q param=%q entries=%d", got, c.trigger, c.value, before+1)
			}
		})
	}
}

func TestE2E_PaneHostPopstateMatchesPane(t *testing.T) {
	ctx := openBehavior(t, string(sharedKeyPaneHost()), PaneHostBehaviorName)
	var param, clicked string
	var terOpen bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#dup-sec`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Click(`#close-sec`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`delete document.querySelector('[data-hui-panehost]').__huiPaneTrigger; history.back()`), chromedp.Sleep(time.Second),
		chromedptest.EvalInto(`new URL(location.href).searchParams.get('pane')`, &param),
		chromedptest.EvalInto(`(() => { var m = document.querySelector('[data-hui-panehost]').__huiPaneTrigger; var el = m && m.get('secondary'); return el ? el.id : ''; })()`, &clicked),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden')`, &terOpen),
	)
	if param != "secondary:dup" || clicked != "dup-sec" || terOpen {
		t.Fatalf("param=%q clicked=%q terOpen=%v", param, clicked, terOpen)
	}
}

// Back can bring a page back with its fullscreen panel marked open. Closing
// that panel is a reaction to history, so it must not write history: a new
// entry would drop the page Forward leads to. The drawer the URL names stays.
// A reader's own exit still closes the drawer and takes it out of the URL.
func TestE2E_RestoredFullscreenKeepsThePaneInTheURL(t *testing.T) {
	host := PaneHost(PaneHostProps{
		ID: "h", Primary: "<p>List</p>", Secondary: "<p>Detail</p>", SecondaryOpen: true, DeepLinkParam: "pane",
	}, nil)
	b := startBehaviorServer(t, string(Fullscreen(FullscreenProps{ID: "fs", Title: "Workspace"}, nil, render.HTML(host)))+`<script>{
		// What a history snapshot of the open panel looks like.
		const q = s => document.querySelector('[data-hui-fullscreen-' + s + ']');
		q('body').append(q('content'));
		q('dialog').setAttribute('open', '');
		document.getElementById('h').setAttribute('data-hui-pane-mode', 'overlay');
		history.replaceState(history.state, '', '?pane=secondary');
		window.__entries = history.length;
	}</script>`)
	ctx := behaviorBrowserCtx(t)
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(360, 700), chromedp.Navigate(b.srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	const (
		restored = `!document.querySelector('dialog[open]') && !!document.querySelector('[data-hui-fullscreen-slot] #h') && !!window.__gofastr?.loadedModules?.['headless-panehost']`
		state    = `[history.length - window.__entries, location.search, document.getElementById('h').getAttribute('data-hui-pane-open') || 'closed'].join('|')`
	)
	if !pollTrue(ctx, restored) {
		t.Fatal("the restored panel never closed")
	}
	if got := evalString(t, ctx, state); got != "0|?pane=secondary|secondary" {
		t.Errorf("new entries|URL|open panes = %s, want 0|?pane=secondary|secondary", got)
	}
	evalString(t, ctx, `(document.querySelector('[data-hui-fullscreen-trigger]').click(), document.querySelector('[data-hui-fullscreen-close]').click(), '')`)
	if !pollTrue(ctx, state+` === '1||closed'`) {
		t.Errorf("after the reader's own exit: %s, want 1||closed", evalString(t, ctx, state))
	}
}
