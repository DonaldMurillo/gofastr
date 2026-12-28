package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// ─── Core site, interactive RPC, and client widget E2E ───────────────────────

func TestE2ENoRuntime401s(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	sink := &runtime401Sink{}
	sink.listen(ctx)
	for _, path := range []string{"/", "/docs/", "/components/button"} {
		mustDo(t, ctx,
			chromedptest.Send(network.Enable, network.EnableParams{}),
			chromedp.Navigate(base+path), chromedp.WaitReady(chromedp.CSS("body")), pageReady(),
			waitFor(`!document.querySelector('meta[name="gofastr-sse"]') || !document.querySelector('[data-cui-push],[data-hui-system-offline]') || (!!window.__gofastr.sseStatus && (window.__gofastr.sseStatus.connected || window.__gofastr.sseStatus.retryCount > 0))`),
		)
	}
	if hits := sink.errors(); len(hits) > 0 {
		t.Fatalf("runtime endpoints 401'd in a real browser: %v", hits)
	}
}

func TestE2ECommandPaletteOpensAndHydrates(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/", clickCSS(`[data-cui-scope="docsite-header"] a.cmd`), chromedp.WaitVisible(chromedp.CSS(`#site-command-palette-input`)))
	if !evalBool(t, ctx, `!!document.querySelector('dialog[data-cui-widget]:modal')`) {
		t.Fatal("clicking the search trigger should open the command palette dialog")
	}
}

func TestE2EDocCardNavigates(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	var h string
	mustDo(t, ctx,
		chromedp.Navigate(base+"/docs/"),
		chromedp.WaitVisible(chromedp.CSS(`a[data-cui-comp="ui-card"][href="/docs/query-dsl"]`)),
		clickCSS(`a[data-cui-comp="ui-card"][href="/docs/query-dsl"]`),
		chromedp.WaitVisible(chromedp.CSS(`.fui-markdown`)),
		chromedptest.Into(&h, chromedp.OuterHTML(chromedp.CSS(`[data-cui-scope="docsite-docpage"] article.content`))),
	)
	if p := evalStr(t, ctx, `window.location.pathname`); p != "/docs/query-dsl" {
		t.Fatalf("expected /docs/query-dsl, got %q", p)
	}
	mustContain(t, "doc article", h, `data-cui-comp="ui-markdown"`)
}

func TestE2EInteractive_RPCSignal(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`button[data-cui-rpc="/__site/interactive/counter"]`),
		evalVoid(`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		waitFor(`(t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim())`),
	)
	if s := strings.TrimSpace(evalStr(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`)); s == "0" || s == "" {
		t.Errorf("counter still %q after click", s)
	}
}

func TestE2EInteractive_FormSubmitWithSignal(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-form-signal"),
		chromedp.WaitVisible(`form[data-cui-rpc="/__site/interactive/submit"]`),
		evalVoid(`const f = document.querySelector('form[data-cui-rpc="/__site/interactive/submit"]'); f.querySelector('input[name="message"]').value = 'hello e2e'; f.requestSubmit();`),
		waitFor(`document.querySelector('[data-cui-signal="guide-rpc-form-reply"]').innerHTML.includes('hello e2e')`),
	)
	mustContain(t, "form signal", evalStr(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-form-reply"]').innerHTML`), "hello e2e")
}

func TestE2EInteractive_FormInputHasLabel(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/rpc-form-signal"), chromedp.WaitVisible(`form[data-cui-rpc="/__site/interactive/submit"]`))
	if evalStr(t, ctx, `(() => { const el = document.querySelector('form[data-cui-rpc="/__site/interactive/submit"] input[name="message"]'); return el ? (el.getAttribute('aria-label') || el.labels?.[0]?.textContent.trim() || '') : ''; })()`) == "" {
		t.Error("form input has no accessible label")
	}
}

func TestE2EInteractive_RPCOpenWidget(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-open-widget"),
		chromedp.WaitVisible(`button[data-cui-rpc-open="demo-result-modal"]`),
		chromedp.Poll[chromedp.Void](`document.__fuiGlobalDispatch === true`),
		evalVoid(`document.querySelector('button[data-cui-rpc-open="demo-result-modal"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="demo-result-modal"]`)),
	)
	if !evalBool(t, ctx, `document.querySelector('[data-cui-widget="demo-result-modal"]') !== null`) {
		t.Error("drawer widget not found in DOM after rpc-open")
	}
}

func TestE2EInteractive_ModalAriaLabelledBy(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-open-widget"),
		chromedp.WaitVisible(`button[data-cui-rpc-open="demo-result-modal"]`),
		chromedp.Poll[chromedp.Void](`document.__fuiGlobalDispatch === true`),
		evalVoid(`document.querySelector('button[data-cui-rpc-open="demo-result-modal"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="demo-result-modal"]`)),
	)
	lbl := evalStr(t, ctx, `document.querySelector('[data-cui-widget="demo-result-modal"]')?.getAttribute('aria-labelledby') || ''`)
	ok := evalBool(t, ctx, `(() => { const w = document.querySelector('[data-cui-widget="demo-result-modal"]'), lb = w?.getAttribute('aria-labelledby'), h = lb && document.getElementById(lb); return !!h && w.contains(h) && h.getClientRects().length > 0; })()`)
	if lbl == "" || !ok {
		t.Errorf("modal aria-labelledby=%q headingExists=%v", lbl, ok)
	}
}

func TestE2EInteractive_SPANavigate(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-navigate"),
		chromedp.WaitVisible(`#guide-rpc-nav-ok`),
		evalVoid(`document.getElementById('guide-rpc-nav-ok').click()`),
		waitFor(`location.pathname === '/components/rpc-signal'`), pageReady(),
	)
	if p := evalStr(t, ctx, `location.pathname`); p != "/components/rpc-signal" {
		t.Errorf("pathname = %q, want /components/rpc-signal", p)
	}
}

func TestE2EInteractive_SignalHasAriaLive(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`#guide-rpc-count-mirror`),
		waitFor(`(n => n.getAttribute('role') === 'status' && !n.hasAttribute('aria-live') && n.getAttribute('aria-atomic') === 'true')(document.getElementById('guide-rpc-count-mirror'))`),
	)
	if evalStr(t, ctx, `document.getElementById('guide-rpc-count-mirror').getAttribute('role') || ''`) != "status" ||
		evalStr(t, ctx, `document.getElementById('guide-rpc-count-mirror').getAttribute('aria-live') || ''`) != "" ||
		evalStr(t, ctx, `document.getElementById('guide-rpc-count-mirror').getAttribute('aria-atomic') || ''`) != "true" {
		t.Error("signal live region attributes mismatch")
	}
}

func TestE2EInteractive_RPCErrorFeedback(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		evalVoid(`const b = document.createElement('button'); b.setAttribute('data-cui-rpc', '/__site/interactive/error'); b.setAttribute('data-cui-rpc-signal', 'guide-rpc-count'); b.id = '__test-err-btn'; document.body.appendChild(b);`),
		evalVoid(`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent; document.getElementById('__test-err-btn').click()`),
		waitFor(`(t => t.trim() !== '' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent)`),
	)
	s := strings.TrimSpace(evalStr(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`))
	if s == "" || (strings.HasPrefix(s, "{") && strings.Contains(s, `"ok"`)) {
		t.Errorf("error signal = %q, want human-readable non-empty message", s)
	}
}

func TestE2EInteractive_NetworkErrorFeedback(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		evalVoid(`const orig = window.fetch; window.fetch = function(u, o) { return typeof u === 'string' && u.includes('counter') ? Promise.reject(new Error('Network error')) : orig.call(this, u, o); };`),
		evalVoid(`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		waitFor(`(t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim())`),
	)
	if s := strings.TrimSpace(evalStr(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`)); s == "0" || s == "" {
		t.Errorf("signal still %q after network error", s)
	}
}

func TestE2EInteractive_LoadingState(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const btn = `document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]')`
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		evalVoid(`const orig = window.fetch; window.fetch = function(u, o) { if (typeof u === 'string' && u.includes('counter')) return new Promise(res => setTimeout(() => orig.call(window, u, o).then(res), 2000)); return orig.call(this, u, o); };`),
		evalVoid(`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); `+btn+`.click()`),
	)
	if !evalBool(t, ctx, btn+`.classList.contains('cui-loading')`) || evalStr(t, ctx, btn+`.getAttribute('aria-busy')`) != "true" {
		t.Error("button missing cui-loading or aria-busy=true during in-flight RPC")
	}
	mustDo(t, ctx, waitFor(`(b => (t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim()) && !b.classList.contains('cui-loading') && b.getAttribute('aria-busy') !== 'true')(`+btn+`)`))
	if s := strings.TrimSpace(evalStr(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`)); s == "0" || s == "" ||
		evalBool(t, ctx, btn+`.classList.contains('cui-loading')`) || evalStr(t, ctx, btn+`.getAttribute('aria-busy')`) == "true" {
		t.Errorf("post-RPC state invalid: signal=%q", s)
	}
}

func TestE2EInteractive_ReducedMotionFlashSkip(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/rpc-signal"),
		chromedp.WaitVisible(`[data-cui-signal="guide-rpc-count"]`),
		evalVoid(`const orig = window.matchMedia; window.matchMedia = function(q) { return q === '(prefers-reduced-motion: reduce)' ? {matches: true, media: q, addListener(){}, removeListener(){}, addEventListener(){}, removeEventListener(){}} : orig.call(this, q); };`),
		evalVoid(`window.__sig0 = document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim(); document.querySelector('button[data-cui-rpc="/__site/interactive/counter"]').click()`),
		waitFor(`(t => t !== '' && t !== '0' && t !== window.__sig0)(document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent.trim())`),
	)
	if s := strings.TrimSpace(evalStr(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-count"]').textContent`)); s == "0" || s == "" {
		t.Errorf("counter still %q after click", s)
	}
	if evalBool(t, ctx, `document.querySelector('[data-cui-signal="guide-rpc-count"]').classList.contains('cui-flash')`) {
		t.Error("signal node has cui-flash despite prefers-reduced-motion")
	}
}

type signalClickStep struct {
	clickSel string
	want     string
}

func assertSignalClicks(t *testing.T, path, readySel, valExpr, initial string, steps ...signalClickStep) {
	t.Helper()
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+path), chromedp.WaitReady(chromedp.CSS(readySel)))
	if got := evalStr(t, ctx, valExpr); got != initial {
		t.Fatalf("%s initial value = %q, want %q", path, got, initial)
	}
	for _, s := range steps {
		mustDo(t, ctx, evalVoid(fmt.Sprintf(`document.querySelector(%q).click()`, s.clickSel)), waitFor(valExpr+` === `+strconv.Quote(s.want)))
		if got := evalStr(t, ctx, valExpr); got != s.want {
			t.Fatalf("%s after clicking %s = %q, want %q", path, s.clickSel, got, s.want)
		}
	}
}

func TestE2E_CounterIncrementsLocally(t *testing.T) {
	chromedptest.Parallel(t)
	assertSignalClicks(t, "/components/counter", ".fui-counter",
		`document.querySelector('.fui-counter [data-cui-signal]').textContent.trim()`, "0",
		signalClickStep{".fui-counter__inc", "1"},
		signalClickStep{".fui-counter__dec", "0"},
	)
}

func TestE2E_TabsSwitchPanels(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/tabs"), chromedp.WaitReady(chromedp.CSS(".fui-tabs")), chromedp.Evaluate[chromedp.Void](hlSettleTransitions, chromedp.EvalAwaitPromise))
	f0 := evalStr(t, ctx, `getComputedStyle(document.querySelectorAll('.fui-tab')[0]).backgroundColor`)
	s0 := evalStr(t, ctx, `getComputedStyle(document.querySelectorAll('.fui-tab')[1]).backgroundColor`)
	if f0 == s0 {
		t.Fatalf("first tab should be visually active initially; both fills = %q", f0)
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelectorAll('.fui-tab')[1].click()`),
		waitFor(`document.querySelector('.fui-tabs').getAttribute('data-active') === '1' && !document.querySelector('.fui-tab-panel[data-cui-tab-index="1"]').hasAttribute('hidden')`),
	)
	if evalStr(t, ctx, `document.querySelector('.fui-tabs').getAttribute('data-active')`) != "1" {
		t.Fatal("data-active != 1")
	}
	panels := evalInto[struct{ Second, First bool }](t, ctx, `(() => { const shown = i => { const p = document.querySelector('.fui-tab-panel[data-cui-tab-index="' + i + '"]'); return !p.hasAttribute('hidden') && (!p.firstElementChild || p.firstElementChild.checkVisibility()); }; return {Second: shown(1), First: shown(0)}; })()`)
	if !panels.Second || panels.First {
		t.Fatalf("after clicking second tab: %+v", panels)
	}
	mustDo(t, ctx, chromedp.Evaluate[chromedp.Void](hlSettleTransitions, chromedp.EvalAwaitPromise))
	f1 := evalStr(t, ctx, `getComputedStyle(document.querySelectorAll('.fui-tab')[0]).backgroundColor`)
	s1 := evalStr(t, ctx, `getComputedStyle(document.querySelectorAll('.fui-tab')[1]).backgroundColor`)
	if s1 != f0 || f1 == f0 {
		t.Fatalf("active highlight did not move: first=%q second=%q want=%q", f1, s1, f0)
	}
}

func TestE2E_ToggleFlipsValue(t *testing.T) {
	chromedptest.Parallel(t)
	assertSignalClicks(t, "/components/toggle", ".fui-toggle",
		`document.querySelector('[data-cui-signal="guide-hide-note"]').textContent.trim()`, "false",
		signalClickStep{".fui-toggle", "true"},
		signalClickStep{".fui-toggle", "false"},
	)
}

func TestE2E_CollapsibleExpandsAndCollapses(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/collapsible"), chromedp.WaitReady(chromedp.CSS(".fui-collapsible")))
	if evalBool(t, ctx, `document.getElementById('guide-col-closed').hasAttribute('open')`) {
		t.Fatal("#guide-col-closed should not be open initially")
	}
	if !evalBool(t, ctx, `document.getElementById('guide-col-open').hasAttribute('open')`) {
		t.Fatal("#guide-col-open should be open initially")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('#guide-col-closed .fui-collapsible__summary').click()`), waitFor(`document.getElementById('guide-col-closed').hasAttribute('open')`))
	if !evalBool(t, ctx, `document.getElementById('guide-col-closed').hasAttribute('open')`) {
		t.Fatal("#guide-col-closed should be open after click")
	}
}

func TestE2E_DropdownOpensAndCloses(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/dropdown"), chromedp.WaitReady(chromedp.CSS("[data-cui-dropdown-wrap]")), waitMod("dropdown"))
	if !evalBool(t, ctx, `document.querySelector('[data-cui-dropdown-panel]').hasAttribute('hidden')`) {
		t.Fatal("dropdown panel should be hidden initially")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-cui-dropdown]').click()`), waitFor(`document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded') === 'true'`))
	if evalStr(t, ctx, `document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded')`) != "true" {
		t.Fatal("aria-expanded != true")
	}
	mustDo(t, ctx, evalVoid(`document.body.click()`), waitFor(`document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded') === 'false'`))
	if evalStr(t, ctx, `document.querySelector('[data-cui-dropdown]').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("aria-expanded after close != false")
	}
}

func TestE2E_ScrollRevealShowsOnViewport(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/scroll-reveal", chromedp.WaitReady(chromedp.CSS("[data-cui-reveal]")))
	if a := evalStr(t, ctx, `document.querySelector('[data-cui-reveal]').getAttribute('data-cui-reveal')`); a != "fade-up" {
		t.Fatalf("data-cui-reveal = %q, want fade-up", a)
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-cui-reveal]').scrollIntoView()`), waitFor(`document.querySelector('[data-cui-reveal]').classList.contains('cui-revealed') || !window.__gofastr?.loadedModules?.reveal`))
}

func TestE2E_SignalAnimateTogglesClass(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/signal-animate"), chromedp.WaitReady(chromedp.CSS("[data-cui-animate-signal]")), waitMod("animate"))
	if evalBool(t, ctx, `document.querySelector('[data-cui-animate-signal]').classList.contains('is-open')`) {
		t.Fatal("is-open should not be present initially")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-cui-signal-toggle]').click()`), waitFor(`document.querySelector('[data-cui-animate-signal]').classList.contains('is-open')`))
	if !evalBool(t, ctx, `document.querySelector('[data-cui-animate-signal]').classList.contains('is-open')`) {
		t.Fatal("is-open should be present after toggle")
	}
}

func TestE2E_CopyButtonWorks(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/copybutton",
		chromedp.WaitReady(chromedp.CSS("[data-cui-comp='ui-copy-btn']")),
		evalVoid(`Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: () => Promise.resolve()}}); document.querySelector('.fui-copy-btn').click()`),
		waitFor(`document.querySelector('.fui-copy-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`),
	)
	if !evalBool(t, ctx, `document.querySelector('.fui-copy-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`) {
		t.Error(`copy wrapper missing data-hui-copy-state="done"`)
	}
}

func TestE2E_PasswordToggleWorks(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/passwordinput", chromedp.WaitReady(chromedp.CSS("[data-cui-comp='ui-password-input']")))
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-password-input"] input').type`) != "password" {
		t.Fatal("initial type != password")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-cui-comp="ui-password-input"] button').click()`), waitFor(`document.querySelector('[data-cui-comp="ui-password-input"] input').type === 'text'`))
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-password-input"] input').type`) != "text" {
		t.Fatal("after toggle type != text")
	}
}

func TestE2E_TextareaAutogrow(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/textarea"), chromedp.WaitReady(chromedp.CSS("textarea[data-cui-autogrow]")))
	if !evalBool(t, ctx, `document.querySelector('textarea[data-cui-autogrow]') !== null`) {
		t.Fatal("textarea should have data-cui-autogrow attribute")
	}
}

func TestE2EInteractive_WorkspacePanes(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	var url1, url2 string
	mustDo(t, ctx,
		chromedp.Navigate(base+"/examples/workspace"),
		chromedp.WaitVisible(`button[data-cui-rpc="/__site/workspace/ticket?id=4021"]`),
		evalVoid(`document.querySelector('button[data-cui-rpc="/__site/workspace/ticket?id=4021"]').click()`),
		waitFor(`document.querySelector('[data-cui-signal="ws-ticket"]').textContent.includes('SSO login')`),
		chromedptest.Into(&url1, chromedp.Location()),
	)
	detail := evalStr(t, ctx, `document.querySelector('[data-cui-signal="ws-ticket"]').textContent`)
	mustDo(t, ctx,
		evalVoid(`document.querySelector('[data-hui-pane-open-control="tertiary"]').click()`),
		waitFor(`document.querySelector('[data-cui-signal="ws-customer"]').textContent.includes('Northwind')`),
		chromedptest.Into(&url2, chromedp.Location()),
	)
	cust := evalStr(t, ctx, `document.querySelector('[data-cui-signal="ws-customer"]').textContent`)
	if !strings.Contains(url1, "/examples/workspace") || !strings.Contains(url2, "/examples/workspace") || !strings.Contains(detail, "SSO login") || !strings.Contains(cust, "Northwind") {
		t.Errorf("workspace panes failed: url1=%q url2=%q detail=%q cust=%q", url1, url2, detail, cust)
	}
}

func TestE2EHomeAdaptsAtTabletAndPhoneWidths(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.EmulateViewport(1024, 768), chromedp.Navigate(base+"/"), chromedp.WaitReady("body"))
	tab := evalInto[struct {
		Docs, Menu        bool
		SearchH, Overflow float64
	}](t, ctx, `(() => { const h = document.querySelector('[data-cui-scope="docsite-header"]'), d = h.querySelector('a[href="/docs/"]'); return {docs: !!d?.checkVisibility() && d.textContent.trim() === 'Docs', menu: !!h.querySelector('nav, details'), searchH: h.querySelector('.cmd').getBoundingClientRect().height, overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth}; })()`)
	if !tab.Docs || tab.Menu || tab.SearchH <= 0 || tab.SearchH > 44 || tab.Overflow > 0 {
		t.Errorf("tablet home failed: %+v", tab)
	}
	mustDo(t, ctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/"), chromedp.WaitReady("body"))
	phone := evalInto[struct {
		CTAEnd, Overflow, MinTouch float64
		Targets                    int
	}](t, ctx, `(() => { const cta = document.querySelector('[aria-label="Hero"] a[href="/get-started"]'), h = document.querySelector('[data-cui-scope="docsite-header"]'); const ts = [...h.querySelectorAll('a, button, summary')].filter(el => el.checkVisibility()).map(el => el.getBoundingClientRect()); return {ctaEnd: cta.getBoundingClientRect().bottom, overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth, targets: ts.length, minTouch: Math.min(...ts.map(r => Math.min(r.width, r.height)))}; })()`)
	if phone.CTAEnd > 844 || phone.Overflow > 0 || phone.Targets != 6 || phone.MinTouch < 44 {
		t.Errorf("phone home failed: %+v", phone)
	}
}

func TestE2EPhoneHeaderDocsAndSearch(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	check := func(t *testing.T, base, philosophy, search string) {
		t.Helper()
		ctx := siteBrowserCtx(t)
		const oneMenu = `document.querySelectorAll('[data-cui-open="docs-section-menu"]').length === 1 && document.querySelector('` + docsTrigger + `')?.checkVisibility()`
		mustDo(t, ctx,
			chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/"), pageReady(), waitFor(oneMenu),
			clickCSS(docsTrigger), sheetOpen("docs-section-menu"),
			sendCSS(`[data-cui-widget="docs-section-menu"] .cui-section-menu__filter-input`, "Why GoFastr"),
			clickCSS(`[data-cui-widget="docs-section-menu"] a[href="`+philosophy+`"]`),
			sheetClosed("docs-section-menu"), waitFor(`location.pathname === '`+philosophy+`' && `+oneMenu),
			clickCSS(docsTrigger), sheetOpen("docs-section-menu"),
			clickCSS(`[data-cui-widget="docs-section-menu"] .cui-sheet-head__close`), sheetClosed("docs-section-menu"),
			clickCSS(`header a[href="`+search+`"]`), chromedp.WaitVisible(chromedp.ID("site-command-palette-input")),
		)
	}
	t.Run("live", func(t *testing.T) { check(t, siteE2EServer(t), "/philosophy", "/search") })
	t.Run("static", func(t *testing.T) {
		dir := t.TempDir()
		if err := newTestApp(t).ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.StripPrefix("/gofastr", http.FileServer(http.Dir(dir))))
		t.Cleanup(srv.Close)
		check(t, srv.URL+"/gofastr", "/gofastr/philosophy/", "/gofastr/search/")
	})
}

// ─── Runtime split, behavior security, & behavior registry ──────────────────

func TestE2E_BrowserGuide(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const status = `document.querySelector('[data-site-browser-guide]')?.textContent || ''`
	const count = `performance.getEntriesByType('resource').filter(e => e.name.includes('/runtime/headless-datepicker.js')).length`
	mustDo(t, ctx, chromedp.EmulateViewport(320, 568), chromedp.Navigate(base+"/docs/browser-runtime"), pageReady(), waitMod("site-browser-guide"))
	mustContain(t, "cold guide", evalStr(t, ctx, status), "Not loaded", "0 requests")
	for i, dates := range [][2]string{{"2026-11-15", "2026-11-16"}, {"2026-11-17", "2026-11-18"}} {
		mustDo(t, ctx,
			clickCSS(`#browser-guide a[href^="/components/datepicker"]`),
			waitFor(`document.querySelector('[data-hui-datepicker]') && window.__gofastr.loadedModules['headless-datepicker']`),
			waitFor(`!document.querySelector('[data-cui-outlet$="#pager"] a') && !document.querySelector('[data-cui-outlet$="#rail"] a[href="#delta-navigation"]')`),
			clickCSS(`#range [data-hui-date="`+dates[0]+`"]`), clickCSS(`#range [data-hui-date="`+dates[1]+`"]`),
			waitFor(`document.querySelector('#range [data-hui-datepicker-input="start"]').value === '`+dates[0]+`' && document.querySelector('#range [data-hui-datepicker-input="end"]').value === '`+dates[1]+`'`),
			evalVoid(`history.back()`),
			waitFor(`!!document.querySelector('#browser-guide') && !!document.querySelector('[data-cui-outlet$="#pager"] a[href="/get-started"]') && !!document.querySelector('[data-cui-outlet$="#rail"] a[href="#delta-navigation"]')`),
		)
		reqs, report := evalInt(t, ctx, count), evalStr(t, ctx, status)
		if reqs != 1 {
			t.Fatalf("visit %d: %d requests, report %q", i+1, reqs, report)
		}
		mustContain(t, fmt.Sprintf("visit %d", i+1), report, "1 request", "Sidebar preserved", "Shared runtime reused", "Date picker: "+[]string{"Loaded", "Reused"}[i])
	}
	mustDo(t, ctx,
		clickCSS(`#inspect-the-response summary`), waitFor(`document.querySelector('#inspect-the-response').innerText.includes('X-Gofastr-Swap')`),
		clickCSS(`#try-a-shared-layout summary`), waitFor(`document.querySelector('#try-a-shared-layout').innerText.includes('tree.Primary()')`),
	)
}

func TestE2E_RuntimeSplit_NoMarkersNoFetch(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/philosophy"), pageReady(),
		evalVoid(`window.__idleSeen = false; requestIdleCallback(() => { window.__idleSeen = true; })`),
		waitFor(`window.__idleSeen === true`), pageReady(),
	)
	for _, mod := range []string{"headless", "menu"} {
		if u, _ := findRuntimeURL(urls, "/runtime/"+mod+".js"); u != "" {
			t.Errorf("/philosophy should NOT fetch %s module; got %s", mod, u)
		}
	}
}

func TestE2E_RuntimeSplit_FileuploadLoadsOnMarker(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(base+"/components/fileupload"), pageReady(),
		waitFor(`!!document.querySelector('script[src*="/runtime/headless.js"]') && !!window.__gofastr.loadedModules?.headless`))
	if u, all := findRuntimeURL(urls, "/runtime/headless.js"); u == "" {
		t.Errorf("/components/fileupload did not fetch headless.js; observed: %v", all)
	}
}

func TestE2E_RuntimeSplit_DrawerLoadsOnMarker(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(base+"/components/drawer"), pageReady(),
		waitFor(`!!document.querySelector('script[src*="/__gofastr/runtime/"]')`))
	if u, all := findRuntimeURL(urls, "/runtime/"); u == "" {
		t.Errorf("/components/drawer did not fetch any runtime module; observed: %v", all)
	}
}

func TestE2E_RuntimeSplit_ToastsLoadOnMarker(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(base+"/components/toast"), pageReady(), waitMod("headless-feedback"))
	if u, _ := findRuntimeURL(urls, "/runtime/headless-feedback.js"); u == "" {
		t.Error("/components/toast should fetch headless-feedback.js")
	}
}

func TestE2E_RuntimeSplit_ManifestIsContentAddressed(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/fileupload", waitFor(`!!document.querySelector('script[src*="/runtime/headless.js"]')`))
	manifest := evalStr(t, ctx, `JSON.stringify(window.__gofastr_runtime_modules || null) || document.getElementById('gofastr-runtime-modules')?.textContent || ''`)
	reqURL := evalStr(t, ctx, `document.querySelector('script[src*="/runtime/headless.js"]')?.getAttribute('src') || ''`)
	mustContain(t, "manifest", manifest, `"headless"`)
	if reqURL == "" || !strings.Contains(reqURL, "?v=") {
		t.Errorf("headless script URL = %q, want ?v=<hash>", reqURL)
	}
}

func TestE2E_RuntimeSplit_ClickBeforeCatalogStillOpens(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	app := newTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/widgets" {
			time.Sleep(800 * time.Millisecond)
		}
		app.Router().ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/components/drawer"),
		chromedp.WaitVisible(chromedp.CSS(`button[data-cui-open="site-demo-drawer"]`)),
		evalVoid(`document.querySelector('button[data-cui-open="site-demo-drawer"]').click()`),
		waitFor(`(w => !!w && !w.hasAttribute('hidden'))(document.querySelector('[data-cui-widget="site-demo-drawer"]'))`),
	)
	if !evalBool(t, ctx, `(w => !!w && !w.hasAttribute('hidden'))(document.querySelector('[data-cui-widget="site-demo-drawer"]'))`) {
		t.Error("data-cui-open click before /__gofastr/widgets resolved did not open widget")
	}
}

const (
	triggerFallbackToastJS = `(async () => {
		const r = await fetch('/__site/toast/push', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
		const header = r.headers.get('X-Gofastr-Toast');
		const apply = fn => { try { const p = JSON.parse(header); for (const c of (Array.isArray(p) ? p : [p])) fn(c); } catch (_) {} };
		window.__gofastr.loadModule('headless-feedback').then(() => apply(window.__gofastr.toast)).catch(() => { if (window.__gofastr._fallbackToast) apply(window.__gofastr._fallbackToast); });
	})()`
	pollFallbackToastJS = `window.__toastFallbackPoll = new Promise(resolve => {
		const t0 = performance.now();
		const tick = () => {
			const fb = document.querySelector('[data-cui-toast-fallback]');
			if (fb && fb.textContent.includes('Saved')) { resolve('ok'); return; }
			if (performance.now() - t0 > 30000) {
				resolve(JSON.stringify({fallbackPresent: !!fb, fallbackText: fb?.textContent || null, runtimeScripts: [...document.querySelectorAll('script[src*="/__gofastr/runtime/"]')].map(s => s.src), loadedModules: Object.keys(window.__gofastr?.loadedModules || {})}));
				return;
			}
			setTimeout(tick, 100);
		};
		tick();
	})`
)

func TestE2E_RuntimeSplit_ToastModuleFailureShowsFallback(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	app := newTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/headless-feedback.js" {
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		app.Router().ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := siteBrowserCtx(t)
	var res string
	mustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"),
		waitFor(`document.readyState === 'complete' && typeof window.__gofastr?.loadModule === 'function'`),
		evalVoid(triggerFallbackToastJS),
		chromedptest.EvalInto(pollFallbackToastJS, &res, chromedp.EvalAwaitPromise),
	)
	if res != "ok" {
		t.Errorf("toast fallback failed: %s", res)
	}
}

func TestE2E_RuntimeSplit_Toast500NotMaskedByStalePortCache(t *testing.T) {
	skipShort(t)
	app := newTestApp(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	prime := httptest.NewUnstartedServer(app.Router())
	prime.Listener = ln
	prime.Start()
	primeURL, addr := prime.URL, ln.Addr().String()
	ctxPrime := siteBrowserCtx(t)
	if err := chromedp.Do(ctxPrime, chromedp.Navigate(primeURL+"/"), waitMod("headless-feedback"), chromedp.Sleep(500*time.Millisecond)); err != nil {
		prime.CloseClientConnections()
		prime.Close()
		t.Fatalf("prime: %v", err)
	}
	prime.CloseClientConnections()
	prime.Close()

	var hits atomic.Int64
	broken := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/headless-feedback.js" {
			hits.Add(1)
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		app.Router().ServeHTTP(w, r)
	}))
	var ln500 net.Listener
	for attempt := 0; ; attempt++ {
		if ln500, err = net.Listen("tcp", addr); err == nil {
			break
		}
		if attempt >= 4 {
			t.Fatalf("rebind %s: %v", addr, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	broken.Listener = ln500
	broken.Start()
	t.Cleanup(func() { broken.CloseClientConnections(); broken.Close() })
	if broken.URL != primeURL {
		t.Fatalf("rebind origin changed: %s vs %s", primeURL, broken.URL)
	}

	ctx := siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	var res string
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(broken.URL+"/"),
		waitFor(`document.readyState === 'complete' && typeof window.__gofastr?.loadModule === 'function'`),
		evalVoid(triggerFallbackToastJS),
		chromedptest.EvalInto(pollFallbackToastJS, &res, chromedp.EvalAwaitPromise),
	)
	u, all := findRuntimeURL(urls, "/runtime/headless-feedback.js")
	if res != "ok" || u == "" || hits.Load() == 0 {
		t.Errorf("second context fallback failed: res=%s url=%q hits=%d all=%v", res, u, hits.Load(), all)
	}
}

func TestE2E_RuntimeSplit_MutationObserverLoadsNewMarker(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"), pageReady(),
		evalVoid(`const w = document.createElement('div'); w.innerHTML = window.__gofastr._html('<div data-hui-drop data-hui-drop-input="mut"><input type="file" id="mut"></div>'); document.body.appendChild(w);`),
		waitFor(`!!document.querySelector('script[src*="/runtime/headless.js"]')`), pageReady(),
	)
	if u, _ := findRuntimeURL(urls, "/runtime/headless.js"); u == "" {
		t.Error("appending [data-hui-drop] did not fetch headless.js")
	}
}

func TestE2E_RuntimeSplit_SPANavRescansLoadedModules(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/toast",
		evalVoid(`window.__gofastr.loadModule('headless-feedback')`),
		waitMod("headless-feedback"),
		evalVoid(`const G = window.__gofastr; window.__heldScanner = G._moduleScanners['headless-feedback']; delete G._moduleScanners['headless-feedback']; const s = document.createElement('div'); s.setAttribute('data-hui-toast-stack', 'spa-nav-rescan-test'); s.innerHTML = G._html('<div data-hui-toast-id="rescan-target" data-hui-toast-ttl-ms="300"><div class="fui-notification fui-notification--info">SPA nav rescan target</div></div>'); document.body.appendChild(s);`),
		evalVoid(`window.__gofastr._moduleScanners['headless-feedback'] = window.__heldScanner`),
	)
	if !evalBool(t, ctx, `!!document.querySelector('[data-hui-toast-id="rescan-target"]')`) || evalBool(t, ctx, `window.__gofastr._toastTimers.has('rescan-target')`) {
		t.Fatal("injected toast precondition failed")
	}
	mustDo(t, ctx,
		evalVoid(`window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: '/x' } }))`),
		waitFor(`!document.querySelector('[data-hui-toast-id="rescan-target"]')`),
	)
}

func TestE2E_RuntimeSplit_HoverPrefetch(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"), pageReady(),
		evalVoid(`const b = document.createElement('button'); b.setAttribute('data-cui-prefetch', 'popover'); b.textContent = 'prefetch test'; document.body.appendChild(b); b.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));`),
		waitFor(`!!document.querySelector('script[src*="/runtime/popover.js"]')`), pageReady(),
	)
	if u, all := findRuntimeURL(urls, "/runtime/popover.js"); u == "" {
		t.Errorf("pointerover on data-cui-prefetch did not fetch popover.js; observed: %v", all)
	}
}

func TestE2E_SetSignalRejectsJavascriptHref(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/",
		evalVoid(`for (const [id, sig] of [['sig-danger', 'danger_href'], ['sig-benign', 'benign_href']]) { const a = document.createElement('a'); a.id = id; a.setAttribute('data-cui-signal', sig); a.setAttribute('data-cui-signal-mode', 'attr'); a.setAttribute('data-cui-signal-attr', 'href'); document.body.appendChild(a); } window.__gofastr.setSignal('danger_href', 'javascript:alert(1)'); window.__gofastr.setSignal('benign_href', '/safe-path');`),
		waitFor(`document.getElementById('sig-benign').getAttribute('href') === '/safe-path'`),
	)
	if d := evalStr(t, ctx, `document.getElementById('sig-danger').getAttribute('href') || ''`); strings.HasPrefix(strings.ToLower(strings.TrimSpace(d)), "javascript:") {
		t.Errorf("setSignal accepted javascript: href — got %q", d)
	}
	if b := evalStr(t, ctx, `document.getElementById('sig-benign').getAttribute('href') || ''`); b != "/safe-path" {
		t.Errorf("setSignal mangled benign href — got %q", b)
	}
}

func TestE2E_AnchorDownloadSkipsSPA(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/",
		evalVoid(`window.__navigateFired = false; window.addEventListener('gofastr:navigate', () => { window.__navigateFired = true; }); const a = document.createElement('a'); a.href = '/some-file.csv'; a.setAttribute('download', 'file.csv'); document.body.appendChild(a); a.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));`),
		chromedp.Sleep(200*time.Millisecond),
	)
	if evalBool(t, ctx, `window.__navigateFired === true`) || evalStr(t, ctx, `location.pathname`) != "/" {
		t.Error("click on <a download> should skip SPA router")
	}
}

func TestE2E_HoverPrefetchLoadsModule(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"), pageReady(),
		evalVoid(`const b = document.createElement('button'); b.setAttribute('data-cui-prefetch', 'popover'); document.body.appendChild(b); b.dispatchEvent(new PointerEvent('pointerover', { bubbles: true })); b.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));`),
		waitMod("popover"),
	)
	if u, all := findRuntimeURL(urls, "/runtime/popover.js"); u == "" {
		t.Errorf("hover did not fetch popover; urls: %v", all)
	}
	if n := evalInt(t, ctx, `document.querySelectorAll('script[src*="/runtime/popover.js"]').length`); n != 1 {
		t.Errorf("popover loaded %d times, want 1", n)
	}
}

func TestE2E_IdleFallbackUsesRIC(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/",
		evalVoid(`window.__timeoutZeroSeen = false; window.requestIdleCallback = undefined; const origST = window.setTimeout; window.setTimeout = function(fn, ms) { if (ms === 0 || ms === undefined) window.__timeoutZeroSeen = true; return origST.call(window, fn, ms); }; if (window.__gofastr.loadedModules) delete window.__gofastr.loadedModules['sse']; if (!document.querySelector('[data-cui-push],[data-hui-system-offline]')) { const d = document.createElement('div'); d.setAttribute('data-island', 'ric-probe'); d.setAttribute('data-cui-push', ''); document.body.appendChild(d); } window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: '/x' } }));`),
		waitFor(`window.__timeoutZeroSeen === true`),
	)
	if !evalBool(t, ctx, `window.__timeoutZeroSeen === true`) {
		t.Error("_scheduleIdleModules never scheduled setTimeout(fn, 0) fallback")
	}
}

const (
	pingModulePath = "/__gofastr/runtime/site-ping.js"
	pingDemoPath   = "/components/button"
)

func waitPingFetched(urls *sync.Map) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for end := time.Now().Add(waitForTimeout); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
			if u, _ := findRuntimeURL(urls, pingModulePath); u != "" {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		_, all := findRuntimeURL(urls, pingModulePath)
		return fmt.Errorf("%s never fetched; observed: %v", pingModulePath, all)
	})
}

func TestE2E_BehaviorRegistry_NoMarkerNoFetch(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(base+"/"), pageReady(), chromedp.Sleep(500*time.Millisecond))
	if u, _ := findRuntimeURL(urls, pingModulePath); u != "" {
		t.Errorf("home page should NOT fetch site-ping; got %s", u)
	}
}

func TestE2E_BehaviorRegistry_MarkerLoadsAndAttaches(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+pingDemoPath), chromedp.WaitVisible(chromedp.ID(`site-ping-btn`)),
		waitFor(`document.getElementById('site-ping-btn').getAttribute('data-site-pinged') === '1'`),
		clickID(`site-ping-btn`),
		waitFor(`document.getElementById('site-ping-btn').getAttribute('aria-pressed') === 'true'`),
		waitFor(`document.querySelector('[data-site-ping-count]').textContent === 'Pings received: 1'`),
	)
	if u, all := findRuntimeURL(urls, pingModulePath); u == "" {
		t.Errorf("%s should fetch site-ping; observed: %v", pingDemoPath, all)
	}
	if evalStr(t, ctx, `document.getElementById('site-ping-btn').getAttribute('data-site-pinged') || ''`) != "1" ||
		evalStr(t, ctx, `document.getElementById('site-ping-btn').getAttribute('aria-pressed') || ''`) != "true" {
		t.Error("site-ping button attach or aria-pressed toggle failed")
	}
}

func TestE2E_BehaviorRegistry_ContentAddressed(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+pingDemoPath), chromedp.WaitVisible(chromedp.ID(`site-ping-btn`)), pageReady(),
		waitPingFetched(urls), waitFor(`document.getElementById('site-ping-btn').getAttribute('data-site-pinged') === '1'`),
	)
	u, all := findRuntimeURL(urls, pingModulePath)
	wantV := runtime.ModuleHash("site-ping")
	if u == "" || wantV == "" || !strings.Contains(u, "?v="+wantV) {
		t.Fatalf("site-ping URL=%q want ?v=%q (all=%v)", u, wantV, all)
	}
	if got := evalStr(t, ctx, `window.__gofastr_runtime_modules?.['site-ping'] || ''`); got != wantV {
		t.Errorf("manifest['site-ping'] = %q, want %q", got, wantV)
	}
	if !evalBool(t, ctx, `!!(window.__gofastr_behaviors?.['site-ping']?.s?.includes('[data-site-ping]'))`) {
		t.Error("window.__gofastr_behaviors missing site-ping marker")
	}
}

func TestE2E_BehaviorRegistry_SPANavLoadsBehavior(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"), pageReady(),
		evalVoid(`const a = document.createElement('a'); a.href = '`+pingDemoPath+`'; document.body.appendChild(a); a.click();`),
		chromedp.WaitVisible(chromedp.ID(`site-ping-btn`)),
		waitFor(`document.getElementById('site-ping-btn').getAttribute('data-site-pinged') === '1'`),
	)
	if u, all := findRuntimeURL(urls, pingModulePath); u == "" {
		t.Errorf("SPA nav to %s did not fetch site-ping; observed: %v", pingDemoPath, all)
	}
}

func TestE2E_BehaviorRegistry_HoverPrefetch(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	urls := collectRuntimeModuleURLs(ctx)
	mustDo(t, ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"), pageReady(),
		evalVoid(`const b = document.createElement('button'); b.setAttribute('data-cui-prefetch', 'site-ping'); document.body.appendChild(b); b.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));`),
		waitPingFetched(urls),
	)
	if u, all := findRuntimeURL(urls, pingModulePath); u == "" {
		t.Errorf("hover prefetch site-ping did not fetch; observed: %v", all)
	}
}

func TestE2E_BehaviorRegistry_OtherPagesCarryNoMarker(t *testing.T) {
	t.Parallel()
	skipShort(t)
	res, err := http.Get(siteE2EServer(t) + "/components/datatable")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Request.URL.Path != "/components/datatable" {
		t.Fatalf("GET /components/datatable: %s (%s)", res.Status, res.Request.URL.Path)
	}
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	mustNotContain(t, "/components/datatable", string(b), "data-site-ping", `data-cui-prefetch="site-ping"`, "Registered behaviour")
}

// ─── Signal store, interactive rendering, & optimistic recipes ───────────────

var interactiveSlugs = []string{
	"counter", "tabs", "toggle", "collapsible", "dropdown", "scroll-reveal", "signal-animate", "signal-store", "section-menu",
}

func TestE2E_InteractiveComponents_NoConsoleErrors(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, slug := range interactiveSlugs {
		t.Run(slug, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			sink := &consoleErrSink{}
			sink.listen(ctx)
			mustDo(t, ctx, chromedptest.Send(cdpruntime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}),
				chromedp.Navigate(base+"/components/"+slug), pageReady(), chromedp.Sleep(700*time.Millisecond))
			if errs := sink.errors(); len(errs) > 0 {
				t.Errorf("/components/%s console errors:\n  %s", slug, strings.Join(errs, "\n  "))
			}
		})
	}
}

const dropdownPanelSettled = `(p=>!!p&&p.getClientRects().length>0&&p.getAnimations().every(a=>a.playState!=='running'))(document.querySelector('[data-cui-dropdown-panel]'))`

func checkInteractiveNoOverflow(t *testing.T, base string) {
	ctx := siteBrowserCtx(t)
	for _, slug := range interactiveSlugs {
		mustDo(t, ctx, chromedp.Navigate(base+"/components/"+slug), chromedp.WaitReady(chromedp.CSS("body")))
		if evalBool(t, ctx, `document.documentElement.scrollWidth > window.innerWidth + 1`) {
			t.Errorf("/components/%s overflows horizontally", slug)
		}
	}
}

func checkStoreProducersStyled(t *testing.T, base string) {
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/signal-store"), chromedp.WaitReady(chromedp.CSS(`button[data-cui-signal-set]`)))
	if !evalBool(t, ctx, `(()=>{const c=getComputedStyle(document.querySelector('button[data-cui-signal-set]'));return c.backgroundColor!=='rgba(0, 0, 0, 0)'||c.borderStyle!=='none'})()`) ||
		evalFloat(t, ctx, `document.querySelector('button[data-cui-signal-set]').getBoundingClientRect().height`) < 36 {
		t.Error("store producer buttons render unstyled or too short")
	}
}

func checkDropdownFloatingMenu(t *testing.T, base string) {
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/dropdown"), chromedp.WaitReady(chromedp.CSS(`[data-cui-dropdown]`)), pageReady())
	if !evalBool(t, ctx, `(()=>{const c=getComputedStyle(document.querySelector('[data-cui-dropdown]'));return c.backgroundColor!=='rgba(0, 0, 0, 0)'||c.borderStyle!=='none'})()`) {
		t.Error("dropdown trigger unstyled")
	}
	mustDo(t, ctx, clickCSS(`[data-cui-dropdown]`), waitFor(dropdownPanelSettled))
	got := evalInto[struct {
		Pos, Shadow, BG string
		LastVisible     bool
	}](t, ctx, `(()=>{const p=document.querySelector('[data-cui-dropdown-panel]'),cs=getComputedStyle(p),items=[...p.querySelectorAll('a')],el=items[items.length-1],r=el.getBoundingClientRect(),top=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2);return {pos:cs.position,shadow:cs.boxShadow,bg:cs.backgroundColor,lastVisible:top===el||el.contains(top)}})()`)
	if got.Pos != "absolute" || got.Shadow == "none" || got.BG == "rgba(0, 0, 0, 0)" || !got.LastVisible {
		t.Errorf("dropdown panel surface invalid: %+v", got)
	}
}

func checkDropdownFollowsDarkTheme(t *testing.T, base string) {
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/dropdown"), chromedp.WaitReady(chromedp.CSS(`[data-cui-dropdown]`)), pageReady(),
		evalVoid(`document.documentElement.setAttribute('data-color-scheme','dark')`), clickCSS(`[data-cui-dropdown]`),
		waitFor(dropdownPanelSettled+`&&document.body.getAnimations().every(a=>a.playState!=='running')`))
	if !evalBool(t, ctx, `(()=>{const L=s=>{const m=/oklch\(([\d.]+)/.exec(s);if(m)return parseFloat(m[1]);const n=/rgb[a]?\((\d+), (\d+), (\d+)/.exec(s);return n?(+n[1]+ +n[2]+ +n[3])/765:null;};const pg=L(getComputedStyle(document.body).backgroundColor),pn=L(getComputedStyle(document.querySelector('[data-cui-dropdown-panel]')).backgroundColor);return pg!=null&&pn!=null&&(pg<0.5)===(pn<0.5);})()`) {
		t.Error("dropdown panel does not follow dark theme")
	}
}

func checkInteractiveShowCode(t *testing.T, base string) {
	ctx := siteBrowserCtx(t)
	for _, slug := range interactiveSlugs {
		mustDo(t, ctx, chromedp.Navigate(base+"/components/"+slug), chromedp.WaitReady(chromedp.CSS("body")))
		if !evalBool(t, ctx, `!!document.querySelector('#example pre')`) {
			t.Errorf("/components/%s missing #example pre", slug)
		}
	}
}

func checkToggleThumbMoves(t *testing.T, base string) {
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/toggle"), chromedp.WaitReady(chromedp.CSS(`.fui-toggle__thumb`)), pageReady())
	offT := evalStr(t, ctx, `getComputedStyle(document.querySelector('.fui-toggle__thumb')).transform`)
	mustDo(t, ctx, clickCSS(`[data-cui-comp="fui-toggle"]`), waitFor(`(t=>getComputedStyle(t).transform!==`+strconv.Quote(offT)+`&&t.getAnimations().every(a=>a.playState!=='running'))(document.querySelector('.fui-toggle__thumb'))`))
	if evalStr(t, ctx, `getComputedStyle(document.querySelector('.fui-toggle__thumb')).transform`) == offT {
		t.Errorf("toggle thumb transform stayed %q", offT)
	}
}

func TestE2E_InteractiveComponents_RenderCorrectly(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	t.Run("no-horizontal-overflow", func(t *testing.T) { checkInteractiveNoOverflow(t, base) })
	t.Run("store-producers-are-styled-buttons", func(t *testing.T) { checkStoreProducersStyled(t, base) })
	t.Run("dropdown-renders-as-floating-menu", func(t *testing.T) { checkDropdownFloatingMenu(t, base) })
	t.Run("dropdown-themes-with-page", func(t *testing.T) { checkDropdownFollowsDarkTheme(t, base) })
	t.Run("interactive-pages-show-example-code", func(t *testing.T) { checkInteractiveShowCode(t, base) })
	t.Run("toggle-thumb-moves-on-flip", func(t *testing.T) { checkToggleThumbMoves(t, base) })
}

func TestE2E_BreadcrumbCategoryScrollsToSection(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/signal-store",
		chromedp.WaitReady(chromedp.CSS(`[data-cui-scope="docsite-docpage"] .crumbs`)),
		clickCSS(`[data-cui-scope="docsite-docpage"] .crumbs a[href*="#"]`),
		waitFor(`location.hash==='#clientside-interactivity'`), pageReady(),
		waitFor(`(()=>{const el=document.getElementById('clientside-interactivity');if(!el)return false;const top=el.getBoundingClientRect().top,h=document.querySelector('header[role="banner"]'),hb=h?h.getBoundingClientRect().bottom:0;return scrollY>=50&&top<innerHeight&&top>=-20&&top>=hb-2})()`),
	)
	if evalStr(t, ctx, `location.hash`) != "#clientside-interactivity" || evalFloat(t, ctx, `window.scrollY`) < 50 {
		t.Error("breadcrumb category hash navigation failed")
	}
}

func TestE2E_ScrollRevealAnimates(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const sel = `#guide-reveal-resilient`
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/scroll-reveal"), chromedp.WaitReady(chromedp.CSS(sel)),
		waitFor(`(el=>el.classList.contains('cui-hidden')&&getComputedStyle(el).opacity==='0')(document.querySelector('`+sel+`'))`))
	if evalStr(t, ctx, `getComputedStyle(document.querySelector('`+sel+`')).opacity`) != "0" {
		t.Error("reveal box should start at opacity 0")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('`+sel+`').scrollIntoView({block:'center'})`),
		waitFor(`(el=>el.classList.contains('cui-revealed')&&getComputedStyle(el).opacity==='1')(document.querySelector('`+sel+`'))`))
	if evalStr(t, ctx, `getComputedStyle(document.querySelector('`+sel+`')).opacity`) != "1" ||
		!strings.Contains(evalStr(t, ctx, `document.querySelector('`+sel+`').className`), "cui-revealed") {
		t.Error("reveal box did not animate to opacity 1 + cui-revealed")
	}
}

func TestE2E_SignalAnimateExpands(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const hasOpen = `document.getElementById('guide-anim-target-a').classList.contains('is-open')`
	ctx, _ := e2eVisit(t, "/components/signal-animate", chromedp.WaitReady(chromedp.CSS(`#guide-anim-target-a`)))
	if evalBool(t, ctx, hasOpen) {
		t.Error("panel carries is-open before toggle")
	}
	mustDo(t, ctx, clickCSS(`#guide-anim-toggle-btn`), waitFor(hasOpen))
	if !evalBool(t, ctx, hasOpen) {
		t.Error("toggling signal did not add is-open")
	}
	mustDo(t, ctx, clickCSS(`#guide-anim-toggle-btn`), waitFor(`!`+hasOpen))
	if evalBool(t, ctx, hasOpen) {
		t.Error("toggling signal off did not remove is-open")
	}
}

func TestE2E_SignalStoreFanout(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/signal-store", chromedp.WaitReady(chromedp.CSS(`#guide-store-consumer-header`)))
	if evalStr(t, ctx, `String(window.__gofastr.getSignal('guide.workspace'))`) != "Northwind" ||
		strings.TrimSpace(evalStr(t, ctx, `document.getElementById('guide-store-consumer-header').innerText`)) != "Northwind" {
		t.Error("initial seeded signal mismatch")
	}
	mustDo(t, ctx, clickCSS(`#guide-store-contoso`),
		waitFor(`['#guide-store-consumer-header','#guide-store-consumer-summary'].every(s=>document.querySelector(s).innerText.trim()==='Contoso')`))
}

func optimisticVisit(t *testing.T, path string) (context.Context, string, *consoleErrSink) {
	t.Helper()
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	mustDo(t, ctx, chromedptest.Send(cdpruntime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}), chromedp.Navigate(base+path), pageReady())
	return ctx, base, sink
}

func TestE2E_Optimistic_InlineEdit_SuccessAndRollback(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _, sink := optimisticVisit(t, "/components/optimisticinlineedit")
	const okBtn = `document.querySelector('[data-hui-action-endpoint="/__site/optimistic/edit/ok"]')`
	const failBtn = `document.querySelector('[data-hui-action-endpoint="/__site/optimistic/edit/fail"]')`
	mustDo(t, ctx, waitMod("headless"))
	if evalStr(t, ctx, okBtn+`.getAttribute('data-state')`) != "idle" {
		t.Error("ok initial state != idle")
	}
	mustDo(t, ctx, evalVoid(okBtn+`.click()`), waitFor(okBtn+`.getAttribute('data-state') === 'committed'`))
	mustDo(t, ctx, evalVoid(failBtn+`.click()`), waitFor(failBtn+`.getAttribute('data-state') === 'error'`), waitFor(failBtn+`.getAttribute('data-state') === 'idle'`))
	if !sink.rejectSeen("/__site/optimistic/edit/fail") {
		t.Error("expected 422 reject entry for /__site/optimistic/edit/fail")
	}
	if errs := sink.errorsExcludingExpectedReject("/__site/optimistic/edit/fail"); len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
}

func TestE2E_Optimistic_Create_AppendsAndPersists(t *testing.T) {
	resetOptimisticNotes()
	t.Cleanup(resetOptimisticNotes)
	ctx, base, sink := optimisticVisit(t, "/components/optimisticcreate")
	const countJS = `document.querySelectorAll('[data-cui-signal="opt-create-list"] [data-opt-id]').length`
	const lastIDJS = `(()=>{const rows=document.querySelectorAll('[data-cui-signal="opt-create-list"] [data-opt-id]');return rows[rows.length-1]?.getAttribute('data-opt-id')||'';})()`
	before, lastBefore := evalInt(t, ctx, countJS), evalStr(t, ctx, lastIDJS)
	if before == 0 {
		t.Fatal("expected non-empty initial list")
	}
	mustDo(t, ctx, clickCSS(`button[data-cui-rpc="/__site/optimistic/create"]`), waitFor(fmt.Sprintf(`%s > %d`, countJS, before)))
	after, lastAfter := evalInt(t, ctx, countJS), evalStr(t, ctx, lastIDJS)
	if after != before+1 || lastAfter == "" || lastAfter == lastBefore {
		t.Errorf("after append: count=%d (want %d) lastID=%q (was %q)", after, before+1, lastAfter, lastBefore)
	}
	mustDo(t, ctx, chromedp.Navigate(base+"/components/optimisticcreate"), pageReady())
	if evalInt(t, ctx, countJS) != after {
		t.Errorf("list length after reload != %d", after)
	}
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

func TestE2E_Optimistic_Delete_RemovesOnConfirm(t *testing.T) {
	resetOptimisticNotes()
	t.Cleanup(resetOptimisticNotes)
	ctx, _, sink := optimisticVisit(t, "/components/optimisticdelete")
	const countJS = `document.querySelectorAll('[data-cui-signal="opt-delete-list"] [data-opt-id]').length`
	const n1JS = `!!document.querySelector('[data-cui-signal="opt-delete-list"] [data-opt-id="n1"]')`
	before := evalInt(t, ctx, countJS)
	if !evalBool(t, ctx, n1JS) {
		t.Fatal("expected n1 before delete")
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelector('button[data-cui-open="opt-delete-n1"]').click()`),
		waitFor(`!!document.querySelector('[data-cui-widget="opt-delete-n1"]')`),
		clickCSS(`[data-cui-widget="opt-delete-n1"] .fui-confirm-action__actions button.fui-button--danger`),
		waitFor(`!`+n1JS),
	)
	if evalInt(t, ctx, countJS) != before-1 || evalBool(t, ctx, n1JS) {
		t.Error("delete confirm did not reconcile list")
	}
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

func TestE2E_Optimistic_Slow_PendingThenCommit(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _, sink := optimisticVisit(t, "/components/optimisticslow")
	const btn = `document.querySelector('[data-hui-action-endpoint="/__site/optimistic/slow"]')`
	mustDo(t, ctx, waitMod("headless"), evalVoid(btn+`.click()`), waitFor(btn+`.getAttribute('data-state') === 'pending'`))
	if evalStr(t, ctx, btn+`.getAttribute('aria-busy')`) != "true" || evalBool(t, ctx, btn+`.disabled`) {
		t.Error("pending must set aria-busy=true and keep disabled=false")
	}
	mustDo(t, ctx, waitFor(btn+`.getAttribute('data-state') === 'committed'`))
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

func TestE2E_Optimistic_Fail_RollsBack(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _, sink := optimisticVisit(t, "/components/optimisticslow")
	const btn = `document.querySelector('[data-hui-action-endpoint="/__site/optimistic/fail"]')`
	mustDo(t, ctx, waitMod("headless"), evalVoid(btn+`.click()`),
		waitFor(btn+`.getAttribute('data-state') === 'error'`), waitFor(btn+`.getAttribute('data-state') === 'idle'`))
	if !sink.rejectSeen("/__site/optimistic/fail") {
		t.Error("expected 422 reject entry for /__site/optimistic/fail")
	}
	if errs := sink.errorsExcludingExpectedReject("/__site/optimistic/fail"); len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
}

func TestE2E_Optimistic_Delete_Fail_LeavesListUnchanged(t *testing.T) {
	resetOptimisticNotes()
	t.Cleanup(resetOptimisticNotes)
	ctx, _, sink := optimisticVisit(t, "/components/optimisticdelete")
	const listHTML = `document.querySelector('[data-cui-signal="guide-opt-delete-fail-list"]').innerHTML`
	const countJS = `document.querySelectorAll('[data-cui-signal="guide-opt-delete-fail-list"] [data-opt-id]').length`
	const n1JS = `!!document.querySelector('[data-cui-signal="guide-opt-delete-fail-list"] [data-opt-id="n1"]')`
	beforeHTML, beforeCount := evalStr(t, ctx, listHTML), evalInt(t, ctx, countJS)
	if beforeCount == 0 || !evalBool(t, ctx, n1JS) {
		t.Fatal("expected non-empty list containing n1")
	}
	mustDo(t, ctx,
		evalVoid(`document.getElementById('guide-opt-delete-fail-btn').click()`),
		waitFor(`!!document.querySelector('dialog[role="alertdialog"][open]')`),
		clickCSS(`dialog[role="alertdialog"][open] [data-cui-confirm-part="accept-danger"]`),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			for end := time.Now().Add(waitForTimeout); !sink.rejectSeen("/__site/optimistic/delete/fail"); time.Sleep(25 * time.Millisecond) {
				if time.Now().After(end) {
					return fmt.Errorf("no 422 entry for /__site/optimistic/delete/fail")
				}
			}
			return nil
		}),
		chromedp.Sleep(200*time.Millisecond),
	)
	if evalStr(t, ctx, listHTML) != beforeHTML || evalInt(t, ctx, countJS) != beforeCount || !evalBool(t, ctx, n1JS) {
		t.Error("failed delete mutated list HTML or count")
	}
	saw422 := false
	sink.mu.Lock()
	for _, e := range sink.errs {
		if e.matchesReject([]string{"/__site/optimistic/delete/fail"}) && strings.Contains(e.text, "422") {
			saw422 = true
		}
	}
	sink.mu.Unlock()
	if !saw422 {
		t.Error("expected HTTP 422 entry for /__site/optimistic/delete/fail")
	}
	if errs := sink.errorsExcludingExpectedReject("/__site/optimistic/delete/fail"); len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
}
