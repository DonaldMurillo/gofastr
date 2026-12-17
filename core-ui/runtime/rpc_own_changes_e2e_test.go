package runtime

// A save's success reads the form again before it opens a widget or
// navigates: a newer edit keeps the reader where they are. These pin
// that the runtime's own changes to the form (a reset, a control it
// disables while the request is in flight or after it, a widget it
// hides) are not read as that edit, and that a fixed request body does
// not hide one.

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// spyEffects records each navigation in __did and each widget the save
// opens in __opened. The widgets module is held (and never loaded) in
// the tests that open one, so the spy stands in for its openWidget.
const spyEffects = `(() => {
  const G = window.__gofastr, nav = G.navigate;
  window.__did = []; window.__opened = [];
  G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); };
  G.openWidget = (n) => window.__opened.push(n);
})()`

// afterSave sets the email to "one" on /a, runs setup, presses click
// and answers the save. While module hold is held after that (the
// toast's or the widget's), it runs typed, then releases the module. It
// returns the navigations and widget opens the save made.
func afterSave(t *testing.T, form, click, hold, setup, typed string) (did, opened string) {
	t.Helper()
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule(hold)+`; `+spyEffects+`; `+setup),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById(`+strconv.Quote(click)+`).click()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](typed+`; window.__releaseModule()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
		chromedptest.EvalInto(`JSON.stringify(window.__opened)`, &opened),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	return did, opened
}

// withAttrs is the commit form with attrs on its <form> tag.
func withAttrs(attrs string) string {
	return strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" `+attrs, 1)
}

const typeTwo = `document.getElementById('email').value = 'two'`

type effectCase struct {
	name, form, click, hold, setup, typed string
	did, opened                           string
}

func runEffectCases(t *testing.T, cases []effectCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			did, opened := afterSave(t, tc.form, tc.click, tc.hold, tc.setup, tc.typed)
			if did != tc.did || opened != tc.opened {
				t.Errorf("after the save: navigations %s, opens %s; want %s, %s", did, opened, tc.did, tc.opened)
			}
		})
	}
}

// TestResetSaveStillOpensAndNavigates: a data-cui-rpc-reset form that
// also opens a widget or navigates. Untouched, it does both after the
// reset; an edit typed after the reset, while the widget or the toast
// loads, still cancels them. Before the fix the reset itself read as a
// newer edit, so neither ever happened.
func TestResetSaveStillOpensAndNavigates(t *testing.T) {
	opens := withAttrs(`data-cui-rpc-reset data-cui-rpc-open="next"`)
	navs := withAttrs(`data-cui-rpc-reset data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`)
	runEffectCases(t, []effectCase{
		{"open, untouched", opens, "save", "widgets", ``, ``, `[]`, `["next"]`},
		{"open, edited after the reset", opens, "save", "widgets", ``, typeTwo, `[]`, `[]`},
		{"navigate, untouched", navs, "save", "headless-feedback", ``, ``, `["/b"]`, `[]`},
		{"navigate, edited after the reset", navs, "save", "headless-feedback", ``, typeTwo, `[]`, `[]`},
	})
}

// TestFixedBodySaveKeepsNewerEdits: a form whose data-cui-rpc-body is
// fixed still holds what the reader types in its fields. An edit while
// the toast loads keeps the page; an edit while the body streams keeps
// the reset from erasing it. Before the fix the edit check compared the
// fixed body with itself and never saw the fields.
func TestFixedBodySaveKeepsNewerEdits(t *testing.T) {
	const body = `data-cui-rpc-body='{"save":true}' `
	navs := withAttrs(body + `data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`)
	runEffectCases(t, []effectCase{
		{"navigate, edited", navs, "save", "headless-feedback", ``, typeTwo, `[]`, `[]`},
		{"navigate, untouched", navs, "save", "headless-feedback", ``, ``, `["/b"]`, `[]`},
	})
	t.Run("reset, edited while streaming", func(t *testing.T) {
		flow := `setEmail('one'); save(); await held(1); window.__held[0](); await tick(); setEmail('three'); ` + endStream + `;`
		saveKeepsStreamedEdit(t, withAttrs(body+`data-cui-rpc-reset`), flow, "three")
	})
}

// TestDisabledTriggerStillOpensAndNavigates: a named input disables
// itself while its save is in flight and is enabled again before the
// widget it opens has loaded; a select marked data-cui-rpc-after-disable
// disables itself after the save. Either leaves the control's value out
// of the form for a while, and the runtime's own disabling is no edit:
// the open and the navigate go ahead. An edit to another field still
// cancels them. Before the fix the control's coming or going read as an
// edit and both were dropped.
func TestDisabledTriggerStillOpensAndNavigates(t *testing.T) {
	input := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="q" name="q" value="x" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-open="next"><div data-hui-field="">`, 1)
	sel := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<select id="s" name="s" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-after-disable `+
			`data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"><option>a</option><option>b</option></select><div data-hui-field="">`, 1)
	runEffectCases(t, []effectCase{
		{"named input, untouched", input, "q", "widgets", ``, ``, `[]`, `["next"]`},
		{"named input, other field edited", input, "q", "widgets", ``, typeTwo, `[]`, `[]`},
		{"after-disable select, untouched", sel, "s", "headless-feedback", ``, ``, `["/b"]`, `[]`},
		{"after-disable select, other field edited", sel, "s", "headless-feedback", ``, typeTwo, `[]`, `[]`},
	})
}

// TestHiddenWidgetKeepsReopenedDraft: a save that closes its widget,
// toasts and navigates. A hydrated widget hides in place, so its form
// stays: reopened during the toast and typed in, the page stays. With
// nothing typed it navigates, and a widget whose close takes the form
// out of the document (a lazily mounted modal) still navigates. Before
// the fix the close waived the edit check either way, so the new draft
// was discarded.
func TestHiddenWidgetKeepsReopenedDraft(t *testing.T) {
	form := `<div data-cui-widget="qa">` + withAttrs(`data-cui-rpc-close data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`) + `</div>`
	const hides = `window.__gofastr._widgets.qa = { dismiss() { document.getElementById('f').hidden = true; } }`
	const reopen = `document.getElementById('f').hidden = false; document.getElementById('email').value = 'second draft'`
	runEffectCases(t, []effectCase{
		{"hidden in place, reopened and typed", form, "save", "headless-feedback", hides, reopen, `[]`, `[]`},
		{"hidden in place, untouched", form, "save", "headless-feedback", hides, ``, `["/b"]`, `[]`},
		{"removed with its widget", form, "save", "headless-feedback", stubWidget, ``, `["/b"]`, `[]`},
	})
}
