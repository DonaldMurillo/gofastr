package headless

import (
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestE2E_ToolbarOverflowCollapsesPreservesStateAndRestores(t *testing.T) {
	t.Parallel()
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

func TestE2E_ToolbarPinnedOrderAndFocus(t *testing.T) {
	t.Parallel()
	group := func(id string, pin bool) render.HTML {
		attrs := html.Attrs{"id": id}
		if pin {
			attrs = Merge(attrs, ToolbarPinHooks())
		}
		return render.Tag("div", attrs, Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
	}
	bar := Toolbar(ToolbarProps{ID: "tools", Overflow: true}, nil, group("a", false), group("middle", true), group("b", false), ToolbarSpacer(nil), group("last", true))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>
		#tools { display:flex; width:270px }
		#tools > div[id] { flex:none; width:100px }
		#tools details { flex:none; width:50px }
		#tools [data-hui-toolbar-overflow-panel] { position:absolute }
	</style>`+string(bar)))
	if !pollTrue(ctx, `document.querySelector('#tools [data-hui-toolbar-overflow-panel]')?.childElementCount===2`) {
		t.Fatal("toolbar didn't collapse")
	}
	if err := chromedp.Do(ctx, chromedp.Focus(chromedp.CSS("#tools summary")), chromedptest.PressEnter(), chromedp.KeyEvent(kb.Tab)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.activeElement.id==='btn-a'`) {
		t.Fatal("Tab didn't enter overflow")
	}
	resize := func(width, order, count, focus string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('tools').style.width='`+width+`px'`)); err != nil {
			t.Fatal(err)
		}
		if !pollTrue(ctx, `(() => {
			const bar=document.getElementById('tools'), menu=bar.querySelector('details');
			return [...bar.children].filter(el=>el!==menu).map(el=>el.id||'spacer').join(',')==='`+order+`' &&
				menu.querySelector('[data-hui-toolbar-overflow-panel]').childElementCount===`+count+` &&
				document.activeElement.id==='`+focus+`';
		})()`) {
			t.Fatalf("at %spx expected %s with focus on %s, got %s", width, order, focus, evalString(t, ctx, `[...[...document.getElementById('tools').children].map(el=>el.id||el.tagName),document.activeElement.id].join(',')`))
		}
	}
	resize("370", "a,middle,spacer,last", "1", "btn-a")
	resize("270", "middle,spacer,last", "2", "btn-a")
	resize("500", "a,middle,b,spacer,last", "0", "btn-a")
	resize("270", "middle,spacer,last", "2", "")
	if !pollTrue(ctx, `document.activeElement.matches('#tools summary')`) {
		t.Fatal("closed overflow didn't receive focus")
	}
	resize("500", "a,middle,b,spacer,last", "0", "btn-a")
}

func TestE2E_ToolbarSwapReplacesItemsCleanly(t *testing.T) {
	t.Parallel()
	item := func(id string, pin bool) render.HTML {
		attrs := html.Attrs{"id": id}
		if pin {
			attrs = Merge(attrs, ToolbarPinHooks())
		}
		return render.Tag("div", attrs, Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
	}
	bar := Toolbar(ToolbarProps{ID: "tb-swap", Overflow: true}, nil, item("a", false), item("b", false), ToolbarSpacer(nil), item("last", true))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>
		#tb-swap { display:flex; width:270px }
		#tb-swap > div[id] { flex:none; width:100px }
		#tb-swap details { flex:none; width:50px }
	</style>`+string(bar)))
	if !pollTrue(ctx, `document.querySelector('#tb-swap [data-hui-toolbar-overflow-panel]')?.childElementCount===1 && document.getElementById('b')?.parentElement?.matches('[data-hui-toolbar-overflow-panel]')`) {
		t.Fatal("toolbar never collapsed b into overflow")
	}
	// Replace 'a' in place while 'b' sits in the overflow panel, then widen
	// without calling the scanner (exercises layout() self-healing + pinned order).
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const bar = document.getElementById('tb-swap');
		const a2 = document.createElement('div');
		a2.id = 'a2';
		a2.textContent = 'A2';
		document.getElementById('a').replaceWith(a2);
		bar.style.width = '500px';
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb-swap');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		const ids = [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(',');
		return ids === 'a2,b,spacer,last' && !document.getElementById('a') && menu.hidden === true;
	})()`) {
		t.Fatalf("collapsed swap broke order or resurrected old item: %s", evalString(t, ctx, `[...document.getElementById('tb-swap').children].map(el=>el.id||el.tagName).join(',')`))
	}
	// Collapse again, remove every item, rescan, and verify empty trigger clears.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('tb-swap').style.width='270px'`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('tb-swap').hasAttribute('data-hui-toolbar-collapsed')`) {
		t.Fatal("toolbar did not re-collapse")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const bar = document.getElementById('tb-swap');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		const panel = menu.querySelector('[data-hui-toolbar-overflow-panel]');
		for (const el of [...bar.children]) { if (el !== menu) el.remove(); }
		for (const el of [...panel.children]) el.remove();
		window.__gofastr._moduleScanners['headless-toolbar'](bar.parentElement);
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb-swap');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		return menu.hidden === true && !bar.hasAttribute('data-hui-toolbar-collapsed') && !bar.hasAttribute('data-hui-toolbar-ready');
	})()`) {
		t.Fatal("empty toolbar swap left stale collapsed trigger or ready marker")
	}
}

func TestE2E_ToolbarCollapsedPanelReplaceAndCachedWire(t *testing.T) {
	t.Parallel()
	item := func(id string, pin bool) render.HTML {
		attrs := html.Attrs{"id": id}
		if pin {
			attrs = Merge(attrs, ToolbarPinHooks())
		}
		return render.Tag("div", attrs, Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
	}
	bar := Toolbar(ToolbarProps{ID: "tb-p", Overflow: true}, nil, item("a", false), item("b", false), item("c", false), ToolbarSpacer(nil), item("last", true))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>
		#tb-p { display:flex; width:270px }
		#tb-p > div[id] { flex:none; width:100px }
		#tb-p details { flex:none; width:50px }
	</style>`+string(bar)))
	if !pollTrue(ctx, `document.querySelector('#tb-p [data-hui-toolbar-overflow-panel]')?.childElementCount===2`) {
		t.Fatal("toolbar did not collapse b and c into overflow")
	}
	// 1. Replace collapsed item 'b' inside the panel while 'c' is focused in the open menu, then nudge width.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const bar = document.getElementById('tb-p');
		bar.querySelector('[data-hui-toolbar-overflow-menu]').open = true;
		document.getElementById('btn-c').focus();
		const b2 = document.createElement('div');
		b2.id = 'b2';
		b2.textContent = 'B2';
		document.getElementById('b').replaceWith(b2);
		bar.style.width = '271px';
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.activeElement?.id==='btn-c'`) {
		t.Fatalf("self-heal dropped focus from open overflow panel: active=%s", evalString(t, ctx, `document.activeElement?.id||document.activeElement?.tagName`))
	}
	// Widen and confirm b2 stayed in slot 1 (before c, spacer, last).
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('tb-p').style.width='600px'`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb-p');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		return [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(',') === 'a,b2,c,spacer,last';
	})()`) {
		t.Fatalf("replaced collapsed item landed in wrong order: %s", evalString(t, ctx, `[...document.getElementById('tb-p').children].map(el=>el.id||el.tagName).join(',')`))
	}
	// 2. Simulate Back replaying a cached collapsed HTML snapshot (fresh element, 2 items in panel).
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const bar = document.getElementById('tb-p');
		bar.style.width = '270px';
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('#tb-p [data-hui-toolbar-overflow-panel]')?.childElementCount===2`) {
		t.Fatal("toolbar did not re-collapse")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const old = document.getElementById('tb-p');
		const clone = old.cloneNode(true);
		old.replaceWith(clone);
		window.__gofastr._moduleScanners['headless-toolbar'](clone.parentElement);
		clone.style.width = '600px';
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb-p');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		const ids = [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(',');
		return ids === 'a,b2,c,spacer,last' && !menu.hasAttribute('data-hui-toolbar-idx') && menu.hidden === true;
	})()`) {
		t.Fatalf("cached collapsed toolbar failed to re-wire cleanly: %s", evalString(t, ctx, `[...document.getElementById('tb-p').children].map(el=>el.id||el.tagName).join(',')`))
	}
}

func TestE2E_ToolbarPanelMultiAppendAndFullReplaceFocus(t *testing.T) {
	t.Parallel()
	item := func(id string, pin bool) render.HTML {
		attrs := html.Attrs{"id": id}
		if pin {
			attrs = Merge(attrs, ToolbarPinHooks())
		}
		return render.Tag("div", attrs, Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
	}
	bar := Toolbar(ToolbarProps{ID: "tb-m", Overflow: true}, nil,
		item("a", false), item("b", false), item("c", false), item("d", false),
		ToolbarSpacer(nil), item("last", true))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>
		#tb-m { display:flex; width:370px }
		#tb-m > div[id] { flex:none; width:100px }
		#tb-m details { flex:none; width:50px }
	</style>`+string(bar)))
	if !pollTrue(ctx, `document.querySelector('#tb-m [data-hui-toolbar-overflow-panel]')?.childElementCount===2`) {
		t.Fatal("toolbar did not collapse c and d into overflow")
	}
	// 1. Append two new items (x, y) after last tracked item in panel while summary has focus, then widen to uncollapse.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const bar = document.getElementById('tb-m');
		const panel = bar.querySelector('[data-hui-toolbar-overflow-panel]');
		bar.querySelector('summary').focus();
		for (const id of ['x', 'y']) {
			const el = document.createElement('div');
			el.id = id;
			el.textContent = id;
			panel.appendChild(el);
		}
		bar.style.width = '900px';
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb-m');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		const ids = [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(',');
		return ids === 'a,b,c,d,x,y,spacer,last' && document.activeElement?.id === 'btn-c';
	})()`) {
		t.Fatalf("multi-append order or trigger focus restore failed: ids=%s active=%s",
			evalString(t, ctx, `[...document.getElementById('tb-m').children].map(el=>el.id||el.tagName).join(',')`),
			evalString(t, ctx, `document.activeElement?.id||document.activeElement?.tagName`))
	}
	// 2. Collapse again, remove bar item 'a' AND replace every collapsed panel item in the same frame, then widen.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('tb-m').style.width='370px'`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('#tb-m [data-hui-toolbar-overflow-panel]')?.childElementCount===4`) {
		t.Fatal("toolbar did not collapse c,d,x,y into overflow")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const bar = document.getElementById('tb-m');
		const panel = bar.querySelector('[data-hui-toolbar-overflow-panel]');
		document.getElementById('a').remove();
		for (const child of [...panel.children]) {
			const repl = document.createElement('div');
			repl.id = child.id + '2';
			repl.textContent = repl.id;
			child.replaceWith(repl);
		}
		bar.style.width = '900px';
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(() => {
		const bar = document.getElementById('tb-m');
		const menu = bar.querySelector('[data-hui-toolbar-overflow-menu]');
		return [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(',') === 'b,c2,d2,x2,y2,spacer,last';
	})()`) {
		t.Fatalf("bar removal + full panel replacement broke order: %s", evalString(t, ctx, `[...document.getElementById('tb-m').children].map(el=>el.id||el.tagName).join(',')`))
	}
}
