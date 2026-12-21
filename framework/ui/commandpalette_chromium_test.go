//go:build chromium

package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// Hard rule 9: dialog bounding is layout — a DOM dump cannot see that a
// tall command list pushed the palette's input past the top of a phone
// screen. These tests boot the REAL widget runtime (router-mounted
// palette + runtime.js, exactly what a host serves), open it at mobile
// and pathologically-short desktop viewports, and measure geometry.

// paletteTestServer mounts an 80-command palette on a real router
// plus the widget runtime, serving everything a page needs to boot:
// the runtime script, the widget chrome/style endpoints, and the
// per-component CSS the runtime lazily fetches. 80 rows: at headless
// Chrome's ~18px/row this stacks ~1.4k px of list — comfortably taller
// than the 844px viewport, so the bound is actually exercised (the
// anti-vacuity check enforces it).
func paletteTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	commands := make([]PaletteCommand, 80)
	for i := range commands {
		commands[i] = PaletteCommand{
			Label: fmt.Sprintf("Command %03d — jump to the thing", i+1),
			Href:  fmt.Sprintf("/cmd/%03d", i+1),
			Meta:  fmt.Sprintf("/cmd/%03d", i+1),
		}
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
			// Component CSS endpoint (registry.RegisterStyle sheets).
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

// paletteChromeCtx boots headless Chrome for the given viewport. The
// emulation override (not WindowSize, which headless does not honor)
// pins the layout viewport so the 540px media query and dvh units
// resolve against real pixels.
func paletteChromeCtx(t *testing.T, w, h int64) context.Context {
	t.Helper()
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], // A cold Chrome start on a shared runner can take longer than
			// chromedp's 20s default wait for the DevTools websocket URL, which
			// surfaces as "websocket url timeout reached" and looks like a test
			// failure rather than a slow launch. The cmd/gofastr chromedp tests
			// already raise it to 90s; these did not.
			chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second),
			chromedp.NoSandbox)...)
	t.Cleanup(cancelAlloc)
	ctx, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(cancelTimeout)
	return ctx
}

// openPalette navigates, pins the viewport, opens the palette via the
// trigger, and waits for the widget + combobox runtime to settle: the
// combobox module loaded and the static listbox open.
func openPalette(t *testing.T, ctx context.Context, url string, vw, vh int64) {
	t.Helper()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url),
		chromedp.EmulateViewport(vw, vh),
		chromedp.WaitVisible(chromedp.ID(`open`)),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
	); err != nil {
		t.Fatalf("open palette: %v", err)
	}
	// The combobox module is demand-loaded when the runtime scans the
	// freshly inserted widget; wait for it before driving the input.
	var comboLoaded bool
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`, &comboLoaded,
			chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*1e6)),
	); err != nil {
		var loaded string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify((window.__gofastr&&window.__gofastr.loadedModules)||{})`, &loaded))
		t.Fatalf("combobox module never loaded (loaded=%s): %v", loaded, err)
	}
	// The arrival pass opens the list on the focused input
	// (TestPaletteOpensOnItsCommandsChromium); ArrowDown then
	// highlights the first row, the state these tests measure.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('command-palette-input').focus()`),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.WaitVisible(chromedp.ID(`command-palette-input-listbox`)),
		chromedp.Sleep(250*time.Millisecond),
		// The overlay opens with a spring easing that overshoots; measure the settled layout.
		chromedp.Evaluate[chromedp.Void](`Promise.all(document.getAnimations().filter(a => a.effect?.getTiming().iterations !== Infinity).map(a => a.finished)).then(() => true)`,
			chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("open listbox: %v", err)
	}
}

// TestCommandPaletteBoundedDialogChromium renders an 80-command palette
// whose untruncated list is several viewports tall and asserts the
// dialog stays inside the viewport with its input and footer visible
// and the list scrolling inside the remaining space. The 1280x240
// subtest engages the desktop max-block-size guard: with the listbox
// capped at 50vh=120px, form+list+footer exceed the 208px available, so
// only the dialog-level cap can keep the palette on screen.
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

// paletteViewport is a viewport to open the palette in, the most the
// palette may be tall there, and whether to save a screenshot.
type paletteViewport struct {
	name         string
	w, h         int64
	wantShot     bool
	heightBudget float64 // max palette height: vh, or vh - 2*spacing-lg when centered
}

// checkPaletteBounds checks that the open palette's 80 commands are
// taller than the viewport and that the dialog, at most heightBudget
// tall, keeps its input and footer on screen with the list scrolling
// in the space between.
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
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const pal = document.querySelector('[data-cui-comp="ui-cmd-palette"]');
		const r = pal.getBoundingClientRect();
		const input = document.getElementById('command-palette-input').getBoundingClientRect();
		const footer = pal.querySelector('.fui-cmd-palette__footer').getBoundingClientRect();
		const list = document.getElementById('command-palette-input-listbox');
		return {innerHeight: window.innerHeight,
			paletteTop: r.top, paletteBottom: r.bottom, paletteHeight: r.height,
			inputTop: input.top, inputBottom: input.bottom,
			footerBottom: footer.bottom,
			listboxScrollH: list.scrollHeight, listboxClientH: list.clientHeight,
			options: list.querySelectorAll('[role="option"]').length};
	})()`, &m))

	// Anti-vacuity: the fixture must actually stress the guard.
	if m.Options < 80 {
		t.Fatalf("expected >= 80 options, saw %d", m.Options)
	}
	if m.ListboxScrollH <= m.InnerHeight {
		t.Fatalf("fixture too weak: listbox scrollHeight %d <= viewport %d; the list is not taller than the screen", m.ListboxScrollH, m.InnerHeight)
	}

	if m.PaletteTop < -0.5 || m.PaletteBottom > float64(m.InnerHeight)+0.5 {
		t.Errorf("palette escapes viewport: top %.1f bottom %.1f (vh %d)", m.PaletteTop, m.PaletteBottom, m.InnerHeight)
	}
	if m.PaletteHeight > heightBudget+1 {
		t.Errorf("palette height %.1f exceeds budget %.0f", m.PaletteHeight, heightBudget)
	}
	if m.InputTop < -0.5 || m.InputBottom > float64(m.InnerHeight)+0.5 {
		t.Errorf("input not fully visible: top %.1f bottom %.1f (vh %d) — the input the user must type into is clipped", m.InputTop, m.InputBottom, m.InnerHeight)
	}
	if m.FooterBottom > float64(m.InnerHeight)+0.5 {
		t.Errorf("footer pushed off-screen: bottom %.1f (vh %d)", m.FooterBottom, m.InnerHeight)
	}
	if m.ListboxClientH <= 0 {
		t.Errorf("listbox collapsed to %dpx — the flex column starved the scrolling region", m.ListboxClientH)
	}
}

// checkPaletteTailReachable scrolls the palette's list to the bottom
// and checks that its last command lands inside the list's box.
func checkPaletteTailReachable(t *testing.T, ctx context.Context) {
	t.Helper()
	// Scroll-reachability: bounds alone don't make the tail of an
	// 80-command list usable — the listbox must be the scrolling
	// region. Jump to the bottom and require the LAST painted
	// option to land inside the listbox's visible box. If
	// overflow-y is lost (content pushing the dialog instead),
	// scrollTop stays 0 and the last row sits far below the fold.
	var sr struct {
		ScrollTop  float64 `json:"scrollTop"`
		LastTop    float64 `json:"lastTop"`
		LastBottom float64 `json:"lastBottom"`
		ListTop    float64 `json:"listTop"`
		ListBottom float64 `json:"listBottom"`
		LastLabel  string  `json:"lastLabel"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const list = document.getElementById('command-palette-input-listbox');
		list.scrollTop = list.scrollHeight;
		const lb = list.getBoundingClientRect();
		const opts = [...list.querySelectorAll('[role="option"]')].filter(o => o.getClientRects().length > 0);
		const last = opts[opts.length - 1];
		const r = last.getBoundingClientRect();
		return {scrollTop: list.scrollTop, lastTop: r.top, lastBottom: r.bottom,
			listTop: lb.top, listBottom: lb.bottom, lastLabel: last.textContent.trim()};
	})()`, &sr))
	if sr.ScrollTop <= 0 {
		t.Errorf("listbox did not scroll (scrollTop=%.1f after jump-to-bottom) — the 80-command tail is unreachable", sr.ScrollTop)
	}
	if sr.LastBottom > sr.ListBottom+0.5 || sr.LastTop < sr.ListTop-0.5 {
		t.Errorf("last command %q not scroll-reachable: option box [%.1f,%.1f] outside listbox [%.1f,%.1f]",
			sr.LastLabel, sr.LastTop, sr.LastBottom, sr.ListTop, sr.ListBottom)
	}
}

// savePaletteShot saves a screenshot of the open palette under name.
func savePaletteShot(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	var shot []byte
	chromedptest.MustDo(t, ctx, chromedptest.Into(&shot, chromedp.FullScreenshot(100)))
	if len(shot) == 0 {
		t.Fatal("empty screenshot")
	}
	out := fmt.Sprintf("/tmp/gofastr-palette-%s.png", name)
	if err := os.WriteFile(out, shot, 0o644); err != nil {
		t.Fatalf("save screenshot: %v", err)
	}
	t.Logf("screenshot: %s", out)
}

// TestCommandPaletteCloseBehaviorChromium drives the visible close
// control end-to-end through the real widget runtime: it renders with
// an accessible name, dismisses the palette, returns focus to the
// trigger, keeps the focus trap cycling with the new control in the
// DOM, and the palette reopens afterwards.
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
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const btn = document.querySelector('.fui-cmd-palette__close');
		return {label: btn.getAttribute('aria-label') || '',
			type: btn.getAttribute('type') || '',
			visible: btn.offsetParent !== null,
			inputFocused: document.activeElement === document.getElementById('command-palette-input')};
	})()`, &aria)); err != nil {
		t.Fatal(err)
	}
	if aria.Label == "" {
		t.Error("close button has no accessible name")
	}
	if aria.Type != "button" {
		t.Errorf("close button type = %q, want button", aria.Type)
	}
	if !aria.Visible {
		t.Error("close button is not rendered visibly")
	}
	if !aria.InputFocused {
		t.Error("initial focus did not land on the input")
	}

	// Focus trap with the new control in the DOM: the palette's
	// tabbables are [input, close]. Tab from the input must land on
	// the close button (it is IN the focus order); Tab from close must
	// wrap back to the input (the trap still cycles and close is the
	// last node). A button outside the order, or a trap broken by the
	// new control, fails one of the two.
	var afterTab1, afterTab2 string
	if err := chromedp.Do(ctx,
		chromedp.KeyEvent(kb.Tab),
		chromedp.Sleep(50*time.Millisecond),
		chromedptest.EvalInto(`document.activeElement.className`, &afterTab1),
		chromedp.KeyEvent(kb.Tab),
		chromedp.Sleep(50*time.Millisecond),
		chromedptest.EvalInto(`document.activeElement.id`, &afterTab2),
	); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Fields(afterTab1), "fui-cmd-palette__close") {
		t.Errorf("Tab from input landed on %q, want the close button — the control is not in the focus order", afterTab1)
	}
	if afterTab2 != "command-palette-input" {
		t.Errorf("Tab from close landed on %q, want wrap to the input — the focus trap no longer cycles", afterTab2)
	}

	// Dismiss via the close control, then check focus restore + reopen.
	var closed, focusBack bool
	if err := chromedp.Do(ctx,
		chromedp.Click(`.fui-cmd-palette__close`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const w = document.querySelector('[data-cui-widget="command-palette"]');
			return !w || w.hidden || getComputedStyle(w).display === 'none';
		})()`, &closed),
		chromedptest.EvalInto(`document.activeElement === document.getElementById('open')`, &focusBack),
	); err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Error("clicking the close button did not dismiss the palette")
	}
	if !focusBack {
		t.Error("focus was not restored to the opening trigger after close")
	}

	// Reopen: dismissal must not have destroyed the widget.
	var reopened bool
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const pal = document.querySelector('[data-cui-comp="ui-cmd-palette"]');
			return !!pal && pal.offsetParent !== null;
		})()`, &reopened),
	); err != nil {
		t.Fatal(err)
	}
	if !reopened {
		t.Error("palette did not reopen after close-button dismissal")
	}

	// Escape still closes (preserved affordance).
	var escClosed bool
	if err := chromedp.Do(ctx,
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const w = document.querySelector('[data-cui-widget="command-palette"]');
			return !w || w.hidden || getComputedStyle(w).display === 'none';
		})()`, &escClosed),
	); err != nil {
		t.Fatal(err)
	}
	if !escClosed {
		t.Error("Escape no longer dismisses the palette")
	}
}

// TestCommandPaletteStaticFilteringPaintsOnlyMatchesChromium guards the
// palette's primary interaction: typing filters the static command list.
// The assertion counts PAINTED rows (client rects), never `hidden`
// attributes. combobox.js sets opt.hidden correctly, but the combobox
// stylesheet's `[role="option"] { display: block }` is author-origin and
// beats the UA `[hidden] { display: none }` regardless of specificity —
// an attribute-level assertion passes while every row stays painted
// (#337). The same sheet re-sets display:flex on options under
// @media (pointer: coarse), so the test re-measures under emulated
// coarse pointer: the [hidden] guard must hold in both environments.
func TestCommandPaletteStaticFilteringPaintsOnlyMatchesChromium(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 390, 844)
	openPalette(t, ctx, srv.URL, 390, 844)

	// Harness guard: the palette's own stylesheet must actually load.
	// Since the palette renders through headless.Combobox it carries no
	// combobox sheet; ui-cmd-palette styles the list and its options, so
	// that is the author sheet whose display rules could beat [hidden].
	// A catalog pointing at an unserved URL once left every palette test
	// running with no CSS at all, invisible to every other assertion.
	var sheetRules int64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const link = document.querySelector('link[data-cui-style="ui-cmd-palette"]');
		return (link && link.sheet) ? link.sheet.cssRules.length : -1;
	})()`, &sheetRules))
	if sheetRules <= 0 {
		t.Fatalf("palette stylesheet not applied (cssRules=%d) — the harness catalog points at an unserved URL; the painted-row assertions are meaningless without it", sheetRules)
	}

	// "command 05" matches Command 050–059: 10 of 80 options.
	chromedptest.MustDo(t, ctx,
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "command 05"),
		chromedp.Sleep(300*time.Millisecond),
	)

	measure := `(() => {
		const list = document.getElementById('command-palette-input-listbox');
		const opts = [...list.querySelectorAll('[role="option"]')];
		let hiddenAttr = 0, painted = 0, firstPainted = '', lastPainted = '';
		for (const o of opts) {
			if (o.hidden) hiddenAttr++;
			if (o.getClientRects().length > 0) {
				painted++;
				if (!firstPainted) firstPainted = o.textContent.trim();
				lastPainted = o.textContent.trim();
			}
		}
		return {total: opts.length, hiddenAttr, painted, firstPainted, lastPainted};
	})()`
	var m struct {
		Total        int64  `json:"total"`
		HiddenAttr   int64  `json:"hiddenAttr"`
		Painted      int64  `json:"painted"`
		FirstPainted string `json:"firstPainted"`
		LastPainted  string `json:"lastPainted"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(measure, &m))
	t.Logf("filter \"command 05\": total=%d hiddenAttr=%d painted=%d first=%q last=%q",
		m.Total, m.HiddenAttr, m.Painted, m.FirstPainted, m.LastPainted)

	shot := func(name string) {
		var png []byte
		chromedptest.MustDo(t, ctx, chromedptest.Into(&png, chromedp.FullScreenshot(100)))
		out := "/tmp/gofastr-palette-filter-" + name + ".png"
		if err := os.WriteFile(out, png, 0o644); err != nil {
			t.Fatalf("save screenshot: %v", err)
		}
		t.Logf("screenshot: %s", out)
	}
	shot("fine") // saved before assertions so a red run still records the render

	if m.Total != 80 {
		t.Fatalf("fixture changed: %d options, want 80", m.Total)
	}
	if m.HiddenAttr != 70 {
		t.Errorf("expected 70 options flagged hidden by the runtime, got %d", m.HiddenAttr)
	}
	if m.Painted != 10 {
		t.Errorf("typing \"command 05\" must leave 10 painted rows, got %d — the [hidden] attribute is set but an author display rule is beating the UA default (#337)", m.Painted)
	}
	if m.Painted == 10 {
		if !strings.HasPrefix(m.FirstPainted, "Command 050") || !strings.HasPrefix(m.LastPainted, "Command 059") {
			t.Errorf("painted set is wrong: first=%q last=%q, want Command 050…Command 059", m.FirstPainted, m.LastPainted)
		}
	}

	// Coarse pointer re-check: the combobox sheet sets display:flex on
	// options inside @media (pointer: coarse). If the [hidden] guard
	// doesn't out-specify THAT rule too, phones filter nothing while
	// desktop works.
	chromedptest.MustDo(t, ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}}}))
		}),
		chromedp.Sleep(150*time.Millisecond),
	)
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(measure, &m))
	shot("coarse")
	if m.Painted != 10 {
		t.Errorf("coarse pointer (touch) must also leave 10 painted rows, got %d — the @media (pointer: coarse) display:flex rule beats the [hidden] guard", m.Painted)
	}
}

// TestPaletteOpensOnItsCommandsChromium: opening a Commands palette
// shows its list at once. The widget focuses the input before the
// combobox module binds, so no focusin reaches the module; its arrival
// pass opens a static list whose input already has focus.
func TestPaletteOpensOnItsCommandsChromium(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	var loaded bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.EmulateViewport(1280, 800),
		chromedp.WaitVisible(chromedp.ID(`open`)),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
		chromedptest.PollInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`, &loaded,
			chromedp.WithPollingTimeout(15*time.Second)),
	); err != nil {
		t.Fatalf("open palette: %v", err)
	}
	var state struct {
		Focused  bool `json:"focused"`
		Expanded string
		Visible  bool `json:"visible"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const input = document.getElementById('command-palette-input');
			const lb = document.getElementById('command-palette-input-listbox');
			return {focused: document.activeElement === input, expanded: input.getAttribute('aria-expanded'),
				visible: !lb.hidden && lb.getBoundingClientRect().height > 0};
		})()`, &state),
	); err != nil {
		t.Fatal(err)
	}
	if !state.Focused {
		t.Fatalf("the palette did not focus its input: %+v", state)
	}
	if !state.Visible || state.Expanded != "true" {
		t.Errorf("the palette opened on an empty list: %+v", state)
	}
}

// TestPaletteReopensOnItsCommands: a palette closed and opened again
// by a reader's click shows its list, and its trigger clicked while it
// is open (the shortcut does that) leaves the list shown. The second
// open mounts cached chrome in the microtasks a trusted click runs
// between listeners, so the combobox's outside-click listener heard
// the opening click after the list opened and closed it.
func TestPaletteReopensOnItsCommands(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	const listShown = `(() => {
		const input = document.getElementById('command-palette-input');
		const lb = document.getElementById('command-palette-input-listbox');
		return !!input && document.activeElement === input && input.getAttribute('aria-expanded') === 'true' &&
			!lb.hidden && [...lb.querySelectorAll('[role=option]')].filter(o => o.getClientRects().length).length === 80;
	})()`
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

// TestPaletteHidesKeyHintsOnTouch: a touch screen has no arrow keys or
// Esc to hint at, so the footer keeps only its close button there; a
// mouse-and-keyboard screen keeps the hints.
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
			// After openPalette: EmulateViewport switches touch off.
			var shown bool
			if err := chromedp.Do(ctx,
				chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: tc.touch}),
				chromedptest.EvalInto(`(() => {
				const h = document.querySelector('[data-cui-comp="ui-cmd-palette"] .fui-cmd-palette__hints');
				return h.getBoundingClientRect().width > 0;
			})()`, &shown)); err != nil {
				t.Fatal(err)
			}
			if shown != tc.want {
				t.Errorf("hints shown = %v, want %v", shown, tc.want)
			}
		})
	}
}

// TestPaletteFooterStaysDownOnPhones: the phone palette fills the
// screen, and a list filtered to one row leaves its footer (the close
// button) at the bottom edge, not floating under the row.
func TestPaletteFooterStaysDownOnPhones(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 390, 844)
	openPalette(t, ctx, srv.URL, 390, 844)
	var m struct {
		FooterBottom float64 `json:"footerBottom"`
		Inner        float64 `json:"inner"`
		Rows         int     `json:"rows"`
	}
	if err := chromedp.Do(ctx,
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "Command 007"),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => ({
			footerBottom: document.querySelector('[data-cui-comp="ui-cmd-palette"] .fui-cmd-palette__footer').getBoundingClientRect().bottom,
			inner: innerHeight,
			rows: document.querySelectorAll('#command-palette-input-listbox [role="option"]:not([hidden])').length,
		}))()`, &m),
	); err != nil {
		t.Fatal(err)
	}
	if m.Rows != 1 {
		t.Fatalf("the filter left %d rows, want 1", m.Rows)
	}
	if m.Inner-m.FooterBottom > 1 {
		t.Errorf("footer ends at %.0f of a %.0f-tall screen", m.FooterBottom, m.Inner)
	}
}

// Arrow keys move the active option past the list's visible rows; the
// list scrolls to keep it in sight, down past the fold and up across
// the wrap to the last row.
func TestPaletteKeepsActiveOptionInView(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	openPalette(t, ctx, srv.URL, 1280, 800)
	const inView = `(() => {
		const a = document.querySelector('#command-palette-input-listbox [role="option"].is-active');
		if (!a) return 'no active option';
		let box = a.parentElement;
		while (box && !(box.scrollHeight > box.clientHeight && /auto|scroll/.test(getComputedStyle(box).overflowY))) box = box.parentElement;
		if (!box) return 'no scroll container';
		const r = a.getBoundingClientRect(), b = box.getBoundingClientRect();
		return r.top >= b.top - 1 && r.bottom <= b.bottom + 1 ? 'ok' : a.textContent.trim().slice(0, 12) + ' at ' + Math.round(r.top) + ' outside ' + Math.round(b.top) + '-' + Math.round(b.bottom);
	})()`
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
		if err := chromedp.Do(ctx, actions...); err != nil {
			t.Fatal(err)
		}
		if got != "ok" {
			t.Errorf("%s: %s", step.name, got)
		}
	}
}

// The panel keeps one height while the reader types: a filter that
// leaves one row does not shrink it, so the input and footer stay put.
func TestPaletteHoldsItsHeightWhileTyping(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	openPalette(t, ctx, srv.URL, 1280, 800)
	// offsetHeight, not getBoundingClientRect: the overlay scales in from
	// 0.96, and a rect read mid-animation (a slow CI runner) reads 461 of 480.
	const height = `document.querySelector('[data-cui-comp="ui-cmd-palette"]').offsetHeight`
	var full, one, none float64
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(height, &full),
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "Command 007"),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(height, &one),
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "zzz"),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(height, &none),
	); err != nil {
		t.Fatal(err)
	}
	if one != full || none != full {
		t.Errorf("panel height %.0f with every command, %.0f with one, %.0f with none; want one height", full, one, none)
	}
}

// The palette's result list is the dialog's own content, not a popup
// over it: one Escape closes the palette even while the list is shown.
// A combobox inside some other dialog keeps Escape for its popup list.
func TestPaletteEscapeClosesInOnePress(t *testing.T) {
	srv := paletteTestServer(t)
	ctx := paletteChromeCtx(t, 1280, 800)
	var loaded bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.EmulateViewport(1280, 800),
		chromedp.WaitVisible(chromedp.ID(`open`)),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.WaitVisible(`[data-cui-comp="ui-cmd-palette"]`),
		chromedptest.PollInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`, &loaded,
			chromedp.WithPollingTimeout(15*time.Second)),
		chromedptest.PollInto(`document.getElementById('command-palette-input').getAttribute('aria-expanded') === 'true'`, &loaded,
			chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("open palette: %v", err)
	}
	var closed bool
	if err := chromedp.Do(ctx,
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const w = document.querySelector('[data-cui-widget="command-palette"]');
			return !w || w.hidden || getComputedStyle(w).display === 'none';
		})()`, &closed),
	); err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Error("one Escape with the result list shown left the palette open")
	}
}

func paletteRPCTestServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	_, pal := CommandPalette(CommandPaletteConfig{
		Commands:     []PaletteCommand{{Label: "Recent invoice", Href: "/invoices/1", Meta: "Recent"}},
		RPCPath:      "/palette/search",
		DebounceMs:   20,
		FallbackHref: "/search",
	})
	r := router.New()
	widget.MountBuilder(r, pal)
	widget.MountRuntime(r)
	th := theme.Default()
	mux := http.NewServeMux()
	mux.HandleFunc("/palette/search", func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, PaletteResults(req.Context(), "command-palette", []PaletteCommand{
			{Label: "Invoice #99", Href: "/invoices/99", Meta: "Match"},
		}, ""))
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

// A palette with Commands and RPCPath shows the SSR commands on open
// with zero RPC calls (even when clicking the input inside the modal
// widget) and swaps in PaletteResults once the reader types.
func TestPaletteCommandsSeedRPCOpenAndSearch(t *testing.T) {
	var hits atomic.Int32
	srv := paletteRPCTestServer(t, &hits)
	ctx := paletteChromeCtx(t, 1280, 800)
	openPalette(t, ctx, srv.URL, 1280, 800)
	var seeded bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('#command-palette-input-listbox [data-value="Recent invoice"]') !== null`, &seeded),
		chromedp.Click(chromedp.ID(`command-palette-input`)),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if !seeded {
		t.Fatal("SSR initial command was not rendered on open")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("RPC endpoint received %d calls before typing, want 0", n)
	}
	var swapped bool
	if err := chromedp.Do(ctx,
		chromedp.SendKeys(chromedp.ID(`command-palette-input`), "99"),
		chromedptest.PollInto(`document.querySelector('#command-palette-input-listbox [data-value="Invoice #99"]') !== null && document.querySelector('#command-palette-input-listbox [data-value="Recent invoice"]') === null`, &swapped,
			chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("typing did not swap in RPC results: %v", err)
	}
}
