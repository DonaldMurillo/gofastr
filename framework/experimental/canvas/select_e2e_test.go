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
		const s = document.querySelector('.fui-canvas__area > span');
		return s.hidden ? 'none' : [s.style.left, s.style.top, s.style.width, s.style.height].join(' ');
	})()`
	focusArea = `document.querySelector('.fui-canvas__area').focus()`
)

func run(js string) chromedp.Action[chromedp.Void] { return chromedp.Evaluate[chromedp.Void](js) }

func ask(t *testing.T, tab context.Context, js string) string {
	t.Helper()
	var got string
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`String(`+js+`)`, &got))
	return got
}

// A parent that stretches the drawing's root, and padding on it, move nothing
// that sits on the drawing.
func TestWhatIsOverADrawingStaysOnIt(t *testing.T) {
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(`(() => {
		document.querySelector('#region').style.cssText = 'display:grid;height:400px;width:600px';
		document.querySelector('#slide').style.cssText = 'max-inline-size:none;inline-size:auto;padding:20px 30px';
	})()`))
	got := ask(t, tab, `['canvas', '.fui-canvas__area', '[data-fui-canvas-box]'].map((s) => {
		const r = document.querySelector(s).getBoundingClientRect(), root = document.querySelector('#slide').getBoundingClientRect();
		return [r.x - root.x, r.y - root.y, r.width, r.height].join(' ');
	}).join(', ')`)
	if want := "30 20 200 100, 30 20 200 100, 30 20 20 20"; got != want {
		t.Errorf("the canvas, the area and the link are at %s, want %s", got, want)
	}
	if got := ask(t, tab, `getComputedStyle(document.querySelector('.fui-canvas__area')).touchAction`); got != "pan-y pinch-zoom" {
		t.Errorf("a touch on the drawing may only %s", got)
	}
}

// The drawing is replaced in the same task that sent the area, so the answer
// always comes after.
func TestAnAnswerSurvivesAnUpdate(t *testing.T) {
	tab := slideTab(t)
	press := func(key string) string {
		return `document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key: '` + key + `', bubbles: true }));`
	}
	chromedptest.MustDo(t, tab, run(focusArea+`;`+press("ArrowRight")+press("Enter")+swapJS(slide(0, "", canvas.Rect{}))), poll(rowsJS+` === '80 40 40 20'`))
	if got := ask(t, tab, `document.querySelectorAll('form').length`); got != "2" {
		t.Errorf("the page has %s forms after one area was sent, want the drawing's and one that waits for the answer", got)
	}
}

func TestAnUnsentBoxSurvivesAnUpdate(t *testing.T) {
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight))
	before := ask(t, tab, markJS)
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{X: 1, Y: 1, W: 9, H: 9})))
	if after := ask(t, tab, markJS); before != "42% 40% 20% 20%" || after != before {
		t.Errorf("the box moved from %s to %s before it was sent", before, after)
	}
}

func TestAFlatDragMarksAThinArea(t *testing.T) {
	tab := slideTab(t)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(moved, x+140, y+80), mouse(released, x+140, y+80), poll(rowsJS+` === '60 80 80 1'`),
		// Along the right edge the area has no room to grow to the right.
		mouse(pressed, x+199.9, y+30), mouse(moved, x+220, y+70), mouse(released, x+220, y+70), poll(rowsJS+` === '199 30 1 40'`))
}

func TestEscapeEndsADrag(t *testing.T) {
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
	tab := slideTab(t, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	const focus = `document.activeElement.id || document.activeElement.tagName`
	chromedptest.MustDo(t, tab, run(focusArea), swapSlide(slide(0, "", canvas.Rect{})))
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
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(markJS+` !== 'none'`),
		run(`window.__gofastr.navigate('/every')`), poll(`!!document.querySelector('#every canvas')?.style.width`),
		run(`window.__gofastr.navigate('/slide?again=1')`), poll(`!!document.querySelector('#slide canvas')?.style.width`))
	if got := ask(t, tab, markJS); got != "none" {
		t.Errorf("a box marked on another page is drawn at %s", got)
	}
}

// Only one drawing on a page has a box that was not sent.
func TestASecondDrawingTakesTheBox(t *testing.T) {
	tab := slideTab(t)
	second := canvas.Render(canvas.Config{
		Width: 200, Height: 100, Label: "Second", ID: "second", Draw: func(*canvas.Context) {},
		Select: &canvas.Select{Label: "Choose others", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("rows"))},
	})
	both := ui.Stack(ui.StackConfig{}, slide(0, "", canvas.Rect{}), html.Div(html.DivConfig{}, second))
	const hidden = `[...document.querySelectorAll('.fui-canvas__area > span')].map((s) => s.hidden).join(' ')`
	chromedptest.MustDo(t, tab, swapSlide(both), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(hidden+` === 'false true'`),
		run(`document.querySelector('#second-select').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(hidden+` === 'true false'`),
		chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`))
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

func TestOnlyTheMainButtonMarks(t *testing.T) {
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
			const c = document.querySelector('canvas').getBoundingClientRect(), r = document.querySelector('.fui-canvas__label').getBoundingClientRect();
			return [(c.x + 100 - r.x) / r.width, (c.y + 50 - r.y) / r.height].map((v) => +v.toFixed(2)).join(' ');
		})()`)
		if want := fmt.Sprint(tc.across, " ", tc.along); got != want {
			t.Errorf("%s %s puts the point at %s of the label, want %s", tc.align, tc.baseline, got, want)
		}
	}
}
