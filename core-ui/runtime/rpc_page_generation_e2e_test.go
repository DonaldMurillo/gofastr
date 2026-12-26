package runtime

// A layout form outlives the swap from /a to /b, so whatever /a's
// submit still has pending (a module load, a confirm dialog, a POST in
// flight, a success effect waiting on a module) must neither post the
// edits the reader made on /b nor swallow /b's own save.

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// holdScript defers the script tag of the runtime module name until
// window.__releaseScript() appends it, or window.__failScript() fails
// its load, so the module stays cold while it is held.
func holdScript(name string) string {
	return `(() => {
  const ap = document.head.appendChild;
  document.head.appendChild = function (n) {
    if (!String(n.src || '').includes('/runtime/` + name + `.js')) return ap.call(this, n);
    window.__releaseScript = () => ap.call(this, n);
    window.__failScript = () => n.onerror();
    return n;
  };
})()`
}

// recordResults records each gofastr:formresult's ok in __results.
const recordResults = `window.__results = []; document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok))`

// refuseAnswer is a 422 answer to a held form submit.
const refuseAnswer = `new Response('{"error":"validation failed","fields":{"email":["is required"]}}', { status: 422, headers: { 'Content-Type': 'application/json' } })`

// TestFailedRPCLoadSkipsTheNativeReplay: a plain SPA form submitted on
// /a while the RPC module loads. The reader moves to /b and types, then
// the module fails to load. Nothing is submitted natively. Before the
// fix the failure arm skipped the page check the success arm makes and
// replayed the native submit with /b's unsaved edit.
func TestFailedRPCLoadSkipsTheNativeReplay(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	const spyReplay = `window.__replays = []; HTMLFormElement.prototype.requestSubmit = function () { window.__replays.push(new FormData(this).get('email')); }`
	var replays string
	var cold bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedptest.EvalInto(`!window.__gofastr.loadedModules?.rpc`, &cold),
		chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spyReplay),
		setEmail("on-a"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Evaluate[chromedp.Void](`window.__failScript()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__replays)`, &replays),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !cold {
		t.Fatal("fixture: the RPC module was loaded before the submit")
	}
	if replays != `[]` {
		t.Errorf("native submits after the module failed on /b = %s, want none", replays)
	}
}

// confirmCarriers are the controls a data-cui-confirm gates: a
// data-cui-rpc form and a plain SPA form (the submit bridge asks), and
// an RPC button inside the form (rpc.js asks, then sends the form).
var confirmCarriers = []struct{ name, form, click string }{
	{"rpc form", strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" data-cui-confirm="Sure?"`, 1), "save"},
	{"plain form", strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-spa data-cui-confirm="Sure?"`, 1), "save"},
	{"rpc button", strings.Replace(commitForm("rpc"), `<button type="submit"`,
		`<button type="button" id="ask" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-confirm="Sure?">Ask</button><button type="submit"`, 1), "ask"},
}

// acceptConfirm presses the open confirm dialog's accept, if any.
const acceptConfirm = `document.querySelector('body > dialog [data-cui-confirm-part="accept"]')?.click()`

// TestConfirmStaysOnItsPage: a gated save asked on /a. The reader moves
// to /b and types there while the confirm module loads (load), or while
// its dialog is open (open). No dialog opens on /b, and an accept given
// there sends nothing. Before the fix the page generation was taken
// after the answer: the dialog opened on /b and its accept posted /b's
// unsaved edit.
func TestConfirmStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, c := range confirmCarriers {
		t.Run(c.name+" load", func(t *testing.T) { confirmDuringLoad(t, c.form+confirmTemplate, c.click) })
		t.Run(c.name+" open", func(t *testing.T) { confirmWhileOpen(t, c.form+confirmTemplate, c.click) })
	}
}

func confirmDuringLoad(t *testing.T, form, click string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var shown bool
	var bodies string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+holdScript("confirm")),
		setEmail("on-a"),
		chromedp.Click(chromedp.ID(click)),
		chromedp.Poll[chromedp.Void](`!!window.__releaseScript`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Evaluate[chromedp.Void](`window.__releaseScript()`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.confirm`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('body > dialog')`, &shown),
		chromedp.Evaluate[chromedp.Void](acceptConfirm),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if shown || bodies != `[]` {
		t.Errorf("/a's question on /b: dialog shown %v, bodies sent %s; want no dialog, none", shown, bodies)
	}
}

func confirmWhileOpen(t *testing.T, form, click string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		setEmail("on-a"),
		chromedp.Click(chromedp.ID(click)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/b')`),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Evaluate[chromedp.Void](acceptConfirm),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if bodies != `[]` {
		t.Errorf("bodies sent by an accept given on /b = %s, want none", bodies)
	}
}

// TestNextPageSaveIsNotADoubleClick: a layout form's save is in flight
// from /a when the reader moves to /b and saves the same value there.
// /b's save goes out once /a's answers, and its refusal is reported.
// Before the fix the payloads matched, so /b's save was dropped as a
// double click and /a's refusal, its page gone, reported nothing: no
// POST and no result for /b.
func TestNextPageSaveIsNotADoubleClick(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { nextPageSaveSent(t, kind) })
	}
}

func nextPageSaveSent(t *testing.T, kind string) {
	srv := commitSite(t, commitForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sent int
	var results string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(refuseAnswer)),
		setEmail("same"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		chromedp.Evaluate[chromedp.Void](recordResults),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__held[1]?.()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`window.__bodies.length`, &sent),
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if sent != 2 || results != `[false]` {
		t.Errorf("/b's save of the value /a had in flight: %d POSTs, results %s; want 2, [false]", sent, results)
	}
}

// TestSuccessEffectsSkipARemovedForm: a 200 whose success effect waits
// on a module (the toast before data-cui-rpc-navigate, the widgets
// module before data-cui-rpc-open), and the form leaves the page before
// it lands. The form carries no data-cui-rpc-close, so nothing of this
// save removed it on purpose: the effect is dropped. Before the fix
// every success stopped checking the form, so the removed form still
// navigated or opened its widget.
func TestSuccessEffectsSkipARemovedForm(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, attrs, module, spy string }{
		{"navigate after the toast", `data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`, "headless-feedback",
			`const G = window.__gofastr, nav = G.navigate; window.__did = []; G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); }`},
		{"open a widget", `data-cui-rpc-open="details"`, "widgets",
			`window.__did = []; window.__gofastr.openWidget = (n) => { window.__did.push(n); }`},
	} {
		t.Run(tc.name, func(t *testing.T) { removedFormSkipsEffect(t, tc.attrs, tc.module, tc.spy) })
	}
}

func removedFormSkipsEffect(t *testing.T, attrs, module, spy string) {
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" `+attrs, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var did string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule(module)+`; `+spy),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove(); window.__releaseModule()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if did != `[]` {
		t.Errorf("the removed form's success effect ran: calls %s, want none", did)
	}
}

// TestRedirectReadOnAnotherPageStaysThere: a plain form's save on /a
// answers with a redirect, and the page reads the whole answer before it
// follows. The reader moves to /b meanwhile and stays there.
func TestRedirectReadOnAnotherPageStaysThere(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	const redirected = `Object.defineProperties(new Response('<p>saved</p>'), { redirected: { value: true }, url: { value: location.origin + '/a?saved=1' } })`
	for name, moves := range map[string]bool{"moved": true, "stayed": false} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`save`)),
				chromedp.Evaluate[chromedp.Void](holdSaves(redirected)+`; window.__gofastr._carry = () => new Promise((read) => { window.__read = read; })`),
				setEmail("on-a"),
				chromedp.Click(chromedp.ID(`save`)),
				chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
				chromedp.Poll[chromedp.Void](`!!window.__read`, chromedp.WithPollingTimeout(10*time.Second)))
			if moves {
				chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`to-b`)), waitOnB)
			}
			var at string
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__read()`),
				chromedp.Sleep(700*time.Millisecond),
				chromedptest.EvalInto(`location.pathname + location.search`, &at))
			if want := map[bool]string{true: "/b", false: "/a?saved=1"}[moves]; at != want {
				t.Errorf("the page is at %s, want %s", at, want)
			}
		})
	}
}
