package headless

import (
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestE2E_ToolbarOverflowCollapsesPreservesStateAndRestores(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	bar := Toolbar(ToolbarProps{
		ID:       "tb",
		Overflow: true,
	}, nil,
		render.Tag("div", Merge(ToolbarPinHooks(), html.Attrs{"id": "grp-pin"}),
			Button(ButtonProps{ID: "btn-pin", Label: "PinnedPrimaryAction"}, nil),
		),
		render.Tag("div", html.Attrs{"id": "grp-mid"},
			Button(ButtonProps{ID: "btn-mid", Label: "MiddleFormattingTools"}, nil),
		),
		render.Tag("div", html.Attrs{"id": "grp-end"},
			Button(ButtonProps{ID: "btn-end", Label: "TrailingExportActions"}, nil),
		),
	)
	page := `<style>
#wrap { width: 900px; }
#tb { display: flex; flex-wrap: wrap; gap: 8px; }
#tb[data-hui-toolbar-ready] { flex-wrap: nowrap; }
#tb > div { flex-shrink: 0; white-space: nowrap; }
#tb button { min-width: 180px; }
</style><div id="wrap">` + string(bar) + `</div>`

	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)

	// Module loads via marker and requires headless-disclosure.
	if !pollTrue(ctx, `!!(window.__gofastr?.loadedModules?.['headless-toolbar'] && window.__gofastr?.loadedModules?.['headless-disclosure'])`) {
		t.Fatal("headless-toolbar or its headless-disclosure requirement failed to load")
	}
	// Wide container: all groups fit on the bar, overflow menu stays hidden.
	if !pollTrue(ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').hidden === true && document.querySelector('#tb [data-hui-toolbar-overflow-panel]').childElementCount === 0`) {
		t.Fatal("wide toolbar should keep all items on the bar and hide overflow trigger")
	}

	// Narrow container: trailing unpinned groups collapse in left-to-right order while pinned group stays on bar.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('wrap').style.width = '300px'`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const menu = document.querySelector('#tb [data-hui-toolbar-overflow-menu]');
		const panel = document.querySelector('#tb [data-hui-toolbar-overflow-panel]');
		const ids = [...panel.children].map(el => el.id).join(',');
		return !menu.hidden && document.querySelector('#tb > #grp-pin') !== null && ids === 'grp-mid,grp-end';
	})()`) {
		t.Fatal("narrow toolbar should keep grp-pin on bar and move grp-mid,grp-end into overflow panel in reading order")
	}

	// Open overflow disclosure, mutate live DOM state on a moved button, press Escape to close.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#tb [data-hui-toolbar-overflow-menu] > summary`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').open === true`) {
		t.Fatal("overflow disclosure should open on summary click")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('btn-mid').setAttribute('aria-pressed', 'true')`),
		chromedp.KeyEvent(kb.Escape),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').open === false`) {
		t.Fatal("Escape should close the overflow disclosure")
	}

	// Widen container back: all items return in original DOM order with live state preserved.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('wrap').style.width = '900px'`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		const order = [...bar.children].filter(el => el !== menu).map(el => el.id).join(',');
		return menu.hidden === true && order === 'grp-pin,grp-mid,grp-end' && document.getElementById('btn-mid').getAttribute('aria-pressed') === 'true';
	})()`) {
		t.Fatal("widening toolbar should restore exact original DOM order, preserve live button state, and re-hide overflow trigger")
	}
}
