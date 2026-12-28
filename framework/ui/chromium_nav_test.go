//go:build chromium

package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func paletteTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	commands := make([]PaletteCommand, 80)
	for i := range commands {
		commands[i] = PaletteCommand{Label: fmt.Sprintf("Command %03d — jump to the thing", i+1), Href: fmt.Sprintf("/cmd/%03d", i+1), Meta: fmt.Sprintf("/cmd/%03d", i+1)}
	}
	_, pal := CommandPalette(CommandPaletteConfig{Commands: commands, FallbackHref: "/cmds"})
	r := router.New()
	widget.MountBuilder(r, pal)
	widget.MountRuntime(r)
	th := theme.Default()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/__gofastr/comp/"):
			name := strings.TrimSuffix(path.Base(req.URL.Path), ".css")
			e, ok := registry.Lookup(name)
			if !ok {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			fmt.Fprint(w, e.CSSFor(th))
		case req.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><meta charset=utf-8>
<meta name=viewport content="width=device-width, initial-scale=1">
<style>`+th.CSSCustomProperties()+`
body{margin:0}
.fui-visually-hidden{position:absolute !important;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap;border:0}
</style>
<script type="application/json" id="gofastr-catalog">
{"ui-cmd-palette":{"stylePath":"/__gofastr/comp/ui-cmd-palette.css","version":"test","loadMode":"auto"}}
</script>
<button id="open" type="button" data-cui-open="command-palette">Open palette</button>
`+widget.RuntimeTag())
		default:
			r.ServeHTTP(w, req)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func paletteChromeCtx(t *testing.T, w, h int64) context.Context {
	t.Helper()
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], // A cold Chrome start on a shared runner can take longer than
			chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second),
			chromedp.NoSandbox)...)
	t.Cleanup(cancelAlloc)
	ctx, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(cancelTimeout)
	return ctx
}

func openPalette(t *testing.T, ctx context.Context, url string, vw, vh int64) {
	t.Helper()
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(url), chromedp.EmulateViewport(vw, vh), chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
	)
	var comboLoaded bool
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`, &comboLoaded,
			chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*1e6)),
	); err != nil {
		var loaded string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify((window.__gofastr&&window.__gofastr.loadedModules)||{})`, &loaded))
		t.Fatalf("combobox module never loaded (loaded=%s): %v", loaded, err)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('command-palette-input').focus()`), chromedp.KeyEvent(kb.ArrowDown),
		chromedp.WaitVisible(chromedp.ID(`command-palette-input-listbox`)), chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`Promise.all(document.getAnimations().filter(a => a.effect?.getTiming().iterations !== Infinity).map(a => a.finished)).then(() => true)`,
			chromedp.EvalAwaitPromise),
	)
}

func TestCommandPaletteBoundedDialogChromium(t *testing.T) {
	srv := paletteTestServer(t)
	for _, vp := range []paletteViewport{
		{name: "mobile_390x844", w: 390, h: 844, wantShot: true, heightBudget: 844},           // full-bleed: exactly 100dvh
		{name: "desktop_1280x800", w: 1280, h: 800, wantShot: true, heightBudget: 800 - 2*16}, // centered: vh - 2*spacing-lg
		{name: "desktop_short_1280x240", w: 1280, h: 240, heightBudget: 240 - 2*16},           // centered: vh - 2*spacing-lg
	} {
		t.Run(vp.name, func(t *testing.T) {
			ctx := paletteChromeCtx(t, vp.w, vp.h)
			openPalette(t, ctx, srv.URL, vp.w, vp.h)
			checkPaletteBounds(t, ctx, vp.heightBudget)
			checkPaletteTailReachable(t, ctx)
			if vp.wantShot {
				savePaletteShot(t, ctx, vp.name)
			}
		})
	}
}

type paletteViewport struct {
	name         string
	w, h         int64
	wantShot     bool
	heightBudget float64 // max palette height: vh, or vh - 2*spacing-lg when centered
}

func checkPaletteBounds(t *testing.T, ctx context.Context, heightBudget float64) {
	t.Helper()
	var m struct {
		InnerHeight    int64   `json:"innerHeight"`
		PaletteTop     float64 `json:"paletteTop"`
		PaletteBottom  float64 `json:"paletteBottom"`
		PaletteHeight  float64 `json:"paletteHeight"`
		InputTop       float64 `json:"inputTop"`
		InputBottom    float64 `json:"inputBottom"`
		FooterBottom   float64 `json:"footerBottom"`
		ListboxScrollH int64   `json:"listboxScrollH"`
		ListboxClientH int64   `json:"listboxClientH"`
		Options        int64   `json:"options"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const pal = document.querySelector('[data-cui-comp="ui-cmd-palette"]'); const r = pal.getBoundingClientRect(); const input = document.getElementById('command-palette-input').getBoundingClientRect();
		const footer = pal.querySelector('.fui-cmd-palette__footer').getBoundingClientRect(); const list = document.getElementById('command-palette-input-listbox');
		return {innerHeight: window.innerHeight, paletteTop: r.top, paletteBottom: r.bottom, paletteHeight: r.height, inputTop: input.top, inputBottom: input.bottom, footerBottom: footer.bottom, listboxScrollH: list.scrollHeight, listboxClientH: list.clientHeight, options: list.querySelectorAll('[role="option"]').length};
		})()`, &m))
	fatalIf(t, m.Options < 80, "expected >= 80 options, saw %d", m.Options)
	fatalIf(t, m.ListboxScrollH <= m.InnerHeight, "fixture too weak: listbox scrollHeight %d <= viewport %d; the list is not taller than the screen", m.ListboxScrollH, m.InnerHeight)
	failIf(t, m.PaletteTop < -0.5 || m.PaletteBottom > float64(m.InnerHeight)+0.5, "palette escapes viewport: top %.1f bottom %.1f (vh %d)", m.PaletteTop, m.PaletteBottom, m.InnerHeight)
	mustTrue(t, m.PaletteHeight <= heightBudget+1, "palette height %.1f exceeds budget %.0f", m.PaletteHeight, heightBudget)
	failIf(t, m.InputTop < -0.5 || m.InputBottom > float64(m.InnerHeight)+0.5, "input not fully visible: top %.1f bottom %.1f (vh %d) — the input the user must type into is clipped", m.InputTop, m.InputBottom, m.InnerHeight)
	mustTrue(t, m.FooterBottom <= float64(m.InnerHeight)+0.5, "footer pushed off-screen: bottom %.1f (vh %d)", m.FooterBottom, m.InnerHeight)
	mustTrue(t, m.ListboxClientH > 0, "listbox collapsed to %dpx — the flex column starved the scrolling region", m.ListboxClientH)
}

func checkPaletteTailReachable(t *testing.T, ctx context.Context) {
	t.Helper()
	var sr struct {
		ScrollTop  float64 `json:"scrollTop"`
		LastTop    float64 `json:"lastTop"`
		LastBottom float64 `json:"lastBottom"`
		ListTop    float64 `json:"listTop"`
		ListBottom float64 `json:"listBottom"`
		LastLabel  string  `json:"lastLabel"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const list = document.getElementById('command-palette-input-listbox'); list.scrollTop = list.scrollHeight; const lb = list.getBoundingClientRect();
		const opts = [...list.querySelectorAll('[role="option"]')].filter(o => o.getClientRects().length > 0); const last = opts[opts.length - 1]; const r = last.getBoundingClientRect();
		return {scrollTop: list.scrollTop, lastTop: r.top, lastBottom: r.bottom, listTop: lb.top, listBottom: lb.bottom, lastLabel: last.textContent.trim()}; })()`, &sr))
	mustTrue(t, sr.ScrollTop > 0, "listbox did not scroll (scrollTop=%.1f after jump-to-bottom) — the 80-command tail is unreachable", sr.ScrollTop)
	if sr.LastBottom > sr.ListBottom+0.5 || sr.LastTop < sr.ListTop-0.5 {
		t.Errorf("last command %q not scroll-reachable: option box [%.1f,%.1f] outside listbox [%.1f,%.1f]",
			sr.LastLabel, sr.LastTop, sr.LastBottom, sr.ListTop, sr.ListBottom)
	}
}

func savePaletteShot(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	var shot []byte
	chromedptest.MustDo(t, ctx, chromedptest.Into(&shot, chromedp.FullScreenshot(100)))
	fatalIf(t, len(shot) == 0, "empty screenshot")
	out := fmt.Sprintf("/tmp/gofastr-palette-%s.png", name)
	mustNoErr(t, os.WriteFile(out, shot, 0o644))
	t.Logf("screenshot: %s", out)
}

func TestCommandPaletteCloseBehaviorChromium(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 390, 844)
	openPalette(t, ctx, srv.URL, 390, 844)
	var aria struct {
		Label        string `json:"label"`
		Type         string `json:"type"`
		Visible      bool   `json:"visible"`
		InputFocused bool   `json:"inputFocused"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { const btn = document.querySelector('.fui-cmd-palette__close'); return {label: btn.getAttribute('aria-label') || '', type: btn.getAttribute('type') || '', visible: btn.offsetParent !== null, inputFocused: document.activeElement === document.getElementById('command-palette-input')}; })()`, &aria))
	mustTrue(t, aria.Label != "", "close button has no accessible name")
	mustTrue(t, aria.Type == "button", "close button type = %q, want button", aria.Type)
	mustTrue(t, aria.Visible, "close button is not rendered visibly")
	mustTrue(t, aria.InputFocused, "initial focus did not land on the input")
	var afterTab1, afterTab2 string
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Tab), chromedp.Sleep(50*time.Millisecond), chromedptest.EvalInto(`document.activeElement.className`, &afterTab1),
		chromedp.KeyEvent(kb.Tab), chromedp.Sleep(50*time.Millisecond), chromedptest.EvalInto(`document.activeElement.id`, &afterTab2),
	)
	failIf(t, !slices.Contains(strings.Fields(afterTab1), "fui-cmd-palette__close"), "Tab from input landed on %q, want the close button — the control is not in the focus order", afterTab1)
	mustTrue(t, afterTab2 == "command-palette-input", "Tab from close landed on %q, want wrap to the input — the focus trap no longer cycles", afterTab2)
	var closed, focusBack bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`.fui-cmd-palette__close`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const w = document.querySelector('[data-cui-widget="command-palette"]'); return !w || w.hidden || getComputedStyle(w).display === 'none'; })()`, &closed),
		chromedptest.EvalInto(`document.activeElement === document.getElementById('open')`, &focusBack),
	)
	mustTrue(t, closed, "clicking the close button did not dismiss the palette")
	mustTrue(t, focusBack, "focus was not restored to the opening trigger after close")
	var reopened bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.ID(`open`)), chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`), chromedp.Sleep(250*time.Millisecond),
		chromedptest.EvalInto(`(() => { const pal = document.querySelector('[data-cui-comp="ui-cmd-palette"]'); return !!pal && pal.offsetParent !== null; })()`, &reopened),
	)
	mustTrue(t, reopened, "palette did not reopen after close-button dismissal")
	var escClosed bool
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const w = document.querySelector('[data-cui-widget="command-palette"]'); return !w || w.hidden || getComputedStyle(w).display === 'none'; })()`, &escClosed),
	)
	mustTrue(t, escClosed, "Escape no longer dismisses the palette")
}

func TestCommandPaletteStaticFilteringPaintsOnlyMatchesChromium(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 390, 844)
	openPalette(t, ctx, srv.URL, 390, 844)
	var sheetRules int64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { const link = document.querySelector('link[data-cui-style="ui-cmd-palette"]'); return (link && link.sheet) ? link.sheet.cssRules.length : -1; })()`, &sheetRules))
	fatalIf(t, sheetRules <= 0, "palette stylesheet not applied (cssRules=%d) — the harness catalog points at an unserved URL; the painted-row assertions are meaningless without it", sheetRules)
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID(`command-palette-input`), "command 05"), chromedp.Sleep(300*time.Millisecond))
	measure := `		(() => { const list = document.getElementById('command-palette-input-listbox'); const opts = [...list.querySelectorAll('[role="option"]')]; let hiddenAttr = 0, painted = 0, firstPainted = '', lastPainted = '';
		for (const o of opts) { if (o.hidden) hiddenAttr++; if (o.getClientRects().length > 0) { painted++; if (!firstPainted) firstPainted = o.textContent.trim(); lastPainted = o.textContent.trim();
		} } return {total: opts.length, hiddenAttr, painted, firstPainted, lastPainted}; })()`
	var m struct {
		Total        int64  `json:"total"`
		HiddenAttr   int64  `json:"hiddenAttr"`
		Painted      int64  `json:"painted"`
		FirstPainted string `json:"firstPainted"`
		LastPainted  string `json:"lastPainted"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(measure, &m))
	t.Logf("filter \"command 05\": total=%d hiddenAttr=%d painted=%d first=%q last=%q", m.Total, m.HiddenAttr, m.Painted, m.FirstPainted, m.LastPainted)
	shot := func(name string) {
		var png []byte
		chromedptest.MustDo(t, ctx, chromedptest.Into(&png, chromedp.FullScreenshot(100)))
		out := "/tmp/gofastr-palette-filter-" + name + ".png"
		mustNoErr(t, os.WriteFile(out, png, 0o644))
		t.Logf("screenshot: %s", out)
	}
	shot("fine") // saved before assertions so a red run still records the render
	fatalIf(t, m.Total != 80, "fixture changed: %d options, want 80", m.Total)
	mustTrue(t, m.HiddenAttr == 70, "expected 70 options flagged hidden by the runtime, got %d", m.HiddenAttr)
	mustTrue(t, m.Painted == 10, "typing \"command 05\" must leave 10 painted rows, got %d — the [hidden] attribute is set but an author display rule is beating the UA default (#337)", m.Painted)
	if m.Painted == 10 {
		failIf(t, !strings.HasPrefix(m.FirstPainted, "Command 050") || !strings.HasPrefix(m.LastPainted, "Command 059"), "painted set is wrong: first=%q last=%q, want Command 050…Command 059", m.FirstPainted, m.LastPainted)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}}}))
		}),
		chromedp.Sleep(150*time.Millisecond),
	)
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(measure, &m))
	shot("coarse")
	mustTrue(t, m.Painted == 10, "coarse pointer (touch) must also leave 10 painted rows, got %d — the @media (pointer: coarse) display:flex rule beats the [hidden] guard", m.Painted)
}

func TestPaletteOpensOnItsCommandsChromium(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	var loaded bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL), chromedp.EmulateViewport(1280, 800), chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
		chromedptest.PollInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`, &loaded,
			chromedp.WithPollingTimeout(15*time.Second)),
	)
	var state struct {
		Focused  bool `json:"focused"`
		Expanded string
		Visible  bool `json:"visible"`
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const input = document.getElementById('command-palette-input'); const lb = document.getElementById('command-palette-input-listbox'); return {focused: document.activeElement === input, expanded: input.getAttribute('aria-expanded'), visible: !lb.hidden && lb.getBoundingClientRect().height > 0}; })()`, &state),
	)
	fatalIf(t, !state.Focused, "the palette did not focus its input: %+v", state)
	failIf(t, !state.Visible || state.Expanded != "true", "the palette opened on an empty list: %+v", state)
}

func TestPaletteReopensOnItsCommands(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	const listShown = `		(() => { const input = document.getElementById('command-palette-input'); const lb = document.getElementById('command-palette-input-listbox');
		return !!input && document.activeElement === input && input.getAttribute('aria-expanded') === 'true' &&
		!lb.hidden && [...lb.querySelectorAll('[role=option]')].filter(o => o.getClientRects().length).length === 80; })()`
	const closed = `!document.querySelector('[data-cui-widget="command-palette"]')`
	var ok bool
	poll := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedptest.PollInto(expr, &ok, chromedp.WithPollingTimeout(10*time.Second))
	}
	steps := []struct {
		name    string
		actions []chromedp.Action[chromedp.Void]
	}{
		{"first open", []chromedp.Action[chromedp.Void]{chromedp.Navigate(srv.URL), chromedp.EmulateViewport(1280, 800),
			chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Click(chromedp.ID(`open`)), poll(listShown)}},
		{"close", []chromedp.Action[chromedp.Void]{chromedp.KeyEvent(kb.Escape), poll(closed)}},
		{"reopen by click", []chromedp.Action[chromedp.Void]{chromedp.Click(chromedp.ID(`open`)), poll(listShown), chromedp.Sleep(300 * time.Millisecond), poll(listShown)}},
		{"trigger while open", []chromedp.Action[chromedp.Void]{chromedp.Evaluate[chromedp.Void](`document.getElementById('open').click()`),
			chromedp.Sleep(300 * time.Millisecond), poll(listShown)}},
	}
	for _, s := range steps {
		if err := chromedp.Do(ctx, s.actions...); err != nil {
			var state string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify((() => {
				const input = document.getElementById('command-palette-input');
				const lb = document.getElementById('command-palette-input-listbox');
				return input && {focused: document.activeElement === input, expanded: input.getAttribute('aria-expanded'), hidden: lb.hidden};
			})())`, &state))
			t.Fatalf("%s: %v (palette %s)", s.name, err, state)
		}
	}
}

func TestPaletteHidesKeyHintsOnTouch(t *testing.T) {
	srv := paletteTestServer(t)
	for _, tc := range []struct {
		name  string
		touch bool
		want  bool
	}{{"mouse", false, true}, {"touch", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := paletteChromeCtx(t, 390, 844)
			openPalette(t, ctx, srv.URL, 390, 844)
			var shown bool
			chromedptest.MustDo(t, ctx,
				chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: tc.touch}),
				chromedptest.EvalInto(`(() => { const h = document.querySelector('[data-cui-comp="ui-cmd-palette"] .fui-cmd-palette__hints'); return h.getBoundingClientRect().width > 0; })()`, &shown))
			mustTrue(t, shown == tc.want, "hints shown = %v, want %v", shown, tc.want)
		})
	}
}

func TestPaletteFooterStaysDownOnPhones(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 390, 844)
	openPalette(t, ctx, srv.URL, 390, 844)
	var m struct {
		FooterBottom float64 `json:"footerBottom"`
		Inner        float64 `json:"inner"`
		Rows         int     `json:"rows"`
	}
	chromedptest.MustDo(t, ctx,
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "Command 007"), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => ({ footerBottom: document.querySelector('[data-cui-comp="ui-cmd-palette"] .fui-cmd-palette__footer').getBoundingClientRect().bottom, inner: innerHeight, rows: document.querySelectorAll('#command-palette-input-listbox [role="option"]:not([hidden])').length, }))()`, &m),
	)
	fatalIf(t, m.Rows != 1, "the filter left %d rows, want 1", m.Rows)
	mustTrue(t, m.Inner-m.FooterBottom <= 1, "footer ends at %.0f of a %.0f-tall screen", m.FooterBottom, m.Inner)
}

func TestPaletteKeepsActiveOptionInView(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	openPalette(t, ctx, srv.URL, 1280, 800)
	const inView = `		(() => { const a = document.querySelector('#command-palette-input-listbox [role="option"].is-active'); if (!a) return 'no active option'; let box = a.parentElement;
		while (box && !(box.scrollHeight > box.clientHeight && /auto|scroll/.test(getComputedStyle(box).overflowY))) box = box.parentElement; if (!box) return 'no scroll container';
		const r = a.getBoundingClientRect(), b = box.getBoundingClientRect();
		return r.top >= b.top - 1 && r.bottom <= b.bottom + 1 ? 'ok' : a.textContent.trim().slice(0, 12) + ' at ' + Math.round(r.top) + ' outside ' + Math.round(b.top) + '-' + Math.round(b.bottom); })()`
	for _, step := range []struct {
		name  string
		key   string
		times int
	}{{"down past the fold", kb.ArrowDown, 30}, {"up across the wrap", kb.ArrowUp, 31}} {
		var got string
		actions := []chromedp.Action[chromedp.Void]{chromedp.Focus(chromedp.ID(`command-palette-input`))}
		for range step.times {
			actions = append(actions, chromedp.KeyEvent(step.key))
		}
		actions = append(actions, chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(inView, &got))
		chromedptest.MustDo(t, ctx, actions...)
		mustTrue(t, got == "ok", "%s: %s", step.name, got)
	}
}

func TestPaletteHoldsItsHeightWhileTyping(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	openPalette(t, ctx, srv.URL, 1280, 800)
	const height = `document.querySelector('[data-cui-comp="ui-cmd-palette"]').offsetHeight`
	var full, one, none float64
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(height, &full), chromedp.SendKeys(chromedp.ID(`command-palette-input`), "Command 007"), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(height, &one), chromedp.SendKeys(chromedp.ID(`command-palette-input`), "zzz"), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(height, &none),
	)
	failIf(t, one != full || none != full, "panel height %.0f with every command, %.0f with one, %.0f with none; want one height", full, one, none)
}

func TestPaletteEscapeClosesInOnePress(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	var loaded bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL), chromedp.EmulateViewport(1280, 800), chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
		chromedptest.PollInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`, &loaded,
			chromedp.WithPollingTimeout(15*time.Second)),
		chromedptest.PollInto(`document.getElementById('command-palette-input').getAttribute('aria-expanded') === 'true'`, &loaded,
			chromedp.WithPollingTimeout(5*time.Second)),
	)
	var closed bool
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const w = document.querySelector('[data-cui-widget="command-palette"]'); return !w || w.hidden || getComputedStyle(w).display === 'none'; })()`, &closed),
	)
	mustTrue(t, closed, "one Escape with the result list shown left the palette open")
}

func paletteRPCTestServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	_, pal := CommandPalette(CommandPaletteConfig{
		Commands: []PaletteCommand{{Label: "Recent invoice", Href: "/invoices/1", Meta: "Recent"}},
		RPCPath:  "/palette/search", DebounceMs: 20, FallbackHref: "/search",
	})
	r := router.New()
	widget.MountBuilder(r, pal)
	widget.MountRuntime(r)
	th := theme.Default()
	mux := http.NewServeMux()
	mux.HandleFunc("/palette/search", func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, PaletteResults(req.Context(), "command-palette", []PaletteCommand{{Label: "Invoice #99", Href: "/invoices/99", Meta: "Match"}}, ""))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/__gofastr/comp/"):
			name := strings.TrimSuffix(path.Base(req.URL.Path), ".css")
			e, ok := registry.Lookup(name)
			if !ok {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = fmt.Fprint(w, e.CSSFor(th))
		case req.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><style>`+th.CSSCustomProperties()+`</style>
<script type="application/json" id="gofastr-catalog">
{"ui-cmd-palette":{"stylePath":"/__gofastr/comp/ui-cmd-palette.css","version":"test","loadMode":"auto"}}
</script>
<button id="open" type="button" data-cui-open="command-palette">Open palette</button>
`+widget.RuntimeTag())
		default:
			r.ServeHTTP(w, req)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestPaletteCommandsSeedRPCOpenAndSearch(t *testing.T) {
	var hits atomic.Int32
	srv := paletteRPCTestServer(t, &hits)
	ctx := paletteChromeCtx(t, 1280, 800)
	openPalette(t, ctx, srv.URL, 1280, 800)
	var seeded bool
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`document.querySelector('#command-palette-input-listbox [data-value="Recent invoice"]') !== null`, &seeded),
		chromedp.Click(chromedp.ID(`command-palette-input`)), chromedp.Sleep(150*time.Millisecond),
	)
	fatalIf(t, !seeded, "SSR initial command was not rendered on open")
	if n := hits.Load(); n != 0 {
		t.Fatalf("RPC endpoint received %d calls before typing, want 0", n)
	}
	var swapped bool
	chromedptest.MustDo(t, ctx,
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "99"),
		chromedptest.PollInto(`document.querySelector('#command-palette-input-listbox [data-value="Invoice #99"]') !== null && document.querySelector('#command-palette-input-listbox [data-value="Recent invoice"]') === null`, &swapped,
			chromedp.WithPollingTimeout(5*time.Second)),
	)
}

func TestAutoHideRailWidensOnFocus(t *testing.T) {
	page := component.RenderComponent(Sidebar(SidebarConfig{
		Title: "App", Variant: SidebarAutoHide,
		Items:  []SidebarItem{{Label: "Overview", Href: "/"}, {Label: "Customers", Href: "/customers"}},
		Footer: "<a href=\"/logout\">Sign out</a>",
	}))
	css := sidebarStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0;display:flex;min-height:100vh}%s
%s</style>%s<main>content</main>`, theme.Default().CSSCustomProperties(), css, string(page)))
	ctx := chromiumCtx(t)
	const width = `getComputedStyle(document.querySelector('.fui-sidebar__inline')).width`
	var rest, revealed string
	const titleDisplay = `getComputedStyle(document.querySelector('.fui-sidebar__title')).display`
	var titleRest, titleRevealed string
	var restShot, revealedShot []byte
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL), chromedp.EmulateViewport(1280, 800),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('.fui-sidebar__inline a')`,
			chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedptest.EvalInto(width, &rest), chromedptest.EvalInto(titleDisplay, &titleRest), chromedptest.Into(&restShot, chromedp.CaptureScreenshot()),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.fui-sidebar__inline a').focus()`), chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(width, &revealed), chromedptest.EvalInto(titleDisplay, &titleRevealed), chromedptest.Into(&revealedShot, chromedp.CaptureScreenshot()),
	)
	if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "sidebar-autohide-rest.png"), restShot, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "sidebar-autohide-revealed.png"), revealedShot, 0o600)
	}
	mustTrue(t, rest == "64px", "auto-hide rail at rest should be 64px wide, got %v", rest)
	mustTrue(t, revealed == "220px", "auto-hide rail should widen to 220px on focus-within, got %v (rest %v)", revealed, rest)
	mustTrue(t, titleRest == "none", "auto-hide rail at rest should hide the title, got display %q", titleRest)
	mustTrue(t, titleRevealed != "none", "auto-hide reveal should show the title again, got display %q", titleRevealed)
}

func TestCompactSidebarFitsNarrowColumn(t *testing.T) {
	nav, err := component.SafeRenderCtx(context.Background(), Sidebar(SidebarConfig{
		NavLabel: "Help", Compact: true, CurrentPath: "/help/long",
		Items: []SidebarItem{
			{Label: "Articles", Open: true, Children: []SidebarItem{{Label: "Organizing work into projects and shared team spaces", Href: "/help/long"}, {Label: "Short", Href: "/help/short"}}},
		},
	}))
	mustNoErr(t, err)
	th := theme.Default()
	css := th.CSSCustomProperties() + sidebarStyle.Entry().CSSFor(th)
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0;font-family:sans-serif}.rail{width:13rem;overflow:hidden}</style>
<style>%s</style><div class="rail">%s</div>`, css, string(nav)))
	ctx := chromiumCtx(t, chromedp.WindowSize(1280, 800))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`		(() => { const rail = document.querySelector('.rail').getBoundingClientRect(); const inline = document.querySelector('.fui-sidebar__inline').getBoundingClientRect();
		const label = document.querySelector('a[href="/help/long"] .fui-sidebar__label'); const r = label.getBoundingClientRect(); const line = parseFloat(getComputedStyle(label).lineHeight) || 20;
		return {railRight: rail.right, inlineRight: inline.right, labelRight: r.right, labelWidth: r.width, lines: Math.round(r.height / line)}; })()`, &m),
	)
	fatalIf(t, m["labelWidth"] < 20, "rail did not lay out (label width %.0f)", m["labelWidth"])
	mustTrue(t, m["inlineRight"] <= m["railRight"]+0.5, "the compact sidebar spills %.0fpx past its 13rem column", m["inlineRight"]-m["railRight"])
	mustTrue(t, m["labelRight"] <= m["railRight"]+0.5, "a long link label runs %.0fpx past the column and is clipped; it should wrap", m["labelRight"]-m["railRight"])
	mustTrue(t, m["lines"] >= 2, "the long label sits on %.0f line(s); at 13rem it should wrap", m["lines"])
}

func TestCompactSidebarGroupsShowHierarchy(t *testing.T) {
	nav, err := component.SafeRenderCtx(context.Background(), Sidebar(SidebarConfig{
		NavLabel: "Help", Compact: true, CurrentPath: "/help/b",
		Items: []SidebarItem{
			{Label: "Getting started", Open: true, Children: []SidebarItem{{Label: "Article A", Href: "/help/a"}, {Label: "Article B", Href: "/help/b"}}},
			{Label: "Account", Open: true, Children: []SidebarItem{{Label: "Article C", Href: "/help/c"}}},
		},
	}))
	mustNoErr(t, err)
	th := theme.Default()
	css := th.CSSCustomProperties() + sidebarStyle.Entry().CSSFor(th)
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0;font-family:sans-serif}.rail{width:260px}</style>
<style>%s</style><div class="rail">%s</div>`, css, string(nav)))
	ctx := chromiumCtx(t, chromedp.WindowSize(1280, 800))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`		(() => { const inline = document.querySelector('.fui-sidebar__inline'); const sum = inline.querySelector('.fui-sidebar__group > summary'); const label = el => el.querySelector('.fui-sidebar__label');
		const child = inline.querySelector('.fui-sidebar__sublist a[href="/help/a"]'); const cur = inline.querySelector('.fui-sidebar__sublist a[aria-current="page"]');
		return { sumWeight: parseFloat(getComputedStyle(sum).fontWeight), childWeight: parseFloat(getComputedStyle(child).fontWeight), sumLeft: label(sum).getBoundingClientRect().left, childLeft: label(child).getBoundingClientRect().left, childWidth: child.getBoundingClientRect().width, curFound: cur ? 1 : 0, };
		})()`, &m),
	)
	fatalIf(t, m["childWidth"] < 20 || m["curFound"] != 1, "rail did not lay out (child width %.0f, current link found %.0f)", m["childWidth"], m["curFound"])
	mustTrue(t, m["sumWeight"] > m["childWeight"], "group label weight %.0f is not heavier than its links (%.0f); groups read as links", m["sumWeight"], m["childWeight"])
	mustTrue(t, m["childLeft"]-m["sumLeft"] >= 8, "a group's link text starts %.1fpx right of the group label; want an indent of at least 8px", m["childLeft"]-m["sumLeft"])
}

func TestDrawerBreakpointLGMovesTheSwitch(t *testing.T) {
	rendered := renderSidebarPerBreakpoint(t)
	css := sidebarStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(serveSidebarAtBreakpoint(rendered, css))
	defer srv.Close()
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox)...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 90*time.Second)
	defer cancelTimeout()
	posture := func(bp string, width int64) (inline, trigger string) {
		return sidebarPosture(t, ctx, srv.URL, bp, width)
	}
	if inline, trigger := posture("", 900); inline == "none" || trigger != "none" {
		t.Errorf("default at 900px: inline column should show and trigger hide, got inline=%q trigger=%q", inline, trigger)
	}
	if inline, trigger := posture("lg", 900); inline != "none" || trigger == "none" {
		t.Errorf("lg at 900px: trigger should show and inline column hide, got inline=%q trigger=%q", inline, trigger)
	}
	for _, bp := range []string{"", "lg"} {
		if inline, trigger := posture(bp, 1280); inline == "none" || trigger != "none" {
			t.Errorf("bp=%q at 1280px: inline column should show and trigger hide, got inline=%q trigger=%q", bp, inline, trigger)
		}
	}
	for _, bp := range []string{"", "lg"} {
		if inline, trigger := posture(bp, 600); inline != "none" || trigger == "none" {
			t.Errorf("bp=%q at 600px: trigger should show and inline column hide, got inline=%q trigger=%q", bp, inline, trigger)
		}
	}
}

func serveSidebarAtBreakpoint(rendered map[StackBreakpoint]string, css string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bp := StackBreakpoint(r.URL.Query().Get("bp"))
		body := rendered[StackBelowMD]
		if bp == StackBelowLG {
			body = rendered[StackBelowLG]
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><head><style>" + css + "</style></head><body>" + body + "</body></html>"))
	}
}

func sidebarPosture(t *testing.T, ctx context.Context, url, bp string, width int64) (inline, trigger string) {
	t.Helper()
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(width, 800), chromedp.Navigate(url+"/?bp="+bp),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('.fui-sidebar__inline a')`,
			chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-sidebar__inline')).display`, &inline),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-sidebar__hamburger')).display`, &trigger),
	); err != nil {
		t.Fatalf("chromedp (%s at %d): %v", bp, width, err)
	}
	return inline, trigger
}

func renderSidebarPerBreakpoint(t *testing.T) map[StackBreakpoint]string {
	t.Helper()
	cfgFor := func(bp StackBreakpoint) SidebarConfig {
		return SidebarConfig{NavLabel: "Projects", DrawerBreakpoint: bp, Items: []SidebarItem{{Label: "Project", Href: "/workspace"}}}
	}
	rendered := map[StackBreakpoint]string{}
	for _, bp := range []StackBreakpoint{StackBelowMD, StackBelowLG} {
		html, err := component.SafeRenderCtx(context.Background(), Sidebar(cfgFor(bp)))
		fatalIf(t, err != nil, "sidebar render: %v", err)
		rendered[bp] = string(html)
	}
	return rendered
}
