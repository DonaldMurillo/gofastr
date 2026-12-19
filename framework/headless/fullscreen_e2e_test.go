package headless

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestE2E_FullscreenMovesLiveContentIntoDialogAndRestores(t *testing.T) {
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
