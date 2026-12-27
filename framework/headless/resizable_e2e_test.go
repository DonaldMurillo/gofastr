package headless

import (
	"context"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestE2E_ResizablePresetsKeyboardAndPointerDrag(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	b := startBehaviorServer(t, resizableE2EMarkup())
	ctx := behaviorPage(t, b)
	t.Run("horizontal", func(t *testing.T) { testResizableHorizontal(t, ctx) })
	t.Run("vertical", func(t *testing.T) { testResizableVertical(t, ctx) })
	t.Run("split", func(t *testing.T) { testResizableSplit(t, ctx) })
	t.Run("initial preset in a narrow parent", func(t *testing.T) {
		if !pollTrue(ctx, `document.querySelector('#rz-init [data-hui-resizable-size]')?.textContent === '380px'`) {
			t.Fatal("the pane did not settle at its parent's width")
		}
		if got := evalString(t, ctx, `[...document.querySelectorAll('#rz-init [aria-pressed=true]')].map(b => b.textContent).join()`); got != "500px" {
			t.Errorf("pressed presets = %q, want 500px", got)
		}
	})
}

func resizableE2EMarkup() string {
	classes := Classes{
		PartRoot:               "r-root",
		PartResizableStage:     "r-stage",
		PartResizablePane:      "r-pane",
		PartResizableSecondary: "r-sec",
		PartResizableHandle:    "r-handle",
		PartResizablePreset:    "r-preset",
		PartResizableSize:      "r-size",
	}
	return `<style>
		.r-root { width: 800px; margin-bottom: 24px; }
		.r-stage { display: flex; width: 100%; }
		.r-pane { flex: 0 1 auto; width: min(var(--hui-resizable-size, 100%), 100%); box-sizing: border-box; }
		.r-handle { flex: 0 0 20px; width: 20px; cursor: col-resize; touch-action: none; }
		#rz-init { width: 400px; }
		#rz-v .r-stage { flex-direction: column; }
		#rz-v .r-pane { width: 100%; height: var(--hui-resizable-size, 180px); }
		#rz-v .r-handle { width: 100%; height: 20px; cursor: row-resize; }
		#rz-split .r-pane { flex: 0 0 auto; width: var(--hui-resizable-size, 50%); }
		#rz-split .r-sec { flex: 1 1 0; min-width: 0; }
	</style>` +
		string(Resizable(ResizableProps{
			ID:       "rz",
			Min:      240,
			Step:     40,
			ShowSize: true,
			Presets: []ResizablePreset{
				{Label: "320px", Width: 320},
				{Label: "500px", Width: 500},
				{Width: 0},
			},
		}, classes, render.HTML("<p>Body</p>"))) +
		string(Resizable(ResizableProps{
			ID:       "rz-init",
			Min:      240,
			Initial:  500,
			ShowSize: true,
			Presets:  []ResizablePreset{{Label: "500px", Width: 500}, {Label: "600px", Width: 600}, {Width: 0}},
		}, classes, render.HTML("<p>Initial</p>"))) +
		string(Resizable(ResizableProps{
			ID:       "rz-v",
			Axis:     "vertical",
			Min:      120,
			Max:      500,
			Initial:  200,
			Step:     30,
			ShowSize: true,
		}, classes, render.HTML("<p>Vertical</p>"))) +
		string(Resizable(ResizableProps{
			ID:            "rz-split",
			Min:           150,
			MinSecondary:  150,
			ShowSize:      true,
			Secondary:     render.HTML("<p>Right</p>"),
			HandleContent: render.Text("⋮"),
		}, classes, render.HTML("<p>Left</p>")))
}

func mustEvalResizable(t *testing.T, ctx context.Context, js string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
		t.Fatal(err)
	}
}

func testResizableHorizontal(t *testing.T, ctx context.Context) {
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-resizable']) && document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px'`) {
		t.Fatalf("initial readout did not settle to 780px: %q", evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent || ''`))
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`#rz [data-hui-resizable-preset="320"]`))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '320px' && document.querySelector('#rz [data-hui-resizable-preset="320"]')?.getAttribute('aria-pressed') === 'true'`) {
		t.Fatalf("preset 320px failed: size=%q pressed=%q",
			evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent || ''`),
			evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-preset="320"]')?.getAttribute('aria-pressed') || ''`))
	}
	mustEvalResizable(t, ctx, `(() => {
		const h = document.querySelector('#rz [data-hui-resizable-handle]');
		h.focus();
		h.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
	})()`)
	if !pollTrue(ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '360px'`) {
		t.Fatalf("ArrowRight step failed: size=%q", evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent || ''`))
	}
	mustEvalResizable(t, ctx, `(() => {
		const h = document.querySelector('#rz [data-hui-resizable-handle]');
		const r = h.getBoundingClientRect();
		h.dispatchEvent(new PointerEvent('pointerdown', { pointerId: 1, pointerType: 'mouse', button: 0, clientX: r.left + 5, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointermove', { pointerId: 1, pointerType: 'mouse', clientX: r.left + 105, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointerup', { pointerId: 1, pointerType: 'mouse', clientX: r.left + 105, bubbles: true }));
	})()`)
	if !pollTrue(ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '460px'`) {
		t.Fatalf("pointer drag failed: size=%q", evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent || ''`))
	}
	mustEvalResizable(t, ctx, `document.querySelector('#rz [data-hui-resizable-handle]').dispatchEvent(new KeyboardEvent('keydown', { key: 'End', bubbles: true }))`)
	if !pollTrue(ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px' && document.querySelector('#rz [data-hui-resizable-preset="0"]')?.getAttribute('aria-pressed') === 'true'`) {
		t.Fatalf("End reset failed: size=%q", evalString(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent || ''`))
	}
}

func testResizableVertical(t *testing.T, ctx context.Context) {
	if !pollTrue(ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '200px'`) {
		t.Fatalf("vertical initial size failed: %q", evalString(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent || ''`))
	}
	mustEvalResizable(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-handle]').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))`)
	if !pollTrue(ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '230px'`) {
		t.Fatalf("vertical ArrowDown failed: %q", evalString(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent || ''`))
	}
	mustEvalResizable(t, ctx, `(() => {
		const h = document.querySelector('#rz-v [data-hui-resizable-handle]');
		const r = h.getBoundingClientRect();
		h.dispatchEvent(new PointerEvent('pointerdown', { pointerId: 2, pointerType: 'mouse', button: 0, clientY: r.top + 5, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointermove', { pointerId: 2, pointerType: 'mouse', clientY: r.top + 75, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointerup', { pointerId: 2, pointerType: 'mouse', clientY: r.top + 75, bubbles: true }));
	})()`)
	if !pollTrue(ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '300px'`) {
		t.Fatalf("vertical pointer drag failed: %q", evalString(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent || ''`))
	}
}

func testResizableSplit(t *testing.T, ctx context.Context) {
	mustEvalResizable(t, ctx, `(() => {
		const h = document.querySelector('#rz-split [data-hui-resizable-handle]');
		const r = h.getBoundingClientRect();
		h.dispatchEvent(new PointerEvent('pointerdown', { pointerId: 3, pointerType: 'mouse', button: 0, clientX: r.left + 5, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointermove', { pointerId: 3, pointerType: 'mouse', clientX: r.left + 500, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointerup', { pointerId: 3, pointerType: 'mouse', clientX: r.left + 500, bubbles: true }));
	})()`)
	// Stage 800 - handle 20 = 780 avail; MinSecondary 150 -> primary clamps at 630px, secondary stays 150px.
	if !pollTrue(ctx, `document.querySelector('#rz-split [data-hui-resizable-size]')?.textContent === '630px' && Math.round(document.querySelector('#rz-split [data-hui-resizable-secondary]').getBoundingClientRect().width) === 150`) {
		t.Fatalf("split clamp failed: primary=%q secondaryW=%q",
			evalString(t, ctx, `document.querySelector('#rz-split [data-hui-resizable-size]')?.textContent || ''`),
			evalString(t, ctx, `String(Math.round(document.querySelector('#rz-split [data-hui-resizable-secondary]').getBoundingClientRect().width))`))
	}
}
