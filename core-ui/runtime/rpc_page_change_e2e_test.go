package runtime

// What a form dispatch does after its page changed: a layout form
// outlives the swap to /b, so work it deferred on /a (a queued save, a
// success effect waiting on a module, a body still reading, an error
// clear waiting on formerrors) must not land on /b. The cache still
// learns every write.

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// holdModule makes the page's loadModule hold every load of name until
// window.__releaseModule() runs; a load then goes ahead unless
// window.__skipLoad is set, when the promise settles with nothing
// loaded (a spy stands in for the module).
func holdModule(name string) string {
	return `(() => {
  const G = window.__gofastr, lm = G.loadModule;
  window.__holds = [];
  G.loadModule = function (n) {
    if (n !== ` + strconv.Quote(name) + `) return lm.apply(this, arguments);
    return new Promise((r) => window.__holds.push(() => r(window.__skipLoad ? undefined : lm.call(G, n))));
  };
  window.__releaseModule = () => window.__holds.splice(0).forEach((f) => f());
})()`
}

// spyInvalidate records every screen-cache eviction in __inv.
const spyInvalidate = `(() => {
  const G = window.__gofastr, inv = G.invalidate;
  window.__inv = [];
  G.invalidate = function (...s) { window.__inv.push(s.join(',')); return inv.apply(this, s); };
})()`

// okAnswer is a 200 JSON answer to a held form submit.
const okAnswer = `new Response('"ok"', { status: 200, headers: { 'Content-Type': 'application/json' } })`

// holdSaves makes the page's transport hold each submit of the form
// (to /rpc/refuse) until window.__held[i]() answers it with answer,
// recording each body in __bodies.
func holdSaves(answer string) string {
	return `(() => {
  const base = window.__gofastr_transport;
  window.__bodies = []; window.__held = [];
  window.__gofastr_transport = (input, init) => {
    if (!String((input && input.url) || input).includes('/rpc/refuse')) return base(input, init);
    window.__bodies.push(String(init.body));
    return new Promise((res) => window.__held.push(() => res(` + answer + `)));
  };
})()`
}

func setEmail(v string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`document.getElementById('email').value = ` + strconv.Quote(v))
}

var waitOnB = chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second))

// TestQueuedSaveIsDroppedOnTheNextPage: a changed save queued behind
// the one in flight on /a is /a's. When /a's request answers after the
// reader moved to /b and typed without saving, the queued save is
// dropped: the form is read when a dispatch goes out, so sending it
// posted /b's unsaved edit. The form is free again (not busy, a new
// submit goes out). Before the fix the release sent the queue on /b.
func TestQueuedSaveIsDroppedOnTheNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { queuedSaveDropped(t, kind) })
	}
}

func queuedSaveDropped(t *testing.T, kind string) {
	srv := commitSite(t, commitForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, busy bool
	var bodies, later string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__soft = 1`),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
		chromedptest.EvalInto(`(() => { const f = document.getElementById('f'); return f.hasAttribute('aria-busy') || f.classList.contains('cui-loading'); })()`, &busy),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__bodies.length > 1`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.__bodies[1]`, &later),
	); err != nil {
		t.Fatalf("chromedp: %v (bodies sent: %s)", err, bodies)
	}
	if !soft {
		t.Fatal("fixture: the navigation to /b reloaded the document")
	}
	if strings.Count(bodies, "one") != 1 || strings.Contains(bodies, "unsaved-on-b") || strings.Contains(bodies, "two") {
		t.Errorf("bodies sent after /a's save answered on /b = %s, want only /a's first save", bodies)
	}
	if busy {
		t.Error("the form stayed busy after its queued save was dropped")
	}
	if !strings.Contains(later, "unsaved-on-b") {
		t.Errorf("a save on /b sent %q, want /b's edit", later)
	}
}

// TestSuccessEffectsStayOnTheirPage: a 200 whose success effect waits
// on a module (the toast before data-cui-rpc-navigate, the widgets
// module before data-cui-rpc-open) must not run it after the reader
// moved to /b meanwhile. Before the fix the check was the form's newer
// dispatch only, so the module's arrival navigated away from /b or
// opened /a's widget over it. A standalone button (no form) is held to
// the same page: before its fix the page check needed a form, so the
// button's late success navigated or opened on /b.
func TestSuccessEffectsStayOnTheirPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, attrs, module, spy, read string }{
		{"navigate after the toast", `data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/a"`, "headless-feedback",
			`const G = window.__gofastr, nav = G.navigate; window.__did = []; G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); }`, `JSON.stringify(window.__did)`},
		{"open a widget", `data-cui-rpc-open="details"`, "widgets",
			`window.__did = []; window.__gofastr.openWidget = (n) => { window.__did.push(n); }`, `JSON.stringify(window.__did)`},
	} {
		for _, carrier := range []string{"form", "button"} {
			t.Run(tc.name+" "+carrier, func(t *testing.T) { successEffectStays(t, carrier, tc.attrs, tc.module, tc.spy, tc.read) })
		}
	}
}

func successEffectStays(t *testing.T, carrier, attrs, module, spy, read string) {
	markup := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" `+attrs, 1)
	if carrier == "button" {
		markup = `<button type="button" id="save" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" ` + attrs + `>Save</button>`
	}
	srv := commitSite(t, markup, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var did, path string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule(module)+`; `+spy),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(read, &did),
		chromedptest.EvalInto(`location.pathname`, &path),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if did != `[]` || path != "/b" {
		t.Errorf("/a's success effect ran on /b: calls %s, path %s; want none, /b", did, path)
	}
}

// TestSupersededBodyLeavesTheSignal: a 200 whose body is still reading
// when the reader queues a changed save is superseded: its body must
// not land in the signal while the newer save is pending. Before the
// fix the check after the body read was the page's only.
func TestSupersededBodyLeavesTheSignal(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-signal="save-result"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	// The first save's body streams on window.__body(); the next save waits.
	const held = `new Response(new ReadableStream({ start(c) { window.__body = () => { c.enqueue(new TextEncoder().encode('"stale"')); c.close(); }; } }), { status: 200, headers: { 'Content-Type': 'application/json' } })`
	var signal string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(held)+`; window.__gofastr.setSignal('save-result', 'before')`),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`!!window.__body`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__body()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if signal != `"before"` {
		t.Errorf("the superseded save's body reached the signal: %s, want \"before\" while the newer save is pending", signal)
	}
}

// TestSupersededWriteStillEvicts: a 200 to a save the reader has since
// superseded still evicts what the server names and the page it ran
// on, though nothing else of it touches the page. Before the fix the
// superseded answer returned first and the cache kept the pre-write
// screens; the newer save's 422 evicted nothing.
func TestSupersededWriteStillEvicts(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("rpc"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	// The first save answers 200 naming /list; the next one 422.
	const answer = `window.__bodies.length === 1 ? new Response('"ok"', { status: 200, headers: { 'Content-Type': 'application/json', 'X-Gofastr-Invalidate': '["/list"]' } }) : new Response('{"error":"no"}', { status: 422, headers: { 'Content-Type': 'application/json' } })`
	var inv string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(answer)+`; `+spyInvalidate),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[1]()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__inv)`, &inv),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(inv, `"/list"`) || !strings.Contains(inv, `"/a"`) {
		t.Errorf("evictions = %s, want /list (the header) and /a (the page the write ran on)", inv)
	}
}

// TestWriteDuringNavigationEvictsTheShownPage: a save sent while a
// navigation to /b is loading ran on /a, the page shown, though the URL
// already names /b. Its 200, answering after /b committed, evicts /a.
// Before the fix the page was read off the URL: /b was evicted and /a's
// pre-write screen stayed cached for Back.
func TestWriteDuringNavigationEvictsTheShownPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("rpc"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var inv string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyInvalidate+`; window.__holdNav = true`),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`!!window.__releaseNav && location.pathname === '/b'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__releaseNav()`),
		waitOnB,
		chromedp.Evaluate[chromedp.Void](`window.__inv = []; window.__held[0]()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__inv)`, &inv),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if inv != `["/a"]` {
		t.Errorf("evictions after the save answered = %s, want [\"/a\"] (the page shown when it was sent)", inv)
	}
}

// TestDeferredErrorClearSkipsTheNextPage: a 200 to a form showing the
// server's error clears it once formerrors loads. A navigation that
// commits before the module arrives makes the clear another page's
// business, so it is skipped. The guard is the page check (gone), not
// only the newer-dispatch one (stale): with stale the late clear ran
// on /b.
func TestDeferredErrorClearSkipsTheNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { deferredClearSkipped(t, kind) })
	}
}

func deferredClearSkipped(t *testing.T, kind string) {
	form := strings.Replace(commitForm(kind), `name="email" value=""`, `name="email" value="" aria-invalid="true"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var invalid string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+holdModule("formerrors")),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._formErrors`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('email').getAttribute('aria-invalid') || ''`, &invalid),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if invalid != "true" {
		t.Errorf("/a's deferred error clear ran on /b: aria-invalid = %q, want \"true\"", invalid)
	}
}
