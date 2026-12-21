//go:build chromium

package ui_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type guardedPaletteScreen struct{}

// The page carries a leave-guarded form, so a test can make it dirty
// and check that a picked row asks before leaving.
func (guardedPaletteScreen) Render() render.HTML {
	return html.Main(html.MainConfig{},
		render.Tag("button", map[string]string{
			"id": "open", "type": "button", "data-cui-open": "command-palette",
		}, render.Text("Open palette")),
		render.Tag("form", map[string]string{"data-hui-leave-guard": ""},
			render.Tag("input", map[string]string{"id": "draft", "name": "draft", "aria-label": "Draft"})),
	)
}

// guardedPaletteServer serves the palette through uihost, which brings
// the leave guard and the kit's confirm dialog.
func guardedPaletteServer(t *testing.T) string {
	t.Helper()
	commands := make([]ui.PaletteCommand, 12)
	for i := range commands {
		commands[i] = ui.PaletteCommand{
			Label: fmt.Sprintf("Command %03d — jump to the thing", i+1),
			Href:  fmt.Sprintf("/cmd/%03d", i+1),
		}
	}
	_, pal := ui.CommandPalette(ui.CommandPaletteConfig{Commands: commands, FallbackHref: "/cmds"})
	coreApp := coreapp.NewApp("GuardedPalette")
	coreApp.RegisterScreen(coreapp.NewScreen("/", guardedPaletteScreen{}).WithTitle("Palette"), nil)
	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	widget.MountBuilder(r, pal)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv.URL
}

// pressEnter presses Enter as a keyboard does: one keyDown carrying the
// text, so a cancelled keydown also cancels a form's implicit
// submission. chromedp's KeyEvent sends the text as a separate char
// event, which submits a form whatever the keydown listeners did.
func pressEnter() chromedp.Action[chromedp.Void] {
	down := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Key: "Enter", Code: "Enter",
		WindowsVirtualKeyCode: 13, Text: "\r", UnmodifiedText: "\r"}
	up := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: "Enter", Code: "Enter",
		WindowsVirtualKeyCode: 13}
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		if _, err := chromedptest.Send(input.DispatchKeyEvent, down)(ctx, t); err != nil {
			return chromedp.Void{}, err
		}
		return chromedptest.Send(input.DispatchKeyEvent, up)(ctx, t)
	}
}

// TestPalettePickAsksLeaveGuard: a click on the palette's footer keeps
// its list, and a row picked with Enter over a dirty leave-guarded form
// asks first: Cancel stays, Discard opens the row.
func TestPalettePickAsksLeaveGuard(t *testing.T) {
	base := guardedPaletteServer(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(60*time.Second))

	var ok bool
	poll := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedptest.PollInto(expr, &ok, chromedp.WithPollingTimeout(10*time.Second))
	}
	const ready = `(() => {
		const G = window.__gofastr, input = document.getElementById('command-palette-input');
		return !!(G && G.loadedModules && G.loadedModules['headless-combobox'] && G.loadedModules['headless-leaveguard'] &&
			input && document.activeElement === input);
	})()`
	listShown := `(() => { const lb = document.getElementById(document.getElementById('command-palette-input').getAttribute('aria-controls')); return !!lb && !lb.hidden && !!lb.querySelector('[role="option"]:not([hidden])'); })()`
	clear := chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('command-palette-input'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	typeWords := func(words string) chromedp.Action[chromedp.Void] {
		return chromedp.SendKeys(`#command-palette-input`, words)
	}
	rowActive := poll(`!!document.getElementById('command-palette-input').getAttribute('aria-activedescendant')`)
	// framework/ui registers the kit's confirm dialog, so the guard asks
	// there; the test answers it.
	asked := `(() => { const d = document.querySelector('[data-cui-confirm-part="cancel"]')?.closest('dialog'); return !!d && d.open && d.textContent.includes('unsaved changes'); })()`
	answer := func(part string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`document.querySelector('dialog[open] [data-cui-confirm-part="` + part + `"]').click()`)
	}

	steps := []struct {
		name    string
		actions []chromedp.Action[chromedp.Void]
	}{
		{"open", []chromedp.Action[chromedp.Void]{
			chromedp.Navigate(base + "/"),
			chromedp.WaitVisible(chromedp.ID(`open`)),
			chromedp.Evaluate[chromedp.Void](`window.__nav = []`),
			chromedp.Click(chromedp.ID(`open`)),
			poll(ready),
			// Record navigations instead of leaving the page, once the
			// runtime has loaded its own navigate.
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate = (h) => { window.__nav.push(h); return Promise.resolve(); }`),
		}},
		// The footer sits in the palette but outside its combobox: a
		// click on it is not an outside click that hides the list.
		{"a click on the footer keeps the list", []chromedp.Action[chromedp.Void]{
			typeWords("Command 00"),
			poll(listShown),
			chromedp.Click(`.fui-cmd-palette__hints`),
			chromedp.Sleep(200 * time.Millisecond),
			poll(listShown),
		}},
		{"a dirty form is asked before a picked row leaves", []chromedp.Action[chromedp.Void]{
			chromedp.Evaluate[chromedp.Void](`(() => { const d = document.getElementById('draft'); d.value = 'unsaved'; d.dispatchEvent(new Event('input', {bubbles: true})); })()`),
			clear,
			typeWords("Command 004"),
			rowActive,
			pressEnter(),
			poll(asked),
			answer("cancel"),
			chromedp.Sleep(200 * time.Millisecond),
			poll(`window.__nav.length === 0 && !!document.querySelector('[data-cui-widget="command-palette"]')`),
		}},
		{"Discard opens the picked row", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("Command 004"),
			rowActive,
			pressEnter(),
			poll(asked),
			answer("accept-danger"),
			poll(`window.__nav.join() === '/cmd/004'`),
		}},
	}
	for _, s := range steps {
		if err := chromedp.Do(ctx, s.actions...); err != nil {
			var state string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({nav: window.__nav,
				open: !!document.querySelector('[data-cui-widget="command-palette"]'), value: (document.getElementById('command-palette-input') || {}).value})`, &state))
			t.Fatalf("%s: %v (%s)", s.name, err, state)
		}
	}
}
