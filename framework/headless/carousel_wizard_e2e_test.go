package headless

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	carouselLayout = `<style>[data-hui-carousel-track]{display:flex;width:600px;overflow-x:auto;scroll-snap-type:x mandatory}[data-hui-carousel-track]>*{flex:0 0 var(--w,600px);scroll-snap-align:start}</style>`
	dotsState      = `(id) => { const dots = [...document.querySelectorAll('#' + id + ' [data-hui-carousel-goto]')]; return {shown: dots.filter(d => !d.hidden).length, current: dots.findIndex(d => d.getAttribute('aria-current') === 'true')}; }`
)

func carouselHTML(id string, n int, loop bool) render.HTML {
	slides := make([]CarouselSlide, n)
	for i := range slides {
		slides[i] = CarouselSlide{Content: render.Text("Slide " + string(rune('1'+i)))}
	}
	return Carousel(CarouselProps{Label: "Demo", ID: id, Loop: loop, Slides: slides}, nil)
}

func rotatingCarousel(id string, ms int, n int, loop bool) string {
	slides := make([]CarouselSlide, n)
	for i := range slides {
		slides[i] = CarouselSlide{Content: render.Text("Slide " + string(rune('a'+i)))}
	}
	return string(Carousel(CarouselProps{Label: "Rotating", ID: id, AutoRotateMS: ms, Loop: loop, Slides: slides}, nil))
}

func currentSlideJS(id string) string {
	return `(() => { const s = document.querySelectorAll('#` + id + ` [data-hui-carousel-track] > [aria-label]'); for (let i = 0; i < s.length; i++) if (s[i].getAttribute('aria-current') === 'true') return i; return -1; })()`
}

func carouselCurrent(t *testing.T, ctx context.Context, id string) int {
	t.Helper()
	return evalInt(t, ctx, currentSlideJS(id))
}

func countCarouselStepsJS(id string) string {
	return `(() => { if (window.__stepObs) window.__stepObs.disconnect(); window.__steps = 0; window.__stepObs = new MutationObserver((ms) => { for (const m of ms) if (m.target.getAttribute('aria-current') === 'true') window.__steps++; }); window.__stepObs.observe(document.querySelector('#` + id + ` [data-hui-carousel-track]'), { attributes: true, subtree: true, attributeFilter: ['aria-current'] }); })();`
}

func emulateReducedMotion() chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
	})
}

// --- Carousel Core, Keyboard, Rotation, Pause ---

func TestE2E_CarouselControlsAndStatus(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("ctl", 3, false)), CarouselBehaviorName)
	if got := carouselCurrent(t, ctx, "ctl"); got != 0 {
		t.Fatalf("initial = %d", got)
	}
	mustClick(t, ctx, `#ctl [data-hui-carousel-next]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 1`, "Next did not step to slide 1")
	if got := evalString(t, ctx, `document.querySelector('#ctl [data-hui-carousel-track]').getAttribute('data-hui-carousel-status')`); got != "Slide 2 of 3" {
		t.Fatalf("status = %q", got)
	}
	mustPoll(t, ctx, `document.querySelector('#ctl [data-hui-carousel-goto="1"]').getAttribute('aria-current') === 'true'`, "dot 1 not current")
	mustClick(t, ctx, `#ctl [data-hui-carousel-goto="2"]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 2`, "dot 2 did not jump")
	mustClick(t, ctx, `#ctl [data-hui-carousel-next]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 2`, "Next stepped past end without loop")
	mustClick(t, ctx, `#ctl [data-hui-carousel-prev]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 1`, "Prev did not step back")
}

func TestE2E_CarouselLoopsAtTheEnds(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("loop", 2, true)), CarouselBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#loop [data-hui-carousel-next]`)), chromedp.Click(chromedp.CSS(`#loop [data-hui-carousel-next]`)))
	mustPoll(t, ctx, currentSlideJS("loop")+` === 0`, "Next did not wrap under Loop")
}

func TestE2E_CarouselKeyboardAndRTL(t *testing.T) {
	ctx := openBehavior(t, `<div dir="rtl">`+string(carouselHTML("kb", 3, false))+`</div>`, CarouselBehaviorName)
	key := func(k string) {
		mustEval(t, ctx, `document.querySelector('#kb [data-hui-carousel-track]').focus()`)
		dispatchKey(t, ctx, "", k)
	}
	key("ArrowLeft")
	mustPoll(t, ctx, currentSlideJS("kb")+` === 1`, "RTL ArrowLeft did not step forward")
	key("End")
	if carouselCurrent(t, ctx, "kb") != 2 {
		t.Fatal("End did not jump to last slide")
	}
	key("Home")
	if carouselCurrent(t, ctx, "kb") != 0 {
		t.Fatal("Home did not jump to first slide")
	}
}

func TestE2E_CarouselInsertedAfterLoadIsArmed(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("first", 2, false)), CarouselBehaviorName)
	mustEval(t, ctx, `(() => { const d = document.createElement('div'); d.innerHTML = `+"`"+string(carouselHTML("late", 2, false))+"`"+`; document.body.appendChild(d.firstElementChild); })()`)
	mustClick(t, ctx, `#late [data-hui-carousel-next]`)
	mustPoll(t, ctx, currentSlideJS("late")+` === 1`, "inserted carousel not armed")
}

func TestE2E_CarouselDetachClearsItsTimer(t *testing.T) {
	ctx := openBehavior(t, rotatingCarousel("rot-gone", 300, 2, false)+rotatingCarousel("rot-stays", 300, 2, false), CarouselBehaviorName)
	mustPoll(t, ctx, currentSlideJS("rot-gone")+` === 1`, "300ms carousel never advanced")
	mustEval(t, ctx, `(() => { window.__clearSpy = []; const orig = window.clearInterval; window.clearInterval = function (id) { window.__clearSpy.push(id); return orig.call(window, id); }; document.getElementById('rot-gone').remove(); })()`)
	mustPoll(t, ctx, `window.__clearSpy.length >= 1`, "detach cleared no interval")
	mustEval(t, ctx, `document.querySelector('#rot-stays [data-hui-carousel-goto="0"]').click()`)
	mustPoll(t, ctx, currentSlideJS("rot-stays")+` === 1`, "surviving carousel stopped rotating")
}

func TestE2E_CarouselRotationAdvancesAndPauses(t *testing.T) {
	ctx := openBehavior(t, rotatingCarousel("rot-fast", 300, 2, false)+rotatingCarousel("rot-slow", 4000, 2, false), CarouselBehaviorName)
	mustPoll(t, ctx, currentSlideJS("rot-fast")+` === 1`, "300ms carousel never advanced")
	if carouselCurrent(t, ctx, "rot-slow") == 1 {
		t.Fatal("4000ms carousel stepped on 300ms timer")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#rot-fast [data-hui-carousel-goto="0"]').click(); document.querySelector('#rot-fast [data-hui-carousel-track]').focus();`+countCarouselStepsJS("rot-fast")),
		chromedp.Sleep(1100*time.Millisecond),
	)
	if n := evalInt(t, ctx, `window.__steps`); n != 0 {
		t.Fatalf("stepped %d times while focused", n)
	}
	chromedptest.MustDo(t, ctx, emulateReducedMotion(), chromedp.Evaluate[chromedp.Void](`document.activeElement.blur();`+countCarouselStepsJS("rot-fast")), chromedp.Sleep(1100*time.Millisecond))
	if n := evalInt(t, ctx, `window.__steps`); n != 0 {
		t.Fatalf("stepped %d times under reduced motion", n)
	}
}

func TestCarouselUsesLocalizedTotal(t *testing.T) {
	locale := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	words := (&Strings{CarouselSlide: "الشريحة {{n}} من {{total}}"}).ForRequest(locale)
	carousel := Carousel(CarouselProps{ID: "slides", Label: "Slides", Strings: words,
		Slides: []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}, {Content: render.Text("Three")}}}, nil)
	hasAll(t, carousel, "الشريحة ١ من ٣")
	ctx := openBehavior(t, string(carousel), CarouselBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'ar-EG'`), chromedp.Click(chromedp.CSS(`#slides [data-hui-carousel-next]`)))
	const want = "الشريحة ٢ من ٣"
	for _, expr := range []string{`document.querySelector('#slides [data-hui-carousel-live]').textContent`, `document.querySelector('#slides [data-hui-carousel-status]').getAttribute('data-hui-carousel-status')`} {
		if got := evalString(t, ctx, expr); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestE2E_CarouselArrowsInAFieldInsideASlide(t *testing.T) {
	c := Carousel(CarouselProps{Label: "Promos", ID: "pc", Slides: []CarouselSlide{
		{Content: render.HTML(`<input id="ci" type="text" value="abc">`)}, {Content: render.Text("two")}, {Content: render.Text("three")},
	}}, nil)
	ctx := openBehavior(t, string(c), CarouselBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`ci`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('ci').setSelectionRange(1,1)`), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.End))
	time.Sleep(200 * time.Millisecond)
	if got := evalString(t, ctx, `JSON.stringify([document.getElementById('ci').selectionStart, `+currentSlideJS("pc")+`])`); got != `[3,0]` {
		t.Fatalf("caret/slide = %s, want [3,0]", got)
	}
	mustEval(t, ctx, `(() => { const tr = document.querySelector('#pc [data-hui-carousel-track]'); tr.setAttribute('tabindex', '-1'); tr.focus(); tr.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowRight', shiftKey: true, bubbles: true, cancelable: true})); })()`)
	time.Sleep(200 * time.Millisecond)
	if carouselCurrent(t, ctx, "pc") != 0 {
		t.Fatal("Shift+ArrowRight moved carousel")
	}
	dispatchKey(t, ctx, `#pc [data-hui-carousel-track]`, "ArrowRight")
	mustPoll(t, ctx, currentSlideJS("pc")+` === 1`, "plain ArrowRight did not step")
}

func TestE2E_CarouselInKeptChromeKeepsRotating(t *testing.T) {
	c := rotatingCarousel("rc", 250, 3, true)
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/p1", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, c, keptRoutes+`<a id="go" href="/p2">next</a>`)
		})
		mux.HandleFunc("/p2", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, c, keptRoutes+`<p id="arrived">p2</p>`)
		})
	})
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/p1"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(CarouselBehaviorName), "carousel never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__stay = 1; window.__rc = document.getElementById('rc')`), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `!!document.getElementById('arrived') && window.__stay === 1 && document.getElementById('rc') === window.__rc`, "chrome carousel not kept across nav")
	first := evalInt(t, ctx, `document.activeElement && document.activeElement.blur && document.activeElement.blur(); `+currentSlideJS("rc"))
	mustPoll(t, ctx, currentSlideJS("rc")+` !== `+fmt.Sprint(first), "kept chrome carousel stopped rotating")
}

func TestE2E_CarouselSaysTheSlideThroughTheLiveRegion(t *testing.T) {
	slides := []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}, {Content: render.Text("Three")}}
	body := string(Carousel(CarouselProps{Label: "Steps", ID: "cs", Slides: slides}, nil)) +
		string(Carousel(CarouselProps{Label: "Auto", ID: "ca", Slides: slides, AutoRotateMS: 300, Loop: true}, nil)) + `<button id="away">away</button>`
	ctx := openBehavior(t, body, CarouselBehaviorName)
	mustClick(t, ctx, `#cs [data-hui-carousel-next]`)
	mustPoll(t, ctx, `(() => { const l = document.querySelector('#cs [data-hui-carousel-live]'); return l.textContent === 'Slide 2 of 3' && l.getAttribute('aria-live') === 'polite'; })()`, "Next did not announce politely")
	mustFocus(t, ctx, `#away`)
	mustPoll(t, ctx, `(() => { const l = document.querySelector('#ca [data-hui-carousel-live]'); return l.textContent !== 'Slide 1 of 3' && l.getAttribute('aria-live') === 'off'; })()`, "auto step not quiet")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#ca [data-hui-carousel-next]`)), chromedp.Evaluate[chromedp.Void](`document.querySelector('#ca [data-hui-carousel-next]').click()`))
	mustPoll(t, ctx, `document.querySelector('#ca [data-hui-carousel-live]').getAttribute('aria-live') === 'polite'`, "user step on rotating carousel was quiet")
}

func TestE2E_CarouselPauseButtonHolds(t *testing.T) {
	ctx := openBehavior(t, rotatingCarousel("pz", 200, 3, true), CarouselBehaviorName)
	pressed := `document.querySelector('#pz [data-hui-carousel-pause]').getAttribute('aria-pressed')`
	if got := evalString(t, ctx, pressed); got != "false" {
		t.Fatalf("initial aria-pressed=%q", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('#pz [data-hui-carousel-pause]').click(); document.activeElement.blur();`+countCarouselStepsJS("pz")), chromedp.Sleep(900*time.Millisecond))
	if evalString(t, ctx, pressed) != "true" || evalInt(t, ctx, `window.__steps`) != 0 || evalString(t, ctx, `document.querySelector('#pz [data-hui-carousel-live]').getAttribute('aria-live')`) != "polite" {
		t.Fatal("Pause did not hold rotation or set polite live")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](countCarouselStepsJS("pz")), chromedp.Click(chromedp.CSS(`#pz [data-hui-carousel-pause]`)))
	if evalString(t, ctx, pressed) != "false" {
		t.Fatal("Play did not clear aria-pressed")
	}
	mustPoll(t, ctx, `window.__steps > 0`, "Play did not restart rotation")
}

func TestE2E_CarouselReducedMotionStartsHeld(t *testing.T) {
	b := startBehaviorServer(t, rotatingCarousel("rm", 200, 3, true))
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, emulateReducedMotion(), chromedp.Navigate(b.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(CarouselBehaviorName), "carousel never loaded")
	mustPoll(t, ctx, `document.querySelector('#rm [data-hui-carousel-pause]').getAttribute('aria-pressed') === 'true'`, "reduced motion did not start held")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](countCarouselStepsJS("rm")), chromedp.Sleep(700*time.Millisecond))
	if evalInt(t, ctx, `window.__steps`) != 0 {
		t.Fatal("stepped under reduced motion")
	}
	mustEval(t, ctx, `document.querySelector('#rm [data-hui-carousel-pause]').click(); document.activeElement.blur();`)
	mustPoll(t, ctx, `window.__steps > 0`, "Play under reduced motion did not start rotation")
}

func TestE2E_CarouselArrowsDisableAtTheEnds(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("ends", 3, false)), CarouselBehaviorName)
	state := `JSON.stringify(['prev', 'next'].map(k => document.querySelector('#ends [data-hui-carousel-' + k + ']').getAttribute('aria-disabled')))`
	if got := evalString(t, ctx, state); got != `["true",null]` {
		t.Fatalf("start aria-disabled = %s", got)
	}
	mustClick(t, ctx, `#ends [data-hui-carousel-goto="2"]`)
	mustPoll(t, ctx, state+` === '[null,"true"]'`, "end aria-disabled wrong")
}

func TestE2E_CarouselEndsFollowTheLayout(t *testing.T) {
	style := `<style id="w">[data-hui-carousel-track]{display:flex;overflow-x:auto;inline-size:900px}[data-hui-carousel-track]>*{flex:0 0 300px}</style>`
	ctx := openBehavior(t, style+string(carouselHTML("lay", 3, false)), CarouselBehaviorName)
	next := `document.querySelector('#lay [data-hui-carousel-next]').getAttribute('aria-disabled')`
	mustPoll(t, ctx, next+` === 'true'`, "all in view did not disable Next")
	mustEval(t, ctx, `document.getElementById('w').textContent = document.getElementById('w').textContent.replace('flex:0 0 300px', 'flex:0 0 900px')`)
	mustPoll(t, ctx, next+` === null`, "one in view did not enable Next")
	mustEval(t, ctx, `document.getElementById('w').textContent = document.getElementById('w').textContent.replace('flex:0 0 900px', 'flex:0 0 300px')`)
	mustPoll(t, ctx, next+` === 'true'`, "back to all in view did not disable Next")
}

// --- Carousel Scroll, Multi-Slide Positions, RTL, Scale, Nesting ---

func TestE2E_CarouselScrollMovesTheDots(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+string(carouselHTML("swipe", 5, false)), CarouselBehaviorName)
	mustEval(t, ctx, `document.querySelector('#swipe [data-hui-carousel-track]').scrollLeft = 1200`)
	mustPoll(t, ctx, `(`+dotsState+`)('swipe').current === 2`, "scroll did not move dot to 2")
	if carouselCurrent(t, ctx, "swipe") != 2 {
		t.Error("aria-current slide != 2")
	}
}

func TestE2E_CarouselDotsCountPositions(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div id="wrap" style="--w:200px">`+string(carouselHTML("pos", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('pos').shown === 4`, "3-in-view of 6 should show 4 dots")
	for range 5 {
		mustClick(t, ctx, `#pos [data-hui-carousel-next]`)
	}
	mustPoll(t, ctx, `(`+dotsState+`)('pos').current === 3`, "Next did not stop at dot 3")
	mustEval(t, ctx, `document.getElementById('wrap').style.setProperty('--w', '600px')`)
	mustPoll(t, ctx, `(`+dotsState+`)('pos').shown === 6`, "wider slide did not restore 6 dots")
}

func TestE2E_CarouselNextStopsAtLast(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+string(carouselHTML("last", 6, false))+`</div>`, CarouselBehaviorName)
	for i := 1; i <= 3; i++ {
		mustClick(t, ctx, `#last [data-hui-carousel-next]`)
		mustPollf(t, ctx, fmt.Sprintf(`(%s)('last').current === %d`, dotsState, i), "Next %d failed", i)
	}
	mustPoll(t, ctx, `(() => { const tr = document.querySelector('#last [data-hui-carousel-track]'); return tr.scrollLeft >= tr.scrollWidth - tr.clientWidth - 1; })()`, "track did not settle at end")
	time.Sleep(400 * time.Millisecond)
	mustClick(t, ctx, `#last [data-hui-carousel-next]`)
	time.Sleep(time.Second)
	s := evalInto[map[string]float64](t, ctx, `(`+dotsState+`)('last')`)
	if s["current"] != 3 || s["shown"] != 4 {
		t.Errorf("at last position: %v", s)
	}
}

func TestE2E_CarouselRotationWraps(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+rotatingCarousel("rot", 300, 6, false)+`</div>`, CarouselBehaviorName)
	mustEval(t, ctx, `window.__seen = []; setInterval(() => window.__seen.push((`+dotsState+`)('rot').current), 50)`)
	mustPoll(t, ctx, `window.__seen.includes(3) && window.__seen.lastIndexOf(0) > window.__seen.indexOf(3)`, "rotation never wrapped 3 -> 0")
	if evalBool(t, ctx, `window.__seen.some(c => c > 3)`) {
		t.Error("rotation marked position past 3")
	}
}

func TestE2E_CarouselPeekReachesLastSlide(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:240px">`+string(carouselHTML("peek", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('peek').shown === 5`, "2.5-in-view should show 5 dots")
	for range 5 {
		mustClick(t, ctx, `#peek [data-hui-carousel-next]`)
	}
	mustPoll(t, ctx, `(() => { const tr = document.querySelector('#peek [data-hui-carousel-track]'); return tr.lastElementChild.getBoundingClientRect().right <= tr.getBoundingClientRect().right + 1; })()`, "last slide still clipped")
}

func TestE2E_CarouselRotationKeepsPage(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="block-size:3000px"></div>`+rotatingCarousel("fold", 300, 3, false), CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('fold').current === 2`, "rotation never reached slide 2")
	if evalInt(t, ctx, `Math.round(window.scrollY)`) != 0 {
		t.Error("rotation below fold scrolled page")
	}
}

func TestE2E_CarouselLoopWrapsPositions(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+string(carouselHTML("lw", 6, true))+`</div>`, CarouselBehaviorName)
	for i := 1; i <= 3; i++ {
		mustClick(t, ctx, `#lw [data-hui-carousel-next]`)
		mustPollf(t, ctx, fmt.Sprintf(`(%s)('lw').current === %d`, dotsState, i), "Next %d failed", i)
	}
	mustClick(t, ctx, `#lw [data-hui-carousel-next]`)
	mustPoll(t, ctx, `(`+dotsState+`)('lw').current === 0`, "Loop did not wrap from last position")
}

func TestE2E_CarouselEndKeyStopsAtLast(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+string(carouselHTML("end", 6, false))+`</div>`, CarouselBehaviorName)
	mustEval(t, ctx, `window.__marked = []; new MutationObserver(ms => ms.forEach(m => m.target.getAttribute('aria-current') === 'true' && window.__marked.push([...m.target.parentNode.children].indexOf(m.target)))).observe(document.querySelector('#end [data-hui-carousel-track]'), {subtree: true, attributeFilter: ['aria-current']}); document.querySelector('#end [data-hui-carousel-track]').focus();`)
	dispatchKey(t, ctx, "", "End")
	mustPoll(t, ctx, `(`+dotsState+`)('end').current === 3`, "End did not stop at position 3")
	if carouselCurrent(t, ctx, "end") != 3 {
		t.Fatal("End slide current != 3")
	}
	if marked := evalInto[[]int](t, ctx, `window.__marked`); slices.ContainsFunc(marked, func(i int) bool { return i > 3 }) {
		t.Errorf("End marked slide > 3: %v", marked)
	}
}

func TestE2E_CarouselCountsSlideGaps(t *testing.T) {
	layout := `<style>[data-hui-carousel-track]{display:flex;gap:20px;width:600px;overflow-x:auto;scroll-snap-type:x mandatory}[data-hui-carousel-track]>*{flex:0 0 190px;scroll-snap-align:start}</style>`
	ctx := openBehavior(t, layout+string(carouselHTML("gap", 6, false)), CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('gap').shown === 5`, "gap math did not yield 5 dots")
}

func TestE2E_CarouselScrollEndMarksLast(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:220px">`+string(carouselHTML("tail", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('tail').shown === 5`, "expected 5 positions")
	mustEval(t, ctx, `(() => { const tr = document.querySelector('#tail [data-hui-carousel-track]'); tr.scrollLeft = tr.scrollWidth; })()`)
	mustPoll(t, ctx, `(`+dotsState+`)('tail').current === 4`, "scroll end did not mark last position 4")
}

func TestE2E_CarouselRTLScrollMovesDots(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div dir="rtl" style="--w:200px">`+string(carouselHTML("rtl", 6, false))+`</div>`, CarouselBehaviorName)
	mustEval(t, ctx, `document.querySelector('#rtl [data-hui-carousel-track]').scrollLeft = -400`)
	mustPoll(t, ctx, `(`+dotsState+`)('rtl').current === 2`, "RTL scroll did not move dot to 2")
}

func TestE2E_CarouselResizeKeepsADotLit(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div id="rw">`+string(carouselHTML("rs", 6, false))+`</div>`, CarouselBehaviorName)
	mustClick(t, ctx, `#rs [data-hui-carousel-goto="5"]`)
	mustPoll(t, ctx, `(`+dotsState+`)('rs').current === 5`, "dot 5 did not activate")
	mustEval(t, ctx, `document.getElementById('rw').style.setProperty('--w', '200px')`)
	mustPoll(t, ctx, `(`+dotsState+`)('rs').shown === 4 && (`+dotsState+`)('rs').current === 3`, "resize did not clamp active dot to 3 of 4")
}

func TestE2E_CarouselRTLNextScrollsTrack(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div dir="rtl" style="--w:200px">`+string(carouselHTML("rtln", 6, false))+`</div>`, CarouselBehaviorName)
	mustClick(t, ctx, `#rtln [data-hui-carousel-next]`)
	mustClick(t, ctx, `#rtln [data-hui-carousel-next]`)
	mustPoll(t, ctx, `document.querySelector('#rtln [data-hui-carousel-track]').scrollLeft <= -399`, "RTL Next did not scroll track")
}

func TestE2E_CarouselScaledCountsPositions(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px;transform:scale(.5);transform-origin:0 0">`+string(carouselHTML("half", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('half').shown === 4`, "half scale did not count 4 dots")
	for range 3 {
		mustEval(t, ctx, `document.querySelector('#half [data-hui-carousel-next]').click()`)
	}
	mustPoll(t, ctx, `(() => { const tr = document.querySelector('#half [data-hui-carousel-track]'); return tr.scrollLeft >= tr.scrollWidth - tr.clientWidth - 1; })() && (`+dotsState+`)('half').current === 3`, "half scale Next did not reach end")
}

func TestE2E_CarouselNestedStaysOwn(t *testing.T) {
	slides := []CarouselSlide{{Content: carouselHTML("inner", 3, false)}}
	for range 4 {
		slides = append(slides, CarouselSlide{Content: render.Text("Outer")})
	}
	ctx := openBehavior(t, carouselLayout+string(Carousel(CarouselProps{Label: "Outer", ID: "outer", Slides: slides}, nil)), CarouselBehaviorName)
	mustEval(t, ctx, `[...document.querySelectorAll('#outer [data-hui-carousel-next]')].find(n => n.closest('[data-hui-carousel]').id === 'outer').click()`)
	mustPoll(t, ctx, `document.querySelector('#outer [data-hui-carousel-track]').scrollLeft >= 599`, "outer Next did not scroll")
	if carouselCurrent(t, ctx, "inner") != 0 || evalInto[map[string]float64](t, ctx, `(`+dotsState+`)('inner')`)["current"] != 0 {
		t.Error("outer Next moved inner carousel")
	}
	if evalInt(t, ctx, `[...document.querySelectorAll('#outer [data-hui-carousel-goto]')].filter(d => d.closest('[data-hui-carousel]').id === 'outer' && d.getAttribute('aria-current') === 'true').length`) != 1 {
		t.Error("outer carousel current dots != 1")
	}
}

// --- StepWizard ---

func wizardIslandPage(t *testing.T, current int, errors string) string {
	t.Helper()
	return `<div data-cui-signal="setup" data-cui-signal-mode="html">` + string(StepWizard(StepWizardProps{
		Action: "/__hui/setup", Current: current, ID: "setup",
		Steps:  []WizardStep{{Heading: "Source"}, {Heading: "Build"}},
		Island: Island{Endpoint: "/__hui/setup", Signal: "setup"}, Errors: render.HTML(errors),
	}, nil)) + `</div>`
}

func TestWizardSwapAnnouncesStep(t *testing.T) {
	answer := wizardIslandPage(t, 1, "")
	_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(answer))
		})
	}, WizardBehaviorName, "rpc")
	mustEval(t, ctx, `window.wizardStatusChanges = []; new MutationObserver(rs => rs.forEach(r => { if (r.target.matches?.('[data-hui-step-wizard-status]')) window.wizardStatusChanges.push(r.target.textContent); })).observe(document, {childList: true, subtree: true}); document.querySelector('[data-hui-step-wizard-action="next"]').click();`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.tagName === 'H2' && document.activeElement.textContent === 'Build'`, "focus did not land on new step heading")
	mustPoll(t, ctx, `window.wizardStatusChanges.includes('') && window.wizardStatusChanges.includes('Step 2 of 2')`, "new step not announced")
}

func TestE2E_WizardFailedSubmitFocusesTheSummary(t *testing.T) {
	summary := ValidationSummary(ValidationSummaryProps{ID: "setup-errors", Errors: []FieldError{{Message: "Pick a source"}}}, nil)
	answer := wizardIslandPage(t, 0, string(summary))
	_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(answer))
		})
	}, WizardBehaviorName)
	mustEval(t, ctx, `document.querySelector('[data-hui-step-wizard-action="next"]').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.getAttribute('role') === 'alert'`, "focus did not land on summary")
	mustEval(t, ctx, `window.__huiWizStatusSaid = 0; new MutationObserver(() => window.__huiWizStatusSaid++).observe(document.querySelector('[data-hui-step-wizard-status]'), {childList: true, characterData: true, subtree: true}); document.querySelector('[data-hui-step-wizard-action="next"]').click();`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-form-errors]') !== null`, "failed answer did not arrive")
	if n := evalInt(t, ctx, `window.__huiWizStatusSaid`); n != 0 {
		t.Fatalf("failed submit re-said step %d times", n)
	}
}

func TestWizardNavDropsPendingFocus(t *testing.T) {
	for _, pending := range []bool{true, false} {
		t.Run(fmt.Sprint("pending=", pending), func(t *testing.T) {
			received, release := make(chan struct{}, 1), make(chan struct{})
			dest := wizardIslandPage(t, 1, "")
			_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
				mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
					received <- struct{}{}
					if pending {
						awaitRelease(r, release)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				})
				mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprint(w, `<main><div id="other">`+dest+`</div></main>`)
				})
			}, WizardBehaviorName, "rpc")
			t.Cleanup(func() { close(release) })
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`Promise.all(['rpc', 'headless-wizard'].map(n => window.__gofastr.loadModule(n)))`, chromedp.EvalAwaitPromise))
			mustEval(t, ctx, `window.__answered = false; const send = window.__gofastr.fetch; window.__gofastr.fetch = (...a) => send(...a).finally(() => { window.__answered = true; }); document.querySelector('[data-hui-step-wizard-action="next"]').click();`)
			waitSignal(t, received, 5*time.Second, "wizard did not submit")
			if !pending {
				mustPoll(t, ctx, `window.__answered`, "failed request did not finish")
			}
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/other')`),
				chromedp.Poll[chromedp.Void](`location.pathname === '/other' && document.getElementById('other') !== null`),
				chromedp.Evaluate[chromedp.Void](`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`, chromedp.EvalAwaitPromise),
			)
			if evalBool(t, ctx, `document.activeElement.matches('h2')`) {
				t.Fatal("unrelated navigation focused wizard heading")
			}
		})
	}
}

func TestE2E_StepWizardEnterInAFieldSubmitsNext(t *testing.T) {
	ctx := openBehavior(t, string(enterWizard(1)))
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('form').addEventListener('submit', (e) => { e.preventDefault(); window.__by = String(new FormData(e.target, e.submitter).getAll('wizard_action')); })`),
		chromedp.Focus(chromedp.ID(`wf`)),
		chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `window.__by !== undefined`, "Enter submitted nothing")
	if got := evalString(t, ctx, `window.__by`); got != "next" {
		t.Fatalf("Enter submitted %q, want next", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`wf`)), chromedp.KeyEvent("\t"))
	if got := evalString(t, ctx, `document.activeElement.value || document.activeElement.tagName`); got != "back" {
		t.Fatalf("Tab landed on %q, want back", got)
	}
}
