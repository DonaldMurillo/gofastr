package runtime

// What a save's success may do to a form the reader edited after the
// save went out, when the edit lands while the answer's body is still
// streaming, and when the success would close the form's widget and
// navigate away.

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// streamAnswer is a 200 JSON answer whose body stays open until
// window.__body.close(); window.__body.enqueue writes to it.
const streamAnswer = `new Response(new ReadableStream({ start(c) { window.__body = c; } }), { status: 200, headers: { 'Content-Type': 'application/json' } })`

// endStream writes "ok" to the held body and closes it.
const endStream = `window.__body.enqueue(new TextEncoder().encode('"ok"')); window.__body.close()`

// TestStreamedSaveKeepsNewerEdits: a data-cui-rpc-reset form saves, the
// 200 answers, and the reader types while its body is still streaming.
// The reset does not erase the typed value. A save with nothing typed
// still resets. Before the fix the edit check ran before the body read,
// so the reset after it erased "three".
func TestStreamedSaveKeepsNewerEdits(t *testing.T) {
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" data-cui-rpc-reset`, 1)
	for _, tc := range []struct{ name, typed, want string }{
		{"edited", `setEmail('three');`, "three"},
		{"untouched", ``, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := `setEmail('one'); save(); await held(1); window.__held[0](); await tick(); ` + tc.typed + ` ` + endStream + `;`
			saveKeepsStreamedEdit(t, form, flow, tc.want)
		})
	}
}

func saveKeepsStreamedEdit(t *testing.T, form, flow, want string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var value string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(streamAnswer)),
		chromedp.Evaluate[chromedp.Void](`(async () => { `+editFlow+` `+flow+` })()`, chromedp.EvalAwaitPromise),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('email').value`, &value),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if value != want {
		t.Errorf("field after the streamed answer = %q, want %q", value, want)
	}
}

// stubWidget registers widget qa: its dismiss counts in __dismissed and
// takes the form out with it, as a closing modal does.
const stubWidget = `window.__dismissed = 0; window.__gofastr._widgets.qa = { dismiss() { window.__dismissed++; document.getElementById('f').remove(); } }`

// TestCloseAndNavigateKeepNewerEdits: a quick-add form that closes its
// widget and navigates on success. The reader types while the save is
// in flight: the widget stays open, the page stays, and the typed value
// is kept. A save with nothing typed after it still closes and
// navigates. Before the fix only the reset honoured the newer edit: the
// widget closed and the page moved to /b, discarding it.
func TestCloseAndNavigateKeepNewerEdits(t *testing.T) {
	form := `<div data-cui-widget="qa">` + strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-close data-cui-rpc-navigate="/b"`, 1) + `</div>`
	for _, tc := range []struct {
		name, typed, page string
		dismissed         int
	}{
		{"edited", `setEmail('Still typing');`, "/a", 0},
		{"untouched", ``, "/b", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			flow := `setEmail('one'); save(); await held(1); ` + tc.typed + ` window.__held[0]();`
			var page string
			var dismissed int
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`save`)),
				chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+stubWidget),
				chromedp.Evaluate[chromedp.Void](`(async () => { `+editFlow+` `+flow+` })()`, chromedp.EvalAwaitPromise),
				chromedp.Sleep(800*time.Millisecond),
				chromedptest.EvalInto(`document.getElementById('page').textContent`, &page),
				chromedptest.EvalInto(`window.__dismissed`, &dismissed),
			); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if page != tc.page || dismissed != tc.dismissed {
				t.Errorf("after the save: page %s, widget closed %d times; want %s, %d", page, dismissed, tc.page, tc.dismissed)
			}
		})
	}
}

// TestNamedInputTriggerReportsClean: a named input inside a form sends
// itself as you type (data-cui-rpc-trigger="input", no signal), so the
// runtime disables it while the request is in flight. A 200 reports the
// form committed. Before the fix the success check read the form with
// the input disabled, which FormData leaves out, so it always looked
// edited and the form never reported clean.
func TestNamedInputTriggerReportsClean(t *testing.T) {
	page := namedControlPage(`<form id="f">`, `<input id="q" name="q" data-cui-rpc="/rpc/save" data-cui-rpc-trigger="input">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var results string
	var disabled bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`q`)),
		chromedp.Evaluate[chromedp.Void](`const q = document.getElementById('q'); q.value = 'x'; q.dispatchEvent(new Event('input', { bubbles: true }))`),
		chromedp.Sleep(1200*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
		chromedptest.EvalInto(`document.getElementById('q').disabled`, &disabled),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if results != `[true]` || disabled {
		t.Errorf("formresult events %s, input disabled %v; want [true], false", results, disabled)
	}
}

// TestNavigateAfterToastKeepsNewerEdits: a save that toasts before it
// navigates, with the toast module slow to load. The reader types while
// it loads: the page stays. With nothing typed it still navigates.
// Before the fix the edit was only checked before the toast's wait, so
// the navigation discarded what was typed during it.
func TestNavigateAfterToastKeepsNewerEdits(t *testing.T) {
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`, 1)
	const spyNav = `const G = window.__gofastr, nav = G.navigate; window.__did = []; G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); }`
	for _, tc := range []struct{ name, typed, want string }{
		{"edited", `typed during the toast`, `[]`},
		{"untouched", ``, `["/b"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var did string
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`save`)),
				chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule("headless-feedback")+`; `+spyNav),
				chromedp.Click(chromedp.ID(`save`)),
				chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
				chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate[chromedp.Void](`if (`+strconv.Quote(tc.typed)+`) document.getElementById('email').value = `+strconv.Quote(tc.typed)+`; window.__releaseModule()`),
				chromedp.Sleep(500*time.Millisecond),
				chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
			); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if did != tc.want {
				t.Errorf("navigations after the toast = %s, want %s", did, tc.want)
			}
		})
	}
}
