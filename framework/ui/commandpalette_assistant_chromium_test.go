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
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// stubRouterWorkerJS answers the palette's call the way a Cactus Needle
// worker does, after checking the call carries the palette's tool, its
// system prompt and the app's payload. The prompt picks the answer.
const stubRouterWorkerJS = `
self.onmessage = async ({ data: { id, fn, payload } }) => {
  const reply = (result) => self.postMessage({ id, ok: true, result });
  const tool = payload.tools && payload.tools[0];
  const enumOK = tool && tool.parameters.properties.page.enum.includes('Command 007 — jump to the thing');
  if (fn !== 'complete' || payload.modelFile !== 'router-test.cact' || !payload.systemPrompt || !tool || tool.name !== 'open_page' || !enumOK) {
    self.postMessage({ id, ok: false, error: 'bad call: ' + JSON.stringify({ fn, keys: Object.keys(payload) }) });
    return;
  }
  const p = payload.prompt;
  if (p.includes('slow')) {
    self.postMessage({ id, progress: { status: 'progress', file: 'router-test.cact', progress: 40 } });
    await new Promise((r) => setTimeout(r, 700));
  }
  if (p.includes('boom')) { self.postMessage({ id, ok: false, error: 'model crashed' }); return; }
  if (p.includes('evil')) { reply({ function_calls: [{ name: 'open_page', arguments: { page: '/admin/secret' } }] }); return; }
  if (p.includes('both sigmas')) { reply({ function_calls: [{ name: 'open_page', arguments: { page: 'Ος' } }] }); return; }
  if (p.includes('sigma')) { reply({ function_calls: [{ name: 'open_page', arguments: { page: 'ος' } }] }); return; }
  if (p.includes('array')) { reply({ function_calls: [{ name: 'open_page', arguments: { page: ['Command 007 — jump to the thing'] } }] }); return; }
  if (p.includes('colour')) {
    reply({ parsed: { function_calls: [{ name: 'open_page', arguments: JSON.stringify({ page: 'command 007 — JUMP to the thing' }) }] } });
    return;
  }
  reply({ parsed: { function_calls: [] } });
};`

type assistantScreen struct{}

// The page carries a leave-guarded form, so a test can make it dirty
// and check that the assistant and a picked row ask before leaving.
func (assistantScreen) Render() render.HTML {
	return html.Main(html.MainConfig{},
		render.Tag("button", map[string]string{
			"id": "open", "type": "button", "data-cui-open": "command-palette",
		}, render.Text("Open palette")),
		render.Tag("form", map[string]string{"data-hui-leave-guard": ""},
			render.Tag("input", map[string]string{"id": "draft", "name": "draft", "aria-label": "Draft"})),
	)
}

func assistantPaletteServer(t *testing.T) string {
	t.Helper()
	compute.RegisterWorkerWithOptions("palette-router-stub", []byte(stubRouterWorkerJS), compute.WorkerOptions{Timeout: 20 * time.Second})
	commands := make([]ui.PaletteCommand, 12)
	for i := range commands {
		commands[i] = ui.PaletteCommand{
			Label: fmt.Sprintf("Command %03d — jump to the thing", i+1),
			Href:  fmt.Sprintf("/cmd/%03d", i+1),
		}
	}
	// Go lowercases ΟΣ to οσ and JavaScript to ος, so these two labels
	// stay apart on the server and collide in a case-blind JS lookup.
	commands = append(commands,
		ui.PaletteCommand{Label: "ΟΣ", Href: "/greek/1"},
		ui.PaletteCommand{Label: "ος", Href: "/greek/2"})
	_, pal := ui.CommandPalette(ui.CommandPaletteConfig{
		Commands:     commands,
		FallbackHref: "/cmds",
		Assistant: &ui.PaletteAssistant{
			Worker:  "palette-router-stub",
			Payload: map[string]any{"modelFile": "router-test.cact"},
		},
	})
	coreApp := coreapp.NewApp("PaletteAssistant")
	coreApp.RegisterScreen(coreapp.NewScreen("/", assistantScreen{}).WithTitle("Palette"), nil)
	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	widget.MountBuilder(r, pal)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv.URL
}

// enter presses Enter as a keyboard does: one keyDown carrying the
// text, so a cancelled keydown also cancels the form's implicit
// submission. chromedp's KeyEvent sends the text as a separate char
// event, which submits a form whatever the keydown listeners did.
// metaKey is the Meta/Command bit of a CDP key event.
const metaKey = 4

func enter(modifiers int64) chromedp.Action[chromedp.Void] {
	down := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Key: "Enter", Code: "Enter",
		WindowsVirtualKeyCode: 13, Text: "\r", UnmodifiedText: "\r", Modifiers: modifiers}
	up := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: "Enter", Code: "Enter",
		WindowsVirtualKeyCode: 13, Modifiers: modifiers}
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		if _, err := chromedptest.Send(input.DispatchKeyEvent, down)(ctx, t); err != nil {
			return chromedp.Void{}, err
		}
		return chromedptest.Send(input.DispatchKeyEvent, up)(ctx, t)
	}
}

// TestPaletteAssistantRoutesPlainWords drives the assistant the way a
// reader does: words no row matches, then Enter, open the command the
// model named; a page the model makes up opens nothing; a failing
// model says so; new words void an answer still loading; Enter over
// rows asks nothing; a click on the bar keeps the list; and Enter on a
// matching row still picks the row.
func TestPaletteAssistantRoutesPlainWords(t *testing.T) {
	base := assistantPaletteServer(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(60*time.Second))

	var ok bool
	poll := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedptest.PollInto(expr, &ok, chromedp.WithPollingTimeout(10*time.Second))
	}
	const ready = `(() => {
		const G = window.__gofastr, input = document.getElementById('command-palette-input');
		return !!(G && G.loadedModules && G.loadedModules['palette-assistant'] && G.loadedModules['headless-combobox'] &&
			input && document.activeElement === input);
	})()`
	// Record navigations instead of leaving the page, once the runtime
	// has loaded its own navigate.
	record := chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate = (h) => { window.__nav.push(h); return Promise.resolve(); }`)
	open := []chromedp.Action[chromedp.Void]{chromedp.Click(chromedp.ID(`open`)), poll(ready), record}
	status := `document.querySelector('[data-fui-palette-assistant-status]').textContent`
	typeWords := func(words string) chromedp.Action[chromedp.Void] {
		return chromedp.SendKeys(`#command-palette-input`, words)
	}
	listShown := `(() => { const lb = document.getElementById(document.getElementById('command-palette-input').getAttribute('aria-controls')); return !!lb && !lb.hidden && !!lb.querySelector('[role="option"]:not([hidden])'); })()`
	clear := chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('command-palette-input'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)

	steps := []struct {
		name    string
		actions []chromedp.Action[chromedp.Void]
	}{
		{"hint", append([]chromedp.Action[chromedp.Void]{
			chromedp.Navigate(base + "/"),
			chromedp.WaitVisible(chromedp.ID(`open`)),
			chromedp.Evaluate[chromedp.Void](`window.__nav = []`),
		}, append(open,
			poll(status+` === 'Not sure where it is? Describe it in plain words.'`),
			poll(`document.getElementById('command-palette-input').getAttribute('aria-describedby') === document.querySelector('[data-fui-palette-assistant-status]').id`),
			poll(`(() => { const b = document.querySelector('[data-fui-palette-ask]'); return !!b && b.getClientRects().length > 0 && getComputedStyle(b).cursor === 'pointer'; })()`),
		)...)},
		{"plain words, Enter", []chromedp.Action[chromedp.Void]{
			typeWords("where do I change the colours"),
			enter(0),
			poll(`window.__nav.join() === '/cmd/007'`),
			poll(`!document.querySelector('[data-cui-widget="command-palette"]')`),
		}},
		{"made-up page opens nothing", append(open,
			typeWords("take me somewhere evil"),
			enter(metaKey),
			poll(status+` === 'No page matches “take me somewhere evil”. Try other words.'`),
			poll(`window.__nav.join() === '/cmd/007' && !!document.querySelector('[data-cui-widget="command-palette"]')`),
		)},
		{"failing model", []chromedp.Action[chromedp.Void]{
			clear,
			poll(status + ` === 'Not sure where it is? Describe it in plain words.'`),
			typeWords("boom"),
			chromedp.Click(`[data-fui-palette-ask]`),
			poll(status + ` === 'The assistant could not answer. Try again.'`),
		}},
		{"new words void a loading answer", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("slow colours"),
			enter(0),
			poll(status + `.includes('40%')`),
			poll(`document.querySelector('[data-fui-palette-ask]').getAttribute('aria-busy') === 'true' && !document.querySelector('[data-fui-palette-assistant]').hasAttribute('aria-busy')`),
			typeWords("!"),
			poll(status + ` === 'Not sure where it is? Describe it in plain words.'`),
			chromedp.Sleep(1200 * time.Millisecond),
			poll(`window.__nav.join() === '/cmd/007'`),
		}},
		// Server search can draw rows with none highlighted: a plain
		// Enter over rows the reader could pick must not ask the model.
		{"Enter over rows with none active asks nothing", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("Command 004"),
			poll(`!!document.getElementById('command-palette-input').getAttribute('aria-activedescendant')`),
			chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('command-palette-input'); i.setAttribute('aria-activedescendant', ''); for (const o of document.querySelectorAll('[role="option"].is-active')) o.classList.remove('is-active'); })()`),
			enter(0),
			chromedp.Sleep(300 * time.Millisecond),
			poll(status + ` === 'Not sure where it is? Describe it in plain words.' && !document.querySelector('[data-fui-palette-ask]').hasAttribute('aria-busy') && window.__nav.join() === '/cmd/007'`),
		}},
		// The bar sits in the palette but outside its combobox: a click
		// on it is not an outside click that hides the list.
		{"a click on the bar keeps the list", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("Command 00"),
			poll(listShown),
			chromedp.Click(`.fui-cmd-palette__assist-text`),
			chromedp.Sleep(200 * time.Millisecond),
			poll(listShown),
		}},
		{"Enter on a matching row picks it", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("Command 003"),
			poll(`!!document.getElementById('command-palette-input').getAttribute('aria-activedescendant')`),
			enter(0),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003'`),
		}},
	}
	// A dirty leave-guarded form. framework/ui registers the kit's confirm
	// dialog, so the guard asks there; the test answers it.
	dirty := chromedp.Evaluate[chromedp.Void](`(() => { const d = document.getElementById('draft'); d.value = 'unsaved'; d.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	asked := `(() => { const d = document.querySelector('[data-cui-confirm-part="cancel"]')?.closest('dialog'); return !!d && d.open && d.textContent.includes('unsaved changes'); })()`
	answer := func(part string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`document.querySelector('dialog[open] [data-cui-confirm-part="` + part + `"]').click()`)
	}
	type step = struct {
		name    string
		actions []chromedp.Action[chromedp.Void]
	}
	steps = append(steps,
		step{"a page that is not a string opens nothing", append(open,
			typeWords("array of pages"),
			enter(metaKey),
			poll(status+` === 'No page matches “array of pages”. Try other words.'`),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003'`),
		)},
		step{"a dirty form is asked before the assistant leaves", []chromedp.Action[chromedp.Void]{
			poll(`!!window.__gofastr.loadedModules['headless-leaveguard']`),
			dirty,
			clear,
			typeWords("colour"),
			enter(metaKey),
			poll(asked),
			answer("cancel"),
			chromedp.Sleep(200 * time.Millisecond),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003' && !!document.querySelector('[data-cui-widget="command-palette"]')`),
		}},
		step{"a dirty form is asked before a picked row leaves", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("Command 004"),
			poll(`!!document.getElementById('command-palette-input').getAttribute('aria-activedescendant')`),
			enter(0),
			poll(asked),
			answer("cancel"),
			chromedp.Sleep(200 * time.Millisecond),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003'`),
			clear,
			typeWords("Command 004"),
			poll(`!!document.getElementById('command-palette-input').getAttribute('aria-activedescendant')`),
			enter(0),
			poll(asked),
			answer("accept-danger"),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003,/cmd/004'`),
		}},
		step{"an exact label wins over a case-blind match", append(open,
			typeWords("sigma"),
			enter(metaKey),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003,/cmd/004,/greek/2'`),
		)},
		step{"a case-blind match of two labels opens neither", append(open,
			typeWords("both sigmas"),
			enter(metaKey),
			poll(status+` === 'No page matches “both sigmas”. Try other words.'`),
			poll(`window.__nav.join() === '/cmd/007,/cmd/003,/cmd/004,/greek/2'`),
		)},
	)
	for _, s := range steps {
		if err := chromedp.Do(ctx, s.actions...); err != nil {
			var state string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({nav: window.__nav, status: (document.querySelector('[data-fui-palette-assistant-status]') || {}).textContent,
				open: !!document.querySelector('[data-cui-widget="command-palette"]'), value: (document.getElementById('command-palette-input') || {}).value})`, &state))
			t.Fatalf("%s: %v (%s)", s.name, err, state)
		}
	}
}
