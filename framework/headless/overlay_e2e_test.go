package headless

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestOverlayPanicsOnUnknownPlacement(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("Overlay with unknown Placement should panic")
		}
	}()
	_ = Overlay(OverlayProps{Placement: "diagonal"}, nil)
}

func TestE2E_OverlayOpenTrapEscapeAndFocusRestore(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	page := string(render.Join(
		Overlay(OverlayProps{
			ID:           "demo-drawer",
			Placement:    OverlayEnd,
			Title:        "Release details",
			TriggerLabel: "Open drawer",
		}, nil,
			render.Tag("a", map[string]string{"id": "ov-link", "href": "#x"}, render.Text("Docs")),
			render.Tag("button", map[string]string{"id": "ov-action", "type": "button"}, render.Text("Promote")),
		),
		render.Tag("button", map[string]string{
			"id":                    "ext-open",
			"type":                  "button",
			"data-hui-overlay-open": "demo-drawer",
		}, render.Text("External open")),
	))

	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)

	const ready = `!!(window.__gofastr?.loadedModules?.['headless-overlay'] && window.__gofastr?.loadedModules?.['overlay'])`
	if !pollTrue(ctx, ready) {
		t.Fatal("headless-overlay or its shared overlay requirement did not load")
	}
	var opened, scrollLocked, tabWrapped, closedOnEsc, restoredToTrigger, extOpened, closedOnCloseBtn, restoredToExt bool

	if err := chromedp.Do(ctx,
		// Open from inline trigger
		chromedp.Click(chromedp.CSS(`#demo-drawer [data-hui-overlay-trigger]`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === true`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#demo-drawer dialog').open === true`, &opened),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow === 'hidden'`, &scrollLocked),
		// Tab from last focusable wraps back to first focusable (Close button)
		chromedp.Evaluate[chromedp.Void](`document.getElementById('ov-action').focus()`),
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-close]')`, &tabWrapped),
		// Escape closes and restores focus to trigger
		chromedp.KeyEvent(kb.Escape),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === false`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#demo-drawer dialog').open === false`, &closedOnEsc),
		chromedptest.EvalInto(`document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-trigger]')`, &restoredToTrigger),
		// Open from external [data-hui-overlay-open] trigger and close via close button
		chromedp.Click(chromedp.ID("ext-open")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === true`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#demo-drawer dialog').open === true`, &extOpened),
		chromedp.Click(chromedp.CSS(`#demo-drawer [data-hui-overlay-close]`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === false`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#demo-drawer dialog').open === false`, &closedOnCloseBtn),
		chromedptest.EvalInto(`document.activeElement === document.getElementById('ext-open')`, &restoredToExt),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	if !opened {
		t.Error("inline trigger did not open overlay dialog")
	}
	if !scrollLocked {
		t.Error("open overlay did not lock documentElement scroll")
	}
	if !tabWrapped {
		t.Error("Tab from last control did not wrap to first control via shared __gofastr._overlay.trapTab")
	}
	if !closedOnEsc {
		t.Error("Escape did not close overlay dialog")
	}
	if !restoredToTrigger {
		t.Error("closing overlay did not restore focus to inline trigger")
	}
	if !extOpened || !closedOnCloseBtn || !restoredToExt {
		t.Errorf("external trigger flow failed: extOpened=%v closedOnCloseBtn=%v restoredToExt=%v", extOpened, closedOnCloseBtn, restoredToExt)
	}
}
