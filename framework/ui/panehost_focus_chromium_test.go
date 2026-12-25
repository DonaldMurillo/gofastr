package ui

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A drawer the server rendered open on a phone-width first load takes
// focus, and Tab with focus outside it (the page body, background nav)
// goes into the drawer instead of the page behind the scrim.
func TestSSROpenDrawerTakesFocus(t *testing.T) {
	t.Parallel()
	body := PaneHost(PaneHostConfig{
		Primary: render.Join(
			render.Tag("a", map[string]string{"id": "bg-nav", "href": "#nav"}, render.Text("Background nav")),
			render.Text("The list"),
		),
		Secondary: render.Join(
			render.Tag("a", map[string]string{"id": "p-first", "href": "#a"}, render.Text("first")),
			render.Tag("a", map[string]string{"id": "p-last", "href": "#b"}, render.Text("last")),
		),
		SecondaryOpen: true,
	})
	srv := paneHostTestPage(t, string(body))
	ctx := chromedptest.Context(t)
	var onLoad, afterTab, afterShiftTab string
	tab := func(shift string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Tab', shiftKey: ` + shift + `, bubbles: true, cancelable: true}))`)
	}
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.activeElement.id`, &onLoad),
		// Focus behind the drawer: Tab enters the drawer at its first
		// tabbable, Shift+Tab at its last.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bg-nav').focus()`),
		tab("false"),
		chromedptest.EvalInto(`document.activeElement.id`, &afterTab),
		chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`),
		tab("true"),
		chromedptest.EvalInto(`document.activeElement.id`, &afterShiftTab),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if onLoad != "p-first" {
		t.Errorf("first load focus on %q, want the open drawer's first tabbable p-first", onLoad)
	}
	if afterTab != "p-first" {
		t.Errorf("Tab from background nav went to %q, want p-first", afterTab)
	}
	if afterShiftTab != "p-last" {
		t.Errorf("Shift+Tab from the body went to %q, want p-last", afterShiftTab)
	}
}

// Narrowing the window under an open pane while a modal holds focus
// leaves focus in the modal: the drawer opening behind it must not take
// focus, the same deference the keys already give an open modal.
func TestResizeKeepsModalFocus(t *testing.T) {
	t.Parallel()
	body := render.Join(
		PaneHost(PaneHostConfig{
			Primary: render.Text("The list"),
			Secondary: render.Join(
				render.Tag("a", map[string]string{"id": "p-first", "href": "#a"}, render.Text("first")),
			),
			SecondaryOpen: true,
		}),
		render.Tag("button", map[string]string{"id": "modal-btn", "type": "button"}, render.Text("In the modal")),
	)
	srv := paneHostTestPage(t, string(body))
	ctx := chromedptest.Context(t)
	var before, after string
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)),
		chromedptest.EvalInto(`window.__gofastr._modalStack.push('m'); document.getElementById('modal-btn').focus(); document.activeElement.id`, &before),
		chromedp.EmulateViewport(390, 844),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.activeElement.id`, &after),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before != "modal-btn" || after != "modal-btn" {
		t.Errorf("focus before %q, after the resize %q; want modal-btn both times", before, after)
	}
}
