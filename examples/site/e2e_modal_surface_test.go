package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A plain preset.Modal must paint a visible panel behind its slot
// content: non-transparent surface background, padding, and rounded
// corners. The chrome groups all slots inside one .cui-panel and
// paints that (so multi-slot modals read as ONE dialog). Regression
// guard for the invisible-modal defect where slot content floated
// bare on the dimmed backdrop.
func TestE2E_ModalSlotPaintsSurface(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var bg, padTop, radius string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/modal"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-modal"]').click()`),
		// Lazy-fetched widget: wait for the chrome request + mount and
		// the panel's painted surface.
		waitFor(`(s => !!s && !['rgba(0, 0, 0, 0)', 'transparent'].includes(getComputedStyle(s).backgroundColor) && getComputedStyle(s).paddingTop !== '0px' && getComputedStyle(s).borderTopLeftRadius !== '0px')(document.querySelector('[data-cui-widget="site-demo-modal"] .cui-panel'))`),
		chromedptest.EvalInto(`(() => {
            const s = document.querySelector('[data-cui-widget="site-demo-modal"] .cui-panel');
            return s ? getComputedStyle(s).backgroundColor : '';
        })()`, &bg),
		chromedptest.EvalInto(`(() => {
            const s = document.querySelector('[data-cui-widget="site-demo-modal"] .cui-panel');
            return s ? getComputedStyle(s).paddingTop : '';
        })()`, &padTop),
		chromedptest.EvalInto(`(() => {
            const s = document.querySelector('[data-cui-widget="site-demo-modal"] .cui-panel');
            return s ? getComputedStyle(s).borderTopLeftRadius : '';
        })()`, &radius),
	); err != nil {
		t.Fatalf("modal surface: %v", err)
	}

	if bg == "" {
		t.Fatal("modal panel not found after opening site-demo-modal")
	}
	if bg == "rgba(0, 0, 0, 0)" || bg == "transparent" {
		t.Errorf("panel background = %q — modal paints no panel (invisible-modal defect)", bg)
	}
	if padTop == "0px" {
		t.Error("panel padding-top = 0px, want a nonzero panel padding")
	}
	if radius == "0px" {
		t.Error("panel border-radius = 0px, want rounded panel corners")
	}
}

// A preset.BottomSheet must paint its panel on the widget root
// (surface background + shadow), like drawers do, not float slot
// text over the page.
func TestE2E_SheetPaintsSurface(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var bg string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/bottomsheet"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-bottomsheet"]').click()`),
		waitFor(`(w => !!w && !['rgba(0, 0, 0, 0)', 'transparent'].includes(getComputedStyle(w).backgroundColor))(document.querySelector('[data-cui-widget="site-demo-bottomsheet"]'))`),
		chromedptest.EvalInto(`(() => {
            const w = document.querySelector('[data-cui-widget="site-demo-bottomsheet"]');
            return w ? getComputedStyle(w).backgroundColor : '';
        })()`, &bg),
	); err != nil {
		t.Fatalf("sheet surface: %v", err)
	}
	if bg == "" {
		t.Fatal("bottom sheet not found after opening")
	}
	if bg == "rgba(0, 0, 0, 0)" || bg == "transparent" {
		t.Errorf("sheet background = %q — sheet paints no panel", bg)
	}
}

// The command palette is excluded from the default panel surface, it
// paints its own chrome, so the .cui-panel around it must stay
// transparent (the :has() opt-out branch, exercised in real DOM rather
// than by string-matching the selector).
func TestE2E_PaletteSlotUnstyled(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var panelBG, paletteBG string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-open="site-command-palette"]').click()`),
		// Mounted, the palette painting its own surface, and every
		// stylesheet loaded so the panel's opt-out is already in force.
		waitFor(`(p => !!p && !!document.querySelector('[data-cui-widget="site-command-palette"] .cui-panel') && !['rgba(0, 0, 0, 0)', 'transparent', ''].includes(getComputedStyle(p).backgroundColor) && [...document.querySelectorAll('link[rel="stylesheet"]')].every(l => !!l.sheet))(document.querySelector('[data-cui-widget="site-command-palette"] [data-cui-comp="ui-cmd-palette"]'))`),
		chromedptest.EvalInto(`(() => {
            const p = document.querySelector('[data-cui-widget="site-command-palette"] .cui-panel');
            return p ? getComputedStyle(p).backgroundColor : '';
        })()`, &panelBG),
		chromedptest.EvalInto(`(() => {
            const c = document.querySelector('[data-cui-widget="site-command-palette"] [data-cui-comp="ui-cmd-palette"]');
            return c ? getComputedStyle(c).backgroundColor : '';
        })()`, &paletteBG),
	); err != nil {
		t.Fatalf("palette surface: %v", err)
	}
	if panelBG == "" {
		t.Fatal("palette panel not found after opening site-command-palette")
	}
	if panelBG != "rgba(0, 0, 0, 0)" && panelBG != "transparent" {
		t.Errorf("panel background = %q — cmd-palette opt-out not applied, double chrome", panelBG)
	}
	if paletteBG == "" || paletteBG == "rgba(0, 0, 0, 0)" || paletteBG == "transparent" {
		t.Errorf("palette own background = %q — palette should paint its own surface", paletteBG)
	}
}
