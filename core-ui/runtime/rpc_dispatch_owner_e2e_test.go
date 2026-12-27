package runtime

// What a deferred dispatch sends and who owns its marks: a queued save
// posts the payload the reader confirmed, an interaction a navigation
// overtook before it went out stays on its page, and a form's busy
// marks belong to its own dispatch.

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestQueuedSaveSendsWhatWasConfirmed: save "one", change to "two" and
// save (queued behind the first), then type without saving. When the
// first answers, the queued save posts "two", the payload the reader
// confirmed. Before the fix it read the form when it went out: it posted
// the unsaved "three", or a second "one" when the reader typed the
// first value back.
func TestQueuedSaveSendsWhatWasConfirmed(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, typed := range []string{"three", "one"} {
			t.Run(kind+" then "+typed, func(t *testing.T) { queuedSaveSendsConfirmed(t, kind, typed) })
		}
	}
}

func queuedSaveSendsConfirmed(t *testing.T, kind, typed string) {
	srv := commitSite(t, commitForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var second string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		setEmail(typed),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__bodies.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__bodies[1]`, &second),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(second, "two") || strings.Contains(second, typed) {
		t.Errorf("queued save sent %q, want the confirmed \"two\", not the unsaved %q", second, typed)
	}
}

// holdRPCModule defers the RPC module's script tag until
// window.__releaseRpc(), so the module stays cold while it is held.
const holdRPCModule = `(() => {
  const ap = document.head.appendChild;
  document.head.appendChild = function (n) {
    if (!String(n.src || '').includes('/runtime/rpc.js')) return ap.call(this, n);
    window.__releaseRpc = () => ap.call(this, n);
    return n;
  };
})()`

// TestColdSubmitStaysOnItsPage: a layout form submitted on /a while the
// RPC module is still loading belongs to /a. The reader moves to /b and
// types there; when the module lands nothing is sent. Before the fix
// the bridge dispatched on arrival and posted /b's unsaved edit.
func TestColdSubmitStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	var cold bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedptest.EvalInto(`!window.__gofastr.loadedModules?.rpc`, &cold),
		chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)),
		setEmail("on-a"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__releaseRpc`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Evaluate[chromedp.Void](`window.__releaseRpc()`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.rpc`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !cold {
		t.Fatal("fixture: the RPC module was loaded before the submit")
	}
	if bodies != `[]` {
		t.Errorf("bodies sent after the module landed on /b = %s, want none", bodies)
	}
}

// TestDebouncedInputStaysOnItsPage: a layout form that saves as you
// type, edited on /a. The reader moves to /b before the debounce runs
// out and types there without an input event (a restored value). The
// timer sends nothing. Before the fix it checked only that the form was
// still in the document, and posted /b's value.
func TestDebouncedInputStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="1500"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.rpc`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		chromedp.SendKeys(chromedp.ID(`email`), "on-a"),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Sleep(2000*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if bodies != `[]` {
		t.Errorf("bodies the debounce sent on /b = %s, want none", bodies)
	}
}

// TestFormBusyClearsAfterAButtonInside: a form's save and then an RPC
// button inside that form, both in flight. Once both answer, neither the
// form nor the button stays busy. Before the fix the button's dispatch
// took over the form's entry, the form's cleanup read it as superseded
// and left aria-busy and cui-loading on the form.
func TestFormBusyClearsAfterAButtonInside(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<button type="submit"`,
		`<button type="button" id="ping" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="PATCH">Ping</button><button type="submit"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var busy string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`ping`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0](); window.__held[1]()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`['f', 'ping'].filter((id) => { const n = document.getElementById(id); return n.hasAttribute('aria-busy') || n.classList.contains('cui-loading'); }).join(' ')`, &busy),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if busy != "" {
		t.Errorf("still busy after both answered: %q, want none", busy)
	}
}

// TestAfterDisableWithNamedSetAttribute: a form marked
// data-cui-rpc-after-disable holds a control named setAttribute, which
// shadows the form's method. Its 200 still lands: the signal takes the
// answer and the form is marked aria-disabled. Before the fix the mark
// called the control, threw, and the catch replaced the signal with a
// network error.
func TestAfterDisableWithNamedSetAttribute(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-after-disable data-cui-rpc-signal="save-result">`,
		`<input type="hidden" name="setAttribute" value="x">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var signal, disabled string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal),
		chromedptest.EvalInto(`document.getElementById('f').getAttribute('aria-disabled') || ''`, &disabled),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if signal != `{"ok":true}` || disabled != "true" {
		t.Errorf("after the save: signal %s, aria-disabled %q; want {\"ok\":true}, \"true\"", signal, disabled)
	}
}
