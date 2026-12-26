package runtime

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestColdQueuedSavesKeepLaterEdits: submitting two different values while
// rpc.js is still downloading and then typing an unsubmitted third edit sends
// both confirmed saves while keeping the third edit dirty and unreset.
func TestColdQueuedSavesKeepLaterEdits(t *testing.T) {
	chromedptest.Parallel(t)
	// Start without data-cui-rpc so the boot scanner keeps rpc.js cold, then
	// attach the RPC attributes after installing holdRPCModule.
	form := strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-rpc-method="POST" data-cui-rpc-reset data-cui-rpc-navigate="/b"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies, val, results, did string
	const listenRes = `window.__res = []; const f = document.getElementById('f'); f.setAttribute('data-cui-rpc', '/rpc/refuse'); f.addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)+`; `+spyEffects+`; `+listenRes),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		setEmail("unsent"),
		chromedp.Evaluate[chromedp.Void](`window.__releaseRpc()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[1]()`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
		chromedptest.EvalInto(`document.getElementById('email').value`, &val),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if bodies != `["{\"email\":\"one\"}","{\"email\":\"two\"}"]` || val != "unsent" || results != `[]` || did != `[]` {
		t.Errorf("cold queued saves: bodies=%s val=%q res=%s nav=%s; want [one,two], \"unsent\", [], []", bodies, val, results, did)
	}
}

// TestNamedTagNameControlDeduplicatesPlainPOST: a plain SPA form holding an
// <input name="tagName"> still deduplicates double-clicks and emits formresult.
func TestNamedTagNameControlDeduplicatesPlainPOST(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("plain"), `<div data-hui-field="">`,
		`<input type="hidden" name="tagName" value="shadow"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var results string
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+listenRes),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click(); document.getElementById('save').click();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`window.__held.length`, &hits),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(250*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hits != 1 || results != `[true]` {
		t.Errorf("tagName shadowed plain POST: hits=%d res=%s; want 1, [true]", hits, results)
	}
}

// TestPlainFormWithRPCSignalAttrDoesNotCorruptCtls: a plain SPA form carrying
// data-cui-rpc-signal must not store false in _ctls or write failures to that
// signal when an overlapping RPC button targets the same signal name.
func TestPlainFormWithRPCSignalAttrDoesNotCorruptCtls(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-spa data-cui-rpc-signal="shared"`, 1) +
		`<button type="button" id="ping" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-signal="shared">Ping</button>` +
		`<span id="out" data-cui-signal="shared">initial</span>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var out string
	var errs int
	const setup = `window.__unhandled = 0; window.addEventListener('unhandledrejection', () => window.__unhandled++);`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`ping`)),
		chromedp.Evaluate[chromedp.Void](setup+`; `+holdSaves(okAnswer)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('ping').click();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0](); window.__held[1]();`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('out').textContent`, &out),
		chromedptest.EvalInto(`window.__unhandled`, &errs),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if errs != 0 || out != `ok` {
		t.Errorf("plain form + rpc signal: unhandled=%d out=%q; want 0, \"ok\"", errs, out)
	}
}

// TestSiblingDebouncedInputsStayIndependent: typing in two sibling debounced
// inputs inside the same form within their debounce window sends both RPCs.
func TestSiblingDebouncedInputsStayIndependent(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="city" name="city" data-cui-rpc="/rpc/city" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="50">`+
			`<input id="country" name="country" data-cui-rpc="/rpc/country" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="50">`+
			`<div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var urls string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__urls = [];
		window.__gofastr_transport = (u, init) => {
			const s = String((u && u.url) || u);
			if (!s.includes('/rpc/')) return base(u, init);
			window.__urls.push(s);
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`city`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Evaluate[chromedp.Void](`
			const c1 = document.getElementById('city'), c2 = document.getElementById('country');
			c1.value = 'Austin'; c1.dispatchEvent(new Event('input', { bubbles: true }));
			c2.value = 'US'; c2.dispatchEvent(new Event('input', { bubbles: true }));
		`),
		chromedp.Poll[chromedp.Void](`window.__urls.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`JSON.stringify(window.__urls.slice().sort())`, &urls),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if urls != `["/rpc/city","/rpc/country"]` {
		t.Errorf("sibling debounced inputs = %s, want [\"/rpc/city\",\"/rpc/country\"]", urls)
	}
}

// TestQueuedPOSTKeepsConfirmedMethodAndAction: mutating form.method to GET and
// form.action to /changed after queueing a second plain POST must still send
// the queued POST to its confirmed endpoint instead of navigating via GET.
func TestQueuedPOSTKeepsConfirmedMethodAndAction(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sent, did string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__sent = []; window.__held = [];
		window.__gofastr_transport = (u, init) => {
			const s = String((u && u.url) || u);
			if (!s.includes('/rpc/') && !s.includes('/changed')) return base(u, init);
			window.__sent.push((init?.method || 'GET') + ' ' + s + ' ' + String(init?.body || ''));
			return new Promise((res) => window.__held.push(() => res(` + okAnswer + `)));
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup+`; `+spyEffects),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Evaluate[chromedp.Void](`
			document.getElementById('save').click();
			const f = document.getElementById('f');
			f.setAttribute('method', 'GET');
			f.setAttribute('action', '/changed');
			window.__held[0]();
		`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[1]()`),
		chromedp.Sleep(250*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__sent)`, &sent),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if sent != `["POST /rpc/refuse email=one","POST /rpc/refuse email=two"]` || did != `[]` {
		t.Errorf("queued POST snapshot: sent=%s nav=%s; want two POST /rpc/refuse and no nav", sent, did)
	}
}

// TestFailedColdLoadSkipsReplayWhenEdited: submitting a plain SPA form while
// rpc.js is held, typing an unsubmitted edit, and then failing module loading
// skips native replay, emits formresult(false), and surfaces failure feedback.
func TestFailedColdLoadSkipsReplayWhenEdited(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var replays, results, toastText string
	const spy = `
		window.__replays = [];
		window.__res = [];
		HTMLFormElement.prototype.requestSubmit = function () { window.__replays.push(new FormData(this).get('email')); };
		document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
	`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spy),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("unsent"),
		chromedp.Evaluate[chromedp.Void](`window.__failScript()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__replays)`, &replays),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
		chromedptest.EvalInto(`document.querySelector('[data-cui-toast-fallback],[data-hui-toast]')?.textContent || ''`, &toastText),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if replays != `[]` || results != `[false]` || !strings.Contains(toastText, "Could not complete that submission.") {
		t.Errorf("failed cold load with edit: replays=%s res=%s toast=%q; want [], [false], submit_failed toast", replays, results, toastText)
	}
}

// TestPlainTransportAbortSurfacesFailure: a plain SPA form whose host
// transport rejects with AbortError emits formresult(false) and a toast.
func TestPlainTransportAbortSurfacesFailure(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results, toasts string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__res = []; window.__toasts = [];
		document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
		window.__gofastr.toast = (cfg) => { window.__toasts.push((cfg?.title || '') + ' ' + (cfg?.body || '') + ' ' + cfg?.ttl + ' ' + cfg?.lost); return {}; };
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			return Promise.reject(new DOMException('timed out', 'AbortError'));
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
		chromedptest.EvalInto(`JSON.stringify(window.__toasts)`, &toasts),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if results != `[false]` || !strings.Contains(toasts, "Could not complete that submission.") {
		t.Errorf("plain AbortError: res=%s toasts=%s; want [false] and submit_failed toast", results, toasts)
	}
	// It may have gone through, so the reader is told to look, and the words stay.
	if !strings.Contains(toasts, "whether it went through") || !strings.Contains(toasts, ` 6000 true"`) {
		t.Errorf("a submit with no answer toasts %s; want submit_lost and lost", toasts)
	}
}

// TestPlainRedirectPreservesInFlightEdits: editing a plain SPA form while its
// submit is in flight prevents a same-origin redirect answer from navigating
// away and discarding the unsubmitted edit.
func TestPlainRedirectPreservesInFlightEdits(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, val, results string
	const redirAnswer = `Object.defineProperties(new Response('', { status: 200 }), { redirected: { value: true }, url: { value: location.origin + '/b' } })`
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(redirAnswer)+`; `+listenRes),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("unsent"),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('email').value`, &val),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if path != "/a" || val != "unsent" || results != `[]` {
		t.Errorf("plain redirect with edits: path=%q val=%q res=%s; want /a, \"unsent\", []", path, val, results)
	}
}

// TestDisabledFileInputKeepsMultipartEncoding: an RPC form carrying a disabled
// <input type="file"> still encodes its POST as multipart FormData, not JSON.
func TestDisabledFileInputKeepsMultipartEncoding(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="photo" type="file" name="photo" disabled><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var isFD bool
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__isFD = null;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__isFD = init?.body instanceof FormData;
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__isFD !== null`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__isFD`, &isFD),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !isFD {
		t.Error("disabled file input encoded RPC POST as non-FormData; want multipart FormData")
	}
}

func TestSignalInsertingButtonInputDoesNotCountAsEdit(t *testing.T) {
	chromedptest.Parallel(t)
	assertSignalNonEditableDoesNotCountAsEdit(t, `<input type="button" value="Done">`)
}

// TestColdUnnamedEditStaysDirty: editing an unnamed input while rpc.js is
// downloading withholds formresult(true) and preserves the unnamed value.
func TestColdUnnamedEditStaysDirty(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(
		strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-rpc-method="POST" data-cui-rpc-reset data-cui-rpc-navigate="/b"`, 1),
		`<div data-hui-field="">`, `<input id="note" value="before"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var noteVal, results, did string
	const listenRes = `window.__res = []; const f = document.getElementById('f'); f.setAttribute('data-cui-rpc', '/rpc/refuse'); f.addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)+`; `+spyEffects+`; `+listenRes),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'after'; window.__releaseRpc();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('note').value`, &noteVal),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if noteVal != "after" || results != `[]` || did != `[]` {
		t.Errorf("cold unnamed edit: note=%q res=%s nav=%s; want \"after\", [], []", noteVal, results, did)
	}
}

// TestWidgetFormTagNameControlClickDoesNotSubmit: clicking inside an input
// named "tagName" inside a mounted widget RPC form must not trigger RPC submit,
// bypass confirmation, reset the form, or emit formresult(true).
func TestWidgetFormTagNameControlClickDoesNotSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div id="w" data-cui-widget="w"><form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-reset>` +
		`<input id="tn" name="tagName" value="orig">` +
		`<button id="save" type="submit" data-cui-confirm="Confirm?">Save</button></form></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var val, results string
	const setup = `(() => {
		window.__hits = 0; window.__res = [];
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__hits++;
			return Promise.resolve(` + okAnswer + `);
		};
		document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
		window.__gofastr.loadModule('widgets').then(() => {
			window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
			window.__mounted = true;
		});
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`tn`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Poll[chromedp.Void](`window.__mounted === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`const tn = document.getElementById('tn'); tn.value = 'edited'; tn.click();`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`window.__hits`, &hits),
		chromedptest.EvalInto(`document.getElementById('tn').value`, &val),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hits != 0 || val != "edited" || results != `[]` {
		t.Errorf("widget tagName input click: hits=%d val=%q res=%s; want 0, \"edited\", []", hits, val, results)
	}
}

// TestImplicitPOSTMethodSurvivesMutationDuringColdLoad: omitting
// data-cui-rpc-method snapshots implicit POST at submit time so mutating
// data-cui-rpc-method="GET" during cold load still sends POST.
func TestImplicitPOSTMethodSurvivesMutationDuringColdLoad(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("plain"), `data-cui-spa`, ``, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var method string
	const setup = `(() => {
		window.__method = '';
		const f = document.getElementById('f');
		f.setAttribute('data-cui-rpc', '/rpc/refuse');
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__method = init?.method || '';
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+setup),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').setAttribute('data-cui-rpc-method', 'GET'); window.__releaseRpc();`),
		chromedp.Poll[chromedp.Void](`window.__method !== ''`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__method`, &method),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if method != "POST" {
		t.Errorf("implicit POST mutated to %q during cold load; want POST", method)
	}
}

// TestFailedColdLoadSkipsReplayWhenSubmitterValueChanges: mutating a
// submitter's value or disabling a submitted field while rpc.js fails to load
// prevents native fallback from replaying a different operation.
func TestFailedColdLoadSkipsReplayWhenSubmitterValueChanges(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name   string
		mutate string
	}{
		{name: "submitter_value", mutate: `document.getElementById('save').value = 'publish';`},
		{name: "field_disabled", mutate: `document.getElementById('email').disabled = true;`},
		{name: "unnamed_edit", mutate: `const n = document.getElementById('note'); n.value = 'draft'; n.dispatchEvent(new Event('input', { bubbles: true }));`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := strings.Replace(commitForm("plain"),
				`<button type="submit" id="save">Save</button>`,
				`<input id="note" type="text" value=""><button type="submit" id="save" name="intent" value="draft">Save</button>`, 1)
			srv := commitSite(t, form, true, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var replays, results, toastText string
			const spy = `
				window.__replays = [];
				window.__res = [];
				HTMLFormElement.prototype.requestSubmit = function (sub) { window.__replays.push(new FormData(this, sub).get('intent')); };
				document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
			`
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`save`)),
				chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spy),
				setEmail("one"),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
				chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate[chromedp.Void](tc.mutate+` window.__failScript();`),
				chromedp.Sleep(400*time.Millisecond),
				chromedptest.EvalInto(`JSON.stringify(window.__replays)`, &replays),
				chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
				chromedptest.EvalInto(`document.querySelector('[data-cui-toast-fallback],[data-hui-toast]')?.textContent || ''`, &toastText),
			); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if replays != `[]` || results != `[false]` || !strings.Contains(toastText, "Could not complete that submission.") {
				t.Errorf("%s: replays=%s res=%s toast=%q; want [], [false], submit_failed toast", tc.name, replays, results, toastText)
			}
		})
	}
}

// TestControlNamedClosestDoesNotBreakFormSubmitInterception: a control named
// "closest" must not break submit interception on either the document bridge or
// a mounted widget form.
func TestControlNamedClosestDoesNotBreakFormSubmitInterception(t *testing.T) {
	chromedptest.Parallel(t)
	for _, inWidget := range []bool{false, true} {
		name := "document"
		form := `<form id="f" action="/b" method="post" data-cui-rpc="/rpc/refuse">` +
			`<input id="cl" name="closest" value="v"><button id="save" type="submit">Save</button></form>`
		if inWidget {
			name = "widget"
			form = `<div id="w" data-cui-widget="w">` + form + `</div>`
		}
		t.Run(name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			var hits int
			var path string
			setup := `(() => {
				window.__hits = 0; window.__ready = false;
				const base = window.__gofastr_transport;
				window.__gofastr_transport = (u, init) => {
					if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
					window.__hits++;
					return Promise.resolve(` + okAnswer + `);
				};`
			if inWidget {
				setup += `window.__gofastr.loadModule('widgets').then(() => {
					window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
					window.__ready = true;
				});`
			} else {
				setup += `window.__ready = true;`
			}
			setup += `})()`
			runReadySaveClick(t, srv.URL, setup, `window.__hits === 1`,
				chromedptest.EvalInto(`window.__hits`, &hits),
				chromedptest.EvalInto(`location.pathname`, &path),
			)
			if hits != 1 || path != "/a" {
				t.Errorf("%s closest control: hits=%d path=%q; want 1, /a", name, hits, path)
			}
		})
	}
}

func runReadySaveClick(t *testing.T, srvURL, setup, doneExpr string, tail ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](doneExpr, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(250 * time.Millisecond),
	}
	if err := chromedp.Do(ctx, append(actions, tail...)...); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
}

// TestControlNamedOkCannotBypassConfirmation: a control named "_ok" must not
// shadow confirmation state and bypass data-cui-confirm; declining sends 0
// requests, accepting sends 1.
func TestControlNamedOkCannotBypassConfirmation(t *testing.T) {
	chromedptest.Parallel(t)
	for _, inWidget := range []bool{false, true} {
		name := "document"
		form := `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-confirm="Delete item?">` +
			`<input name="_ok" value="1"><button id="save" type="submit">Delete</button></form>`
		if inWidget {
			name = "widget"
			form = `<div id="w" data-cui-widget="w">` + form + `</div>`
		}
		t.Run(name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var declineHits, acceptHits int
			var asked string
			setup := `(() => {
				window.__hits = 0; window.__asked = []; window.__ans = false; window.__ready = false;
				window.confirm = (m) => { window.__asked.push(m); return window.__ans; };
				const base = window.__gofastr_transport;
				window.__gofastr_transport = (u, init) => {
					if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
					window.__hits++;
					return Promise.resolve(` + okAnswer + `);
				};`
			if inWidget {
				setup += `window.__gofastr.loadModule('widgets').then(() => {
					window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
					window.__ready = true;
				});`
			} else {
				setup += `window.__ready = true;`
			}
			setup += `})()`
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`save`)),
				chromedp.Evaluate[chromedp.Void](setup),
				chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
				chromedp.Poll[chromedp.Void](`window.__asked.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(200*time.Millisecond),
				chromedptest.EvalInto(`window.__hits`, &declineHits),
				chromedp.Evaluate[chromedp.Void](`window.__ans = true; document.getElementById('save').click()`),
				chromedp.Poll[chromedp.Void](`window.__hits === 1`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedptest.EvalInto(`window.__hits`, &acceptHits),
				chromedptest.EvalInto(`JSON.stringify(window.__asked)`, &asked),
			); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if declineHits != 0 || acceptHits != 1 || asked != `["Delete item?","Delete item?"]` {
				t.Errorf("%s _ok control: declineHits=%d acceptHits=%d asked=%s; want 0, 1, [\"Delete item?\",\"Delete item?\"]", name, declineHits, acceptHits, asked)
			}
		})
	}
}

// TestControlNamedGetAttributeAllowsConfirmedSubmit: a control named
// "getAttribute" inside a form with data-cui-confirm must not crash confirm.js
// when prompting or submitting.
func TestControlNamedGetAttributeAllowsConfirmedSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div id="w" data-cui-widget="w"><form id="f" data-cui-rpc="/rpc/refuse" data-cui-confirm="Proceed?">` +
		`<input name="getAttribute" value="1"><button id="save" type="submit">Go</button></form></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var asked string
	const setup = `(() => {
		window.__hits = 0; window.__asked = []; window.__ready = false;
		window.confirm = (m) => { window.__asked.push(m); return true; };
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__hits++;
			return Promise.resolve(` + okAnswer + `);
		};
		window.__gofastr.loadModule('widgets').then(() => {
			window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
			window.__ready = true;
		});
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__hits === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__hits`, &hits),
		chromedptest.EvalInto(`JSON.stringify(window.__asked)`, &asked),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hits != 1 || asked != `["Proceed?"]` {
		t.Errorf("getAttribute control confirm: hits=%d asked=%s; want 1, [\"Proceed?\"]", hits, asked)
	}
}

// TestNonElementEventTargetsDoNotThrowInRuntime: dispatching events on document
// or a Text node inside a mounted widget must not throw inside _E.
func TestNonElementEventTargetsDoNotThrowInRuntime(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div id="w" data-cui-widget="w"><span id="txt">hello</span></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var errs string
	const setup = `(() => {
		window.__errs = []; window.__ready = false;
		window.addEventListener('error', (e) => window.__errs.push(String(e.message || e.error)));
		window.addEventListener('unhandledrejection', (e) => window.__errs.push(String(e.reason)));
		window.__gofastr.loadModule('widgets').then(() => {
			window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
			window.__ready = true;
		});
	})()`
	const fire = `(() => {
		document.dispatchEvent(new MouseEvent('click'));
		document.dispatchEvent(new Event('input'));
		document.dispatchEvent(new Event('change'));
		document.dispatchEvent(new Event('submit'));
		document.getElementById('txt').firstChild.dispatchEvent(new MouseEvent('click', { bubbles: true }));
		window.__gofastr._E('closest', null, 'form');
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`txt`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](fire),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__errs)`, &errs),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if errs != `[]` {
		t.Errorf("non-Element event targets threw: %s; want []", errs)
	}
}

// TestActionSubmitFormWithClosestAndAttributesControls: a data-action-submit
// form with controls named "closest" and "attributes" still resolves
// closestAttr/collectParams, cancels native submission, and triggers the action.
func TestActionSubmitFormWithClosestAndAttributesControls(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div data-component="locator"><form id="f" data-action-submit="find" data-param-kind="shop" action="/b" method="post">` +
		`<input name="closest" value="1"><input name="attributes" value="2"><button id="save" type="submit">Find</button></form></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var triggered, path, errs string
	const setup = `(() => {
		window.__triggered = []; window.__errs = [];
		window.addEventListener('error', (e) => window.__errs.push(String(e.message || e.error)));
		const orig = window.__gofastr.trigger;
		window.__gofastr.trigger = (name, action, params) => {
			window.__triggered.push({ name, action, kind: params?.kind, eventType: params?.eventType });
			return orig?.(name, action, params);
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__triggered.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__triggered)`, &triggered),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`JSON.stringify(window.__errs)`, &errs),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if triggered != `[{"name":"locator","action":"find","kind":"shop","eventType":"submit"}]` || path != "/a" || errs != `[]` {
		t.Errorf("data-action-submit closest/attributes: triggered=%s path=%q errs=%s", triggered, path, errs)
	}
}

// TestActionSubmitHonorsConfirmGate: a data-action-submit or html.OnSubmit
// (data-action + data-action-type="submit") form carrying data-cui-confirm must
// ask before triggering in both document and widget contexts — declining never
// triggers, accepting triggers exactly once.
func TestActionSubmitHonorsConfirmGate(t *testing.T) {
	chromedptest.Parallel(t)
	for _, formAttr := range []struct {
		name string
		attr string
	}{
		{name: "action_submit", attr: `data-action-submit="remove"`},
		{name: "on_submit", attr: `data-action="remove" data-action-type="submit"`},
	} {
		for _, tc := range []struct {
			name     string
			inWidget bool
			accept   bool
			want     string
		}{
			{name: "document_decline", inWidget: false, accept: false, want: `["asked"]`},
			{name: "document_accept", inWidget: false, accept: true, want: `["asked","removed"]`},
			{name: "widget_decline", inWidget: true, accept: false, want: `["asked"]`},
			{name: "widget_accept", inWidget: true, accept: true, want: `["asked","removed"]`},
		} {
			t.Run(formAttr.name+"/"+tc.name, func(t *testing.T) {
				runActionSubmitConfirmCase(t, formAttr.attr, tc.inWidget, tc.accept, tc.want)
			})
		}
	}
}

func runActionSubmitConfirmCase(t *testing.T, formAttr string, inWidget, accept bool, want string) {
	t.Helper()
	form := `<div data-component="locator"><form id="f" ` + formAttr + ` data-cui-confirm="Delete item?" action="/b" method="post">` +
		`<input name="closest" value="1"><input name="attributes" value="2"><button id="save" type="submit">Delete</button></form></div>`
	readyJS := `window.__ready = true;`
	if inWidget {
		form = `<div id="w" data-cui-widget="w">` + form + `</div>`
		readyJS = `window.__gofastr.loadModule('widgets').then(() => { window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w')); window.__ready = true; });`
	}
	ans := "false"
	if accept {
		ans = "true"
	}
	setup := `(() => {
		window.__ev = []; window.__ready = false;
		window.confirm = () => { window.__ev.push('asked'); return ` + ans + `; };
		window.__gofastr.trigger = (name, action) => { if (name === 'locator' && action === 'remove') window.__ev.push('removed'); };` +
		readyJS + `})()`
	srv := commitSite(t, form, false, false)
	var events, path string
	runReadySaveClick(t, srv.URL, setup, `window.__ev.includes('asked')`,
		chromedptest.EvalInto(`JSON.stringify(window.__ev)`, &events),
		chromedptest.EvalInto(`location.pathname`, &path),
	)
	if events != want || path != "/a" {
		t.Errorf("events=%s path=%q; want %s, /a", events, path, want)
	}
}

func TestEmbedAllowsActionSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatalf("EmbedJS: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/embed.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(embedJS))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="gofastr-embed" content='{"surface":"s","content":"/c","exchange":"/e"}'></head><body>
<div id="gofastr-embed-root"></div>
<div data-component="locator">
  <form id="f1" data-action="find" data-action-type="submit" action="/nav" method="post"><button id="b1" type="submit">Go1</button></form>
  <form id="f2" data-action-submit="find2" action="/nav" method="post"><button id="b2" type="submit">Go2</button></form>
  <div data-action="outer" data-action-type="submit"><form id="f3" action="/nav" method="post"><button id="b3" type="submit">Go3</button></form></div>
  <form id="f4" data-action-submit="" action="/nav" method="post"><button id="b4" type="submit">Go4</button></form>
  <form id="f5" action="/nav" method="post"><button id="b5" type="submit">Go5</button></form>
</div>
<form id="f6" data-action="orphan" data-action-type="submit" action="/nav" method="post"><button id="b6" type="submit">Go6</button></form>
<script src="/embed.js"></script></body></html>`))
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var fired, path string
	var alerts int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`b1`)),
		chromedp.Evaluate[chromedp.Void](`window.__fired = []; window.__gofastr.trigger = (n, a) => window.__fired.push(n + ':' + a);`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b1').click(); document.getElementById('b2').click(); document.getElementById('b3').click();`),
		chromedptest.EvalInto(`JSON.stringify(window.__fired)`, &fired),
		chromedptest.EvalInto(`document.querySelectorAll('[role="alert"]').length`, &alerts),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if fired != `["locator:find","locator:find2","locator:outer"]` || alerts != 0 {
		t.Errorf("embed action submits: fired=%s alerts=%d; want [\"locator:find\",\"locator:find2\",\"locator:outer\"], 0", fired, alerts)
	}
	for _, id := range []string{"b4", "b5", "b6"} {
		if err := chromedp.Do(ctx,
			chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('[role="alert"]').forEach(n => n.remove()); document.getElementById('`+id+`').click();`),
			chromedp.Sleep(50*time.Millisecond),
			chromedptest.EvalInto(`location.pathname`, &path),
			chromedptest.EvalInto(`document.querySelectorAll('[role="alert"]').length`, &alerts),
		); err != nil {
			t.Fatalf("chromedp blocked %s: %v", id, err)
		}
		if path != "/" || alerts != 1 {
			t.Errorf("embed blocked %s: path=%q alerts=%d; want \"/\", 1", id, path, alerts)
		}
	}
}

func TestNonControlDebounceCarrierCancelledOnFormSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-reset method="post">` +
		`<div id="wrap" data-cui-rpc="/rpc/draft" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="150">` +
		`<input id="email" name="email" value=""></div>` +
		`<button id="save" type="submit">Save</button></form>`
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var urls, val string
	const spyTransport = `(() => {
		window.__urls = [];
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			const s = String((u && u.url) || u);
			if (!s.includes('/rpc/')) return base(u, init);
			window.__urls.push(new URL(s, location.origin).pathname);
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr._csrf === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](spyTransport),
		chromedp.Evaluate[chromedp.Void](`const el = document.getElementById('email'); el.value = 'one'; el.dispatchEvent(new Event('input', { bubbles: true })); document.getElementById('save').click();`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__urls)`, &urls),
		chromedptest.EvalInto(`document.getElementById('email').value`, &val),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if urls != `["/rpc/refuse"]` || val != "" {
		t.Errorf("non-control debounce carrier: urls=%s email=%q; want [\"/rpc/refuse\"], \"\"", urls, val)
	}
}
