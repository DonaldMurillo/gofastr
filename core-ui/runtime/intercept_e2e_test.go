package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestInterceptTabSteps(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	tab := wrapTab(t, ctx)
	tab.waitJS("window.__gofastr._overlay")
	tab.eval(`
		document.getElementById('rec-a').innerHTML =
			'<button id="start">Start</button><a href="/" id="link">Link</a><input type="checkbox" id="check">' +
			'<input type="radio" name="x"><input type="radio" name="x" id="chosen" checked>' +
			'<form><input type="radio" name="x" id="first"><input type="radio" name="x"></form><input id="end">';
		document.getElementById('start').focus();
		window.addEventListener('keydown', e => window.stepped = e.defaultPrevented);
	`)
	for _, tc := range []struct {
		mod   chromedp.Modifier
		order string
	}{
		{chromedp.ModifierNone, "link check chosen first end start"},
		{chromedp.ModifierShift, "end first chosen check link start"},
	} {
		for _, want := range strings.Fields(tc.order) {
			tab.do(chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(tc.mod)))
			if got := tab.evalStr("document.activeElement.id"); got != want || !tab.evalBool("stepped") {
				t.Fatalf("Tab (modifier %v) focused %q, defaultPrevented=%t, want explicit step to %q", tc.mod, got, tab.evalBool("stepped"), want)
			}
		}
	}
	tab.eval("document.activeElement.addEventListener('keydown', e => e.preventDefault(), {once:true})")
	tab.do(chromedp.KeyEvent(kb.Tab))
	if got := tab.evalStr("document.activeElement.id"); got != "start" {
		t.Fatalf("canceled Tab moved focus to %q", got)
	}
}

func TestInterceptEmbeddedControls(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	tab := wrapTab(t, ctx)
	tab.waitJS("window.__gofastr._overlay")
	tab.eval(`
		document.getElementById('rec-a').innerHTML =
			'<button id="start">Start</button><div id="scroll" style="height:16px;overflow:auto"><div style="height:80px"></div></div>' +
			'<x-card></x-card><iframe id="pay" srcdoc="<input id=number>"></iframe>';
		const card = document.querySelector('x-card').attachShadow({mode:'open'});
		card.innerHTML = '<input id="name"><button tabindex="-2">Skip</button><x-more></x-more>';
		card.querySelector('x-more').attachShadow({mode:'open'}).innerHTML = '<button id="more">More</button>';
		document.getElementById('start').focus();
	`)
	tab.waitJS("document.getElementById('pay').contentDocument?.getElementById('number')")
	for _, tc := range []struct {
		mod   chromedp.Modifier
		order string
	}{
		{chromedp.ModifierNone, "scroll name more pay number start"},
		{chromedp.ModifierShift, "pay number more name scroll start"},
	} {
		for _, want := range strings.Fields(tc.order) {
			tab.do(chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(tc.mod)))
			got := tab.evalStr(`(() => {
				let el = document.activeElement;
				while (el.shadowRoot?.activeElement) el = el.shadowRoot.activeElement;
				return el.contentDocument?.activeElement.id || el.id;
			})()`)
			if got != want {
				t.Fatalf("Tab (modifier %v) focused %q, want %q", tc.mod, got, want)
			}
		}
	}
	for _, tc := range []struct {
		mod  chromedp.Modifier
		want string
	}{
		{chromedp.ModifierNone, "more"},
		{chromedp.ModifierShift, "name"},
	} {
		tab.eval(`document.querySelector('x-card').shadowRoot.querySelector('[tabindex="-2"]').focus()`)
		tab.do(chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(tc.mod)))
		got := tab.evalStr(`(() => {
			let el = document.activeElement;
			while (el.shadowRoot?.activeElement) el = el.shadowRoot.activeElement;
			return el.id;
		})()`)
		if got != tc.want {
			t.Fatalf("Shadow negative-tabindex recovery (modifier %v) focused %q, want %q", tc.mod, got, tc.want)
		}
	}
}

func TestInterceptNativeTabStops(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	tab := wrapTab(t, ctx)
	tab.waitJS("window.__gofastr._overlay")
	// Chromium exposes several segments per date. Count visits instead of
	// assuming a particular locale, picker button or time precision.
	tab.eval(`
		document.head.insertAdjacentHTML('beforeend', '<style>.cui-visually-hidden{position:absolute!important;width:1px;height:1px;padding:0;margin:-1px;overflow:clip;clip-path:inset(50%);white-space:nowrap;border:0}.grid-field{display:grid;gap:16px}</style>');
		document.getElementById('rec-a').innerHTML =
			'<button id="start">Start</button><div class="grid-field"><label for="day">Day</label><input id="day" type="date"><input id="when" type="datetime-local"></div>' +
			'<audio id="sound" controls></audio><video id="movie" controls></video>';
		document.getElementById('start').focus();
	`)
	dayBefore, whenBefore := elementRect(tab, "day"), elementRect(tab, "when")
	for _, tc := range []struct {
		mod   chromedp.Modifier
		order string
	}{
		{chromedp.ModifierNone, "day when sound movie start"},
		{chromedp.ModifierShift, "movie sound when day start"},
	} {
		checkNativeTabCycle(t, tab, tc.mod, tc.order, dayBefore, whenBefore)
	}
	assertGridAligned(t, tab, dayBefore, whenBefore, "after guards cleared")
}

func elementRect(tab *e2eTab, id string) string {
	return tab.evalStr(`(() => { const r = document.getElementById('` + id + `').getBoundingClientRect(); return Math.round(r.left) + ',' + Math.round(r.top) + ',' + Math.round(r.width) + ',' + Math.round(r.height); })()`)
}

func assertGridAligned(t *testing.T, tab *e2eTab, dayBefore, whenBefore, phase string) {
	t.Helper()
	if gotDay, gotWhen := elementRect(tab, "day"), elementRect(tab, "when"); gotDay != dayBefore || gotWhen != whenBefore {
		t.Fatalf("grid field shifted %s: day %q->%q, when %q->%q", phase, dayBefore, gotDay, whenBefore, gotWhen)
	}
}

func checkNativeTabCycle(t *testing.T, tab *e2eTab, mod chromedp.Modifier, wantOrder, dayBefore, whenBefore string) {
	t.Helper()
	var order []string
	visits := make(map[string]int)
	for range 32 {
		tab.do(chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(mod)))
		got := tab.evalStr("document.activeElement.id")
		if got == "day" || got == "when" {
			assertGridAligned(t, tab, dayBefore, whenBefore, "while guards active")
		}
		if len(order) == 0 || order[len(order)-1] != got {
			order = append(order, got)
		}
		visits[got]++
		if got == "start" {
			break
		}
	}
	if strings.Join(order, " ") != wantOrder || visits["day"] < 3 || visits["when"] < 3 {
		t.Fatalf("Tab (modifier %v) visited %v (%v), want %s with date segments", mod, order, visits, wantOrder)
	}
}

func TestInterceptBackground(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, startInterceptStackServer(t).srv.URL+"/list")
	tab.eval(`
		document.querySelector('main').setAttribute('aria-hidden', 'false');
		document.querySelector('main').insertAdjacentHTML('beforeend', '<dialog id="page-dlg"><button id="dlg-ok">OK</button><button id="dlg-cancel">Cancel</button></dialog>');
		document.getElementById('ready').setAttribute('data-cui-widget', 'background');
		document.body.insertAdjacentHTML('beforeend', '<header id="hdr">Nav</header><aside inert="inert" aria-hidden="false"></aside><div role="status"></div>');
		const hdr = document.getElementById('hdr');
		(window.__gofastr._inertClaims ||= new WeakMap()).set(hdr, 1);
		hdr.setAttribute('inert', '');
	`)
	tab.click("#to-a")
	tab.waitVisible("#rec-a")
	tab.eval(`
		document.getElementById('to-a').focus();
		document.body.insertAdjacentHTML('beforeend', '<button id="late">Late</button><div popover></div><div data-cui-widget="alerts"><div data-hui-toast-stack></div></div>');
	`)
	const untouched = `document.querySelector('aside[inert="inert"][aria-hidden="false"]') && !document.querySelector(':is([role=status],[popover],[data-cui-widget=alerts]):is([inert],[aria-hidden])')`
	if !tab.evalBool(untouched + ` && document.activeElement.id === 'rec-note' && document.querySelectorAll('body > :is(main,#ready,#late,#hdr)[inert]').length === 4 && !!document.querySelector('main[aria-hidden=false]')`) {
		t.Fatal("background controls must be inert without clobbering aria-hidden, portals and existing inert state untouched")
	}
	if !tab.evalBool(`(() => {
		const hdr = document.getElementById('hdr');
		const c = window.__gofastr._inertClaims;
		const n = (c.get(hdr) || 0) - 1;
		if (n <= 0) { c.delete(hdr); hdr.removeAttribute('inert'); } else c.set(hdr, n);
		return hdr.inert;
	})()`) {
		t.Fatal("releasing a prior shared inert claim while a drawer is open must keep header inert")
	}
	if !tab.evalBool(`(() => {
		const dlg = document.getElementById('page-dlg');
		dlg.showModal();
		const first = window.__gofastr._overlay.focusFirst(dlg);
		const ev = new KeyboardEvent('keydown', { key: 'Tab', cancelable: true });
		window.__gofastr._overlay.trapTab(ev, dlg);
		const second = document.activeElement;
		dlg.close();
		return first?.id === 'dlg-ok' && second?.id === 'dlg-cancel';
	})()`) {
		t.Fatal("modal dialog inside isolated page container must stay reachable by focusFirst and trapTab")
	}
	tab.click("#a-to-rel")
	tab.waitVisible("#rel-r1")
	tab.do(chromedp.KeyEvent(kb.Escape))
	tab.waitJS("location.pathname === '/rec/a'")
	if !tab.evalBool("document.querySelector('main').inert") {
		t.Fatal("closing the top layer released the page")
	}
	tab.click("#a-close")
	tab.waitJS("!document.getElementById('cui-intercept')")
	if !tab.evalBool(untouched + ` && document.querySelector('main[aria-hidden=false]:not([inert])') && !document.querySelector(':is(#late,#ready,#hdr):is([inert],[aria-hidden])') && document.activeElement.id === 'to-a'`) {
		t.Fatal("last close did not restore background attributes and focus")
	}
}

func TestInterceptDefersToConfirmDialog(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	tab := wrapTab(t, ctx)
	tab.eval(fmt.Sprintf(`
		document.body.insertAdjacentHTML('beforeend', %q);
		document.getElementById('rec-a').insertAdjacentHTML('beforeend', '<button id="ask">Delete</button>');
		document.getElementById('ask').onclick = async () => {
			await __gofastr.loadModule('confirm');
			window.answer = await __gofastr.askWords({message:'Delete?'});
		};
	`, confirmTemplate))
	for _, key := range []string{kb.Escape, kb.Enter} {
		tab.click("#ask")
		tab.waitJS("document.querySelector('body > dialog:modal')")
		if tab.evalBool("!!document.querySelector('dialog:is([inert],[aria-hidden])')") {
			t.Fatal("confirm hidden by drawer")
		}
		tab.do(chromedp.KeyEvent(kb.Tab))
		tab.waitJS(`document.activeElement.getAttribute('data-cui-confirm-part') === 'accept'`)
		tab.do(chromedp.KeyEvent(key))
		tab.waitJS(`!document.querySelector('dialog:modal') && document.activeElement.id === 'ask'`)
		if tab.evalBool("answer") != (key == kb.Enter) {
			t.Fatalf("wrong answer to confirm for %q", key)
		}
	}
	if snapshot := readStack(ctx); len(snapshot.Layers) != 1 || snapshot.URL != "/rec/a" {
		t.Fatalf("confirm closed its intercept pane: %+v", snapshot)
	}
	tab.do(chromedp.KeyEvent(kb.Escape))
	tab.waitJS("!document.getElementById('rec-a')")
}

func TestInterceptGuardsUnsupportedModal(t *testing.T) {
	chromedptest.Parallel(t)
	for _, key := range []string{"Escape", "Tab", "ShiftTab"} {
		t.Run(key, func(t *testing.T) {
			server := startInterceptStackServer(t)
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(server.srv.URL+"/list"),
				chromedp.Click("#to-a"), chromedp.WaitVisible("#rec-a"),
				chromedp.Evaluate[chromedp.Void](`(()=>{
const query=document.querySelector.bind(document);
document.querySelector=selector=>{if(selector.includes(':modal')) throw new DOMException('Unsupported :modal selector','SyntaxError');return query(selector)};
const pane=document.getElementById('rec-a').parentElement;
window.paneItems=[...pane.querySelectorAll(__gofastr._focusSel)].filter(item=>item.offsetParent!==null);
window.paneItems[window.paneItems.length-1].focus();
})()`))
			var handled bool
			expression := `(()=>{
const key=` + fmt.Sprintf("%q", key) + `,reverse=key==='ShiftTab';
if(reverse) window.paneItems[0].focus();
const event=new KeyboardEvent('keydown',{key:reverse?'Tab':key,shiftKey:reverse,bubbles:true,cancelable:true});
document.activeElement.dispatchEvent(event);
return event.defaultPrevented && (key==='Escape' || document.activeElement===window.paneItems[reverse?window.paneItems.length-1:0]);
})()`
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(expression, &handled))
			if !handled {
				t.Fatalf("%s was not handled when :modal rejects", key)
			}
			if key == "Escape" {
				chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!document.getElementById('rec-a')`, chromedp.WithPollingTimeout(3*time.Second)))
			}
		})
	}
}

// An intercepted pane loads the stylesheet of every component it brings that the page under it did not carry: the.
func TestInterceptPaneLoadsComponentCSS(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('rec-a')`) {
		t.Fatalf("the record pane never opened: %+v", readStack(ctx))
	}
	styled := `(() => { const p = document.querySelector('#rec-a [data-cui-comp="intercept-probe"]');
		return !!document.querySelector('link[data-cui-style="intercept-probe"]') && !!p && p.getBoundingClientRect().width === 7; })()`
	if !interceptWait(ctx, styled) {
		t.Fatal("the pane's component stylesheet never loaded")
	}
}

// An intercepted pane enters the DOM styled: it waits for the sheets it brings the way a navigation does, so a slow.
func TestInterceptPaneWaitsForSheet(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	s.cssDelay.Store(700)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`new MutationObserver(() => { const p = document.querySelector('#rec-a [data-cui-comp="intercept-probe"]');
			if (p && window.__paneW === undefined) window.__paneW = p.getBoundingClientRect().width; })
			.observe(document.body, { childList: true, subtree: true }); true`))
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('rec-a')`) {
		t.Fatalf("the record pane never opened: %+v", readStack(ctx))
	}
	var w float64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__paneW`, &w))
	if w != 7 {
		t.Fatalf("the pane entered the DOM %vpx wide, want 7: it painted before its component sheet loaded", w)
	}
}

// TestPlainNavDropsPendingPane: a pane still waiting for its sheet when an ordinary navigation starts is dropped.
func TestPlainNavDropsPendingPane(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	s.cssDelay.Store(700)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	stackStep(t, ctx, 0)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow-page'); true`))
	if !interceptWait(ctx, `!!document.getElementById('plain-screen')`) {
		t.Fatalf("the navigation never committed: %+v", readStack(ctx))
	}
	time.Sleep(300 * time.Millisecond)
	if st := readStack(ctx); st.URL != "/slow-page" || len(st.Layers) != 0 {
		t.Fatalf("after the navigation: %+v; want /slow-page with no pane: the overtaken pane mounted and pushed its URL", st)
	}
}

// TestPlainNavOutlivesMissedPane: an overlay request a navigation overtook and that then comes back without a pane.
func TestPlainNavOutlivesMissedPane(t *testing.T) {
	chromedptest.Parallel(t)
	for _, miss := range []string{"decline", "fail", "drop"} {
		t.Run(miss, func(t *testing.T) {
			s := startInterceptStackServer(t)
			s.overlayMiss.Store(miss)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
			stackStep(t, ctx, 0)
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow-page'); true`))
			if !interceptWait(ctx, `!!document.getElementById('plain-screen')`) {
				t.Fatalf("the navigation never committed: %+v", readStack(ctx))
			}
			time.Sleep(500 * time.Millisecond)
			if st := readStack(ctx); st.URL != "/slow-page" || len(st.Layers) != 0 {
				t.Fatalf("after the navigation: %+v; want /slow-page: the missed pane's fallback navigated over it", st)
			}
		})
	}
}

// A drawer opened onto a record deleted since the reader last visited its page: the overlay answers 404, the runtime.
func TestInterceptMissingRecordSkipsCache(t *testing.T) {
	chromedptest.Parallel(t)
	s, ctx := cachedRecordRig(t)
	s.gone.Store(true)
	stackStep(t, ctx, 0)
	assertGonePage(t, ctx)
}

// The same through a history refetch whose URL carries a #fragment: cache keys never do, so the drop must strip it.
func TestInterceptGoneRefetchWithHash(t *testing.T) {
	chromedptest.Parallel(t)
	s, ctx := cachedRecordRig(t)
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('rec-a')`) {
		t.Fatalf("the drawer never opened: %+v", readStack(ctx))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.replaceState(history.state, '', '/rec/a#details'); true`))
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`pg-2`)))
	if !interceptWait(ctx, `!!document.getElementById('rec-a-page-2')`) {
		t.Fatalf("the pane's page 2 never rendered: %+v", readStack(ctx))
	}
	s.gone.Store(true)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	assertGonePage(t, ctx)
}

// cachedRecordRig visits /rec/a as a page, so the screen cache holds
// it, and returns to the list.
func cachedRecordRig(t *testing.T) (*interceptStackServer, context.Context) {
	t.Helper()
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/rec/a'); true`))
	if !interceptWait(ctx, `!!document.getElementById('plain-screen') && location.pathname === '/rec/a'`) {
		t.Fatalf("the record page never rendered: %+v", readStack(ctx))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/list'); true`))
	if !interceptWait(ctx, `location.pathname === '/list' && !!document.getElementById('to-a')`) {
		t.Fatalf("never got back to the list: %+v", readStack(ctx))
	}
	return s, ctx
}

// assertGonePage waits for the fallback and requires the fetched 404
// page at /rec/a, not the cached record and not a drawer.
func assertGonePage(t *testing.T, ctx context.Context) {
	t.Helper()
	if !interceptWait(ctx, `location.pathname === '/rec/a' && (!!document.getElementById('gone') || !!document.getElementById('plain-screen'))`) {
		t.Fatalf("nothing rendered for the missing record: %+v", readStack(ctx))
	}
	time.Sleep(300 * time.Millisecond)
	var gone bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!document.getElementById('gone') && !document.getElementById('plain-screen')`, &gone))
	if st := readStack(ctx); pathOnly(st.URL) != "/rec/a" || len(st.Layers) != 0 || !gone {
		t.Fatalf("after opening the deleted record: %+v (404 page shown: %v); want the 404 page, not the cached record", st, gone)
	}
}

func pathOnly(u string) string { return strings.SplitN(u, "?", 2)[0] }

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

// ownedModalSite serves the intercept stack with three backdrop widgets: owned (deep-linked to a record), nested and unrelated.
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

// settleOwnedOpen opens the nested widget from the owned one where the owned open is not stale, and waits for the.
func settleOwnedOpen(t *testing.T, ctx context.Context, action string, pending bool, pendingName string) {
	t.Helper()
	if !pending || pendingName == "nested" {
		// Here the owned open is not stale: it mounts, then loads widgetlinks and writes its record.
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

func TestReturnRefocusesFreshPane(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"parent", "self"} {
		t.Run(mode, func(t *testing.T) {
			ctx := returnRig(t)
			returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
			want := "rec-save"
			if mode == "parent" {
				returnClick(t, ctx, "rec-new", `!!document.getElementById('new-pane')`)
				returnClick(t, ctx, "new-save", `!document.getElementById('new-pane') && `+`document.getElementById('rec-count').textContent === 'REC 1'`)
				want = "rec-new"
			} else {
				returnClick(t, ctx, "rec-save", `document.getElementById('rec-count').textContent === 'REC 1'`)
			}
			var focused string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.activeElement.id || document.activeElement.tagName`, &focused))
			if focused != want {
				t.Fatalf("return focus = %q, want replacement %q", focused, want)
			}
		})
	}
}

func TestHistoryRefocusesFreshPane(t *testing.T) {
	t.Parallel()
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "query", true: "lower"}[nested], func(t *testing.T) {
			_, ctx := interceptOpenRecord(t)
			returnClick(t, ctx, "a-sort", `!!document.getElementById('rec-a-sorted')`)
			move := `history.back(); true`
			if nested {
				returnClick(t, ctx, "sorted-to-rel", `!!document.getElementById('rel-r1')`)
				move = `history.go(-2); true`
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](move))
			if !interceptWait(ctx, `!!document.getElementById('rec-a') && !document.getElementById('rel-r1')`) {
				t.Fatal("Back did not re-render the record")
			}
			var focused string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.activeElement.id || document.activeElement.tagName`, &focused))
			if focused != "rec-note" {
				t.Fatalf("Back focus = %q, want first fresh control rec-note", focused)
			}
		})
	}
}

// A save inside an intercept layer that names where to go next returns to that place when it is part of the stack:.
const interceptReturnRoutes = `[{"path":"/list"},` +
	`{"path":"/rec/:id","intercept":{"from":"/list","also":["/rec/:id"],"as":"drawer"}},` +
	`{"path":"/new","intercept":{"from":"/list","also":["/rec/:id"],"as":"drawer"}},` +
	`{"path":"/away"}]`

func startInterceptReturnServer(t *testing.T) *httptest.Server {
	t.Helper()

	var saves atomic.Int64
	listBody := func() string {
		return fmt.Sprintf(`<p id="list-count">LIST %d</p><a id="to-a" href="/rec/a">rec a</a>`+
			`<a id="list-new" href="/new">new</a><a id="list-new-away" href="/new?to=away">new elsewhere</a>`, saves.Load())
	}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		saves.Add(1)
		writeJSON(w, `{"success":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.Header.Get("X-Gofastr-Intercept") != "":
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			switch r.URL.Path {
			case "/rec/a":
				fmt.Fprintf(w, `<div id="rec-a"><p id="rec-count">REC %d</p><a id="rec-new" href="/new">add</a>`+
					`<a id="rec-to-b" href="/rec/b">rec b</a><a id="rec-query" href="/rec/a?view=other">other view</a>`+
					`<form id="rec-form" data-cui-rpc="/save" data-cui-rpc-method="POST" data-cui-rpc-navigate="/rec/a">`+
					`<button id="rec-save" type="submit">Save</button></form></div>`, saves.Load())
			case "/rec/b":
				fmt.Fprintf(w, `<div id="rec-b"><p id="rec-b-count">REC %d</p>`+
					`<form data-cui-rpc="/save" data-cui-rpc-method="POST" data-cui-rpc-navigate="/rec/b">`+
					`<button id="rec-b-save" type="submit">Save</button></form></div>`, saves.Load())
			case "/new":
				dest, _, _ := strings.Cut(r.Header.Get("X-Gofastr-From"), "?")
				if r.URL.Query().Get("to") == "away" {
					dest = "/away"
				}
				fmt.Fprintf(w, `<div id="new-pane"><form id="new-form" data-cui-rpc="/save" data-cui-rpc-method="POST" data-cui-rpc-navigate="%s">`+
					`<button id="new-save" type="submit">Create</button></form></div>`, dest)
			}
		case r.Header.Get("X-Gofastr-Navigate") == "1":
			w.Header().Set("X-Gofastr-Partial", "true")
			if r.URL.Path == "/list" {
				fmt.Fprint(w, listBody())
				return
			}
			fmt.Fprintf(w, `<p id="away">AWAY %s</p>`, r.URL.Path)
		default:
			fmt.Fprint(w, `<!doctype html><html><head><title>return</title>`+
				`<script type="application/json" id="gofastr-routes">`+interceptReturnRoutes+`</script>`+
				`</head><body><main id="list-main">`+listBody()+`</main>`+
				`<script src="/__gofastr/runtime.js"></script></body></html>`)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func returnRig(t *testing.T) context.Context {
	t.Helper()
	srv := startInterceptReturnServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	return ctx
}

func returnClick(t *testing.T, ctx context.Context, id, waitFor string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("#"+id))); err != nil {
		t.Fatalf("click #%s: %v", id, err)
	}
	if !interceptWait(ctx, waitFor) {
		snap := readStack(ctx)
		t.Fatalf("after #%s, never %s (url %s, %d layers)", id, waitFor, snap.URL, len(snap.Layers))
	}
}

func historyLen(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`history.length`, &n))
	return n
}

const textIs = `(document.getElementById('%s') || {}).textContent === '%s'`

func TestCreateOverRecordReturnsToIt(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	h := historyLen(t, ctx)
	returnClick(t, ctx, "rec-new", `!!document.getElementById('new-pane')`)
	returnClick(t, ctx, "new-save", `!document.getElementById('new-pane') && `+fmt.Sprintf(textIs, "rec-count", "REC 1"))
	snap := readStack(ctx)
	if len(snap.Layers) != 1 || snap.URL != "/rec/a" || snap.Main != "list-main" {
		t.Fatalf("want the record alone over the list at /rec/a, got %d layers at %s over %s", len(snap.Layers), snap.URL, snap.Main)
	}
	// The create's entry was consumed, not added to: one Back from the
	// record lands on the list.
	if got := historyLen(t, ctx); got != h+1 {
		t.Errorf("history length = %d, want %d (the create's entry, now forward)", got, h+1)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `location.pathname === '/list' && !document.getElementById('rec-a')`) {
		t.Fatalf("Back from the record did not land on the list: %+v", readStack(ctx))
	}
}

func TestCreateOverListReturnsToIt(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	h := historyLen(t, ctx)
	returnClick(t, ctx, "list-new", `!!document.getElementById('new-pane')`)
	returnClick(t, ctx, "new-save", `!document.getElementById('new-pane') && `+fmt.Sprintf(textIs, "list-count", "LIST 1"))
	snap := readStack(ctx)
	if len(snap.Layers) != 0 || snap.URL != "/list" {
		t.Fatalf("want the list with no layers, got %d layers at %s", len(snap.Layers), snap.URL)
	}
	if got := historyLen(t, ctx); got != h+1 {
		t.Errorf("history length = %d, want %d: the return pushed an entry", got, h+1)
	}
}

func TestSaveInPaneKeepsIt(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	h := historyLen(t, ctx)
	returnClick(t, ctx, "rec-save", fmt.Sprintf(textIs, "rec-count", "REC 1"))
	snap := readStack(ctx)
	if len(snap.Layers) != 1 || snap.URL != "/rec/a" || snap.Main != "list-main" {
		t.Fatalf("want the record pane kept at /rec/a, got %d layers at %s over %s", len(snap.Layers), snap.URL, snap.Main)
	}
	if got := historyLen(t, ctx); got != h {
		t.Errorf("history length = %d, want %d", got, h)
	}
}

// A save that keeps its pane changed what the page under the stack
// shows: closing the pane, by Escape or by Back, re-renders the list.
func TestSaveInPaneRefreshesTheListOnClose(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name  string
		close chromedp.Action[chromedp.Void]
	}{
		{"escape", chromedp.KeyEvent(kb.Escape)},
		{"back", chromedp.Evaluate[chromedp.Void](`history.back()`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := returnRig(t)
			returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
			returnClick(t, ctx, "rec-save", fmt.Sprintf(textIs, "rec-count", "REC 1"))
			chromedptest.MustDo(t, ctx, tc.close)
			if !interceptWait(ctx, `!document.getElementById('rec-a') && `+fmt.Sprintf(textIs, "list-count", "LIST 1")) {
				var list string
				_ = chromedp.Do(ctx, chromedptest.Into(&list, chromedp.Text(chromedp.ID(`list-count`))))
				t.Fatalf("after the save and close the list reads %q, want LIST 1 (%+v)", list, readStack(ctx))
			}
		})
	}
}

// The same holds one layer up: a save in a record stacked over another re-renders the lower record when the upper.
func TestSaveInUpperPaneRefreshesTheLayersUnder(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	returnClick(t, ctx, "rec-to-b", `!!document.getElementById('rec-b')`)
	returnClick(t, ctx, "rec-b-save", fmt.Sprintf(textIs, "rec-b-count", "REC 1"))
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `!document.getElementById('rec-b') && `+fmt.Sprintf(textIs, "rec-count", "REC 1")) {
		t.Fatalf("closing the upper record left the lower one stale: %+v", readStack(ctx))
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `!document.getElementById('rec-a') && `+fmt.Sprintf(textIs, "list-count", "LIST 1")) {
		t.Fatalf("closing the lower record left the list stale: %+v", readStack(ctx))
	}
}

func TestUncoveredStalePageSurvivesStartingANewStack(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	returnClick(t, ctx, "rec-save", fmt.Sprintf(textIs, "rec-count", "REC 1"))
	ngEval(t, ctx, `window.__pageGuardCalls = 0;
		__gofastr._leaveGuard = { ok: (scope) => scope !== document || ++window.__pageGuardCalls > 1 };`, nil)
	ngRun(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `location.pathname === '/list' && window.__pageGuardCalls === 1 && `+fmt.Sprintf(textIs, "list-count", "LIST 0")) {
		t.Fatalf("the page guard did not keep the list unchanged: %+v", readStack(ctx))
	}

	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	ngRun(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `location.pathname === '/list' && window.__pageGuardCalls === 2 && `+fmt.Sprintf(textIs, "list-count", "LIST 1")) {
		t.Fatalf("closing the new stack did not refresh the still-stale list: %+v", readStack(ctx))
	}
}

func TestUncoveredStaleLayerRetriesSupersededRefresh(t *testing.T) {
	t.Run("escape", func(t *testing.T) { runUncoveredStaleRetryCase(t, false) })
	t.Run("history-refetch", func(t *testing.T) { runUncoveredStaleRetryCase(t, true) })
}

func runUncoveredStaleRetryCase(t *testing.T, history bool) {
	t.Helper()
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	if history {
		returnClick(t, ctx, "rec-query", `location.search === '?view=other'`)
	}
	returnClick(t, ctx, "rec-to-b", `!!document.getElementById('rec-b')`)
	returnClick(t, ctx, "rec-b-save", fmt.Sprintf(textIs, "rec-b-count", "REC 1"))
	ngEval(t, ctx, `{
		const fetch = __gofastr.fetch;
		window.__lowerFetches = 0;
		__gofastr.fetch = (url, opts) => {
			if (String(url).endsWith('/rec/a') && opts?.headers?.['X-Gofastr-Intercept'] && ++window.__lowerFetches === 1) {
				return new Promise(resolve => { window.__releaseLower = () => resolve(fetch(url, opts)); });
			}
			return fetch(url, opts);
		};
	}`, nil)
	if history {
		ngEval(t, ctx, `history.go(-2)`, nil)
	} else {
		ngRun(t, ctx, chromedp.KeyEvent(kb.Escape))
	}
	if !interceptWait(ctx, `!document.getElementById('rec-b') && window.__lowerFetches === 1 && location.pathname === '/rec/a' && !location.search`) {
		t.Fatalf("expected one pending refresh after uncovering the lower record: %+v", readStack(ctx))
	}
	returnClick(t, ctx, "rec-to-b", `!!document.getElementById('rec-b')`)
	ngRun(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `window.__lowerFetches === 2 && `+fmt.Sprintf(textIs, "rec-count", "REC 1")) {
		t.Fatalf("uncover did not retry the interrupted refresh: %+v", readStack(ctx))
	}
	ngEval(t, ctx, `window.__releaseLower()`, nil)
}

func TestSaveElsewhereLeavesTheStack(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "list-new-away", `!!document.getElementById('new-pane')`)
	returnClick(t, ctx, "new-save", `location.pathname === '/away' && !!document.getElementById('away')`)
	if snap := readStack(ctx); len(snap.Layers) != 0 {
		t.Fatalf("a save navigating out of the stack left %d layers", len(snap.Layers))
	}
}

// Re-rendering an uncovered record discards its edits, so the leave guard asks first; declined, the record keeps what it shows.
func TestUncoveredStaleLayerAsksTheLeaveGuard(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	returnClick(t, ctx, "rec-to-b", `!!document.getElementById('rec-b')`)
	returnClick(t, ctx, "rec-b-save", fmt.Sprintf(textIs, "rec-b-count", "REC 1"))
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__asked = 0; __gofastr._leaveGuard = { ok: (s) => !(s.querySelector && s.querySelector('#rec-a') && ++window.__asked) }`), chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `!document.getElementById('rec-b') && window.__asked === 1`) {
		t.Fatalf("closing the upper record never asked the guard about the lower one: %+v", readStack(ctx))
	}
	time.Sleep(300 * time.Millisecond)
	var count string
	chromedptest.MustDo(t, ctx, chromedptest.Into(&count, chromedp.Text(chromedp.ID(`rec-count`))))
	if count != "REC 0" {
		t.Fatalf("a declined guard still re-rendered the lower record: %q", count)
	}
}

type uncoveredGuardCase struct {
	name, root, closed, count, before, after string
	allow                                    bool
}

func TestUncoveredStaleContentAsksNavigationGuards(t *testing.T) {
	for _, tc := range []uncoveredGuardCase{
		{"drawer/escape", "rec-a", "rec-b", "rec-count", "REC 0", "REC 1", false},
		{"page/back", "list-main", "rec-a", "list-count", "LIST 0", "LIST 1", true},
	} {
		t.Run(tc.name, func(t *testing.T) { runUncoveredStaleGuardCase(t, tc) })
	}
}

func runUncoveredStaleGuardCase(t *testing.T, tc uncoveredGuardCase) {
	t.Helper()
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	if tc.root == "rec-a" {
		returnClick(t, ctx, "rec-to-b", `!!document.getElementById('rec-b')`)
		returnClick(t, ctx, "rec-b-save", fmt.Sprintf(textIs, "rec-b-count", "REC 1"))
	} else {
		returnClick(t, ctx, "rec-save", fmt.Sprintf(textIs, "rec-count", "REC 1"))
	}
	ngEval(t, ctx, fmt.Sprintf(`(async () => {
		await __gofastr.loadModule('navguard');
		const draft = document.createElement('input');
		draft.id = 'unsaved-draft';
		draft.value = 'unsaved';
		document.getElementById(%q).appendChild(draft);
		window.__blocked = false;
		addEventListener('gofastr:navigateblocked', () => { window.__blocked = true; });
		__gofastr.guardNavigation((nav) => {
			if (nav.affects(draft)) return new Promise((resolve) => { window.__answer = resolve; });
		});
	})()`, tc.root), nil)
	if tc.root == "rec-a" {
		ngRun(t, ctx, chromedp.KeyEvent(kb.Escape))
	} else {
		ngEval(t, ctx, `history.back()`, nil)
	}
	countIs := func(text string) string {
		return fmt.Sprintf(`document.getElementById(%q)?.textContent === %q`, tc.count, text)
	}
	preserved := countIs(tc.before) + ` && document.getElementById('unsaved-draft')?.value === 'unsaved'`
	if !interceptWait(ctx, fmt.Sprintf(`!document.getElementById(%q) && typeof window.__answer === 'function' && `, tc.closed)+preserved) {
		t.Fatalf("closing did not wait for a navigation guard on the uncovered draft: %+v", readStack(ctx))
	}
	ngEval(t, ctx, fmt.Sprintf(`window.__answer(%t)`, tc.allow), nil)
	want := `window.__blocked && ` + preserved
	if tc.allow {
		want = countIs(tc.after) + ` && !document.getElementById('unsaved-draft')`
	}
	if !interceptWait(ctx, want) {
		t.Fatalf("refresh did not honor the navigation guard (allow=%t): %+v", tc.allow, readStack(ctx))
	}
}

// An uncovered record whose refetch fails falls back to a plain
// navigation to it rather than going on showing what it showed.
func TestUncoveredStaleLayerFallsBackWhenItsRefetchFails(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := returnRig(t)
	returnClick(t, ctx, "to-a", `!!document.getElementById('rec-a')`)
	returnClick(t, ctx, "rec-to-b", `!!document.getElementById('rec-b')`)
	returnClick(t, ctx, "rec-b-save", fmt.Sprintf(textIs, "rec-b-count", "REC 1"))
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const f = __gofastr.fetch; let once = true;
			__gofastr.fetch = (u, o) => once && String(u).endsWith('/rec/a') && o?.headers?.['X-Gofastr-Intercept'] ? (once = false, Promise.reject(new Error('down'))) : f(u, o); }`), chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `!document.getElementById('rec-a') && `+fmt.Sprintf(textIs, "away", "AWAY /rec/a")) {
		t.Fatalf("a failed refetch left the lower record stale: %+v", readStack(ctx))
	}
}

// An overlay pane applies the signal seed its answer carries, as an
// in-page navigation does, and drops the inert seed script.
func TestInterceptPaneAppliesSeed(t *testing.T) {
	chromedptest.Parallel(t)

	routes := `[{"path":"/list"},{"path":"/rec/:id","intercept":{"from":"/list","as":"drawer"}}]`
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Intercept") != "" {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"open":true},"g":{}}</script><p id="pane">PANE</p>`)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">`+routes+`</script>`+
			`</head><body><main id="list-main"><a id="to-a" href="/rec/a">rec a</a></main>`+
			`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var got struct {
		Open   any  `json:"open"`
		Script bool `json:"script"`
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`to-a`)), chromedp.WaitVisible(chromedp.ID(`pane`)), chromedptest.EvalInto(`({open: window.__gofastr.getSignal('open'), script: !!document.getElementById('gofastr-signals-partial')})`, &got))
	if got.Open != true || got.Script {
		t.Errorf("after the pane opened: open = %v, seed script left = %v; want open = true and no script", got.Open, got.Script)
	}
}

// Intercept stacking (admin rebuild P0, worker C): an intercepted link clicked inside an open intercept pane opens.
const interceptStackRoutes = `[{"path":"/list"},` +
	`{"path":"/rec/:id","intercept":{"from":"/list","as":"drawer"}},` +
	`{"path":"/rel/:id","intercept":{"from":"/rec/:id","as":"drawer"}},` +
	`{"path":"/deep/:id","intercept":{"from":"/rel/:id","as":"drawer"}},` +
	`{"path":"/deepest/:id","intercept":{"from":"/deep/:id","as":"drawer"}},` +
	`{"path":"/beyond/:id","intercept":{"from":"/deepest/:id","as":"drawer"}},` +
	`{"path":"/plain"}]`

// interceptOverlayBody is the overlay variant each intercepted path answers with.
func interceptOverlayBody(path, query string) string {
	if path == "/rec/a" && strings.HasPrefix(query, "page=") {
		n := strings.TrimPrefix(query, "page=")
		return `<div id="rec-a-page-` + n + `"><p>PAGE ` + n + `</p>` + interceptPager + `</div>`
	}
	if path == "/rec/a" && query == "sort=name" {
		return `<div id="rec-a-sorted"><p>REC-A-SORTED</p>` +
			`<a id="sorted-to-rel" href="/rel/r1">related</a>` +
			`<a id="sort-back" href="/rec/a">natural order</a></div>`
	}
	switch path {
	case "/rec/a":
		return `<div id="rec-a"><p>REC-A</p><span data-cui-comp="intercept-probe"></span>` +
			`<input id="rec-note" value="" aria-label="note">` +
			`<a id="a-to-rel" href="/rel/r1">related</a>` +
			`<a id="a-sort" href="/rec/a?sort=name">sort</a>` + interceptPager +
			`<a id="a-page" href="/rec/a" data-cui-intercept-page>page</a>` +
			`<button id="a-close" type="button" data-cui-intercept-close>Close</button></div>`
	case "/rel/r1":
		return `<div id="rel-r1"><p>REL-R1</p>` +
			`<a id="r-to-deep" href="/deep/d1">deep</a>` +
			`<form id="rel-form" data-cui-rpc="/save" data-cui-rpc-method="POST">` +
			`<div data-hui-field><input id="f-title" name="title" value="x" aria-label="title"></div>` +
			`<button id="save" type="submit">Save</button></form></div>`
	case "/deep/d1":
		return `<div id="deep-d1"><p>DEEP-D1</p>` +
			`<a id="d-to-deepest" href="/deepest/x1">deepest</a></div>`
	case "/rec/s":
		return `<div id="rec-s"><p>REC-S</p><a id="s-next" href="/rec/t" data-cui-intercept-swap>next</a>` +
			`<a id="s-plain" href="/rec/t">plain</a></div>`
	case "/rec/t":
		return `<div id="rec-t"><p>REC-T</p><a id="t-prev" href="/rec/s" data-cui-intercept-swap>previous</a></div>`
	case "/deepest/x1":
		return `<div id="deepest-x1"><p>DEEPEST-X1</p>` +
			`<a id="x-to-beyond" href="/beyond/b1">beyond</a></div>`
	}
	return `<div id="overlay-` + strings.Trim(path, "/") + `"></div>`
}

// interceptPager is the record pane's own pager: query-only links that re-render the pane in place.
const interceptPager = `<a id="pg-2" href="/rec/a?page=2">2</a>` +
	`<a id="pg-3" href="/rec/a?page=3">3</a>` +
	`<a id="pg-4" href="/rec/a?page=4">4</a>` +
	`<a id="pg-slow" href="/rec/a?page=slow">slow</a>`

// interceptOverlayAs is the presentation the server picks per path: the
// deep record is a sheet, so a stack mixes them.
func interceptOverlayAs(path string) string {
	if path == "/deep/d1" {
		return "sheet"
	}
	return "drawer"
}

// interceptFullPage is the canonical full-page render: the routes manifest plus a main cell whose text names the URL.
func interceptFullPage(key string) string {
	id := "full-main"
	body := "FULL " + key
	if key == "/list" {
		id = "list-main"
		body = `<a id="to-a" href="/rec/a">rec a</a><a id="to-s" href="/rec/s">rec s</a><a id="to-old" href="/rec/old">rec old</a>LIST`
	}
	if key == "/rec/a" {
		// The record as its own page: Open in panel goes back to the list with the record in a drawer; the second link names.
		body = `<a id="to-panel" href="/list" data-cui-intercept-panel="/rec/a">panel</a>` +
			`<a id="to-panel-bad" href="/list" data-cui-intercept-panel="/rel/r1">panel</a>` +
			`<a id="to-panel-old" href="/list" data-cui-intercept-panel="/rec/old">panel</a>FULL /rec/a`
	}
	return `<!doctype html><html><head><title>stack</title>` +
		`<script type="application/json" id="gofastr-routes">` + interceptStackRoutes + `</script>` +
		`<script>window.__gofastr_catalog={"intercept-probe":{stylePath:"/css/intercept-probe.css"}};</script>` +
		`</head><body><main id="` + id + `">` + body + `</main>` +
		`<span id="ready">ready</span>` +
		`<script src="/__gofastr/runtime.js"></script></body></html>`
}

// interceptStackServer records every overlay fetch's X-Gofastr-From so
// tests can pin which origin each request named.
type interceptStackServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	froms []string
	// cssDelay holds the pane's component stylesheet back, in ms.
	cssDelay atomic.Int64
	// pageDelay holds partial page responses back to test navigation completion.
	pageDelay atomic.Int64
	// overlayMiss, when set, answers every overlay request after 300 ms without a pane: "decline" (200, no.
	overlayMiss atomic.Value
	// gone, when set, answers /rec/a 404 on both the overlay and the
	// page request, the way a record deleted since the last visit does.
	gone atomic.Bool
}

func (s *interceptStackServer) overlayFroms() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.froms))
	copy(out, s.froms)
	return out
}

func (s *interceptStackServer) serveIntercept(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.froms = append(s.froms, r.Header.Get("X-Gofastr-From"))
	s.mu.Unlock()
	if r.URL.RawQuery == "page=slow" {
		time.Sleep(800 * time.Millisecond)
	}
	if miss, _ := s.overlayMiss.Load().(string); miss != "" {
		time.Sleep(300 * time.Millisecond)
		switch miss {
		case "fail":
			w.WriteHeader(http.StatusInternalServerError)
		case "drop":
			panic(http.ErrAbortHandler)
		}
		fmt.Fprint(w, `<p>no pane</p>`)
		return
	}
	w.Header().Set("X-Gofastr-Overlay", interceptOverlayAs(r.URL.Path))
	fmt.Fprint(w, interceptOverlayBody(r.URL.Path, r.URL.RawQuery))
}

func (s *interceptStackServer) serveRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	key := r.URL.Path
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	if r.URL.Path == "/rec/old" {
		http.Redirect(w, r, "/rec/a", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/rec/a" && s.gone.Load() && r.Header.Get("X-Gofastr-Navigate") == "1" {
		if r.Header.Get("X-Gofastr-Intercept") != "" {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
		} else {
			w.Header().Set("X-Gofastr-Partial", "true")
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `<p id="gone">GONE</p>`)
		return
	}
	switch {
	case r.Header.Get("X-Gofastr-Intercept") != "":
		s.serveIntercept(w, r)
	case r.Header.Get("X-Gofastr-Navigate") == "1":
		time.Sleep(time.Duration(s.pageDelay.Load()) * time.Millisecond)
		if r.URL.Path == "/slow-page" {
			time.Sleep(1500 * time.Millisecond)
		}
		w.Header().Set("X-Gofastr-Partial", "true")
		fmt.Fprintf(w, `<p id="plain-screen">plain %s</p>`, key)
	default:
		fmt.Fprint(w, interceptFullPage(key))
	}
}

func startInterceptStackServer(t *testing.T) *interceptStackServer {
	t.Helper()
	s := &interceptStackServer{}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/css/intercept-probe.css", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Duration(s.cssDelay.Load()) * time.Millisecond)
		writeCSS(w, `[data-cui-comp="intercept-probe"]{display:block;inline-size:7px}`)
	})
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":"Check the fields","fields":{"title":["Too short"]}}`)
	})
	mux.HandleFunc("/", s.serveRoot)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// interceptWait polls a boolean expression until true or the budget runs out.
func interceptWait(ctx context.Context, js string) bool {
	for range 50 {
		var v bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &v)); err == nil && v {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// stackStateJS snapshots what the tests assert on: the URL, every layer child's landmark ids, its inert/aria-hidden.
const stackStateJS = `(function () {
  const c = document.getElementById('cui-intercept');
  const kids = c ? Array.from(c.children) : [];
  return JSON.stringify({
    url: location.pathname + location.search,
    layers: kids.map(function (k) {
      return {
        ids: Array.from(k.querySelectorAll('[id]')).map(function (e) { return e.id; }),
        inert: k.hasAttribute('inert'),
        ariaHidden: k.getAttribute('aria-hidden'),
        as: k.getAttribute('data-cui-intercept-as') || '',
      };
    }),
    main: document.querySelector('main') ? document.querySelector('main').id : '',
    focus: document.activeElement ? (document.activeElement.id || document.activeElement.tagName) : '',
  });
})()`

type stackLayer struct {
	IDs        []string `json:"ids"`
	Inert      bool     `json:"inert"`
	AriaHidden string   `json:"ariaHidden"`
	As         string   `json:"as"`
}

type stackSnapshot struct {
	URL    string       `json:"url"`
	Layers []stackLayer `json:"layers"`
	Main   string       `json:"main"`
	Focus  string       `json:"focus"`
}

func readStack(ctx context.Context) stackSnapshot {
	var raw string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(stackStateJS, &raw)); err != nil {
		return stackSnapshot{}
	}
	var snap stackSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return stackSnapshot{}
	}
	return snap
}

// stackStep clicks the chain's i-th opener (0-based): step 0 opens the record from the list, step 1 the related.
func stackStep(t *testing.T, ctx context.Context, i int) {
	t.Helper()
	steps := []string{"to-a", "a-to-rel", "r-to-deep", "d-to-deepest"}
	if !interceptWait(ctx, `!!document.getElementById('`+steps[i]+`')`) {
		t.Fatalf("step %d: trigger #%s never appeared", i+1, steps[i])
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("#"+steps[i]))); err != nil {
		t.Fatalf("click #%s: %v", steps[i], err)
	}
}

// stackTo drives the rig to n layers (1-based).
func stackTo(t *testing.T, ctx context.Context, n int) {
	t.Helper()
	for i := range n {
		stackStep(t, ctx, i)
	}
}

func idListHas(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestInterceptStacksFourLayersThenRefuses(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run",
		chromedp.Navigate(s.srv.URL+"/list"),
		chromedp.WaitVisible(chromedp.ID(`to-a`)),
	)

	// Four layers deep.
	stackTo(t, ctx, 1)
	if !interceptWait(ctx, `!!document.getElementById('rec-a')`) {
		t.Fatal("layer 1 never mounted")
	}
	chromedptest.MustDof(t, ctx, "set note", chromedp.SetValue(chromedp.ID(`rec-note`), "unsaved"))
	want := []string{"rec-a", "rel-r1", "deep-d1", "deepest-x1"}
	for i := 1; i < len(want); i++ {
		stackStep(t, ctx, i)
		if !interceptWait(ctx, `!!document.getElementById('`+want[i]+`')`) {
			t.Fatalf("layer %d never mounted", i+1)
		}
	}
	interceptCheckFourLayers(t, ctx, want)
	interceptFifthOpenRefused(t, ctx, s)
}

// interceptCheckFourLayers checks the stack holds the want layers, each under the top inert and aria-hidden, over.
func interceptCheckFourLayers(t *testing.T, ctx context.Context, want []string) {
	t.Helper()
	snap := readStack(ctx)
	if len(snap.Layers) != 4 {
		t.Fatalf("want 4 layers, got %d (%s)", len(snap.Layers), snap.URL)
	}
	interceptCheckLayers(t, snap, want)
	if snap.Layers[3].Inert {
		t.Error("the top layer must never be inert")
	}
	if snap.Main != "list-main" {
		t.Errorf("page under the stack replaced: main = %q", snap.Main)
	}
	var note string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('rec-note').value`, &note)); err != nil || note != "unsaved" {
		t.Errorf("lower layer lost its DOM edits: note = %q (err %v)", note, err)
	}
	if snap.Focus == "BODY" || snap.Focus == "" {
		t.Error("the top layer must take focus")
	}
}

// interceptCheckLayers checks each layer of snap holds its want id, and
// each under the top is inert and aria-hidden.
func interceptCheckLayers(t *testing.T, snap stackSnapshot, want []string) {
	t.Helper()
	for i, id := range want {
		if !idListHas(snap.Layers[i].IDs, id) {
			t.Errorf("layer %d holds %v, want %s", i+1, snap.Layers[i].IDs, id)
		}
		if i < 3 && !snap.Layers[i].Inert {
			t.Errorf("layer %d must be inert under the open top layer", i+1)
		}
		if i < 3 && snap.Layers[i].AriaHidden != "true" {
			t.Errorf("layer %d must carry aria-hidden under the open top layer", i+1)
		}
	}
}

// interceptFifthOpenRefused checks a fifth open is refused: a toast says why, nothing is fetched, and the stack, the.
func interceptFifthOpenRefused(t *testing.T, ctx context.Context, s *interceptStackServer) {
	t.Helper()
	before := len(s.overlayFroms())
	chromedptest.MustDof(t, ctx, "click beyond", chromedp.Click(chromedp.ID("x-to-beyond")))
	if !interceptWait(ctx, `/panels is the limit/.test(document.body.textContent)`) {
		t.Fatal("the refused fifth open showed no toast")
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 4 || snap.URL != "/deepest/x1" {
		t.Fatalf("a refused open changed the stack: %d layers at %q", len(snap.Layers), snap.URL)
	}
	if !idListHas(snap.Layers[3].IDs, "deepest-x1") {
		t.Errorf("a refused open replaced the top layer: %v", snap.Layers[3].IDs)
	}
	if got := len(s.overlayFroms()); got != before {
		t.Errorf("a refused open fetched an overlay: %d requests, want %d", got, before)
	}
}

func TestInterceptBackClosesOnlyTopLayer(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 2)
	if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
		t.Fatal("layer 2 never mounted")
	}
	chromedptest.MustDof(t, ctx, "run", chromedp.SetValue(chromedp.ID(`rec-note`), "keep me"), chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `!!document.getElementById('rec-a') && !document.querySelector('#cui-intercept > :nth-child(1)').hasAttribute('inert')`) {
		t.Fatal("Back never closed the top layer and un-inerted the layer below")
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 1 {
		t.Fatalf("Back must close exactly the top layer, %d remain", len(snap.Layers))
	}
	if !idListHas(snap.Layers[0].IDs, "rec-a") {
		t.Errorf("remaining layer holds %v, want the record", snap.Layers[0].IDs)
	}
	if snap.URL != "/rec/a" {
		t.Errorf("URL after Back = %q, want /rec/a", snap.URL)
	}
	if snap.Main != "list-main" {
		t.Errorf("Back through a stack must not refetch the page underneath, main = %q", snap.Main)
	}
	if snap.Focus != "a-to-rel" {
		t.Errorf("focus after Back = %q, want the control that opened the closed layer (a-to-rel)", snap.Focus)
	}
	var note string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('rec-note').value`, &note)); err != nil || note != "keep me" {
		t.Errorf("lower layer lost its DOM edits on close: note = %q (err %v)", note, err)
	}
}

func TestInterceptEscClosesOnlyTopLayer(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 2)
	if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
		t.Fatal("layer 2 never mounted")
	}
	chromedptest.MustDof(t, ctx, "esc", chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`))
	if !interceptWait(ctx, `document.querySelectorAll('#cui-intercept > *').length === 1`) {
		t.Fatal("Escape never closed the top layer")
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 1 || !idListHas(snap.Layers[0].IDs, "rec-a") {
		t.Fatalf("Escape must close only the top layer, snapshot %+v", snap)
	}
	if snap.URL != "/rec/a" {
		t.Errorf("URL after Escape = %q, want /rec/a (Esc routes through history)", snap.URL)
	}
	if snap.Focus != "a-to-rel" {
		t.Errorf("focus after Escape = %q, want a-to-rel", snap.Focus)
	}
}

func TestInterceptCloseButtonClosesLayer(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)), chromedp.Click(chromedp.ID("to-a")))
	if !interceptWait(ctx, `!!document.getElementById('a-close')`) {
		t.Fatal("layer 1 never mounted")
	}
	chromedptest.MustDof(t, ctx, "click close", chromedp.Click(chromedp.ID("a-close")))
	if !interceptWait(ctx, `!document.getElementById('cui-intercept')`) {
		t.Fatal("the close control never dropped the overlay")
	}
	snap := readStack(ctx)
	if snap.URL != "/list" {
		t.Errorf("URL after close = %q, want /list (close routes through history)", snap.URL)
	}
	if snap.Focus != "to-a" {
		t.Errorf("focus after close = %q, want the trigger that opened the layer", snap.Focus)
	}
}

func TestInterceptColdLoadRendersFullPage(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 2)
	if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
		t.Fatal("layer 2 never mounted")
	}
	// A refresh / cold load of the top URL renders it as a full page: no
	// X-Gofastr-Intercept header, no overlay, the canonical render.
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/rel/r1"), chromedp.WaitVisible(chromedp.ID(`full-main`)))
	snap := readStack(ctx)
	if len(snap.Layers) != 0 {
		t.Errorf("a cold load must render the record full page, %d layers mounted", len(snap.Layers))
	}
	var main string
	chromedptest.MustDof(t, ctx, "read main", chromedptest.EvalInto(`document.querySelector('main').textContent`, &main))
	if main != "FULL /rel/r1" {
		t.Errorf("cold load main = %q, want the full page render of the record", main)
	}
}

func TestInterceptForwardAfterBackLoadsPage(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 2)
	if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
		t.Fatal("layer 2 never mounted")
	}
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `document.querySelectorAll('#cui-intercept > *').length === 1`) {
		t.Fatal("Back never closed the top layer")
	}
	// Forward today does what the single-layer intercept does: no layer re-opens; the URL renders as a plain page in the content cell.
	s.pageDelay.Store(250)
	chromedptest.MustDof(t, ctx, "forward", chromedp.Evaluate[chromedp.Void](`history.forward()`))
	if !interceptWait(ctx, `location.pathname === '/rel/r1' && !document.getElementById('cui-intercept') && document.getElementById('plain-screen')?.textContent === 'plain /rel/r1'`) {
		t.Fatal("Forward never landed on the record as a plain page")
	}
	var main string
	chromedptest.MustDof(t, ctx, "read main", chromedptest.EvalInto(`(document.querySelector('main p')||{}).textContent || ''`, &main))
	if !strings.Contains(main, "/rel/r1") {
		t.Errorf("Forward must load the record as a page, main = %q", main)
	}
}

func TestInterceptQueryLinkStaysInPane(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)), chromedp.Click(chromedp.ID("to-a")))
	if !interceptWait(ctx, `!!document.getElementById('a-sort')`) {
		t.Fatal("layer 1 never mounted")
	}
	chromedptest.MustDof(t, ctx, "click sort", chromedp.Click(chromedp.ID("a-sort")))
	if !interceptWait(ctx, `!!document.getElementById('rec-a-sorted')`) {
		t.Fatal("the query link never re-rendered inside the pane")
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 1 {
		t.Fatalf("a query-only link must keep the pane, %d layers", len(snap.Layers))
	}
	if !idListHas(snap.Layers[0].IDs, "rec-a-sorted") {
		t.Errorf("pane holds %v, want the sorted render", snap.Layers[0].IDs)
	}
	if snap.URL != "/rec/a?sort=name" {
		t.Errorf("pane URL = %q, want /rec/a?sort=name", snap.URL)
	}
	if snap.Main != "list-main" {
		t.Errorf("a query-only link inside a pane must not navigate the whole page, main = %q", snap.Main)
	}
	// The overlay refetch names the page under the stack as its origin,
	// the same From that opened the layer.
	froms := s.overlayFroms()
	if len(froms) < 2 || froms[len(froms)-1] != "/list" {
		t.Errorf("query refetch X-Gofastr-From = %v, want the last request to name /list", froms)
	}
	// Back walks the pane's own query states, still inside the pane.
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `!!document.getElementById('rec-a') && !!document.getElementById('cui-intercept')`) {
		t.Fatal("Back never restored the pane's previous query state inside the pane")
	}
	snap = readStack(ctx)
	if snap.URL != "/rec/a" || len(snap.Layers) != 1 {
		t.Errorf("after Back through a query state: url %q, %d layers; want /rec/a, 1 layer", snap.URL, len(snap.Layers))
	}
}

func TestInterceptForm422ShowsErrorsInLayer(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 2)
	if !interceptWait(ctx, `!!document.getElementById('save')`) {
		t.Fatal("layer 2 (with the save form) never mounted")
	}
	chromedptest.MustDof(t, ctx, "click save", chromedp.Click(chromedp.ID("save")))
	if !interceptWait(ctx, `(function () {
		const layer = document.querySelector('#cui-intercept > :nth-child(2)');
		const p = layer && layer.querySelector('[data-hui-field-error]');
		return !!(p && p.textContent.indexOf('Too short') !== -1);
	})()`) {
		t.Fatal("the 422 envelope never landed beside the field inside the pane layer")
	}
	var invalid string
	chromedptest.MustDof(t, ctx, "read aria-invalid", chromedptest.EvalInto(`document.getElementById('f-title').getAttribute('aria-invalid')`, &invalid))
	if invalid != "true" {
		t.Errorf("aria-invalid = %q, want true on the refused field", invalid)
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 2 {
		t.Errorf("a refused save must keep the stack, %d layers", len(snap.Layers))
	}
}

// Safari never focuses a clicked link, so the module must not learn which link was clicked from.
func TestInterceptStacksWithoutLinkFocus(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 1)
	if !interceptWait(ctx, `!!document.getElementById('a-to-rel')`) {
		t.Fatal("layer 1 never mounted")
	}
	chromedptest.MustDof(t, ctx, "unfocused click", chromedp.Evaluate[chromedp.Void](`document.activeElement.blur(); document.getElementById('a-to-rel').click()`))
	if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
		t.Fatal("layer 2 never mounted")
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 2 || snap.Main != "list-main" {
		t.Fatalf("want 2 layers over the list, got %d layers, main %q (%s)", len(snap.Layers), snap.Main, snap.URL)
	}
}

// A record whose route redirects: fetch followed the 303 and the overlay of /rec/a mounted under /rec/old's URL.
func TestInterceptRedirectLeavesOverlay(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-old`)), chromedp.Click(chromedp.ID(`to-old`)))
	if !interceptWait(ctx, `!!document.getElementById('rec-a') || !!document.getElementById('plain-screen')`) {
		t.Fatal("the redirect target never rendered")
	}
	if snap := readStack(ctx); snap.URL != "/rec/a" {
		t.Errorf("the redirect left the address bar at %q (%d layers), want /rec/a", snap.URL, len(snap.Layers))
	}
}

// The panel link's record redirects, so it cannot open over the list; it opens as its own page, where the redirect.
func TestInterceptPanelRedirectOpensPage(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/rec/a"), chromedp.WaitVisible(chromedp.ID(`to-panel-old`)), chromedp.Evaluate[chromedp.Void](`window.__mark = 1; document.getElementById('to-panel-old').dataset.stale = '1'`), chromedp.Click(chromedp.ID("to-panel-old")))
	// The page starts on /rec/a too, so it has to be a fresh render of
	// it, reached without a reload.
	if !interceptWait(ctx, `location.pathname === '/rec/a' && window.__mark === 1 && (document.getElementById('to-panel-old')||{dataset:{stale:'1'}}).dataset.stale !== '1'`) {
		t.Fatalf("the redirected record never opened: %+v", readStack(ctx))
	}
}

// interceptOpenRecord loads the list and opens the record pane over it.
func interceptOpenRecord(t *testing.T) (*interceptStackServer, context.Context) {
	t.Helper()
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 1)
	if !interceptWait(ctx, `!!document.getElementById('pg-2')`) {
		t.Fatal("the record pane never mounted")
	}
	return s, ctx
}

// interceptPage clicks the pane's pager link to page n and waits for
// that render.
func interceptPage(t *testing.T, ctx context.Context, n string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("#pg-"+n))); err != nil {
		t.Fatalf("click page %s: %v", n, err)
	}
	if !interceptWait(ctx, `!!document.getElementById('rec-a-page-`+n+`')`) {
		t.Fatalf("page %s never rendered in the pane", n)
	}
}

// interceptHistory moves history by delta and waits for the URL.
func interceptHistory(t *testing.T, ctx context.Context, delta int, url string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`history.go(%d)`, delta))); err != nil {
		t.Fatalf("go(%d): %v", delta, err)
	}
	if !interceptWait(ctx, `location.pathname + location.search === '`+url+`'`) {
		t.Fatalf("go(%d) never reached %s", delta, url)
	}
}

// interceptEscClosesToList presses Esc and asserts the stack closed onto
// the list it opened from: the URL, no overlay, the list still mounted.
func interceptEscClosesToList(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDof(t, ctx, "esc", chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`))
	if !interceptWait(ctx, `location.pathname === '/list' && !document.getElementById('cui-intercept')`) {
		snap := readStack(ctx)
		t.Fatalf("Esc must close the pane onto /list; at %s with %d layers, main %q", snap.URL, len(snap.Layers), snap.Main)
	}
	time.Sleep(300 * time.Millisecond)
	if snap := readStack(ctx); snap.URL != "/list" || len(snap.Layers) != 0 || snap.Main != "list-main" {
		t.Errorf("after Esc: at %s with %d layers, main %q; want /list, 0 layers, the list", snap.URL, len(snap.Layers), snap.Main)
	}
}

// A refetch still in flight when its pane closes is dropped: it must not
// bring the overlay back or push the closed pane's URL.
func TestInterceptCloseDropsInFlightQuery(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	chromedptest.MustDof(t, ctx, "click slow page", chromedp.Click(chromedp.ID("pg-slow")))
	interceptEscClosesToList(t, ctx)
	time.Sleep(1200 * time.Millisecond) // past the slow answer
	if snap := readStack(ctx); snap.URL != "/list" || len(snap.Layers) != 0 {
		t.Errorf("the late answer revived the closed pane: at %s with %d layers", snap.URL, len(snap.Layers))
	}
	var host bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!document.getElementById('cui-intercept')`, &host))
	if host {
		t.Error("the late answer re-created the overlay host (an empty scrim over the page)")
	}
}

// A pane visiting one URL twice still knows which entry it is on: Forward onto the second visit, then Esc, closes.
func TestInterceptPaneRevisitClosesExactly(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	interceptPage(t, ctx, "2")
	interceptPage(t, ctx, "3")
	interceptPage(t, ctx, "2")
	interceptHistory(t, ctx, -2, "/rec/a?page=2")
	interceptHistory(t, ctx, 1, "/rec/a?page=3")
	interceptHistory(t, ctx, 1, "/rec/a?page=2")
	if !interceptWait(ctx, `!!document.getElementById('rec-a-page-2')`) {
		t.Fatal("Forward never re-rendered page 2 in the pane")
	}
	interceptEscClosesToList(t, ctx)
}

// A query move after Back replaces the entries ahead, as the browser
// does; the pane forgets them, so Esc still closes exactly its own.
func TestInterceptQueryAfterBackDropsAhead(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	interceptPage(t, ctx, "2")
	interceptPage(t, ctx, "3")
	interceptHistory(t, ctx, -1, "/rec/a?page=2")
	if !interceptWait(ctx, `!!document.getElementById('rec-a-page-2')`) {
		t.Fatal("Back never re-rendered page 2 in the pane")
	}
	interceptPage(t, ctx, "4")
	interceptEscClosesToList(t, ctx)
}

// Back past two layers hands focus to the control that opened the lower
// of them, which is in the layer left showing.
func TestInterceptBackTwoRestoresFocus(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 3)
	if !interceptWait(ctx, `!!document.getElementById('deep-d1')`) {
		t.Fatal("layer 3 never mounted")
	}
	interceptHistory(t, ctx, -2, "/rec/a")
	if !interceptWait(ctx, `document.querySelectorAll('#cui-intercept > *').length === 1`) {
		t.Fatal("Back two never closed two layers")
	}
	if snap := readStack(ctx); snap.Focus != "a-to-rel" {
		t.Errorf("focus = %q, want a-to-rel (the control that opened layer 2)", snap.Focus)
	}
}

// Back from the only layer onto the list hands focus back to the link
// that opened it.
func TestInterceptBackToListRestoresFocus(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	interceptHistory(t, ctx, -1, "/list")
	if !interceptWait(ctx, `!document.getElementById('cui-intercept')`) {
		t.Fatal("Back never closed the pane")
	}
	if snap := readStack(ctx); snap.Focus != "to-a" {
		t.Errorf("focus = %q, want to-a (the link that opened the pane)", snap.Focus)
	}
}

// Each layer wears the presentation the server chose for it: a sheet
// opened over two drawers leaves the drawers as drawers.
func TestInterceptLayersKeepOwnPresentation(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 3)
	if !interceptWait(ctx, `!!document.getElementById('deep-d1')`) {
		t.Fatal("layer 3 never mounted")
	}
	snap := readStack(ctx)
	var got []string
	for _, l := range snap.Layers {
		got = append(got, l.As)
	}
	if strings.Join(got, ",") != "drawer,drawer,sheet" {
		t.Errorf("layer presentations = %v, want [drawer drawer sheet]", got)
	}
}

// A link in the top pane marked data-cui-intercept-page opens its target as the page: the stack closes, the router.
func TestInterceptPageLinkLeavesStack(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	stackTo(t, ctx, 1)
	if !interceptWait(ctx, `!!document.getElementById('a-page')`) {
		t.Fatal("layer 1 never mounted")
	}
	var depth int
	chromedptest.MustDof(t, ctx, "click page link", chromedptest.EvalInto(`history.length`, &depth), chromedp.Click(chromedp.ID("a-page")))
	if !interceptWait(ctx, `!document.getElementById('cui-intercept') && /plain \/rec\/a/.test((document.querySelector('main p')||{}).textContent || '')`) {
		t.Fatalf("the page link never loaded the record as the page: %+v", readStack(ctx))
	}
	var after int
	chromedptest.MustDof(t, ctx, "history", chromedptest.EvalInto(`history.length`, &after))
	if after != depth {
		t.Errorf("the page pushed an entry (%d → %d); it must take the layer's", depth, after)
	}
	if snap := readStack(ctx); snap.URL != "/rec/a" {
		t.Errorf("url = %q, want /rec/a", snap.URL)
	}
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `location.pathname === '/list' && !document.getElementById('cui-intercept')`) {
		t.Fatalf("Back did not return to the page under the stack: %+v", readStack(ctx))
	}
}

// A data-cui-intercept-panel link on a record's own page goes back to the list with the record in a drawer: the list.
func TestInterceptPanelLinkOpensOverList(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var depth int
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/rec/a"), chromedp.WaitVisible(chromedp.ID(`to-panel`)), chromedptest.EvalInto(`history.length`, &depth), chromedp.Click(chromedp.ID("to-panel")))
	if !interceptWait(ctx, `location.pathname === '/rec/a' && !!document.querySelector('#cui-intercept #rec-a') && /plain \/list/.test((document.querySelector('main p')||{}).textContent || '')`) {
		t.Fatalf("the record never opened over the list: %+v", readStack(ctx))
	}
	if snap := readStack(ctx); len(snap.Layers) != 1 {
		t.Errorf("layers = %d, want 1", len(snap.Layers))
	}
	if froms := s.overlayFroms(); len(froms) != 1 || froms[0] != "/list" {
		t.Errorf("overlay fetches named %v, want one from /list", froms)
	}
	var after int
	chromedptest.MustDof(t, ctx, "history", chromedptest.EvalInto(`history.length`, &after))
	if after != depth+1 {
		t.Errorf("history grew %d → %d; the list takes the page's entry and the layer adds one", depth, after)
	}
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `location.pathname === '/list' && !document.getElementById('cui-intercept')`) {
		t.Fatalf("Back did not close the layer onto the list: %+v", readStack(ctx))
	}
}

// A data-cui-intercept-panel naming a route that does not open over the link's target is a plain navigation to the.
func TestInterceptPanelLinkWrongOriginNavigates(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/rec/a"), chromedp.WaitVisible(chromedp.ID(`to-panel-bad`)), chromedp.Click(chromedp.ID("to-panel-bad")))
	if !interceptWait(ctx, `location.pathname === '/list' && /plain \/list/.test((document.querySelector('main p')||{}).textContent || '')`) {
		t.Fatalf("the link never navigated to the list: %+v", readStack(ctx))
	}
	time.Sleep(300 * time.Millisecond)
	if snap := readStack(ctx); len(snap.Layers) != 0 {
		t.Errorf("a layer opened over the wrong origin: %+v", snap)
	}
	if froms := s.overlayFroms(); len(froms) != 0 {
		t.Errorf("overlay fetches %v, want none", froms)
	}
}

// A data-cui-intercept-swap link in the top pane renders its target in that pane, the way a query link does, though.
func TestInterceptSwapLinkStaysInLayer(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-s`)), chromedp.Click(chromedp.ID("to-s")))
	if !interceptWait(ctx, `!!document.getElementById('s-next')`) {
		t.Fatal("the record pane never mounted")
	}
	chromedptest.MustDof(t, ctx, "click next", chromedp.Click(chromedp.ID("s-next")))
	if !interceptWait(ctx, `!!document.getElementById('rec-t')`) {
		t.Fatal("the swap link never rendered its target in the pane")
	}
	snap := readStack(ctx)
	if len(snap.Layers) != 1 || !idListHas(snap.Layers[0].IDs, "rec-t") {
		t.Fatalf("a swap link must render in the top pane, got %d layers %v", len(snap.Layers), snap.Layers)
	}
	if snap.URL != "/rec/t" || snap.Main != "list-main" {
		t.Errorf("after the swap: url %q main %q, want /rec/t over list-main", snap.URL, snap.Main)
	}
	if froms := s.overlayFroms(); len(froms) < 2 || froms[len(froms)-1] != "/list" {
		t.Errorf("swap fetch X-Gofastr-From = %v, want the layer's own origin /list", froms)
	}
	interceptHistory(t, ctx, -1, "/rec/s")
	if !interceptWait(ctx, `!!document.getElementById('rec-s') && document.getElementById('cui-intercept').children.length === 1`) {
		t.Fatal("Back never stepped back inside the pane")
	}
	interceptHistory(t, ctx, 1, "/rec/t")
	if !interceptWait(ctx, `!!document.getElementById('rec-t')`) {
		t.Fatal("Forward never stepped forward inside the pane")
	}
	interceptEscClosesToList(t, ctx)
}

// Without the marker, the same link from inside the pane is no swap: /rec/:id does not open over /rec/:id, so the.
func TestInterceptUnmarkedLinkLeavesPane(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-s`)), chromedp.Click(chromedp.ID("to-s")))
	if !interceptWait(ctx, `!!document.getElementById('s-plain')`) {
		t.Fatal("the record pane never mounted")
	}
	chromedptest.MustDof(t, ctx, "click plain", chromedp.Click(chromedp.ID("s-plain")))
	if !interceptWait(ctx, `!!document.getElementById('plain-screen') && !document.getElementById('cui-intercept')`) {
		snap := readStack(ctx)
		t.Fatalf("an unmarked link must navigate the page; at %s with %d layers", snap.URL, len(snap.Layers))
	}
}

// The refusal toast fills its count the way the page's language writes
// numbers: an ar-EG page reads ٤, not the ASCII 4 a raw fill gives.
func TestInterceptLimitToastFormatsCount(t *testing.T) {
	chromedptest.Parallel(t)
	s := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`to-a`)))
	want := []string{"rec-a", "rel-r1", "deep-d1", "deepest-x1"}
	for i := range want {
		stackStep(t, ctx, i)
		if !interceptWait(ctx, `!!document.getElementById('`+want[i]+`')`) {
			t.Fatalf("layer %d never mounted", i+1)
		}
	}
	chromedptest.MustDof(t, ctx, "click beyond", chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'ar-EG'`), chromedp.Click(chromedp.ID("x-to-beyond")))
	if !interceptWait(ctx, `/panels is the limit/.test(document.body.textContent)`) {
		t.Fatal("the refused fifth open showed no toast")
	}
	var text string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`(document.body.textContent.match(/([0-9\u0660-\u0669]+) panels is the limit/) || ['', ''])[1]`, &text))
	if text != "٤" {
		t.Fatalf("toast count reads %q on an ar-EG page, want ٤", text)
	}
}

// A page link followed after the pane wrote entries of its own (a pager move, cur >= 1) consumes every entry the.
func TestInterceptPageLinkDropsPaneEntries(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	interceptPage(t, ctx, "2")
	interceptPage(t, ctx, "3")
	chromedptest.MustDof(t, ctx, "click page link", chromedp.Evaluate[chromedp.Void](`(() => {
  const a = document.createElement('a');
  a.id = 'p3-page'; a.href = '/rec/a'; a.setAttribute('data-cui-intercept-page', ''); a.textContent = 'page';
  document.getElementById('rec-a-page-3').appendChild(a);
})()`), chromedp.Click(chromedp.ID("p3-page")))
	if !interceptWait(ctx, `location.pathname + location.search === '/rec/a' && !document.getElementById('cui-intercept') && /plain \/rec\/a/.test((document.querySelector('main p')||{}).textContent || '')`) {
		t.Fatalf("the page link never loaded the record as the page: %+v", readStack(ctx))
	}
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back()`))
	if !interceptWait(ctx, `location.pathname + location.search === '/list' && !document.getElementById('cui-intercept')`) {
		t.Fatalf("Back from the page did not return to the list under the stack: %+v", readStack(ctx))
	}
}

// Dragging an intercepted layer's handle upward resizes it taller, and swiping it downward past the dismiss.
func TestInterceptSheetHandleResizeAndDismiss(t *testing.T) {
	chromedptest.Parallel(t)
	_, ctx := interceptOpenRecord(t)
	if !interceptWait(ctx, `!!window.__gofastr?.loadedModules?.dragdismiss && !!document.querySelector('#cui-intercept [data-cui-drag-handle="true"]')`) {
		t.Fatalf("dragdismiss module or drag handle never appeared: %+v", readStack(ctx))
	}
	var startH, grownH float64
	chromedptest.MustDof(t, ctx, "resize drag", chromedp.Evaluate[chromedp.Void](`(() => {
  const layer = document.querySelector('#cui-intercept > [data-cui-intercept-as]');
  layer.style.position = 'fixed';
  layer.style.bottom = '0';
  layer.style.left = '0';
  layer.style.right = '0';
  layer.style.height = '260px';
})()`), chromedptest.EvalInto(`document.querySelector('#cui-intercept > [data-cui-intercept-as]').getBoundingClientRect().height`, &startH), chromedp.Evaluate[chromedp.Void](`(() => {
  const h = document.querySelector('#cui-intercept [data-cui-drag-handle="true"]');
  const fire = (type, y) => h.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, pointerId: 1, button: 0, clientY: y }));
  fire('pointerdown', 400);
  fire('pointermove', 240);
  fire('pointerup', 240);
})()`), chromedptest.EvalInto(`document.querySelector('#cui-intercept > [data-cui-intercept-as]').getBoundingClientRect().height`, &grownH))
	if grownH <= startH+100 {
		t.Fatalf("dragging handle up did not grow sheet: startH=%.0f grownH=%.0f", startH, grownH)
	}
	chromedptest.MustDof(t, ctx, "dismiss drag", chromedp.Evaluate[chromedp.Void](`(() => {
  const h = document.querySelector('#cui-intercept [data-cui-drag-handle="true"]');
  const fire = (type, y) => h.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, pointerId: 2, button: 0, clientY: y }));
  fire('pointerdown', 240);
  fire('pointermove', 620);
  fire('pointerup', 620);
})()`))
	if !interceptWait(ctx, `location.pathname + location.search === '/list' && !document.getElementById('cui-intercept')`) {
		t.Fatalf("swiping handle down did not close the layer back to /list: %+v", readStack(ctx))
	}
}

func TestPaneDeclinedLinkKeepsForwardTransition(t *testing.T) {
	chromedptest.Parallel(t)
	const first = "transition"
	ready := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(ready) }) }
	t.Cleanup(unblock)
	server := paneDeclinedServer(t, first, ready)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: server.URL})
		return err
	}), chromedp.WaitReady(chromedp.CSS("main")), chromedp.Poll[chromedp.Void](fmt.Sprintf(`!!window.__gofastr?.loadedModules?.[%q]`, first))); err != nil {
		unblock()
		t.Fatal(err)
	}
	unblock()
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.intercept && !!window.__gofastr.loadedModules.transition`),
		chromedp.Click(chromedp.ID("to-list")),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/list' && !document.documentElement.hasAttribute('aria-busy')`),
		chromedp.Click(chromedp.ID("to-record")),
		chromedp.WaitVisible(chromedp.ID("record")),
	)
	var underPath string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr._pushURL('?p=2');window.__gofastr.currentPath`, &underPath))
	if underPath != "/list" {
		t.Fatalf("pane URL write changed under-page path to %q", underPath)
	}
	readTypes := captureTypes(ctx)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("to-plain")), chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/plain' && !document.documentElement.hasAttribute('aria-busy')`))
	if types := readTypes(); len(types) != 1 || strings.Join(types[0], ",") != "forward,fade" {
		t.Fatalf("ordinary link transition = %v, want forward,fade", types)
	}
}

// paneDeclinedServer serves a list whose records open in a drawer pane;
// the transition and intercept modules, all but first, wait for ready.
func paneDeclinedServer(t *testing.T, first string, ready <-chan struct{}) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		if name != first && (name == "transition" || name == "intercept") {
			select {
			case <-ready:
			case <-req.Context().Done():
				return
			}
		}
		if source, ok := Module(name); ok {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, source)
			return
		}
		http.NotFound(w, req)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if req.Header.Get("X-Gofastr-Intercept") != "" {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="record">Record</p><a id="to-plain" href="/plain">Plain</a>`)
			return
		}
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Transition", map[string]string{"/list": "slide", "/plain": "fade"}[req.URL.Path])
			fmt.Fprintf(w, `<p id="page">%s</p><a id="to-record" href="/rec/a">Record</a>`, req.URL.Path)
			return
		}
		fmt.Fprint(w, `<!doctype html><html data-cui-vt-kinds="slide fade"><head><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/list"},{"path":"/plain"},{"path":"/rec/:id","intercept":{"from":"/list","as":"drawer"}}]</script></head><body><main>Home<a id="to-list" href="/list">List</a></main><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestPaneURLWritesKeepQueryInPane(t *testing.T) {
	chromedptest.Parallel(t)
	for _, write := range []struct {
		name string
		url  string
	}{
		{name: "query", url: `'?p=2'`},
		{name: "hash", url: `'#details'`},
		{name: "absolute", url: `location.origin+'/rec/a?p=2#details'`},
	} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replace=%t", write.name, replace), func(t *testing.T) { paneURLWriteKeepsQuery(t, write.url, replace) })
		}
	}
}

// paneURLWriteKeepsQuery writes url from an open record pane, replacing
// the entry when replace, then follows a query link and closes the pane.
func paneURLWriteKeepsQuery(t *testing.T, url string, replace bool) {
	site := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('a-sort')`) {
		t.Fatal("record pane did not open")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`window.__gofastr._pushURL(%s,{replace:%t})`, url, replace)),
		chromedp.Click(chromedp.ID("a-sort")),
		chromedp.Poll[chromedp.Void](`location.search==='?sort=name'`),
	)
	snapshot := readStack(ctx)
	if len(snapshot.Layers) != 1 || snapshot.Main != "list-main" || !idListHas(snapshot.Layers[0].IDs, "rec-a-sorted") {
		t.Fatalf("resolved pane URL lost its query navigation: %+v", snapshot)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}))`))
	if !interceptWait(ctx, `location.pathname==='/list' && !document.getElementById('cui-intercept')`) {
		t.Fatalf("closing the pane did not consume its URL writes: %+v", readStack(ctx))
	}
}

func TestPaneURLWritesCloseToBase(t *testing.T) {
	chromedptest.Parallel(t)
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "nested"}[nested], func(t *testing.T) { paneURLWritesCloseToBase(t, nested) })
	}
}

// paneURLWritesCloseToBase writes three URLs from an open pane, nested
// over a second pane when nested, and closes it.
func paneURLWritesCloseToBase(t *testing.T, nested bool) {
	site := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('rec-a')`) {
		t.Fatal("record pane did not open")
	}
	if nested {
		stackStep(t, ctx, 1)
		if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
			t.Fatal("nested pane did not open")
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL(location.pathname+'?page=2');window.__gofastr._pushURL(location.pathname+'?page=3');window.__gofastr._pushURL(location.pathname+'?page=4',{replace:true});document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}));true`))
	want := `location.pathname==='/list' && !document.getElementById('rec-a')`
	if nested {
		want = `location.pathname==='/rec/a' && !location.search && !!document.getElementById('rec-a') && !document.getElementById('rel-r1')`
	}
	if !interceptWait(ctx, want) {
		t.Fatalf("pane URL writes escaped its history span: %+v", readStack(ctx))
	}
}

func TestPaneURLWriteOutsideRouteNavigatesPage(t *testing.T) {
	chromedptest.Parallel(t)
	site := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID("ready")))
	stackStep(t, ctx, 0)
	chromedptest.MustDo(t, ctx, chromedp.WaitVisible(chromedp.ID("a-sort")), chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL(location.origin+'/plain?p=2')`), chromedp.Click(chromedp.ID("a-sort")), chromedp.Poll[chromedp.Void](`document.getElementById('plain-screen')?.textContent==='plain /rec/a?sort=name' && !document.getElementById('cui-intercept')`))
}

func TestLoadingArrivesWithNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	page := htmlDoc(
		`<title>Late loading layout</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:x"]},{"path":"/warm","layouts":["l:x"]},{"path":"/introduced","layouts":["l:x","l:y"]},{"path":"/slow","layouts":["l:x","l:y"]}]</script>`,
		`<nav><a id="warm" href="/warm">Warm</a><a id="introduce" href="/introduced">Introduce</a><a id="slow" href="/slow">Slow</a></nav>
<div data-cui-layout="x" data-cui-layout-key="l:x"><div role="main" data-cui-layout-slot="l:x">Boot</div><aside data-cui-outlet="l:x#aside">Aside</aside></div>`,
	)
	send := func(w http.ResponseWriter, key, body string) {
		w.Header().Set("X-Gofastr-Swap", key)
		w.Header().Set("X-Gofastr-Envelope", "2")
		writeHTML(w, fmt.Sprintf(`<template data-cui-fill="%s">%s</template><template data-cui-fill="l:x#aside">Aside</template>`, key, body))
	}
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	base := newRuntimeSite(t,
		htmlRoute("/", page),
		route("/warm", func(w http.ResponseWriter, _ *http.Request) { send(w, "l:x", `<p id="warmed">Warm</p>`) }),
		route("/introduced", func(w http.ResponseWriter, _ *http.Request) {
			send(w, "l:x", `<div data-cui-layout="y" data-cui-layout-key="l:y"><div data-cui-layout-slot="l:y"><p id="introduced">Introduced</p></div><template data-cui-loading="l:y" data-cui-after="10" data-cui-min="0"><span id="late-loading">Loading</span></template></div>`)
		}),
		route("/slow", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-gate:
				send(w, "l:y", `<p id="finished">Finished</p>`)
			case <-r.Context().Done():
			}
		}),
	)
	tab := openTab(t, base, chromedptest.Timeout(45*time.Second))
	tab.click("#warm")
	tab.waitVisible("#warmed")
	tab.waitJS(`window.__gofastr?.loadedModules?.envelope && !window.__gofastr.loadedModules.loading`)
	tab.click("#introduce")
	tab.waitVisible("#introduced")
	tab.click("#slow")
	tab.waitJS(`document.getElementById('late-loading') !== null`, chromedp.WithPollingTimeout(3*time.Second))
	release()
	tab.waitVisible("#finished")
	tab.waitJS(`!document.getElementById('late-loading') && !document.querySelector('[data-cui-loadstate]')`)
}

func TestLoadingMinSpansSheetWait(t *testing.T) {
	chromedptest.Parallel(t)
	const plant = `const take = G._takePrefetched;
		G._takePrefetched = (p) => p === '/d'
			? { html: '<template data-cui-fill="l:x">MAIN-PF</template><template data-cui-fill="l:x#aside">ASIDE-PF</template>', envelope: true, layer: 'l:x', title: 'PF', at: Date.now() }
			: take && take(p);`
	for _, arm := range []struct{ name, link, main, setup string }{
		{"fetched", "#goX3", "MAIN-X3", ""},
		{"cached", "#goX", "BOOT-X", ""},
		{"prefetched", "#goD", "MAIN-PF", plant},
	} {
		t.Run(arm.name, func(t *testing.T) {
			r := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="150" data-cui-min="1000"><span id="skeleton">SKELETON</span></template>`, "", "")
			tab := openTab(t, "", chromedptest.Timeout(60*time.Second))
			warmModule(t, tab.ctx, r)
			tab.eval(`(() => { const G = window.__gofastr; ` + arm.setup + `
				G._cssReady = () => new Promise((r) => setTimeout(r, 700));
				window.__sk = 0; window.__main = 0;
				new MutationObserver(() => {
					if (!window.__sk && document.getElementById('skeleton')) window.__sk = performance.now();
					if (!window.__main && !document.getElementById('skeleton') && document.getElementById('main').textContent.includes('` + arm.main + `')) window.__main = performance.now();
				}).observe(document.body, { childList: true, subtree: true, characterData: true });
			})()`)
			tab.click(arm.link)
			tab.waitJS(`window.__main > 0`, chromedp.WithPollingTimeout(10*time.Second))
			shownFor := tab.evalFloat(`window.__sk ? window.__main - window.__sk : -1`)
			if shownFor < 0 {
				t.Fatal("skeleton never showed during sheet wait")
			}
			if shownFor < 950 {
				t.Fatalf("skeleton gave way after %.0fms, want 1000ms Min", shownFor)
			}
		})
	}
}

func TestLoadingExitSurvivesSupersede(t *testing.T) {
	chromedptest.Parallel(t)
	rig := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="0"><span>Loading</span></template>`, "", "")
	tab := openTab(t, "", chromedptest.Timeout(45*time.Second))
	warmModule(t, tab.ctx, rig)
	rig.hold("/x3")
	t.Cleanup(func() { rig.release("/x3") })
	tab.eval(`window.__gofastr.loadModule('loading')`)
	tab.waitJS(`!!window.__gofastr._navHooks.loading`)
	tab.eval(`(() => {
		const loading = window.__gofastr._navHooks.loading, schedule = loading.schedule;
		window.__finished = 0;
		loading.schedule = options => {
			const st = schedule(options), finish = st.finish;
			st.finish = () => { window.__finished++; return finish(); };
			return st;
		};
		window.__gofastr.navigate('/x3');
	})()`)
	tab.waitJS(`document.querySelector('[data-cui-loadstate="shown"]') !== null`)
	rig.release("/x3")
	tab.waitJS(`document.querySelector('[data-cui-loadstate="exit"]') !== null`)
	tab.eval(`window.__gofastr.navigate('/x')`)
	tab.waitJS(`location.pathname === '/x' && window.__finished >= 2`, chromedp.WithPollingTimeout(3*time.Second))
}

func TestBarePrimaryLoading(t *testing.T) {
	chromedptest.Parallel(t)
	for _, scenario := range []string{"swap", "supersede", "no-loading"} {
		t.Run(scenario, func(t *testing.T) { barePrimaryLoading(t, scenario) })
	}
}

func barePrimaryLoading(t *testing.T, scenario string) {
	loading := `<template data-cui-loading="l:x" data-cui-after="10" data-cui-min="300"><p id="primary-loading">Loading primary</p></template>`
	if scenario == "no-loading" {
		loading = ""
	}
	gate, started, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	tab := openTab(t, barePrimaryServer(t, loading, gate, started, finished), chromedptest.Timeout(30*time.Second))
	tab.waitJS(`!!window.__gofastr?.navigate`)
	tab.eval(`window.__originalPrimary = document.getElementById('original')`)
	if tab.evalBool(`!!window.__gofastr.loadedModules.envelope || !!window.__gofastr.loadedModules.loading`) {
		t.Fatal("bare-primary layout fetched navigation modules before navigation")
	}
	tab.click("#slow")
	awaitSignal(t, tab.ctx, started, "navigation never reached its held request")
	if scenario != "no-loading" {
		barePrimaryShowsLoading(t, tab, scenario)
	}
	winner := "slow-result"
	if scenario == "supersede" {
		winner = "fast-result"
		tab.click("#fast")
	} else {
		release()
	}
	tab.waitVisible("#" + winner)
	tab.waitJS(`!document.getElementById('primary-loading') && !document.querySelector('[data-cui-loadstate],[aria-busy="true"]') && !window.__originalPrimary.isConnected`)
	release()
	awaitSignal(t, tab.ctx, finished, "held response did not finish")
	tab.waitJS(`!document.documentElement.hasAttribute('aria-busy')`)
	time.Sleep(100 * time.Millisecond)
	tab.waitVisible("#" + winner)
	if scenario == "no-loading" && tab.evalBool(`performance.getEntriesByType('resource').some(e => /\/runtime\/(loading|envelope)\.js(?:\?|$)/.test(e.name)) || !!document.querySelector('script[src*="/runtime/loading.js"],script[src*="/runtime/envelope.js"]')`) {
		t.Fatal("layout without Loading fetched a loading or envelope module")
	}
}

func awaitSignal(t *testing.T, ctx context.Context, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal(msg)
	}
}

func barePrimaryServer(t *testing.T, loading string, gate, started, finished chan struct{}) string {
	t.Helper()
	page := htmlDoc(
		`<title>Primary loading</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:x"]},{"path":"/slow","layouts":["l:x"]},{"path":"/fast","layouts":["l:x"]}]</script>`,
		`<div data-cui-layout="x" data-cui-layout-key="l:x"><nav><a id="slow" href="/slow">Slow</a><a id="fast" href="/fast">Fast</a></nav><main data-cui-layout-slot="l:x"><p id="original">Original primary</p></main>`+loading+`</div>`,
	)
	send := func(w http.ResponseWriter, body string) {
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:x")
		writeHTML(w, body)
	}
	return newRuntimeSite(t,
		htmlRoute("/", page),
		route("/slow", func(w http.ResponseWriter, r *http.Request) {
			close(started)
			defer close(finished)
			select {
			case <-gate:
				send(w, `<p id="slow-result">Slow result</p>`)
			case <-r.Context().Done():
			}
		}),
		route("/fast", func(w http.ResponseWriter, _ *http.Request) { send(w, `<p id="fast-result">Fast result</p>`) }),
	)
}

func barePrimaryShowsLoading(t *testing.T, tab *e2eTab, scenario string) {
	t.Helper()
	tab.waitJS(`document.getElementById('primary-loading') !== null`, chromedp.WithPollingTimeout(3*time.Second))
	tab.waitVisible("#primary-loading")
	if dir := os.Getenv("GOFASTR_PRIMARY_VISUAL_DIR"); dir != "" {
		var shot []byte
		tab.do(chromedptest.Into(&shot, chromedp.FullScreenshot(90)))
		if err := os.WriteFile(filepath.Join(dir, "primary-"+scenario+".png"), shot, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func loadingProbe(ctx context.Context, delay time.Duration, id string) (string, error) {
	var skeleton string
	err := chromedp.Do(ctx,
		chromedp.Sleep(delay),
		chromedptest.EvalInto(fmt.Sprintf(`String(document.getElementById(%q) !== null)`, id), &skeleton),
	)
	return skeleton, err
}

func TestLoadingProbeRejectsReadFailure(t *testing.T) {
	ctx, cancel := chromedp.NewContext(context.Background())
	cancel()
	if value, err := loadingProbe(ctx, time.Millisecond, "missing"); err == nil {
		t.Fatalf("failed browser read returned %q without an error", value)
	}
}

func TestSupersededNavKeepsPark(t *testing.T) {
	chromedptest.Parallel(t)
	for _, c := range []struct {
		name        string
		winnerShows bool
	}{
		{"winner shown first", true},
		{"loser stands down first", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="300" data-cui-min="0"><span id="skeleton">SKELETON</span></template>`, "", "/d")
			tab := openTab(t, "", chromedptest.Timeout(120*time.Second))
			warmModule(t, tab.ctx, r)
			tab.eval(`document.getElementById('main').firstChild.__orig = true`)
			r.hold("/x3")
			r.hold("/d")
			tab.click("#goX3")
			tab.waitJS(`document.getElementById('skeleton') !== null`)
			tab.click("#goD")
			if c.winnerShows {
				time.Sleep(600 * time.Millisecond)
			}
			r.release("/x3")
			time.Sleep(600 * time.Millisecond)
			r.release("/d")
			time.Sleep(600 * time.Millisecond)
			if tab.evalBool(`document.getElementById('skeleton') !== null`) {
				t.Error("failed winner left region on superseded skeleton")
			}
			if !tab.evalBool(`document.getElementById('main').firstChild?.__orig === true`) {
				t.Error("region original nodes did not come back after winner failed")
			}
		})
	}
}

func TestSweepRestoresUnfilledRegion(t *testing.T) {
	chromedptest.Parallel(t)
	r := newGapRig(t, `<template data-cui-loading="l:x#aside" data-cui-after="300" data-cui-min="0"><span id="sk-aside">ASIDE-SKELETON</span></template>`, "", "")
	r.mu.Lock()
	r.noAside = map[string]bool{"/d": true}
	r.mu.Unlock()
	tab := openTab(t, "", chromedptest.Timeout(120*time.Second))
	warmModule(t, tab.ctx, r)
	before := tab.evalStr(`document.getElementById('aside').firstChild.__orig = true; document.getElementById('aside').textContent`)
	r.hold("/x3")
	tab.click("#goX3")
	tab.waitJS(`document.getElementById('sk-aside') !== null`)
	tab.click("#goD")
	tab.waitJS(`document.getElementById('main').textContent.includes('MAIN-D')`)
	time.Sleep(500 * time.Millisecond)
	skeleton := tab.evalBool(`document.getElementById('sk-aside') !== null`)
	orig := tab.evalBool(`document.getElementById('aside').firstChild?.__orig === true`)
	aside := tab.evalStr(`document.getElementById('aside').textContent`)
	r.release("/x3")
	if skeleton {
		t.Errorf("aside stayed on superseded skeleton (%q)", aside)
	}
	if !orig {
		t.Errorf("aside original nodes did not come back (aside %q, was %q)", aside, before)
	}
}

func TestInterceptTabTrapIncludesContentEditable(t *testing.T) {
	chromedptest.Parallel(t)
	server := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.srv.URL+"/list"),
		chromedp.Click("#to-a"),
		chromedp.WaitVisible("#rec-a"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?._overlay`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const rec = document.getElementById('rec-a');
			rec.insertAdjacentHTML('beforeend', '<input id="ce-before"><div id="ce-editor" contenteditable="true">body <span id="ce-nested" contenteditable="true">inner</span></div><div id="ce-readonly" contenteditable="false">locked</div><div id="ce-neg" contenteditable="true" tabindex="-7">neg</div><div id="ce-pad" contenteditable="true" tabindex=" -1 ">pad</div><button id="ce-after" type="button">Done</button>');
			document.getElementById('ce-before').focus();
		})()`),
	)
	var ids []string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const layer = document.getElementById('rec-a').closest('[data-cui-intercept-as]');
		return window.__gofastr._overlay.tabbables(layer).map(el => el.id).filter(Boolean);
	})()`, &ids))
	if !idListHas(ids, "ce-editor") || idListHas(ids, "ce-nested") || idListHas(ids, "ce-readonly") || idListHas(ids, "ce-neg") || idListHas(ids, "ce-pad") {
		t.Fatalf("overlay.tabbables = %v, want ce-editor included and nested/readonly/negative-tabindex excluded", ids)
	}
	var landed, afterEditor string
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`document.activeElement?.id || ''`, &landed),
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`document.activeElement?.id || ''`, &afterEditor),
	)
	if landed != "ce-editor" || afterEditor != "ce-after" {
		t.Fatalf("Tab sequence = (%q, %q), want (ce-editor, ce-after)", landed, afterEditor)
	}
}

func TestInterceptEscapeClosesOpenDisclosureBeforeDrawer(t *testing.T) {
	chromedptest.Parallel(t)
	server := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.srv.URL+"/list"),
		chromedp.Click("#to-a"),
		chromedp.WaitVisible("#rec-a"),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const rec = document.getElementById('rec-a');
			rec.insertAdjacentHTML('beforeend',
				'<div inert><details id="d-inert" data-hui-disclosure="" data-hui-disclosure-dismiss="" open><summary>Inert</summary><div>Hidden</div></details></div>' +
				'<details id="d-menu" data-hui-disclosure="" data-hui-disclosure-dismiss="" open><summary id="d-menu-s">Menu</summary><div><button id="d-menu-item" type="button">Copy</button></div></details>' +
				'<details id="d-multi" data-hui-disclosure="" open><summary id="d-multi-s">Labels</summary><div><input id="d-multi-chk" type="checkbox"></div></details>');
			window.__gofastr.loadedModules['headless-disclosure'] = true;
			window.addEventListener('keydown', (e) => {
				if (e.key !== 'Escape' || e.defaultPrevented) return;
				const open = document.querySelectorAll('[data-hui-disclosure][open]');
				let deepest = null;
				for (const d of open) if (d.contains(document.activeElement) && (!deepest || deepest.contains(d))) deepest = d;
				if (deepest) { e.preventDefault(); deepest.removeAttribute('open'); deepest.querySelector('summary')?.focus(); return; }
				for (const d of open) if (d.hasAttribute('data-hui-disclosure-dismiss') && !d.closest('[inert]')) d.removeAttribute('open');
			});
			document.getElementById('d-multi-chk').focus();
		})()`),
		chromedp.KeyEvent(kb.Escape),
	)
	if !interceptWait(ctx, `!document.getElementById('d-multi').open && !!document.getElementById('rec-a')`) {
		t.Fatalf("first Escape did not close focused disclosure while keeping drawer open: %+v", readStack(ctx))
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `!document.getElementById('d-menu').open && !!document.getElementById('rec-a')`) {
		t.Fatalf("second Escape did not close open dismiss disclosure while keeping drawer open: %+v", readStack(ctx))
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !interceptWait(ctx, `!document.getElementById('rec-a')`) {
		t.Fatalf("third Escape did not close drawer after disclosures closed: %+v", readStack(ctx))
	}
}
