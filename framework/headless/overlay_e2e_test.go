package headless

import (
	"context"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestOverlayPanicsOnUnknownPlacement(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("Overlay with unknown Placement should panic")
		}
	}()
	_ = Overlay(OverlayProps{Placement: "diagonal"}, nil)
}

func overlayPage(t *testing.T) context.Context {
	t.Helper()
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
	return ctx
}

func TestE2E_OverlayOpenTrapEscapeAndFocusRestore(t *testing.T) {
	t.Parallel()
	ctx := overlayPage(t)
	// The browser clears open before the close handler restores the trigger.
	const closed = `document.querySelector('#demo-drawer dialog')?.open === false &&
		document.querySelector('#demo-drawer [data-hui-overlay-trigger]').getAttribute('aria-expanded') === 'false'`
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
		chromedp.Poll[chromedp.Void](closed, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#demo-drawer dialog').open === false`, &closedOnEsc),
		chromedptest.EvalInto(`document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-trigger]')`, &restoredToTrigger),
		// Open from external [data-hui-overlay-open] trigger and close via close button
		chromedp.Click(chromedp.ID("ext-open")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === true`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#demo-drawer dialog').open === true`, &extOpened),
		chromedp.Click(chromedp.CSS(`#demo-drawer [data-hui-overlay-close]`)),
		chromedp.Poll[chromedp.Void](closed, chromedp.WithPollingTimeout(5*time.Second)),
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

func TestE2E_OverlayReopenBeforeCloseEvent(t *testing.T) {
	t.Parallel()
	ctx := overlayPage(t)
	var failure string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(async () => {
		const dialog = document.querySelector('#demo-drawer dialog');
		const inline = document.querySelector('#demo-drawer [data-hui-overlay-trigger]');
		const external = document.getElementById('ext-open');
		let notifications = 0;
		document.addEventListener('overlay:close', () => notifications++);
		const closed = () => new Promise(resolve => dialog.addEventListener('close', resolve, { once: true }));
		inline.click();
		const first = closed();
		dialog.close();
		external.click();
		await first;
		if (!dialog.open || inline.getAttribute('aria-expanded') !== 'true' ||
			getComputedStyle(document.documentElement).overflow !== 'hidden') return 'old close tore down the reopened drawer';
		const second = closed();
		dialog.close();
		await second;
		if (document.activeElement !== external) return 'old close consumed the new opener';
		if (inline.getAttribute('aria-expanded') !== 'false' ||
			getComputedStyle(document.documentElement).overflow === 'hidden') return 'final close left the drawer active';
		inline.click();
		const both = closed().then(closed);
		dialog.close();
		external.click();
		dialog.close();
		await both;
		if (document.activeElement !== external) return 'two queued closes restored the wrong opener';
		if (notifications !== 4) return 'missing overlay:close notification';
		return '';
	})()`, &failure, chromedp.EvalAwaitPromise))
	if failure != "" {
		t.Fatal(failure)
	}
}

func TestE2E_OverlayDetachReleasesScrollLock(t *testing.T) {
	t.Parallel()
	ctx := overlayPage(t)
	var locked, unlocked, cleared bool
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#demo-drawer [data-hui-overlay-trigger]`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === true`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.__gofastr.doc.scrollLocked() === true && document.documentElement.style.overflow === 'hidden'`, &locked),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('demo-drawer').remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate')); true`),
		chromedp.Poll[chromedp.Void](`window.__gofastr.doc.scrollLocked() === false && document.documentElement.style.overflow === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.__gofastr.doc.scrollLocked() === false`, &unlocked),
		chromedptest.EvalInto(`document.documentElement.style.overflow === ''`, &cleared),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !locked {
		t.Fatal("open overlay did not acquire scroll lock")
	}
	if !unlocked || !cleared {
		t.Errorf("detaching open overlay leaked scroll lock: unlocked=%v overflowCleared=%v", unlocked, cleared)
	}
}
