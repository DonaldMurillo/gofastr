package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// =============================================================================
// E2E tests ported from examples/website for Wave 7 components:
// Select, AspectRatio, BackToTop, SkipLink, ThemeToggle, Sticky.
//
// Dropped: toggle (website had a /components/toggle slug; site uses
// /components/switch for the ui.Switch component and the existing
// e2e_test.go already covers that via TestE2E_ToggleFlipsValue).
// RadioGroup/CheckboxGroup tests from website's e2e_wave7_test.go all
// hit /components/toggle, there is no equivalent slug in site that
// exposes .fui-choice-group markup, so those are dropped.
// =============================================================================

// ─── Select ─────────────────────────────────────────────────────────

func TestE2E_Select_BasicRenders(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var count int
	var hasLabel bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/select"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-select"]').length`, &count),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-form-field"] label.fui-field__label') !== null`, &hasLabel),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if count < 1 {
		t.Error("expected at least one ui-select component on the page")
	}
	if !hasLabel {
		t.Error("expected a <label> with class fui-field__label inside the component")
	}
}

func TestE2E_Select_HasOptions(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var optCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/select"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('select[data-cui-comp="ui-select"] option').length`, &optCount),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if optCount < 3 {
		t.Errorf("expected ≥3 options in the select demo, got %d", optCount)
	}
}

func TestE2E_Select_CustomArrow(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var maskImage string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/select"),
		pageReady(),
		chromedptest.EvalInto(`(function() {
			var sel = document.querySelector('select[data-cui-comp="ui-select"]');
			return sel ? getComputedStyle(sel.parentElement, '::after').maskImage : '';
		})()`, &maskImage),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if maskImage == "" || maskImage == "none" {
		t.Error("expected a chevron mask on the select control's trailing pseudo-element")
	}
}

// ─── AspectRatio ────────────────────────────────────────────────────

func TestE2E_AspectRatio_RendersBoxes(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var count int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/aspectratio"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-aspect-ratio"]').length`, &count),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if count < 1 {
		t.Errorf("expected ≥1 aspect-ratio boxes on the page, got %d", count)
	}
}

func TestE2E_AspectRatio_CSSAppliesAspectRatio(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var ar string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/aspectratio"),
		pageReady(),
		chromedptest.EvalInto(`(function() {
			var el = document.querySelector('[data-cui-comp="ui-aspect-ratio"]');
			return el ? getComputedStyle(el).aspectRatio : '';
		})()`, &ar),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if ar == "" || ar == "auto" {
		t.Errorf("expected aspect-ratio CSS to apply, got %q", ar)
	}
}

// ─── SkipLink ───────────────────────────────────────────────────────

func TestE2E_SkipLink_Renders(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var href, text string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/skiplink"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('a[data-cui-comp="ui-skip-link"]')?.getAttribute('href') || ''`, &href),
		chromedptest.EvalInto(`document.querySelector('a[data-cui-comp="ui-skip-link"]')?.textContent || ''`, &text),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if href == "" {
		t.Errorf("expected href on skip link, got empty")
	}
	if !strings.Contains(text, "Skip") {
		t.Errorf("expected link text to contain 'Skip', got %q", text)
	}
}

func TestE2E_SkipLink_HiddenByDefault(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var offScreen bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/skiplink"),
		pageReady(),
		chromedptest.EvalInto(`(function() {
			var link = document.querySelector('a[data-cui-comp="ui-skip-link"]');
			if (!link) return false;
			var rect = link.getBoundingClientRect();
			return rect.left < -100 || (rect.width === 0 && rect.height === 0);
		})()`, &offScreen),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !offScreen {
		t.Error("SkipLink should be off-screen by default (only visible on focus)")
	}
}

// ─── ThemeToggle ────────────────────────────────────────────────────

func TestE2E_ThemeToggle_Renders(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var iconPresent bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/themetoggle"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-hui-theme-cycle]') !== null || document.querySelector('[data-hui-theme-toggle]') !== null`, &iconPresent),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !iconPresent {
		t.Error("expected at least one ThemeToggle button")
	}
}

func TestE2E_ThemeToggle_ClickCyclesScheme(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var schemeBefore, schemeAfter string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/themetoggle"),
		pageReady(),
		chromedptest.EvalInto(`window.__schemeBefore = document.documentElement.getAttribute('data-color-scheme') || ''`, &schemeBefore),
		// The cycle button changes the scheme the reader sees on every
		// click (headless navigation.js skips a step that would look the
		// same), so the attribute must change.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-theme-cycle]').click()`),
		waitFor(`(document.documentElement.getAttribute('data-color-scheme') || '') !== window.__schemeBefore`),
		chromedptest.EvalInto(`document.documentElement.getAttribute('data-color-scheme') || ''`, &schemeAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if schemeBefore == "" || schemeAfter == "" || schemeAfter == schemeBefore {
		t.Errorf("data-color-scheme went %q → %q on a ThemeToggle click, want two different set values", schemeBefore, schemeAfter)
	}
}

// ─── Sticky ─────────────────────────────────────────────────────────

func TestE2E_Sticky_Renders(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var count int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/sticky"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-sticky"]').length`, &count),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if count < 1 {
		t.Errorf("expected ≥1 sticky elements on the page, got %d", count)
	}
}

func TestE2E_Sticky_TopHasStickyCSS(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var pos string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/sticky"),
		pageReady(),
		chromedptest.EvalInto(`(function() {
			var el = document.querySelector('[data-cui-comp="ui-sticky"].fui-sticky--top');
			return el ? getComputedStyle(el).position : 'none';
		})()`, &pos),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if pos != "sticky" && pos != "-webkit-sticky" {
		t.Errorf("expected position:sticky, got %q", pos)
	}
}

// ─── BackToTop ──────────────────────────────────────────────────────

func TestE2E_BackToTop_Renders(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var exists bool
	var tag, ariaLabel string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/backtotop"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-hui-back-to-top]') !== null`, &exists),
		chromedptest.EvalInto(`document.querySelector('[data-hui-back-to-top]')?.tagName?.toLowerCase() || ''`, &tag),
		chromedptest.EvalInto(`document.querySelector('[data-hui-back-to-top]')?.getAttribute('aria-label') || ''`, &ariaLabel),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Error("expected [data-hui-back-to-top] element to exist")
	}
	// The headless contract is an ANCHOR: its href is the no-script
	// destination and the module adds threshold, scroll and focus.
	if tag != "a" {
		t.Errorf("expected tag a (the primitive's anchor), got %q", tag)
	}
	if ariaLabel == "" {
		t.Errorf("expected aria-label on BackToTop, got empty")
	}
}

func TestE2E_BackToTop_HiddenByDefault(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var visible bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/backtotop"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-hui-back-to-top]')?.hasAttribute('data-hui-back-to-top-visible') || false`, &visible),
	)
	if err != nil {
		t.Fatal(err)
	}
	if visible {
		t.Error("expected the visibility mark absent initially (a page at its top needs no way back to it)")
	}
}

func TestE2E_BackToTop_RuntimeModuleLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var loaded bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/backtotop"),
		pageReady(),
		waitFor(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-navigation'])`),
		chromedptest.EvalInto(`(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-navigation']) || false`, &loaded),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded {
		t.Error("expected backtotop runtime module to be loaded")
	}
}

func TestE2E_BackToTop_ScrollShowsButton(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var visible bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/backtotop"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 600)`),
		waitFor(`!!document.querySelector('[data-hui-back-to-top]')?.hasAttribute('data-hui-back-to-top-visible')`),
		chromedptest.EvalInto(`document.querySelector('[data-hui-back-to-top]')?.hasAttribute('data-hui-back-to-top-visible') || false`, &visible),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !visible {
		t.Error("expected the visibility mark after scrolling past the threshold")
	}
	// The visibility mark is the whole contract now: a stylesheet
	// keys display off it, and the anchor is focusable whenever it is
	// visible (the old inert dance belonged to the retired module).
}

func TestE2E_BackToTop_ClickScrollsToTop(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var scrollY int64
	var anchorTop float64
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/backtotop"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 800)`),
		waitFor(`!!document.querySelector('[data-hui-back-to-top][data-hui-back-to-top-visible]')`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-back-to-top][data-hui-back-to-top-visible]')?.click()`),
		// The guide configures ScrollTarget: "guide-btt-anchor", so clicking scrolls that landmark into view.
		waitFor(`window.scrollY < 500 && Math.abs(document.getElementById('guide-btt-anchor').getBoundingClientRect().top) <= 120`),
		chromedptest.EvalInto(`window.scrollY`, &scrollY),
		chromedptest.EvalInto(`document.getElementById('guide-btt-anchor').getBoundingClientRect().top`, &anchorTop),
	)
	if err != nil {
		t.Fatal(err)
	}
	if scrollY >= 500 {
		t.Errorf("expected scrollY to move up toward guide-btt-anchor (< 500), got %d (anchorTop=%.1f)", scrollY, anchorTop)
	}
}
