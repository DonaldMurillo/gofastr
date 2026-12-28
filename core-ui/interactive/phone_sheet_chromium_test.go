//go:build chromium

package interactive

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func kitCSS(own *registry.LazyStyle) string {
	var b strings.Builder
	for _, s := range []*registry.LazyStyle{own, &sheetPillStyle, &sheetHeadStyle} {
		b.WriteString(s.Entry().CSSFor(style.Theme{}))
		b.WriteByte('\n')
	}
	return b.String()
}

func sheetPage(t *testing.T) string {
	t.Helper()
	var items strings.Builder
	for i := range 6 {
		fmt.Fprintf(&items, `<li><a href="#s%d">Section %d</a></li>`, i, i)
	}
	sheet := PhoneSheet(PhoneSheetConfig{ID: "toc-sheet", Title: "On this page", SwapAt: SwapMD},
		render.HTML(`<nav aria-label="On this page" id="list"><ol>`+items.String()+`</ol></nav>`))
	css := kitCSS(&phoneSheetStyle)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width">
<style>body{margin:0;font-family:sans-serif}.row{display:flex}.row>main{flex:1;height:3000px}#col{width:240px}</style>
<style>%s</style><div class=row><main><h2 id=s0>S0</h2></main><div id=col>%s</div></div><script>%s</script>`, css, sheet, phoneSheetJS)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const sheetOpen = `document.getElementById('toc-sheet').matches(':popover-open')`

func TestOptimisticButtonDoesNotSubmit(t *testing.T) {
	body := render.Tag("form", nil, OptimisticUpdate(Post("/save"), render.Text("Save"), render.Text("Saved")))
	ctx := chromedptest.Context(t)
	var submits int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(menuPage(t, body.String(), false)),
		chromedp.Evaluate[chromedp.Void](`window.submits = 0; document.querySelector('form').addEventListener('submit', e => { e.preventDefault(); window.submits++; });`),
		chromedp.Click(chromedp.CSS("button")),
		chromedptest.EvalInto(`window.submits`, &submits),
	); err != nil {
		t.Fatal(err)
	}
	if submits != 0 {
		t.Fatalf("unhydrated optimistic action submitted form %d times", submits)
	}
}

func TestPhoneSheetFlowsAboveSwap(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var got string
	if err := chromedp.Do(ctx, chromedp.Navigate(sheetPage(t)), chromedptest.EvalInto(`(() => {
		const col = document.getElementById('col').getBoundingClientRect();
		const list = document.getElementById('list').getBoundingClientRect();
		const pill = getComputedStyle(document.querySelector('.cui-sheet-pill')).display;
		const head = document.querySelector('.cui-sheet-head').getClientRects().length;
		return [Math.round(list.left - col.left), list.height > 0, pill, head].join('|');
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got != "0|true|none|0" {
		t.Errorf("got %s; want 0|true|none|0", got)
	}
}

func TestPhoneSheetOpensAndCloses(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	var hidden, afterClose, afterLink, afterEsc bool
	var at string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(sheetPage(t)),
		chromedptest.EvalInto(`document.getElementById('list').getClientRects().length === 0`, &hidden),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`(() => { const r = document.getElementById('toc-sheet').getBoundingClientRect(); return [`+sheetOpen+`, Math.round(r.bottom) === innerHeight, r.left === 0].join('|'); })()`, &at),
		chromedp.Click(chromedp.CSS(`.cui-sheet-head__close`)),
		chromedptest.EvalInto(sheetOpen, &afterClose),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		chromedp.Click(chromedp.CSS(`#list a[href="#s0"]`)),
		chromedptest.EvalInto(sheetOpen, &afterLink),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		chromedp.KeyEvent("\x1b"),
		chromedptest.EvalInto(sheetOpen, &afterEsc),
	); err != nil {
		t.Fatal(err)
	}
	if !hidden || at != "true|true|true" || afterClose || afterLink || afterEsc {
		t.Errorf("hidden=%v at=%q close=%v link=%v esc=%v", hidden, at, afterClose, afterLink, afterEsc)
	}
}

func TestPhoneSheetPillFollowsCurrent(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	const label = `document.querySelector('.cui-sheet-pill__label').textContent`
	var before, marked, cleared, swapped string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(sheetPage(t)),
		chromedptest.EvalInto(label, &before),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#list a[href="#s3"]').setAttribute('aria-current','true')`),
		chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(label, &marked),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#list a[href="#s3"]').removeAttribute('aria-current')`),
		chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(label, &cleared),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#list ol').innerHTML = '<li><a href="#s4" aria-current="true">Section 4</a></li>'`),
		chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(label, &swapped),
	); err != nil {
		t.Fatal(err)
	}
	if before != "On this page" || marked != "Section 3" || cleared != "On this page" || swapped != "Section 4" {
		t.Errorf("label = %q|%q|%q|%q", before, marked, cleared, swapped)
	}
}

func TestPhoneSheetMovesFocusIn(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	const focused = `(() => { const a = document.activeElement; return a.getAttribute('href') || a.className; })()`
	var first, current, back string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(sheetPage(t)),
		chromedp.Focus(chromedp.CSS(`.cui-sheet-pill`)), chromedptest.PressEnter(),
		chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(focused, &first),
		chromedp.KeyEvent("\x1b"),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#list a[href="#s3"]').setAttribute('aria-current','true')`),
		chromedp.Focus(chromedp.CSS(`.cui-sheet-pill`)), chromedptest.PressEnter(),
		chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(focused, &current),
		chromedp.KeyEvent("\x1b"), chromedptest.EvalInto(focused, &back),
	); err != nil {
		t.Fatal(err)
	}
	if first != "cui-sheet-head__close" || current != "#s3" || !strings.HasPrefix(back, "cui-sheet-pill") {
		t.Errorf("focus = %q|%q|%q", first, current, back)
	}
}

func TestPhoneSheetScrollLockBelowSwap(t *testing.T) {
	for _, c := range []struct {
		w    int
		want string
	}{{390, "hidden"}, {1280, "visible"}} {
		ctx := chromedptest.Context(t, chromedptest.WindowSize(c.w, 800))
		var got string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(sheetPage(t)),
			chromedp.Evaluate[chromedp.Void](`document.getElementById('toc-sheet').showPopover()`),
			chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflowY`, &got),
		); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("at %dpx overflow=%q want %q", c.w, got, c.want)
		}
	}
}

func TestPhoneSheetClosesPastSwap(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	var open, after bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(sheetPage(t)),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		chromedptest.EvalInto(sheetOpen, &open),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1280, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(sheetOpen, &after),
	); err != nil {
		t.Fatal(err)
	}
	if !open || after {
		t.Errorf("open before=%v after=%v", open, after)
	}
}

func TestPhoneSheetPillSkipsLinkChips(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	var got string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(sheetPage(t)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#list ol').innerHTML = '<li><a href="#s2" aria-current="true"><span class="cui-sheet-chip">02</span>Serving <code>HTTP</code><span class="cui-sheet-chip">13</span></a></li>'`),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('.cui-sheet-pill__label').textContent`, &got),
	); err != nil {
		t.Fatal(err)
	}
	if got != "Serving HTTP" {
		t.Errorf("pill label = %q; want Serving HTTP", got)
	}
}

func TestPhoneSheetTopBarPinsUnderHeader(t *testing.T) {
	sheet := PhoneSheet(PhoneSheetConfig{ID: "toc-sheet", Title: "On this page", SwapAt: SwapMD, Top: true},
		render.HTML(`<nav aria-label="On this page"><ol><li><a href="#s0" aria-current="true">Overview</a></li></ol></nav>`))
	css := kitCSS(&phoneSheetStyle)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width">
<style>:root{--ui-sticky-top:56px}body{margin:0;font-family:sans-serif}ol{margin:0;padding:0;list-style:none}header{position:sticky;top:0;height:56px;z-index:200;background:#eee}#drop{position:absolute;top:56px;left:0;right:0;height:300px;display:none}main{height:3000px}</style>
<style>%s</style><header><div id=drop></div></header><div class=page style="padding-inline:24px;--ui-sheet-bar-bleed:24px"><p style="height:200px">intro</p>%s<main></main></div><script>%s</script>`, css, sheet, phoneSheetJS)
	}))
	t.Cleanup(srv.Close)
	const offset = `getComputedStyle(document.documentElement).getPropertyValue('--ui-sheet-bar-offset').trim()`
	const bar = `(() => { const b = document.querySelector('.cui-sheet-pill--bar'), r = b.getBoundingClientRect(), sr = b.querySelector('.cui-sheet-pill__sr').getBoundingClientRect(); return [Math.round(r.top), Math.round(r.height), r.left === 0 && r.right === innerWidth, sr.width > 1].join('|'); })()`
	const trackFrames = `(() => {
		const sheet = document.getElementById('toc-sheet'), bar = document.querySelector('.cui-sheet-pill--bar');
		window.__frames = { above: 0, moved: 0, clips: { open: new Set(), closed: new Set() }, n: 0 };
		sheet.addEventListener('beforetoggle', (e) => {
			const clips = window.__frames.clips[e.newState], t0 = performance.now();
			const tick = () => {
				const f = window.__frames, cs = getComputedStyle(sheet); f.n++;
				if (sheet.getClientRects().length && sheet.getBoundingClientRect().top < bar.getBoundingClientRect().bottom - 0.5) f.above++;
				if (cs.translate !== 'none') f.moved++;
				clips.add(cs.clipPath);
				if (performance.now() - t0 < 400) requestAnimationFrame(tick);
			};
			requestAnimationFrame(tick);
		});
	})()`
	const readOpen = `(() => { const r = document.getElementById('toc-sheet').getBoundingClientRect(), bar = document.querySelector('.cui-sheet-pill--bar'), b = bar.getBoundingClientRect();
		const lit = Math.round(parseFloat(getComputedStyle(document.getElementById('toc-sheet'), '::backdrop').top)) === Math.round(b.bottom);
		const turned = getComputedStyle(bar.querySelector('.cui-sheet-pill__chevron')).rotate;
		const head = document.querySelector('#toc-sheet .cui-sheet-head').getClientRects().length;
		const aligned = Math.round(document.querySelector('#toc-sheet a').getBoundingClientRect().left) === Math.round(bar.querySelector('.cui-sheet-pill__sr').getBoundingClientRect().left);
		return [` + sheetOpen + `, Math.round(r.top) === Math.round(b.bottom), r.bottom < innerHeight, lit, turned, head, aligned, document.activeElement.getAttribute('href')].join('|'); })()`
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	var scrolled, off, open, wide, covered, frames, still string
	var closed bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.Evaluate[chromedp.Void](`scrollTo(0, 1000)`), chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(bar, &scrolled), chromedptest.EvalInto(offset, &off),
		chromedptest.EvalInto(`(() => { const d = document.getElementById('drop'); d.style.display = 'block'; const at = document.elementFromPoint(innerWidth / 2, 78).id; d.style.display = 'none'; return at; })()`, &covered),
		chromedp.Evaluate[chromedp.Void](trackFrames),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill--bar`)), chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(readOpen, &open),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill--bar`)), chromedp.Sleep(600*time.Millisecond),
		chromedptest.EvalInto(`!(`+sheetOpen+`)`, &closed),
		chromedptest.EvalInto(`(() => { const f = window.__frames; return 'above=' + f.above + ' moved=' + f.moved + ' animates=' + (f.clips.open.size > 2 && f.clips.closed.size > 2) + ' sampled=' + (f.n > 5); })()`, &frames),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('toc-sheet')).transitionDuration`, &still),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{}}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1280, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(offset, &wide),
	); err != nil {
		t.Fatal(err)
	}
	if scrolled != "56|44|true|true" || covered != "drop" || off != "2.75rem" || wide != "" ||
		open != "true|true|true|true|none|0|true|#s0" || frames != "above=0 moved=0 animates=true sampled=true" || still != "0s" || !closed {
		t.Errorf("top bar check failed: scrolled=%q covered=%q off=%q wide=%q open=%q frames=%q still=%q closed=%v",
			scrolled, covered, off, wide, open, frames, still, closed)
	}
}

func TestPhoneSheetStaysOpenForAWidgetLink(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	var afterWidgetLink, afterLink bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(sheetPage(t)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#list ol').insertAdjacentHTML('beforeend', '<li><a id="bell" href="#s1" data-cui-open="inbox">Inbox</a></li>')`),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)), chromedp.Sleep(500*time.Millisecond),
		chromedp.Click(chromedp.ID(`bell`)), chromedptest.EvalInto(sheetOpen, &afterWidgetLink),
		chromedp.Click(chromedp.CSS(`#list a[href="#s0"]`)), chromedptest.EvalInto(sheetOpen, &afterLink),
	); err != nil {
		t.Fatal(err)
	}
	if !afterWidgetLink || afterLink {
		t.Errorf("afterWidgetLink=%v afterLink=%v; want true, false", afterWidgetLink, afterLink)
	}
}
