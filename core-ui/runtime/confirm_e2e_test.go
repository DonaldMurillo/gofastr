package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const confirmTemplate = `<template data-cui-confirm-dialog><dialog>
<h2 data-cui-confirm-part="title">Are you sure?</h2>
<p data-cui-confirm-part="message"></p>
<button type="button" data-cui-confirm-part="cancel">Cancel</button>
<button type="button" data-cui-confirm-part="accept">Confirm</button>
<button type="button" data-cui-confirm-part="accept-danger">Confirm</button>
</dialog></template>`

const confirmDialogState = `(() => {
	const d = document.querySelector('body > dialog');
	if (!d) return {open: false};
	const p = (n) => d.querySelector('[data-cui-confirm-part="' + n + '"]');
	return {
		open: d.open,
		title: p('title').textContent,
		message: p('message').textContent,
		accept: !!p('accept'),
		danger: p('accept-danger') ? p('accept-danger').textContent : null,
		cancel: p('cancel').textContent,
		focused: document.activeElement === p('cancel'),
	};
})()`

const holdConfirmSheet = `window.__sheets = [];
window.__loadSheets = () => window.__sheets.forEach((l) => l.dispatchEvent(new Event('load')));
window.__gofastr.loadComponentCSS = (n) => {
  if (document.querySelector('link[data-cui-style="' + n + '"]')) return;
  const l = document.createElement('link');
  l.rel = 'stylesheet';
  l.setAttribute('data-cui-style', n);
  document.head.appendChild(l);
  window.__sheets.push(l);
}`

const atOpenJS = `window.__atOpen = null;
new MutationObserver(() => {
	const d = document.querySelector('body > dialog');
	if (d && d.open && window.__atOpen === null) { window.__atOpen = getComputedStyle(d).outlineWidth; window.__openAt = performance.now(); }
}).observe(document.body, {childList: true, subtree: true, attributes: true});`

func confirmStubJS(answer bool) string {
	a := "false"
	if answer {
		a = "true"
	}
	return `window.__confirmCalls=0;window.__confirmMsgs=[];window.confirm=function(m){window.__confirmCalls++;window.__confirmMsgs.push(m);return ` + a + `;};`
}

func okJSON(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{}`) }

func openConfirmDialog(t *testing.T, base string) (*e2eTab, map[string]any) {
	t.Helper()
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(confirmStubJS(true))
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	var opened map[string]any
	tab.evalJSON(confirmDialogState, &opened)
	return tab, opened
}

func TestDispatchRPC_ConfirmCancelDoesNotAbortInFlight(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t,
		route("/rpc/slow", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(600 * time.Millisecond)
			writeJSON(w, `{"v":1}`)
		}),
		pageRoute("/", `<button id="b" data-cui-rpc="/rpc/slow" data-cui-rpc-signal="sig" data-cui-confirm="Sure?">Go</button><span id="out" data-cui-signal="sig"></span>`),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#b")
	tab.eval(`window.confirm=function(){window.__asked=1;return true;};`)
	tab.click("#b")
	tab.waitJS(`window.__asked === 1`)
	tab.eval(`window.confirm=function(){return false;};`)
	tab.click("#b")
	time.Sleep(1500 * time.Millisecond)
	var sigVal map[string]any
	tab.evalJSON(`window.__gofastr?._signals?.["sig"]?.value`, &sigVal)
	if sigVal == nil || sigVal["v"] != float64(1) {
		t.Errorf("confirm-cancel aborted in-flight RPC: sig = %#v, want {v:1}", sigVal)
	}
}

func TestConfirmDialogGatesRPCButton(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="It cannot be undone." data-cui-confirm-title="Delete this invoice?" data-cui-confirm-accept="Delete" data-cui-confirm-cancel="Keep it" data-cui-confirm-tone="danger">Delete</button>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) }),
	)
	tab, opened := openConfirmDialog(t, base)
	tab.click(`body > dialog [data-cui-confirm-part="cancel"]`)
	time.Sleep(400 * time.Millisecond)
	if opened["open"] != true || opened["title"] != "Delete this invoice?" || opened["message"] != "It cannot be undone." || opened["accept"] != false || opened["danger"] != "Delete" || opened["cancel"] != "Keep it" || opened["focused"] != true {
		t.Errorf("dialog state mismatch: %v", opened)
	}
	if !tab.evalBool(`!document.querySelector('body > dialog')`) || hits.Load() != 0 {
		t.Fatalf("cancel left dialog or sent request (hits=%d)", hits.Load())
	}
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	tab.click(`body > dialog [data-cui-confirm-part="accept-danger"]`)
	time.Sleep(600 * time.Millisecond)
	if !tab.evalBool(`!document.querySelector('body > dialog')`) || hits.Load() != 1 || tab.evalInt(`window.__confirmCalls`) != 0 {
		t.Errorf("accept failed: hits=%d native=%d", hits.Load(), tab.evalInt(`window.__confirmCalls`))
	}
}

func TestConfirmDialogEscapeDeclines(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="Sure?">Go</button>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) }),
	)
	tab, opened := openConfirmDialog(t, base)
	tab.do(chromedp.KeyEvent("\x1b"), chromedp.Sleep(500*time.Millisecond))
	if opened["title"] != "Are you sure?" || opened["accept"] != true || opened["danger"] != nil {
		t.Errorf("unworded confirm state: %v", opened)
	}
	if !tab.evalBool(`!document.querySelector('body > dialog')`) || hits.Load() != 0 {
		t.Errorf("Escape failed to decline: hits=%d", hits.Load())
	}
}

func TestConfirmDialogKeyboardNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="Discard edits?" data-cui-confirm-accept="Discard" data-cui-confirm-cancel="Keep editing" data-cui-confirm-tone="danger">Close</button>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) }),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(confirmStubJS(true) + `
		window.__kdSet = new Set();
		const origAdd = document.addEventListener.bind(document);
		const origRem = document.removeEventListener.bind(document);
		document.addEventListener = function(type, fn, opts) {
			if (type === 'keydown' && opts === true) window.__kdSet.add(fn);
			return origAdd(type, fn, opts);
		};
		document.removeEventListener = function(type, fn, opts) {
			if (type === 'keydown' && opts === true) window.__kdSet.delete(fn);
			return origRem(type, fn, opts);
		};
		window.__tabPrevented = 0;
		origAdd('keydown', (e) => { if (e.key === 'Tab' && e.defaultPrevented) window.__tabPrevented++; });
	`)
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	var opened map[string]any
	tab.evalJSON(confirmDialogState, &opened)
	if opened["focused"] != true {
		t.Fatalf("expected cancel focused on open: %v", opened)
	}
	if n := tab.evalInt(`window.__kdSet.size`); n != 1 {
		t.Fatalf("expected 1 confirm keydown listener while open, got %d", n)
	}
	activePart := func() string {
		return tab.evalStr(`document.activeElement?.getAttribute?.('data-cui-confirm-part') || ''`)
	}
	// Tab must explicitly preventDefault and move focus so WebKit/WKWebView
	// (which skips <button> on native Tab by default) can reach Discard.
	tab.do(chromedp.KeyEvent(kb.Tab))
	if got := activePart(); got != "accept-danger" {
		t.Fatalf("after Tab: active part = %q, want accept-danger", got)
	}
	if n := tab.evalInt(`window.__tabPrevented`); n != 1 {
		t.Fatalf("Tab was not defaultPrevented (count=%d)", n)
	}
	// Tab wraps back to cancel instead of escaping the modal dialog.
	tab.do(chromedp.KeyEvent(kb.Tab))
	if got := activePart(); got != "cancel" {
		t.Fatalf("after second Tab: active part = %q, want cancel", got)
	}
	// Shift+Tab wraps backward to accept-danger.
	tab.do(
		chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Key: "Tab", Code: "Tab", WindowsVirtualKeyCode: 9, NativeVirtualKeyCode: 9, Modifiers: 8}),
		chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: "Tab", Code: "Tab", WindowsVirtualKeyCode: 9, NativeVirtualKeyCode: 9, Modifiers: 8}),
	)
	if got := activePart(); got != "accept-danger" {
		t.Fatalf("after Shift+Tab: active part = %q, want accept-danger", got)
	}
	// Arrow keys move between confirm dialog buttons.
	tab.do(chromedp.KeyEvent(kb.ArrowLeft))
	if got := activePart(); got != "cancel" {
		t.Fatalf("after ArrowLeft: active part = %q, want cancel", got)
	}
	tab.do(chromedp.KeyEvent(kb.ArrowRight))
	if got := activePart(); got != "accept-danger" {
		t.Fatalf("after ArrowRight: active part = %q, want accept-danger", got)
	}
	// Focus dropped to the dialog body still recovers cleanly via Tab.
	tab.eval(`document.querySelector('body > dialog').focus(); document.activeElement.blur();`)
	tab.do(chromedp.KeyEvent(kb.Tab))
	if got := activePart(); got != "cancel" {
		t.Fatalf("after blur + Tab: active part = %q, want cancel", got)
	}
	// Move to Discard with ArrowRight and confirm with Enter.
	tab.do(chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter))
	tab.waitJS(`!document.querySelector('body > dialog')`)
	for deadline := time.Now().Add(3 * time.Second); hits.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(25 * time.Millisecond)
	}
	if hits.Load() != 1 {
		t.Fatalf("Enter on focused accept-danger did not confirm (hits=%d)", hits.Load())
	}
	// Listener must be removed immediately on close, before any further keydown.
	if n := tab.evalInt(`window.__kdSet.size`); n != 0 {
		t.Fatalf("confirm keydown listener remained registered after close (count=%d)", n)
	}
	// Page Tab remains unblocked after close.
	tab.eval(`window.__tabPrevented = 0;`)
	tab.do(chromedp.KeyEvent(kb.Tab))
	if n := tab.evalInt(`window.__tabPrevented`); n != 0 {
		t.Fatalf("Tab remained defaultPrevented after close (tabPrevented=%d)", n)
	}
	// Direct DOM removal of an open dialog must also clean up its listener.
	tab.waitJS(`!document.getElementById('b').hasAttribute('aria-busy') && !document.getElementById('b').hasAttribute('data-cui-confirming')`)
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	tab.eval(`document.querySelector('body > dialog').remove()`)
	tab.waitJS(`window.__kdSet.size === 0`)
}

func TestConfirmDialogGatesRPCForm(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<form id="f" method="post" action="/act" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="Purge it?"><input type="hidden" name="requestSubmit" value="field"><button id="b" type="submit">Purge</button></form>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) }),
	)
	tab, _ := openConfirmDialog(t, base)
	time.Sleep(300 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("form sent %d requests before confirm answered", hits.Load())
	}
	tab.click(`body > dialog [data-cui-confirm-part="accept"]`)
	time.Sleep(800 * time.Millisecond)
	if hits.Load() != 1 || tab.evalStr(`location.pathname`) != "/" {
		t.Errorf("RPC form confirm accept: hits=%d path=%q", hits.Load(), tab.evalStr(`location.pathname`))
	}
}

func TestConfirmDialogGatesNativeForm(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<form id="f" method="post" action="/act"><button id="b" type="submit" name="op" value="disable" data-cui-confirm="Disable billing?">Disable</button></form>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, r *http.Request) {
			if r.FormValue("op") == "disable" {
				hits.Add(1)
			}
			writeHTML(w, `<span id="done">hit</span>`)
		}),
	)
	tab, _ := openConfirmDialog(t, base)
	tab.click(`body > dialog [data-cui-confirm-part="accept"]`)
	tab.waitVisible("#done")
	if hits.Load() != 1 {
		t.Errorf("POST /act with op=disable hit %d times, want 1", hits.Load())
	}
}

func TestConfirmAsksAFormWithNamedControls(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<form id="f" method="post" action="/act" data-cui-confirm="Send it?"><input type="hidden" name="setAttribute" value="x"><input type="hidden" name="removeAttribute" value="x"><button id="b" type="submit">Send</button></form>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusNoContent) }),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(confirmStubJS(true) + `document.addEventListener('gofastr:confirmed', () => { window.__confirmed = true; })`)
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	tab.click(`body > dialog [data-cui-confirm-part="accept"]`)
	tab.waitJS(`window.__confirmed && !document.querySelector('[data-cui-confirming]')`)
	for end := time.Now().Add(5 * time.Second); hits.Load() == 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if hits.Load() != 1 {
		t.Errorf("POST /act hit %d times, want 1", hits.Load())
	}
}

func TestConfirmIfAsksOnlyOverHeldWords(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="What you wrote is not sent." data-cui-confirm-if="#objection textarea">Approve</button><form id="objection"><textarea id="t"></textarea></form>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) }),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	press := func(words string, asked bool) {
		t.Helper()
		tab.eval(fmt.Sprintf(`document.getElementById('t').value = %q`, words))
		tab.click("#b")
		time.Sleep(600 * time.Millisecond)
		if open := tab.evalBool(`!!document.querySelector('body > dialog[open]')`); open != asked {
			t.Fatalf("with %q open=%v, want %v", words, open, asked)
		}
	}
	press("", false)
	press("  \n", false)
	if hits.Load() != 2 {
		t.Fatalf("empty field hits=%d, want 2", hits.Load())
	}
	press("Test it first", true)
	if hits.Load() != 2 {
		t.Fatalf("request went out behind question: %d", hits.Load())
	}
	tab.click(`body > dialog [data-cui-confirm-part="accept"]`)
	time.Sleep(600 * time.Millisecond)
	if hits.Load() != 3 {
		t.Fatalf("after yes hits=%d, want 3", hits.Load())
	}
}

func TestConfirmIfSubmitsAFormOnceLoaded(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<iframe name="to"></iframe><form action="/act" method="POST" target="to" data-cui-confirm="What you wrote is not sent." data-cui-confirm-if="#t"><button id="b">Approve</button></form><textarea id="t"></textarea>`+confirmTemplate),
		route("/act", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); writeHTML(w, `ok`) }),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.waitJS(`!!window.__gofastr?.loadModule`)
	tab.eval(`window.__gofastr.loadModule('confirm').then(() => { window.confirmIn = true; })`)
	tab.waitJS(`window.confirmIn === true`)
	for want := int32(1); want <= 2; want++ {
		tab.click("#b")
		time.Sleep(600 * time.Millisecond)
		if hits.Load() != want {
			t.Fatalf("press %d: hits=%d", want, hits.Load())
		}
	}
}

func TestConfirmInsideModalWidgetOwnsKeyboard(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		jsonRoute("/__gofastr/widgets", `[{"hidden":true,"cfg":{"name":"dlg","chromePath":"/chrome/dlg","backdrop":true,"closeOnEscape":true}}]`),
		htmlRoute("/chrome/dlg", `<div class="cui-widget" data-cui-widget="dlg" role="dialog" aria-label="dlg"><button id="first">First</button><button id="del" data-cui-rpc="/act" data-cui-confirm="It cannot be undone.">Delete</button></div>`),
		route("/act", func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) }),
		pageRoute("/", `<main>home</main>`+confirmTemplate+`<span id="ready">ready</span>`),
	)
	const focused = `(() => { const a = document.activeElement; return a ? (a.getAttribute('data-cui-confirm-part') || a.id || a.tagName) : ''; })()`
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.do(chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue))
	tab.waitJS(`window.__gofastr._modalStack.length === 1 && !!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second))
	tab.click("#del")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(10*time.Second))
	if onOpen := tab.evalStr(focused); onOpen != "cancel" {
		t.Fatalf("confirm opened focused on %q, want cancel", onOpen)
	}
	tab.do(chromedp.KeyEvent(kb.Tab), chromedp.Sleep(100*time.Millisecond))
	if afterTab := tab.evalStr(focused); afterTab != "accept" {
		t.Fatalf("Tab focused %q, want accept", afterTab)
	}
	tab.do(chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond))
	if !tab.evalBool(`!document.querySelector('body > dialog')`) || !tab.evalBool(`!!window.__gofastr._widgets.dlg`) || hits.Load() != 0 {
		t.Fatalf("Escape on confirm failed: hits=%d", hits.Load())
	}
	tab.eval(`document.getElementById('first').focus(); true`)
	tab.do(chromedp.KeyEvent(kb.Escape))
	tab.waitJS(`!window.__gofastr._widgets.dlg`)
}

func driveConfirmFixture(t *testing.T, accept bool, formBody string, routes ...siteRoute) (int, []string) {
	t.Helper()
	base := newRuntimeSite(t, append([]siteRoute{pageRoute("/", formBody)}, routes...)...)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(confirmStubJS(accept))
	tab.click("#b")
	time.Sleep(700 * time.Millisecond)
	var msgs []string
	tab.evalJSON(`window.__confirmMsgs`, &msgs)
	return tab.evalInt(`window.__confirmCalls`), msgs
}

func TestConfirmNativeFormCancelBlocks(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	calls, _ := driveConfirmFixture(t, false, `<form id="f" method="post" action="/act"><button id="b" type="submit" data-cui-confirm="Really?">Go</button></form>`,
		route("/act", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); writeHTML(w, `<span id="done">hit</span>`) }))
	if calls != 1 || hits.Load() != 0 {
		t.Errorf("cancel: calls=%d hits=%d, want 1 and 0", calls, hits.Load())
	}
}

func TestConfirmNativeFormAcceptSubmits(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<form id="f" method="post" action="/act"><button id="b" type="submit" data-cui-confirm="Really?">Go</button></form>`),
		route("/act", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); writeHTML(w, `<span id="done">hit</span>`) }),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(confirmStubJS(true))
	tab.click("#b")
	tab.waitVisible("#done")
	if hits.Load() != 1 {
		t.Errorf("accept hits=%d, want 1", hits.Load())
	}
}

func TestConfirmGating(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct {
		name, formBody, path, ct, res, wantMsg string
		accept                                 bool
		wantHits                               int32
	}{
		{"FormLevelMsgGates", `<form id="f" method="post" action="/act" data-cui-confirm="form-msg"><button id="b" type="submit">Go</button></form>`, "/act", "text/html; charset=utf-8", `<span id="done">hit</span>`, "form-msg", false, 0},
		{"SubmitterBeatsFormMsg", `<form id="f" method="post" action="/act" data-cui-confirm="form-msg"><button id="b" type="submit" data-cui-confirm="button-msg">Go</button></form>`, "/act", "text/html; charset=utf-8", `<span id="done">hit</span>`, "button-msg", false, 0},
		{"RPCFormPromptsOnce", `<form id="f" method="post" action="/rpc/echo" data-cui-rpc="/rpc/echo" data-cui-confirm="form-msg"><button id="b" type="submit" data-cui-confirm="button-msg">Go</button></form>`, "/rpc/echo", "application/json", `{"ok":true}`, "button-msg", true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			calls, msgs := driveConfirmFixture(t, tc.accept, tc.formBody, route(tc.path, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", tc.ct)
				fmt.Fprint(w, tc.res)
			}))
			if calls != 1 || len(msgs) != 1 || msgs[0] != tc.wantMsg {
				t.Errorf("confirm prompted %v (%d), want [%s]", msgs, calls, tc.wantMsg)
			}
			if hits.Load() != tc.wantHits {
				t.Errorf("%s hits=%d, want %d", tc.path, hits.Load(), tc.wantHits)
			}
		})
	}
}

func TestConfirmWidgetPlainFormGated(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	calls, _ := driveConfirmFixture(t, false, "",
		jsonRoute("/__gofastr/widgets", `[{"hidden":false,"cfg":{"name":"boxer","position":"bottom-right","backdrop":false,"closeOnEscape":false,"closeOnClick":false,"stylePath":"/core-ui/widget/boxer/style.css","chromePath":"/core-ui/widget/boxer/chrome"}}]`),
		htmlRoute("/core-ui/widget/boxer/chrome", `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="boxer"><form id="f" method="post" action="/act"><button id="b" type="submit" data-cui-confirm="Really?">Go</button></form></div>`),
		cssRoute("/core-ui/widget/boxer/style.css", ""),
		route("/act", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); writeHTML(w, `<span id="done">hit</span>`) }),
	)
	if calls != 1 || hits.Load() != 0 {
		t.Errorf("widget plain form: calls=%d hits=%d, want 1 and 0", calls, hits.Load())
	}
}

func TestPolledRegionWaitsForAnOpenConfirm(t *testing.T) {
	chromedptest.Parallel(t)
	var polls, sent atomic.Int32
	base := newRuntimeSite(t,
		pageRoute("/", `<div id="r" data-cui-poll="5s" data-cui-poll-src="/part"><form method="post" action="/act" data-cui-confirm="Sure?"><button id="b">Go</button></form></div>`+confirmTemplate),
		route("/part", func(w http.ResponseWriter, _ *http.Request) {
			writeHTML(w, fmt.Sprintf(`<p>poll %d</p>`, polls.Add(1)))
		}),
		route("/act", func(w http.ResponseWriter, _ *http.Request) { sent.Add(1); writeHTML(w, `<p id="done">done</p>`) }),
	)
	tab := openTab(t, base+"/")
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]') && window.__gofastr.pollStatus?.ticks > 0`)
	tab.click(`body > dialog [data-cui-confirm-part="accept"]`)
	tab.waitVisible("#done")
	if polls.Load() == 0 || sent.Load() != 1 {
		t.Errorf("polls=%d submits=%d, want >=1 and 1", polls.Load(), sent.Load())
	}
}

func TestConfirmWaitingOnSheetStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	tpl := strings.Replace(confirmTemplate, `<dialog>`, `<dialog data-cui-comp="confirm-probe">`, 1)
	for _, c := range confirmCarriers {
		t.Run(c.name, func(t *testing.T) {
			srv := commitSite(t, c.form+tpl, true, false)
			tab := openTab(t, srv.URL+"/a", chromedptest.Timeout(60*time.Second))
			tab.waitVisible("#save")
			tab.eval(holdSaves(okAnswer) + `; ` + holdConfirmSheet)
			tab.do(setEmail("on-a"))
			tab.click("#" + c.click)
			tab.waitJS(`window.__sheets.length > 0`, chromedp.WithPollingTimeout(10*time.Second))
			tab.click("#to-b")
			tab.do(waitOnB)
			tab.eval(`document.getElementById('to-b').focus(); window.__focused = document.activeElement; window.__loadSheets()`)
			time.Sleep(400 * time.Millisecond)
			shown := tab.evalBool(`!!document.querySelector('body > dialog')`)
			kept := tab.evalBool(`document.activeElement === window.__focused`)
			tab.eval(acceptConfirm)
			time.Sleep(300 * time.Millisecond)
			if shown || !kept || tab.evalStr(`JSON.stringify(window.__bodies)`) != `[]` {
				t.Errorf("/a question leaked onto /b: shown=%v kept=%v bodies=%s", shown, kept, tab.evalStr(`JSON.stringify(window.__bodies)`))
			}
		})
	}
}

func TestStaleConfirmLetsNextPageAsk(t *testing.T) {
	chromedptest.Parallel(t)
	tpl := strings.Replace(confirmTemplate, `<dialog>`, `<dialog data-cui-comp="confirm-probe">`, 1)
	for _, c := range confirmCarriers {
		t.Run(c.name, func(t *testing.T) {
			srv := commitSite(t, c.form+tpl, true, false)
			tab := openTab(t, srv.URL+"/a", chromedptest.Timeout(60*time.Second))
			tab.waitVisible("#save")
			tab.eval(holdSaves(okAnswer) + `; ` + holdConfirmSheet)
			tab.click("#" + c.click)
			tab.waitJS(`window.__sheets.length > 0`, chromedp.WithPollingTimeout(10*time.Second))
			tab.click("#to-b")
			tab.do(waitOnB)
			tab.eval(`window.__sheets[0].remove(); window.__gofastr.loadComponentCSS = () => {}`)
			tab.do(setEmail("on-b"))
			tab.click("#" + c.click)
			time.Sleep(300 * time.Millisecond)
			shown := tab.evalBool(`!!document.querySelector('body > dialog')?.open`)
			tab.eval(acceptConfirm)
			time.Sleep(300 * time.Millisecond)
			if !shown || tab.evalInt(`window.__bodies.length`) != 1 {
				t.Errorf("/b question blocked: shown=%v saves=%d", shown, tab.evalInt(`window.__bodies.length`))
			}
		})
	}
}

func confirmPage(t *testing.T, catalog, attrs string, sheets map[string]time.Duration, act http.HandlerFunc) string {
	t.Helper()
	routes := []siteRoute{
		route("/act", act),
		htmlRoute("/", htmlDoc(
			`<script>window.__gofastr_catalog=`+catalog+`;</script>`,
			`<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="Sure?">Go</button>`+
				`<template data-cui-confirm-dialog><dialog `+attrs+`><p data-cui-confirm-part="message"></p><button type="button" data-cui-confirm-part="cancel">Cancel</button><button type="button" data-cui-confirm-part="accept">Confirm</button></dialog></template>`,
		)),
	}
	for name, delay := range sheets {
		n, d := name, delay
		routes = append(routes, route("/css/"+n+".css", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(d)
			writeCSS(w, fmt.Sprintf(`dialog[data-probe="%s"]{outline:9px solid rgb(1, 2, 3)}`, n))
		}))
	}
	return newRuntimeSite(t, routes...)
}

func TestConfirmDialogOpensStyled(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t,
		htmlRoute("/", htmlDoc(
			`<script>window.__gofastr_catalog={"confirm-probe":{stylePath:"/css/confirm-probe.css"}};</script>`,
			`<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="Sure?">Go</button><template data-cui-confirm-dialog><dialog data-cui-comp="confirm-probe"><p data-cui-confirm-part="message"></p><button type="button" data-cui-confirm-part="cancel">Cancel</button><button type="button" data-cui-confirm-part="accept">Confirm</button></dialog></template>`,
		)),
		route("/css/confirm-probe.css", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(1500 * time.Millisecond)
			writeCSS(w, `dialog[data-cui-comp="confirm-probe"]{outline:7px solid rgb(1, 2, 3)}`)
		}),
		route("/act", okJSON),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(atOpenJS + confirmStubJS(true))
	tab.click("#b")
	tab.waitJS(`window.__atOpen !== null`)
	if got := tab.evalStr(`window.__atOpen`); got != "7px" {
		t.Fatalf("confirm opened with outline %q before sheet loaded, want 7px", got)
	}
}

func TestConfirmLoadsRootScopeSheet(t *testing.T) {
	chromedptest.Parallel(t)
	base := confirmPage(t, `{"confirm-scope":{stylePath:"/css/confirm-scope.css"}}`,
		`data-cui-scope="confirm-scope" data-probe="confirm-scope"`,
		map[string]time.Duration{"confirm-scope": 800 * time.Millisecond}, okJSON)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.eval(atOpenJS)
	tab.click("#b")
	tab.waitJS(`window.__atOpen !== null`)
	if got := tab.evalStr(`window.__atOpen`); got != "9px" {
		t.Fatalf("dialog outline = %q, want 9px", got)
	}
}

func TestConfirmAsksOneAtATime(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := confirmPage(t, `{"confirm-probe":{stylePath:"/css/confirm-probe.css"}}`,
		`data-cui-comp="confirm-probe" data-probe="confirm-probe"`,
		map[string]time.Duration{"confirm-probe": 800 * time.Millisecond},
		func(w http.ResponseWriter, r *http.Request) { hits.Add(1); okJSON(w, r) })
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.click("#b")
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	time.Sleep(300 * time.Millisecond)
	dialogs := tab.evalInt(`document.querySelectorAll('body > dialog').length`)
	marked := tab.evalBool(`document.getElementById('b').hasAttribute('data-cui-confirming')`)
	tab.click(`body > dialog [data-cui-confirm-part="accept"]`)
	time.Sleep(500 * time.Millisecond)
	if dialogs != 1 || !marked || hits.Load() != 1 {
		t.Errorf("one-at-a-time failed: dialogs=%d marked=%v hits=%d", dialogs, marked, hits.Load())
	}
}

func TestConfirmIgnoresUnrelatedPrewarm(t *testing.T) {
	chromedptest.Parallel(t)
	base := confirmPage(t, `{"confirm-probe":{stylePath:"/css/confirm-probe.css"},"slow-prewarm":{stylePath:"/css/slow-prewarm.css",loadMode:"prewarm"}}`,
		`data-cui-comp="confirm-probe" data-probe="confirm-probe"`,
		map[string]time.Duration{"confirm-probe": 0, "slow-prewarm": 2500 * time.Millisecond}, okJSON)
	tab := openTab(t, base+"/")
	tab.waitVisible("#b")
	tab.waitJS(`!!document.querySelector('link[data-cui-style="slow-prewarm"]')`)
	tab.eval(atOpenJS + `;window.__clickAt = performance.now();`)
	tab.click("#b")
	tab.waitJS(`window.__atOpen !== null`)
	if waited := tab.evalFloat(`window.__openAt - window.__clickAt`); waited > 1500 {
		t.Fatalf("dialog waited %.0f ms behind unrelated prewarm", waited)
	}
}

func TestConfirmRemovedDialogFreesNextAsk(t *testing.T) {
	chromedptest.Parallel(t)
	base := confirmPage(t, `{"confirm-probe":{stylePath:"/css/confirm-probe.css"}}`,
		`data-cui-comp="confirm-probe" data-probe="confirm-probe"`,
		map[string]time.Duration{"confirm-probe": 0}, okJSON)
	tab := openTab(t, base+"/")
	tab.waitJS(`!!(window.__gofastr && window.__gofastr.loadComponentCSS)`)
	tab.click("#b")
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
	tab.eval(`document.querySelector('body > dialog').remove()`)
	tab.eval(`window.__gofastr.askWords({message: 'again'}); null`)
	tab.waitJS(`!!document.querySelector('body > dialog[open]')`)
}

func TestConfirmTeardownRunsInTheClosingTask(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t, pageRoute("/", `<button id="b">b</button>`+confirmTemplate))
	tab := openTab(t, "")
	for _, c := range []struct {
		name, close string
		answer      any
	}{
		{"close()", `d.close()`, false},
		{"accept", `d.querySelector('[data-cui-confirm-part="accept"]').click()`, true},
		{"cancel", `d.querySelector('[data-cui-confirm-part="cancel"]').click()`, false},
		{"requestClose", `d.requestClose ? d.requestClose() : d.close()`, false},
	} {
		tab.navigate(base + "/")
		tab.waitVisible("#b")
		var got map[string]any
		tab.do(chromedptest.EvalInto(`(async () => {
			const G = window.__gofastr; await G.loadModule('confirm');
			let answer = 'pending'; G.askWords({message: 'Sure?'}).then((v) => { answer = v; });
			while (!document.querySelector('body > dialog[open]')) await new Promise((r) => setTimeout(r, 10));
			const d = document.querySelector('body > dialog'); `+c.close+`;
			for (let i = 0; i < 5; i++) await Promise.resolve();
			return {open: d.open, attached: d.isConnected, answer};
		})()`, &got, chromedp.EvalAwaitPromise))
		if got["open"] != false || got["attached"] != false || got["answer"] != c.answer {
			t.Errorf("%s: closed confirm %v; want removed and answered %v", c.name, got, c.answer)
		}
	}
}

// handleRuntimeModules exposes the same split-module route production uses.
// Browser tests that render marker attributes must call it; serving only
// runtime.js would turn a demand-loaded interaction into a false no-op.
func handleRuntimeModules(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
}

func mountCoreJS(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
}

func mountRuntimeJS(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	mountCoreJS(t, mux)
	handleRuntimeModules(t, mux)
}

func mountStaticJS(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	js, err := StaticJS()
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/__gofastr/runtime-static.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
}

type siteRoute struct {
	pattern string
	h       http.HandlerFunc
}

func route(pattern string, h http.HandlerFunc) siteRoute { return siteRoute{pattern, h} }

func htmlRoute(pattern, doc string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeHTML(w, doc) })
}

func pageRoute(pattern, body string) siteRoute { return htmlRoute(pattern, htmlPage(body)) }

func jsonRoute(pattern, body string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, body) })
}

func cssRoute(pattern, css string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeCSS(w, css) })
}

func jsRoute(pattern, js string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeJS(w, js) })
}

// newRuntimeSite mounts /__gofastr/runtime.js and all demand modules on an
// httptest.Server unless overridden by routes, cleans up with t.Cleanup, and returns the base URL.
func newRuntimeSite(t *testing.T, routes ...siteRoute) string {
	t.Helper()
	return newTestServer(t, func(mux *http.ServeMux) {
		over := make(map[string]bool, len(routes))
		for _, r := range routes {
			over[r.pattern] = true
			mux.HandleFunc(r.pattern, r.h)
		}
		if !over["/__gofastr/runtime.js"] {
			js, err := RuntimeJS()
			if err != nil {
				t.Fatal(err)
			}
			mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) { writeJS(w, js) })
		}
		if !over["/__gofastr/runtime/"] {
			handleRuntimeModules(t, mux)
		}
	})
}

func newTestServer(t *testing.T, setup func(*http.ServeMux)) string {
	t.Helper()
	mux := http.NewServeMux()
	if setup != nil {
		setup(mux)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func newRuntimeServer(t *testing.T, setup func(*http.ServeMux)) string {
	t.Helper()
	return newTestServer(t, func(mux *http.ServeMux) {
		mountRuntimeJS(t, mux)
		if setup != nil {
			setup(mux)
		}
	})
}

func newStaticServer(t *testing.T, setup func(*http.ServeMux)) string {
	t.Helper()
	mux := http.NewServeMux()
	mountStaticJS(t, mux)
	if setup != nil {
		setup(mux)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func htmlDoc(head, body string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">` + head +
		`</head><body>` + body + `<script src="/__gofastr/runtime.js"></script></body></html>`
}

func htmlPage(body string) string { return htmlDoc("", body) }

func staticDoc(head, body string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">` + head +
		`</head><body>` + body + `<script src="/__gofastr/runtime-static.js"></script></body></html>`
}

// partialPage serves a full document on initial requests and the bare mainHTML
// fragment with X-Gofastr-Title (plus optional k, v header pairs) on X-Gofastr-Partial: 1.
func partialPage(title, mainHTML string, headerPairs ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Partial") == "1" {
			if title != "" {
				w.Header().Set("X-Gofastr-Title", title)
			}
			for i := 0; i+1 < len(headerPairs); i += 2 {
				w.Header().Set(headerPairs[i], headerPairs[i+1])
			}
			writeHTML(w, mainHTML)
			return
		}
		writeHTML(w, htmlDoc("<title>"+title+"</title>", `<main id="main" role="main" tabindex="-1">`+mainHTML+`</main>`))
	}
}

func writeHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, body)
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, body)
}

func writeJS(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/javascript")
	_, _ = w.Write([]byte(body))
}

func writeCSS(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	fmt.Fprint(w, body)
}

type e2eTab struct {
	t   *testing.T
	ctx context.Context
}

func openTab(t *testing.T, url string, opts ...chromedptest.Option) *e2eTab {
	t.Helper()
	tab := &e2eTab{t: t, ctx: chromedptest.Context(t, append(opts, chromedptest.Reusable())...)}
	if url != "" {
		tab.navigate(url)
	}
	return tab
}

func wrapTab(t *testing.T, ctx context.Context) *e2eTab {
	t.Helper()
	return &e2eTab{t: t, ctx: ctx}
}

func (tab *e2eTab) do(actions ...chromedp.Action[chromedp.Void]) {
	tab.t.Helper()
	chromedptest.MustDo(tab.t, tab.ctx, actions...)
}

func (tab *e2eTab) navigate(url string) {
	tab.t.Helper()
	tab.do(chromedp.Navigate(url))
}

func (tab *e2eTab) eval(js string) {
	tab.t.Helper()
	tab.do(chromedp.Evaluate[chromedp.Void](js))
}

func (tab *e2eTab) evalStr(js string) string {
	tab.t.Helper()
	var out string
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalBool(js string) bool {
	tab.t.Helper()
	var out bool
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalInt(js string) int {
	tab.t.Helper()
	var out int
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalFloat(js string) float64 {
	tab.t.Helper()
	var out float64
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) mouse(typ input.DispatchMouseEventType, x, y float64) {
	tab.t.Helper()
	tab.do(chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: typ, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1,
	}))
}

func (tab *e2eTab) evalJSON(js string, dst any) {
	tab.t.Helper()
	var raw string
	tab.do(chromedptest.EvalInto("JSON.stringify("+js+")", &raw))
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		tab.t.Fatalf("evalJSON %q: %v (raw=%s)", js, err, raw)
	}
}

func (tab *e2eTab) waitJS(js string, opts ...chromedp.PollOption) {
	tab.t.Helper()
	var ok bool
	tab.do(chromedptest.PollInto("Boolean("+js+")", &ok, opts...))
}

func (tab *e2eTab) waitReady(sel string) {
	tab.t.Helper()
	tab.do(chromedp.WaitReady(chromedp.CSS(sel)))
}

func (tab *e2eTab) waitVisible(sel string) {
	tab.t.Helper()
	tab.do(chromedp.WaitVisible(chromedp.CSS(sel)))
}

func (tab *e2eTab) click(sel string) {
	tab.t.Helper()
	tab.do(chromedp.Click(chromedp.CSS(sel)))
}

func (tab *e2eTab) text(sel string) string {
	tab.t.Helper()
	var out string
	tab.do(chromedptest.Into(&out, chromedp.Text(chromedp.CSS(sel))))
	return out
}

func (tab *e2eTab) attr(sel, name string) string {
	tab.t.Helper()
	var out string
	tab.do(chromedptest.AttrInto(&out, chromedp.AttributeValue(chromedp.CSS(sel), name)))
	return out
}

func TestEmbedContentPaintsStyled(t *testing.T) {
	chromedptest.Parallel(t)
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]http.HandlerFunc{
		"/e.js": func(w http.ResponseWriter, _ *http.Request) { writeJS(w, embedJS) },
		"/emb.css": func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(500 * time.Millisecond)
			writeCSS(w, `#probe{display:block;width:7px}`)
		},
		"/x": raJSON(`{}`),
		"/c": raHTML(`<div data-cui-comp="emb" id="probe">content</div>`),
		"/frame": raHTML(`<!doctype html><html><head>` +
			`<meta name="gofastr-embed" content='{"surface":"s","exchange":"/x","content":"/c"}'>` +
			`<script>window.__gofastr_catalog={"emb":{"stylePath":"/emb.css","version":"1"}};</script></head>` +
			`<body><div id="gofastr-embed-root" data-cui-embed-state="loading"></div>` +
			`<script>new MutationObserver(() => { const p = document.getElementById('probe');` +
			` if (p && window.__probeW === undefined) window.__probeW = p.getBoundingClientRect().width; })` +
			`.observe(document.body, { childList: true, subtree: true });</script>` +
			`<script src="/e.js"></script></body></html>`),
	}
	s := newRASite(t, raFullJS(t), `<!doctype html><html><body><iframe id="fr" src="/frame" style="width:600px"></iframe></body></html>`, routes)
	tab := openTab(t, "", chromedptest.Timeout(60*time.Second))
	tab.do(
		embedTokenGiven(s.srv.URL),
		chromedp.Poll[chromedp.Void](`document.getElementById('fr').contentWindow.__probeW !== undefined`, chromedp.WithPollingTimeout(20*time.Second)),
	)
	if w := tab.evalFloat(`document.getElementById('fr').contentWindow.__probeW`); w != 7 {
		t.Errorf("embedded component was %vpx wide on DOM entry, want 7", w)
	}
}

func TestEmbedLoaderDestroyStopsWatchdog(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser test")
	}
	base := newRuntimeSite(t,
		jsRoute("/loader.js", MustEmbedLoaderJS()),
		htmlRoute("/{$}", `<!doctype html><html><head><title>host</title></head><body>
<div id="kept"></div><div id="gone"></div>
<script>window.__errors = []; const realST = window.setTimeout; window.setTimeout = (fn, ms, ...r) => realST(fn, ms === 20000 ? 100 : ms, ...r);</script>
<script src="/loader.js" data-target="#none"></script></body></html>`),
	)
	tab := openTab(t, base+"/")
	tab.waitJS(`!!window.GoFastrEmbed`)
	tab.eval(`(() => {
		const mount = (name) => GoFastrEmbed.mount({
			origin: location.origin, surface: name, token: 't', target: '#' + name,
			onError: (d) => window.__errors.push(name + ':' + d.code),
		});
		mount('kept'); mount('gone').destroy();
	})()`)
	tab.waitJS(`window.__errors.includes('kept:no-ready')`)
	time.Sleep(300 * time.Millisecond)
	var errs []string
	tab.evalJSON(`window.__errors`, &errs)
	for _, e := range errs {
		if strings.HasPrefix(e, "gone:") {
			t.Fatalf("destroyed embed reported %q; errors = %v", e, errs)
		}
	}
}

func TestSPAFormBackToItsPageKeepsTheReadersPlace(t *testing.T) {
	chromedptest.Parallel(t)
	for name, c := range map[string]struct {
		back string
		want float64
	}{
		"same page, new query": {"/?notice=saved", 1500},
		"same address":         {"/", 1500},
		"another page":         {"/other", 0},
	} {
		t.Run(name, func(t *testing.T) {
			url := plainFormPage(t, "", `<div style="height:1700px"></div>
<form id="f" action="/submit" method="POST" data-cui-spa><button id="go" type="submit">Save</button></form>
<div style="height:3000px"></div>`,
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, c.back, http.StatusSeeOther) }), nil)
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(url+"/"),
				chromedp.Poll[chromedp.Void](`typeof __gofastr.loadModule === 'function'`),
				chromedp.Evaluate[chromedp.Void](`window.__first = true; window.scrollTo(0, 1500); document.getElementById('go').click()`))
			back := false
			for end := time.Now().Add(8 * time.Second); !back && time.Now().Before(end); {
				back = chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`!window.__first && document.readyState === 'complete' && location.pathname + location.search === '`+c.back+`'`, chromedp.WithPollingTimeout(time.Second))) == nil
			}
			if !back {
				t.Fatal("the save did not land")
			}
			var y float64
			chromedptest.MustDo(t, ctx, chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &y))
			if y != c.want {
				t.Errorf("after the save the page is at %v, want %v", y, c.want)
			}
		})
	}
}
