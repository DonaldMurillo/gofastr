package headless

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestE2E_FullscreenMovesLiveContentIntoDialogAndRestores(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	markup := string(Fullscreen(FullscreenProps{
		ID:    "fs",
		Title: "Live workspace",
	}, nil, render.HTML(`<input id="fs-draft" value="hello">`)))

	b := startBehaviorServer(t, markup)
	ctx := behaviorPage(t, b)

	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-fullscreen'])`) {
		t.Fatal("headless-fullscreen did not load")
	}

	// Mutate input inline, then open fullscreen and verify exact live node + value moved into <dialog>.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('fs-draft').value = 'edited-live'`),
		chromedp.Click(chromedp.CSS(`#fs [data-hui-fullscreen-trigger]`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const d = document.querySelector('#fs [data-hui-fullscreen-dialog]');
		const inp = d && d.querySelector('#fs-draft');
		return !!d && d.open && !!inp && inp.value === 'edited-live' && document.querySelectorAll('#fs-draft').length === 1;
	})()`) {
		t.Fatal("fullscreen dialog did not open with live moved content (zero duplicate IDs)")
	}

	// Close fullscreen and verify node returned to inline slot with value preserved and focus restored.
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`#fs [data-hui-fullscreen-close]`))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const d = document.querySelector('#fs [data-hui-fullscreen-dialog]');
		const slot = document.querySelector('#fs [data-hui-fullscreen-slot]');
		const inp = slot && slot.querySelector('#fs-draft');
		return !!d && !d.open && !!inp && inp.value === 'edited-live' && document.activeElement === document.querySelector('#fs [data-hui-fullscreen-trigger]');
	})()`) {
		t.Fatal("closing fullscreen did not restore live node inline and return focus to trigger")
	}
}

func TestE2E_FullscreenUsesSharedScrollLock(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	markup := string(Fullscreen(FullscreenProps{
		ID:    "fs-lock",
		Title: "Scroll lock",
	}, nil, render.HTML(`<p>body</p>`)))

	b := startBehaviorServer(t, markup)
	ctx := behaviorPage(t, b)

	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-fullscreen'])`) {
		t.Fatal("headless-fullscreen did not load")
	}

	// Open fullscreen, then acquire a nested overlay scroll lock via shared NS.doc.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#fs-lock [data-hui-fullscreen-trigger]`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.documentElement.style.overflow === 'hidden'`) {
		t.Fatal("opening fullscreen did not lock document scroll")
	}

	// Nested lock opens and closes while fullscreen stays open -> scroll MUST remain locked.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.doc.lockScroll('nested-overlay'); window.__gofastr.doc.unlockScroll('nested-overlay');`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.documentElement.style.overflow === 'hidden'`) {
		t.Fatal("closing a nested overlay unlocked scroll while fullscreen was still open")
	}

	// Re-acquire nested lock, close fullscreen first -> scroll MUST stay locked until nested unlocks.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.doc.lockScroll('nested-overlay')`),
		chromedp.Click(chromedp.CSS(`#fs-lock [data-hui-fullscreen-close]`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!document.querySelector('#fs-lock [data-hui-fullscreen-dialog]').open && document.documentElement.style.overflow === 'hidden'`) {
		t.Fatal("closing fullscreen cleared a still-held nested scroll lock")
	}

	// Release nested lock -> scroll MUST now unlock cleanly.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.doc.unlockScroll('nested-overlay')`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.documentElement.style.overflow === ''`) {
		t.Fatal("scroll stayed locked after both fullscreen and nested overlay unlocked")
	}
}

func TestE2E_FullscreenDetachReleasesScrollLock(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	markup := string(Fullscreen(FullscreenProps{
		ID:    "fs-detach",
		Title: "Detach scroll lock",
	}, nil, render.HTML(`<p>body</p>`)))

	b := startBehaviorServer(t, markup)
	ctx := behaviorPage(t, b)

	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-fullscreen'])`) {
		t.Fatal("headless-fullscreen did not load")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#fs-detach [data-hui-fullscreen-trigger]`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__gofastr.doc.scrollLocked() === true && document.documentElement.style.overflow === 'hidden'`) {
		t.Fatal("opening fullscreen did not lock scroll")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('fs-detach').remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate')); true`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__gofastr.doc.scrollLocked() === false && document.documentElement.style.overflow === ''`) {
		t.Fatal("detaching open fullscreen panel leaked scroll lock")
	}
}
