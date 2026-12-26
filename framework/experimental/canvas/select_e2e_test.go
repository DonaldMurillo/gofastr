package canvas_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const (
	pressed  = input.DispatchMouseEventTypeMousePressed
	moved    = input.DispatchMouseEventTypeMouseMoved
	released = input.DispatchMouseEventTypeMouseReleased

	markJS = `(() => {
		const s = document.querySelector('.canvas-area > span');
		return s.hidden ? 'none' : [s.style.left, s.style.top, s.style.width, s.style.height].join(' ');
	})()`
	focusArea = `document.querySelector('.canvas-area').focus()`
)

func run(js string) chromedp.Action[chromedp.Void] { return chromedp.Evaluate[chromedp.Void](js) }

// focusOn makes a page that nobody looks at report where its focus goes.
var focusOn = chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true})

// hover moves the pointer with no button down.
func hover(x, y float64) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: moved, X: x, Y: y, Button: input.MouseButtonNone})
}

func ask(t *testing.T, tab context.Context, js string) string {
	t.Helper()
	var got string
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`String(`+js+`)`, &got))
	return got
}

// A parent that stretches the drawing's root, and padding on it, move nothing
// that sits on the drawing.
func TestWhatIsOverADrawingStaysOnIt(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(`(() => {
		document.querySelector('#region').style.cssText = 'display:grid;height:400px;width:600px';
		document.querySelector('#slide').style.cssText = 'max-inline-size:none;inline-size:auto;padding:20px 30px';
	})()`))
	got := ask(t, tab, `['canvas', '.canvas-area', '[data-fui-canvas-box]'].map((s) => {
		const r = document.querySelector(s).getBoundingClientRect(), root = document.querySelector('#slide').getBoundingClientRect();
		return [r.x - root.x, r.y - root.y, r.width, r.height].join(' ');
	}).join(', ')`)
	if want := "30 20 200 100, 30 20 200 100, 30 20 20 20"; got != want {
		t.Errorf("the canvas, the area and the link are at %s, want %s", got, want)
	}
	if got := ask(t, tab, `getComputedStyle(document.querySelector('.canvas-area')).touchAction`); got != "pan-y pinch-zoom" {
		t.Errorf("a touch on the drawing may only %s", got)
	}
}

// The drawing is replaced in the same task that sent the area, so the answer
// always comes after.
func TestAnAnswerSurvivesAnUpdate(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	press := func(key string) string {
		return `document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key: '` + key + `', bubbles: true }));`
	}
	chromedptest.MustDo(t, tab, run(focusArea+`;`+press("ArrowRight")+press("Enter")+swapJS(slide(0, "", canvas.Rect{}))), poll(rowsJS+` === '80 40 40 20'`))
	if got := ask(t, tab, `document.querySelectorAll('form').length`); got != "1" {
		t.Errorf("the page has %s forms after one area was sent, want one", got)
	}
	// Its place says "Loading" while the answer is on its way. The box is the one
	// the server took, moved once more.
	chromedptest.MustDo(t, tab, run(`document.querySelector('#rows').textContent = ''`), chromedp.Evaluate[chromedp.Void](`(async () => {`+
		focusArea+`;`+press("ArrowRight")+press("Enter")+swapJS("<p>Loading</p>")+`;await 0;await 0;`+swapJS(slide(0, "", canvas.Rect{}))+`})()`), poll(rowsJS+` === '84 40 40 20'`))
}

func TestAnUnsentBoxSurvivesAnUpdate(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight))
	before := ask(t, tab, markJS)
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{X: 1, Y: 1, W: 9, H: 9})))
	if after := ask(t, tab, markJS); before != "42% 40% 20% 20%" || after != before {
		t.Errorf("the box moved from %s to %s before it was sent", before, after)
	}
}

// A modal puts the focus on the drawing before the browser has this script.
func TestAnUnsentBoxSurvivesInAModal(t *testing.T) {
	t.Parallel()
	tab := openedTab(t, "/modal")
	chromedptest.MustDo(t, tab, poll(`document.activeElement.id === 'slide-select'`), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight), swapSlide(slide(0, "", canvas.Rect{})))
	if got := ask(t, tab, markJS+` + ' ' + document.activeElement.id`); got != "42% 40% 20% 20% slide-select" {
		t.Errorf("after an update the box and the focus are %s", got)
	}
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === 'dialog 84 40 40 20'`), chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === 'dialog 0 0 0 0'`))
	if got := ask(t, tab, openJS); got != "true" {
		t.Error("Escape for the box closed the modal")
	}
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Escape), poll(`!(`+openJS+`)`))
}

// Its box is the reader's while they are at it. When they leave it for a
// button that takes it away, the answer does.
func TestAnUnsentBoxGoesWhenTheReaderLeaves(t *testing.T) {
	t.Parallel()
	tab := slideTab(t, focusOn)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), run(`document.querySelector('main a').focus()`))
	if got := ask(t, tab, markJS); got != "40% 40% 20% 20%" {
		t.Errorf("the box went to %s when the focus left it", got)
	}
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.Enter), chromedp.Sleep(200*time.Millisecond))
	if got := ask(t, tab, markJS+` + ' ' + `+rowsJS); got != "none " {
		t.Errorf("after an update the box and the rows are %q", got)
	}
	// Back on the drawing, the box is the server's.
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.ArrowRight), run(`document.querySelector('main a').focus()`), swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})),
		run(focusArea), swapSlide(slide(0, "", canvas.Rect{X: 100, Y: 10, W: 40, H: 40})))
	if got := ask(t, tab, markJS); got != "50% 10% 20% 40%" {
		t.Errorf("the box is at %s, the server's is at 50%%", got)
	}
}

// The server marks another area while the reader has the button down, and the
// drag ends without a box.
func TestAPressLeavesTheServersArea(t *testing.T) {
	t.Parallel()
	area := func(x float64) render.HTML { return slide(0, "", canvas.Rect{X: x, Y: 10, W: 40, H: 40}) }
	for name, tc := range map[string]struct {
		before, after []chromedp.Action[chromedp.Void]
	}{
		"no move":            {nil, []chromedp.Action[chromedp.Void]{mouse(released, 150, 80)}},
		"a release not seen": {[]chromedp.Action[chromedp.Void]{mouse(moved, 170, 90)}, []chromedp.Action[chromedp.Void]{hover(180, 90)}},
	} {
		t.Run(name, func(t *testing.T) {
			tab := slideTab(t, focusOn)
			chromedptest.MustDo(t, tab, run(`document.querySelector('#region').style.cssText = 'position:fixed;left:0;top:0'`), swapSlide(area(20)), mouse(pressed, 150, 80))
			chromedptest.MustDo(t, tab, append(append(tc.before, swapSlide(area(100))), tc.after...)...)
			if got := ask(t, tab, markJS); got != "50% 10% 20% 40%" {
				t.Errorf("the box is at %s, the server's is at 50%%", got)
			}
			chromedptest.MustDo(t, tab, swapSlide(area(120)), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '124 10 40 40'`))
		})
	}
}

func TestALostDragLeavesTheUnsentBox(t *testing.T) {
	t.Parallel()
	tab := slideTab(t, focusOn)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), mouse(pressed, x+60, y+80), mouse(moved, x+100, y+90), hover(x+120, y+90),
		swapSlide(slide(0, "", canvas.Rect{})))
	if got := ask(t, tab, markJS); got != "40% 40% 20% 20%" {
		t.Errorf("the box is at %s", got)
	}
}

// The browser takes the pointer back while the drawing is out of the page.
func TestALostDragWithNoDrawing(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, run(`window.failed = []; addEventListener('error', (e) => failed.push(e.message))`),
		mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), run(`document.querySelector('#region').textContent = ''; document.dispatchEvent(new PointerEvent('pointercancel', { pointerId: 1 }))`),
		swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), mouse(moved, x+120, y+40))
	if got := ask(t, tab, markJS+` + ' ' + failed`); got != "10% 10% 20% 40% " {
		t.Errorf("the box and the errors are %s, the server's box is at 10%%", got)
	}
}

// A palm on the screen ends a drag of the mouse, which leaves the box as it was.
func TestAnotherPointerEndsTheDrag(t *testing.T) {
	t.Parallel()
	tab := slideTab(t, chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}))
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40),
		touch(input.DispatchTouchEventTypeTouchStart, x+150, y+90), touch(input.DispatchTouchEventTypeTouchEnd), mouse(moved, x+140, y+30), mouse(released, x+140, y+30), chromedp.Sleep(200*time.Millisecond))
	if got := ask(t, tab, markJS+` + ' ' + `+rowsJS); got != "10% 10% 20% 40% " {
		t.Errorf("the box and the rows are %q, the server's box is at 10%%", got)
	}
}

// Each box that is sent leaves one form in the page, not one more.
func TestOneFormWaits(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`),
		chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '84 40 40 20'`))
	forms := func(after string) {
		t.Helper()
		if got := ask(t, tab, `document.querySelectorAll('form').length`); got != "1" {
			t.Errorf("the page has %s forms after %s, want one", got, after)
		}
	}
	forms("two boxes")
	other := canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Other", ID: "other", Draw: func(*canvas.Context) {},
		Select: &canvas.Select{Label: "Choose", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("rows"))}})
	chromedptest.MustDo(t, tab, swapSlide(other), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`))
	forms("a box on the next drawing")
}

// The rest of the action runs when the answer takes the place of the drawing.
func TestAnAnswerCanReplaceItsDrawing(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chart := canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Chart", ID: "chart", Draw: func(*canvas.Context) {},
		Select: &canvas.Select{Label: "Choose", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("rows"), interactive.OpenWidget("dialog"))}})
	chromedptest.MustDo(t, tab, focusOn, chromedp.Navigate(base+"/modal"), poll(`!!window.__gofastr?._html`),
		run(fmt.Sprintf(`document.querySelector('#rows').innerHTML = window.__gofastr._html(%q)`, chart)), poll(`!!window.__gofastr._moduleScanners?.['canvas-select']`),
		run(`document.querySelector('#chart-select').focus()`), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`), poll(openJS))
}

// The page has the module that sends a box before the first one.
func TestTheRequestModuleComesWithTheDrawing(t *testing.T) {
	t.Parallel()
	chromedptest.MustDo(t, slideTab(t), poll(`!!window.__gofastr.loadedModules.rpc`))
}

// The answer to a box is dropped when it finds no drawing: the rows, the
// address and all.
func TestAFormGoesWithItsDrawing(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const mark = `;for (const key of ['ArrowRight', 'Enter']) document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));`
	chart := canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Chart", ID: "chart", Draw: func(*canvas.Context) {},
		Select: &canvas.Select{Label: "Choose", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("rows"), interactive.PushState("/pushed"))}})
	const state = `[document.querySelectorAll('form').length, location.pathname, ` + rowsJS + `].join(' ')`
	chromedptest.MustDo(t, tab, swapSlide(chart), run(focusArea+mark+`document.querySelector('#region').textContent = ''`), chromedp.Sleep(300*time.Millisecond))
	if got := ask(t, tab, state); got != "0 /slide " {
		t.Errorf("without the drawing the forms, the address and the rows are %q", got)
	}
	chromedptest.MustDo(t, tab, swapSlide(chart), run(focusArea+mark), poll(rowsJS+` === '80 40 40 20'`))
	if got := ask(t, tab, state); got != "1 /pushed 80 40 40 20" {
		t.Errorf("with the drawing the forms, the address and the rows are %q", got)
	}
}

// waitingJS drives two drawings, a and b, whose requests wait for done. Each
// log says where their boxes are.
const waitingJS = `
	const out = [], open = [], wait = (ms) => new Promise((r) => setTimeout(r, ms));
	window.__gofastr.fetch = (url, o) => new Promise((yes, no) => {
		open.push(yes);
		o.signal?.addEventListener('abort', () => no(new DOMException('', 'AbortError')));
	});
	Element.prototype.setPointerCapture = () => {};
	const area = (id) => document.querySelector('#' + id + '-select');
	const key = (id, key) => { area(id).focus(); area(id).dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true })); };
	const first = Object.fromEntries(['a', 'b'].map((id) => [id, document.querySelector('#' + id).outerHTML]));
	const fresh = async (id) => { document.querySelector('#' + id).outerHTML = window.__gofastr._html(first[id]); await wait(20); };
	const send = async (id) => { key(id, 'ArrowRight'); key(id, 'Enter'); await wait(20); };
	const pointer = (type, share) => {
		const r = area('a').getBoundingClientRect(), at = { clientX: r.left + r.width * share, clientY: r.top + r.height * share };
		area('a').dispatchEvent(new PointerEvent(type, { pointerId: 1, isPrimary: true, buttons: 1, bubbles: true, ...at }));
	};
	const done = async (status) => {
		open.pop()(new Response(status === 200 ? 'rows' : '{"error":"Too wide"}', { status, headers: { 'Content-Type': status === 200 ? 'text/html' : 'application/json' } }));
		await wait(50);
	};
	const away = async (id, during) => { const el = document.querySelector('#' + id), was = el.parentElement, next = el.nextSibling; el.remove(); await during(); was.insertBefore(el, next); await wait(20); };
	const log = () => out.push(['a', 'b'].map((id) => { const s = area(id).querySelector('span'); return s.hidden ? 'none' : s.style.left; }).join(' '));
	const said = () => out.push(document.querySelector('#a [role=status]').textContent);`

// The server's boxes are at 10%, and the reader moves one to 12% and sends it.
func TestABoxOnItsWay(t *testing.T) {
	t.Parallel()
	drawing := func(id, signal string) render.HTML {
		return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: id, ID: id, Draw: func(*canvas.Context) {},
			Select: &canvas.Select{Label: "Choose", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal(signal)), Area: canvas.Rect{X: 20, Y: 10, W: 40, H: 40}}})
	}
	for name, tc := range map[string]struct{ signal, do, want string }{
		"taken":                            {"others", `await send('a'); log(); key('b', 'ArrowDown'); log(); await done(200); log()`, "12% 10%, 12% 10%, 12% 10%"},
		"refused":                          {"others", `await send('a'); await done(422); log(); key('b', 'ArrowDown'); log()`, "12% 10%, 10% 10%"},
		"refused, and sent again":          {"others", `await send('a'); await done(422); key('a', 'Enter'); await wait(20); await done(200); key('b', 'ArrowDown'); log()`, "12% 10%"},
		"the reader leaves and comes back": {"others", `await send('a'); key('b', 'ArrowDown'); key('a', 'ArrowRight'); log(); await done(200); log(); key('b', 'ArrowDown'); log()`, "14% 10%, 14% 10%, 12% 10%"},
		"refused after the reader left":    {"others", `await send('a'); key('b', 'ArrowDown'); log(); await done(422); log()`, "12% 10%, 10% 10%"},
		"a drag the browser cancels":       {"others", `await send('a'); pointer('pointerdown', 0.6); pointer('pointermove', 0.9); log(); pointer('pointercancel', 0.9); log(); await done(200); log()`, "60% 10%, 12% 10%, 12% 10%"},
		"Escape, and it is taken":          {"others", `key('a', 'Escape'); await wait(20); log(); await done(200); log(); said()`, "none 10%, none 10%, "},
		"Escape, and it is refused":        {"others", `key('a', 'Escape'); await wait(20); log(); await done(422); log(); said(); key('a', 'Escape'); await wait(20); out.push(open.length)`, "none 10%, 10% 10%, Box from 10% to 30% across, 10% to 50% down., 1"},
		"Escape is refused during a press": {"others", `key('a', 'Escape'); await wait(20); pointer('pointerdown', 0.6); await done(422); log()`, "10% 10%"},
		"a drag, and it is taken":          {"others", `pointer('pointerdown', 0.6); pointer('pointermove', 0.9); pointer('pointerup', 0.9); await wait(20); await done(200); log(); said()`, "60% 10%, "},
		"a newer one still out":            {"rows", `await send('a'); await send('b'); log(); pointer('pointerdown', 0.6); log()`, "10% 12%, 10% 12%"},
		"a newer one on its signal":        {"rows", `await send('a'); await send('b'); await done(200); log()`, "10% 12%"},
		"its drawing leaves and is back":   {"others", `await send('a'); await away('a', () => done(200)); log(); pointer('pointerdown', 0.6); log()`, "12% 10%, 12% 10%"},
		"a poll, and it is taken":          {"others", `await send('a'); await fresh('a'); log(); await done(200); log(); key('b', 'ArrowDown'); log()`, "12% 10%, 12% 10%, 12% 10%"},
		"a poll, and it is refused":        {"others", `await send('a'); await fresh('a'); await done(422); log(); key('a', 'Enter'); await wait(20); out.push(open.length); await done(200); key('b', 'ArrowDown'); log()`, "12% 10%, 1, 12% 10%"},
		"a poll after the reader left":     {"others", `await send('a'); key('b', 'ArrowDown'); await fresh('a'); log(); await done(422); log()`, "12% 10%, 10% 10%"},
		"the answer brings the drawing":    {"others", `await send('a'); open.pop()(new Response(new ReadableStream(), { headers: { 'Content-Type': 'text/html' } })); await wait(20); await fresh('a'); log()`, "10% 10%"},
		"away when the reader left":        {"others", `key('a', 'ArrowRight'); await away('a', () => key('b', 'ArrowDown')); pointer('pointerdown', 0.6); log()`, "10% 10%"},
	} {
		t.Run(name, func(t *testing.T) {
			tab := slideTab(t)
			chromedptest.MustDo(t, tab, swapSlide(ui.Stack(ui.StackConfig{}, drawing("a", "rows"), drawing("b", tc.signal))), poll(`!!window.__gofastr.loadedModules.rpc`),
				run(`(async () => {`+waitingJS+tc.do+`; window.log = out.join(', '); })()`), poll(`window.log !== undefined`))
			if got := ask(t, tab, `window.log`); got != tc.want {
				t.Errorf("the boxes are at %s, want %s", got, tc.want)
			}
		})
	}
}

// An answer the server gave is applied to its end, also when the drawing or the
// widget around it goes and the reader sends a box on another drawing.
func TestAnAnswerIsReadToItsEnd(t *testing.T) {
	t.Parallel()
	drawing := func(id, signal string) render.HTML {
		return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: id, ID: id, Draw: func(*canvas.Context) {},
			Select: &canvas.Select{Label: "Choose", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal(signal))}})
	}
	const forms = `out.push([...document.querySelectorAll('form')].length);`
	const answer = `let body; const text = new ReadableStream({ start(c) { body = c; } }), a = document.querySelector('#a').parentElement;
		await send('a'); open.pop()(new Response(text, { headers: { 'Content-Type': 'text/plain' } })); await wait(20);`
	const end = `body.enqueue(new TextEncoder().encode('all of it')); body.close(); await wait(50); out.push(document.querySelector('#rows').textContent);`
	for name, tc := range map[string]struct{ do, want string }{
		"the drawing goes": {answer + `a.remove(); await send('b');` + end, "all of it"},
		"its widget goes":  {`document.querySelector('#a').parentElement.dataset.cuiWidget = '';` + answer + `a.remove(); await wait(20);` + end, "all of it"},
		// A form whose answer was dropped does not come back with its drawing.
		"no answer is left": {`await send('a'); await away('a', async () => { await done(200); await send('b'); });` + forms, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			tab := slideTab(t)
			chromedptest.MustDo(t, tab, swapSlide(ui.Stack(ui.StackConfig{}, html.Div(html.DivConfig{}, drawing("a", "rows")), html.Div(html.DivConfig{}, drawing("b", "others")))), poll(`!!window.__gofastr.loadedModules.rpc`),
				run(`(async () => {`+waitingJS+tc.do+`; window.log = out.join(', '); })()`), poll(`window.log !== undefined`))
			if got := ask(t, tab, `window.log`); got != tc.want {
				t.Errorf("the page has %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEscapeTakesBackABoxOnItsWay(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const keys = `;for (const key of ['ArrowRight', 'Enter', 'Escape']) document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));`
	chromedptest.MustDo(t, tab, run(focusArea+keys), poll(rowsJS+` === '0 0 0 0'`))
	if got := ask(t, tab, markJS); got != "none" {
		t.Errorf("the box is at %s, want none", got)
	}
}

// An app's own form keeps its fields when a drawing sits in it, and gets none
// of the drawing's.
func TestADrawingInAForm(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	field := func(name string) render.HTML {
		return render.VoidTag("input", map[string]string{"name": name, "value": name})
	}
	chromedptest.MustDo(t, tab, swapSlide(render.Tag("form", map[string]string{"id": "host"}, field("before"), slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40}), field("after"))),
		run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '24 10 40 40'`))
	if got := ask(t, tab, `new URLSearchParams(new FormData(document.querySelector('#host')))`); got != "before=before&after=after" {
		t.Errorf("the app's form sends %s", got)
	}
}

// A side the arrow key does not move keeps its length, however thin.
func TestAThinBoxGrowsOneWay(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	shift := chromedp.KeyModifiers(chromedp.ModifierShift)
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 1})), run(focusArea),
		chromedp.KeyEvent(kb.ArrowRight, shift), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` !== ''`))
	if got := ask(t, tab, rowsJS); got != "20 10 44 1" {
		t.Errorf("Shift and an arrow to the right made the box %s", got)
	}
}

// The keys that work the box do nothing else, and the rest stay the page's.
func TestOnlyItsKeysAreTaken(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	got := ask(t, tab, `(() => {
		const area = document.querySelector('.canvas-area');
		let heard = 0;
		document.addEventListener('keydown', () => heard++);
		const taken = (key, more) => +!area.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...more }));
		return [taken('Escape'), taken('Enter'), taken('a'), taken('Tab'), taken('ArrowUp', { ctrlKey: true }), taken('ArrowUp', { metaKey: true }), taken('ArrowUp', { altKey: true }),
			taken('ArrowUp', { isComposing: true }), taken('ArrowUp', { keyCode: 229 }), heard, `+markJS+`,
			taken('ArrowUp'), taken('ArrowDown'), taken('ArrowLeft'), taken('ArrowRight'), taken('Enter'), taken('Escape'), heard].join(' ');
	})()`)
	if want := "0 0 0 0 0 0 0 0 0 9 none 1 1 1 1 1 1 9"; got != want {
		t.Errorf("the page lost %s, want %s", got, want)
	}
}

// A press, a drag over an update and an Escape for the box are not a click
// outside or an Escape for what holds the drawing. The next Escape is.
func TestAPopoverStaysOpen(t *testing.T) {
	t.Parallel()
	tab := openedTab(t, "/popover")
	chromedptest.MustDo(t, tab, run(`window.clicks = []; addEventListener('click', (e) => clicks.push(e.target.id))`))
	expect := func(after, want string) {
		t.Helper()
		if got := ask(t, tab, openJS+` + ' ' + `+markJS+` + ' ' + clicks.splice(0)`); got != want {
			t.Errorf("after %s the popover, the box and the clicks are %q, want %q", after, got, want)
		}
	}
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(released, x+60, y+80), chromedp.Sleep(100*time.Millisecond))
	expect("a press", "true none slide-select")
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), swapSlide(slide(0, "", canvas.Rect{})),
		mouse(moved, x+140, y+30), mouse(released, x+140, y+30), poll(rowsJS+` === 'chart 60 30 80 50'`))
	expect("a drag over an update", "true 30% 30% 40% 50% ")
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), mouse(moved, 1, 1), mouse(released, 1, 1), poll(rowsJS+` === 'chart 0 0 60 80'`), chromedp.Sleep(100*time.Millisecond))
	expect("a drag that ends outside", "true 0% 0% 30% 80% ")
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === 'chart 0 0 0 0'`))
	expect("Escape", "true none ")
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Escape), poll(`!(`+openJS+`)`))
}

func TestAFlatDragMarksAThinArea(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(moved, x+140, y+80), mouse(released, x+140, y+80), poll(rowsJS+` === '60 80 80 1'`),
		// Along the right edge the area has no room to grow to the right.
		mouse(pressed, x+199.9, y+30), mouse(moved, x+220, y+70), mouse(released, x+220, y+70), poll(rowsJS+` === '199 30 1 40'`))
}

func TestEscapeEndsADrag(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, run(`window.failed = []; addEventListener('error', (e) => failed.push(e.message))`),
		mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), chromedp.KeyEvent(kb.Escape), mouse(moved, x+120, y+40), mouse(released, x+120, y+40))
	if got := ask(t, tab, markJS+` + ' ' + `+rowsJS+` + failed`); got != "none " {
		t.Errorf("after Escape the box, the rows and the errors are %q", got)
	}
}

// Escape tells the server when it was sent the box, and leaves a box it never
// heard of alone.
func TestEscapeClearsWhatWasSent(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Escape), chromedp.Sleep(200*time.Millisecond))
	if got := ask(t, tab, markJS+` + `+rowsJS); got != "none" {
		t.Errorf("Escape on an unsent box answered %q", got)
	}
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`),
		chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === '0 0 0 0'`),
		swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), poll(markJS+` === '10% 10% 20% 40%'`),
		run(`document.querySelector('#rows').textContent = ''`), chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === '0 0 0 0'`))
	if got := ask(t, tab, markJS); got != "none" {
		t.Errorf("Escape left the server's box at %s", got)
	}
}

func TestKeysSayWhereTheBoxIs(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const said = `document.querySelector('#slide [role="status"]').textContent`
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowDown))
	if got := ask(t, tab, said); got != "Box from 40% to 60% across, 42% to 62% down." {
		t.Errorf("a screen reader hears %q", got)
	}
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Escape))
	if got := ask(t, tab, said); got != "" {
		t.Errorf("after Escape a screen reader hears %q", got)
	}
}

// An update keeps the focus on the area, before its first key as well. A click
// on text outside <main> focuses nothing, and the update must not take the
// focus back.
func TestFocusStaysWhereTheReaderPutIt(t *testing.T) {
	t.Parallel()
	tab := slideTab(t, focusOn)
	const focus = `document.activeElement.id || document.activeElement.tagName`
	chromedptest.MustDo(t, tab, run(focusArea), run(`document.querySelector('#region').textContent = ''`), chromedp.Sleep(50*time.Millisecond), swapSlide(slide(0, "", canvas.Rect{})))
	if got := ask(t, tab, focus); got != "slide-select" {
		t.Errorf("an update put the focus on %s", got)
	}
	chromedptest.MustDo(t, tab, run(`(() => {
		const aside = document.body.appendChild(document.createElement('aside'));
		aside.textContent = 'Aside';
		aside.style.cssText = 'position:fixed;right:0;bottom:0;width:100px;height:100px';
	})()`), chromedp.KeyEvent(kb.ArrowRight))
	var size []float64
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`[innerWidth, innerHeight]`, &size))
	chromedptest.MustDo(t, tab, mouse(pressed, size[0]-50, size[1]-50), mouse(released, size[0]-50, size[1]-50), swapSlide(slide(0, "", canvas.Rect{})))
	if got := ask(t, tab, focus); got != "BODY" {
		t.Errorf("after a click elsewhere an update put the focus on %s", got)
	}
}

func TestABoxStaysOnItsPage(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	mark := func() {
		chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(markJS+` !== 'none'`))
	}
	open := func(page, id string) {
		// The address changes before the page does, and two pages have a #slide.
		chromedptest.MustDo(t, tab, run(`window.left = document.querySelector('canvas'); window.__gofastr.navigate('`+page+`')`),
			poll(`location.pathname + location.search === '`+page+`' && !left.isConnected && !!document.querySelector('#`+id+` canvas')?.style.width`))
	}
	mark()
	open("/every", "every")
	open("/slide?again=1", "slide")
	if got := ask(t, tab, markJS); got != "none" {
		t.Errorf("a box marked two pages ago is drawn at %s", got)
	}
	mark()
	open("/slide?again=2", "slide")
	if got := ask(t, tab, markJS); got != "none" {
		t.Errorf("a box marked on the page before is drawn at %s", got)
	}
}

func TestFormsGoWithTheirPage(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const forms = `document.querySelectorAll('body > form').length + ''`
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`))
	sent := ask(t, tab, forms)
	chromedptest.MustDo(t, tab, run(`window.__gofastr.navigate('/every')`), poll(`!!document.querySelector('#every canvas')?.style.width`))
	if left := ask(t, tab, forms); sent != "1" || left != "0" {
		t.Errorf("%s forms wait for an answer, and %s on the next page", sent, left)
	}
}

// A popover can outlive the page it was opened on.
func TestAPopoverKeepsNoBoxOfAnotherPage(t *testing.T) {
	t.Parallel()
	tab := openedTab(t, "/popover")
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), run(`window.__gofastr.navigate('/every')`), poll(`!!document.querySelector('#every canvas')?.style.width`))
	if got := ask(t, tab, openJS+` + ' ' + `+markJS); got != "true none" {
		t.Errorf("on the next page the popover and the box are %s", got)
	}
}

// both is the slide and a second drawing, whose rows are others.
func both(area canvas.Rect) render.HTML {
	return ui.Stack(ui.StackConfig{}, slide(0, "", area), html.Div(html.DivConfig{}, canvas.Render(canvas.Config{
		Width: 200, Height: 100, Label: "Second", ID: "second", Draw: func(*canvas.Context) {},
		Select: &canvas.Select{Label: "Choose others", Area: area, Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("others"))},
	})), html.Div(html.DivConfig{ID: "others", ExtraAttrs: html.Attrs{"data-cui-signal": "others", "data-cui-signal-mode": "html"}}))
}

const othersJS = `document.querySelector('#others').textContent.trim()`

func TestEachDrawingGetsItsAnswer(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const mark = `;for (const key of ['ArrowRight', 'Enter']) document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));`
	second := `;document.querySelector('#second-select').focus()` + mark
	answered := []chromedp.Action[chromedp.Void]{poll(othersJS + ` === '80 40 40 20'`), poll(rowsJS + ` === '80 40 40 20'`)}
	chromedptest.MustDo(t, tab, swapSlide(both(canvas.Rect{})), run(focusArea+mark+second), answered[0], answered[1], poll(markJS+` === '40% 40% 20% 20%'`))
	// The first drawing is out of the page while the second asks.
	chromedptest.MustDo(t, tab, run(`document.querySelector('#rows').textContent = ''`), swapSlide(both(canvas.Rect{})), chromedp.Evaluate[chromedp.Void](`(async () => {
		const drawing = document.querySelector('#slide'), place = drawing.parentElement;
		`+focusArea+mark+`drawing.remove()`+second+`await 0; place.prepend(drawing);
	})()`), answered[0], answered[1])
}

// The keys take the box to the second drawing while the button is down on the
// first, whose drag ends without a box.
func TestADragStaysOnItsDrawing(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, swapSlide(both(canvas.Rect{})), mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40),
		run(`document.querySelector('#second-select').focus()`), chromedp.KeyEvent(kb.ArrowDown), mouse(moved, x+140, y+30), mouse(released, x+140, y+30), chromedp.Sleep(200*time.Millisecond))
	if got := ask(t, tab, markJS+` + ' ' + document.querySelector('#second-select > span').style.top + ' ' + `+rowsJS+` + `+othersJS); got != "none 40% " {
		t.Errorf("the boxes and the rows are %q", got)
	}
}

// Only one drawing on a page has a box that was not sent, and to pass through
// another with Tab does not start one.
func TestASecondDrawingTakesTheBox(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const hidden = `[...document.querySelectorAll('.canvas-area > span')].map((s) => s.hidden).join(' ')`
	focusSecond := run(`document.querySelector('#second-select').focus()`)
	chromedptest.MustDo(t, tab, swapSlide(both(canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), focusSecond, chromedp.KeyEvent(kb.Shift), poll(hidden+` === 'false true'`),
		chromedp.KeyEvent(kb.ArrowDown), poll(hidden+` === 'true false'`),
		chromedp.KeyEvent(kb.Enter), poll(othersJS+` === '80 40 40 20'`),
		// The server's area shows again when the reader leaves a box that moved it.
		swapSlide(both(canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(markJS+` === '12% 10% 20% 40%'`),
		focusSecond, chromedp.KeyEvent(kb.ArrowDown), poll(markJS+` === '10% 10% 20% 40%'`),
		// Enter in a drawing with no box is not a box.
		swapSlide(both(canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), focusSecond, chromedp.KeyEvent(kb.Enter),
		swapSlide(both(canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), poll(hidden+` === 'false false'`))
}

func touch(kind input.DispatchTouchEventType, at ...float64) chromedp.Action[chromedp.Void] {
	points := []*input.TouchPoint{}
	if at != nil {
		points = append(points, &input.TouchPoint{X: at[0], Y: at[1]})
	}
	return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: points})
}

// A finger marks an area across, over an update, and scrolls the page up and
// down, which leaves the box as it was.
func TestTouch(t *testing.T) {
	t.Parallel()
	tab := slideTab(t, chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}))
	chromedptest.MustDo(t, tab, run(`document.querySelector('main').style.minHeight = '3000px'`))
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab,
		touch(input.DispatchTouchEventTypeTouchStart, x+60, y+30), touch(input.DispatchTouchEventTypeTouchMove, x+90, y+35), touch(input.DispatchTouchEventTypeTouchMove, x+100, y+60),
		swapSlide(slide(0, "", canvas.Rect{})),
		touch(input.DispatchTouchEventTypeTouchMove, x+140, y+80), touch(input.DispatchTouchEventTypeTouchEnd), poll(rowsJS+` === '60 30 80 50'`))
	before := ask(t, tab, markJS)
	chromedptest.MustDo(t, tab, run(`window.ended = []; for (const kind of ['pointercancel', 'pointerup']) addEventListener(kind, () => ended.push(kind))`),
		touch(input.DispatchTouchEventTypeTouchStart, x+20, y+90))
	for i := range 8 {
		chromedptest.MustDo(t, tab, touch(input.DispatchTouchEventTypeTouchMove, x+20, y+80-float64(i*10)), chromedp.Sleep(16*time.Millisecond))
	}
	chromedptest.MustDo(t, tab, touch(input.DispatchTouchEventTypeTouchEnd), poll(`scrollY > 0 && ended.length > 0`))
	if got, want := ask(t, tab, `ended + ' ' + `+markJS+` + ' ' + `+rowsJS), "pointercancel "+before+" 60 30 80 50"; got != want {
		t.Errorf("a scroll over the drawing left %q, want %q", got, want)
	}
}

// The finger that is on the page already is the one that works.
func TestASecondFingerMarksNothing(t *testing.T) {
	t.Parallel()
	tab := slideTab(t, chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 2}))
	x, y := origin(t, tab)
	fingers := func(kind input.DispatchTouchEventType, points ...*input.TouchPoint) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: points})
	}
	first := &input.TouchPoint{X: x + 60, Y: y + 300, ID: new(1.0)}
	chromedptest.MustDo(t, tab, run(`window.marks = new Set(); addEventListener('pointermove', (e) => e.isPrimary || marks.add(`+markJS+`))`),
		fingers(input.DispatchTouchEventTypeTouchStart, first),
		fingers(input.DispatchTouchEventTypeTouchStart, first, &input.TouchPoint{X: x + 60, Y: y + 30, ID: new(2.0)}),
		fingers(input.DispatchTouchEventTypeTouchMove, first, &input.TouchPoint{X: x + 100, Y: y + 32, ID: new(2.0)}),
		fingers(input.DispatchTouchEventTypeTouchMove, first, &input.TouchPoint{X: x + 140, Y: y + 34, ID: new(2.0)}))
	if got := ask(t, tab, `[...marks]`); got != "none" {
		t.Errorf("a second finger marked %q", got)
	}
}

func TestOnlyTheMainButtonMarks(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	right := func(kind input.DispatchMouseEventType, x, y float64) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: kind, X: x, Y: y, Button: input.MouseButtonRight, Buttons: 2, ClickCount: 1})
	}
	chromedptest.MustDo(t, tab, right(pressed, x+60, y+80), right(moved, x+100, y+40), right(released, x+100, y+40))
	if got := ask(t, tab, markJS); got != "none" {
		t.Errorf("the right button marked %s", got)
	}
}

func TestLabelsSitWhereTheyAreAligned(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	label := func(align canvas.Align, baseline canvas.Baseline) render.HTML {
		return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "x", Draw: func(c *canvas.Context) { c.Label("Label", 100, 50, align, baseline) }})
	}
	for _, tc := range []struct {
		align         canvas.Align
		baseline      canvas.Baseline
		across, along float64
	}{
		{canvas.AlignLeft, canvas.TopBaseline, 0, 0}, {canvas.AlignCenter, canvas.MiddleBaseline, 0.5, 0.5}, {canvas.AlignRight, canvas.BottomBaseline, 1, 1},
	} {
		chromedptest.MustDo(t, tab, swapSlide(label(tc.align, tc.baseline)))
		got := ask(t, tab, `(() => {
			const c = document.querySelector('canvas').getBoundingClientRect(), r = document.querySelector('.canvas-label').getBoundingClientRect();
			return [(c.x + 100 - r.x) / r.width, (c.y + 50 - r.y) / r.height].map((v) => +v.toFixed(2)).join(' ');
		})()`)
		if want := fmt.Sprint(tc.across, " ", tc.along); got != want {
			t.Errorf("%s %s puts the point at %s of the label, want %s", tc.align, tc.baseline, got, want)
		}
	}
}
