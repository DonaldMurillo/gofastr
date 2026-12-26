package canvas_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/testkit/nojstest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// slide is a drawing whose bar, circle and link sit at x. A second circle is
// missing while x is 0, one more shape or an outline makes the calls differ,
// and "at once" has no transition.
func slide(x float64, extra string, area canvas.Rect) render.HTML {
	reading := math.NaN()
	if x > 0 {
		reading = 100
	}
	move := 1500 * time.Millisecond
	if extra == "at once" {
		move = 0
	}
	return canvas.Render(canvas.Config{
		Width: 200, Height: 100, Label: "Slide", ID: "slide",
		Transition: move,
		Select:     &canvas.Select{Label: "Choose rows", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("rows")), Area: area},
		Draw: func(c *canvas.Context) {
			c.SetFillStyle(canvas.RGB(255, 0, 0))
			if extra == "an outline" {
				c.StrokeRect(x, 0, 20, 20)
			} else {
				c.FillRect(x, 0, 20, 20)
			}
			c.FillCircles([]float64{x + 10, reading}, []float64{50, 50}, 8)
			if extra == "before the link" {
				c.FillRect(0, 90, 5, 5)
			}
			c.Link("/every", "Bar at "+fmt.Sprint(x), x, 0, 20, 20)
			if extra == "after the link" {
				c.FillRect(0, 90, 5, 5)
			}
		},
	})
}

func slideRegion() render.HTML {
	return ui.Stack(ui.StackConfig{},
		html.Div(html.DivConfig{ID: "region"}, slide(0, "", canvas.Rect{})), rows())
}

func rows() render.HTML {
	return html.Div(html.DivConfig{ID: "rows", ExtraAttrs: html.Attrs{"data-cui-signal": "rows", "data-cui-signal-mode": "html"}})
}

// mountSlide serves the rows, with the widget that asked in front.
func mountSlide(app *framework.App) {
	app.Router().Get("/rows", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		area, err := canvas.SelectedArea(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<p>%s %.0f %.0f %.0f %.0f</p>", r.Header.Get("X-FUI-Widget"), area.X, area.Y, area.W, area.H)
	}))
	for _, w := range []*widget.Builder{preset.Popover("chart").Pages("/popover"), preset.Modal("dialog").Pages("/modal")} {
		widget.MountBuilder(app.Router(), w.LabelledBy("chart-title").Hidden().
			Slot("body", uiapp.NewStaticComponent(ui.Stack(ui.StackConfig{},
				html.Heading(html.HeadingConfig{Level: 2, ID: "chart-title"}, render.Text("Chart")),
				html.Div(html.DivConfig{ID: "region"}, slide(0, "", canvas.Rect{}))))))
	}
}

// opener is a page whose button opens the widget with the slide in it.
func opener(widget string) func() render.HTML {
	return func() render.HTML {
		return ui.Stack(ui.StackConfig{}, interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "Open", ID: "open"}), widget), rows())
	}
}

const openJS = `!!document.querySelector('#region')?.checkVisibility()`

func openedTab(t *testing.T, path string) context.Context {
	t.Helper()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab, focusOn, chromedp.Navigate(base+path), poll(`!!window.__gofastr?.openWidget`), chromedp.Click(chromedp.CSS("#open")),
		poll(`!!document.querySelector('#slide canvas')?.style.width && !!window.__gofastr._moduleScanners['canvas-select'] && `+openJS))
	return tab
}

// swapSlide puts a drawing in the page the way a poll's answer goes in.
func swapSlide(h render.HTML) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](swapJS(h))
}

func swapJS(h render.HTML) string {
	return fmt.Sprintf(`(() => {
		const region = document.querySelector('#region');
		region.innerHTML = window.__gofastr._html(%q);
		for (const scan of Object.values(window.__gofastr._moduleScanners)) scan(region);
	})()`, string(h))
}

func slideTab(t *testing.T, before ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	for _, a := range before {
		chromedptest.MustDo(t, tab, a)
	}
	chromedptest.MustDo(t, tab, chromedp.Navigate(base+"/slide"), chromedp.Evaluate[chromedp.Void](pixelJS),
		poll(`!!document.querySelector('canvas').style.width && !!window.__gofastr._moduleScanners['canvas-select'] && pixel(10, 10) === '255,0,0,255'`))
	return tab
}

const leftJS = `parseFloat(document.querySelector('[data-fui-canvas-box]').style.left)`

func TestTransitionMovesMarksAndLinks(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	var lefts []float64
	chromedptest.MustDo(t, tab, swapSlide(slide(180, "", canvas.Rect{})),
		chromedptest.EvalInto(`new Promise((done) => {
			const seen = [];
			(function look() {
				const left = `+leftJS+`;
				seen.push(left);
				left < 90 ? requestAnimationFrame(look) : done(seen);
			})();
		})`, &lefts, chromedp.EvalAwaitPromise),
		// The link's place rounds to its last one a frame before the move ends.
		poll(`[pixel(10, 10), pixel(190, 10), pixel(190, 50), pixel(100, 50)].join(' ') === '0,0,0,0 255,0,0,255 255,0,0,255 255,0,0,255'`))
	between := 0
	for i, v := range lefts {
		if i > 0 && v < lefts[i-1] {
			t.Errorf("the link went back from %v%% to %v%%", lefts[i-1], v)
		}
		if v > 1 && v < 89 {
			between++
		}
	}
	if between < 3 {
		t.Errorf("the link jumped: its left edge was at %v", lefts)
	}
}

func TestTransitionStartsFromWhatIsShown(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	var lefts []float64
	chromedptest.MustDo(t, tab, swapSlide(slide(180, "", canvas.Rect{})), poll(leftJS+` > 30`),
		chromedptest.EvalInto(`(() => { const at = `+leftJS+`; `+swapJS(slide(0, "", canvas.Rect{}))+`; return [at, `+leftJS+`]; })()`, &lefts))
	if math.Abs(lefts[0]-lefts[1]) > 1 {
		t.Errorf("a new drawing mid-move put the link at %v%%, it was at %v%%", lefts[1], lefts[0])
	}
	chromedptest.MustDo(t, tab, poll(leftJS+` === 0`))
}

func TestTransitionStartsFromADrawingWithNone(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	var left float64
	chromedptest.MustDo(t, tab, swapSlide(slide(180, "at once", canvas.Rect{})),
		chromedptest.EvalInto(`(() => { `+swapJS(slide(60, "", canvas.Rect{}))+`; return `+leftJS+`; })()`, &left))
	if left < 85 {
		t.Errorf("the link moves from %v%%, it was shown at 90%%", left)
	}
}

// The page lets go of a drawing that left it, so one with a new ID for each
// update does not fill the memory.
func TestADrawingThatLeftIsFreed(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(`window.left = new WeakRef(document.querySelector('#slide canvas'))`),
		swapSlide(canvas.Render(canvas.Config{Width: 20, Height: 20, Label: "Another", ID: "another", Draw: func(*canvas.Context) {}})),
		chromedp.Sleep(100*time.Millisecond), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	if got := ask(t, tab, `left.deref() === undefined`); got != "true" {
		t.Error("the page still holds the drawing")
	}
}

// The points, the gap and the placed box of one drawing, by their pixels.
func TestColumnsReplay(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	var got string
	chromedptest.MustDo(t, tab, swapSlide(canvas.Render(canvas.Config{
		Width: 200, Height: 100, Label: "Points",
		Draw: func(c *canvas.Context) {
			gap := math.NaN()
			c.SetFillStyle(canvas.RGB(0, 0, 255).Alpha(0.5))
			c.FillCircles([]float64{20, gap, 100, 100}, []float64{20, 20, 20, 20}, 8)
			c.BeginPath()
			c.SetLineWidth(6)
			c.Polyline([]float64{0, 40, gap, 120, 200}, []float64{60, 60, 60, 60, 60})
			c.Stroke()
			c.Translate(100, 0)
			c.Scale(0.5, 1)
			c.Place("<b>x</b>", 0, 40, 100, 20)
		},
	})), chromedptest.EvalInto(`(() => {
		const alpha = (x, y) => pixel(x, y).split(',')[3];
		const s = document.querySelector('[data-fui-canvas-box]').style;
		return [alpha(20, 20), alpha(60, 20), alpha(100, 20), alpha(20, 60), alpha(80, 60), alpha(160, 60), s.left, s.top, s.width, s.height].join(' ');
	})()`, &got))
	if want := "128 0 191 255 0 255 50% 40% 25% 20%"; got != want && got != strings.Replace(want, "191", "192", 1) {
		t.Errorf("one circle, a gap, two circles, a line, its gap, the line and the box are %s, want %s", got, want)
	}
	chromedptest.MustDo(t, tab, swapSlide(canvas.Render(canvas.Config{
		Width: 200, Height: 100, Label: "No points",
		Draw: func(c *canvas.Context) {
			c.Rect(0, 0, 200, 100)
			c.FillCircles(nil, nil, 8)
			c.Fill()
			c.FillRect(0, 0, 10, 10)
			// The last point is left out, so the path is the circle before it.
			c.SetFillStyle(canvas.RGB(0, 0, 255).Alpha(0.5))
			c.FillCircles([]float64{100, math.NaN()}, []float64{80, 80}, 8)
			c.Fill()
		},
	})), poll(`pixel(5, 5).split(',')[3] === '255'`))
	if got := ask(t, tab, `pixel(100, 50).split(',')[3]`); got != "0" {
		t.Error("FillCircles with no points left the path before it, which Fill painted")
	}
	if got := ask(t, tab, `pixel(100, 80).split(',')[3]`); got != "191" && got != "192" {
		t.Errorf("the circle before a gap was filled to %s, want it filled twice", got)
	}
}

func TestTransitionJumps(t *testing.T) {
	t.Parallel()
	reduce := chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}})
	for name, tc := range map[string]struct {
		before []chromedp.Action[chromedp.Void]
		extra  string
	}{
		"for a reader who asked for less motion": {before: []chromedp.Action[chromedp.Void]{reduce}},
		"between drawings that differ":           {extra: "before the link"},
		"to a drawing with one more mark":        {extra: "after the link"},
		"to a drawing with another call":         {extra: "an outline"},
	} {
		t.Run(name, func(t *testing.T) {
			tab := slideTab(t, tc.before...)
			var left float64
			chromedptest.MustDo(t, tab, swapSlide(slide(180, tc.extra, canvas.Rect{})), chromedptest.EvalInto(leftJS, &left))
			if left != 90 {
				t.Errorf("the link is at %v%%, want 90%% at once", left)
			}
		})
	}
}

func mouse(kind input.DispatchMouseEventType, x, y float64) chromedp.Action[chromedp.Void] {
	buttons := int64(1)
	if kind == input.DispatchMouseEventTypeMouseReleased {
		buttons = 0
	}
	return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: kind, X: x, Y: y, Button: input.MouseButtonLeft, Buttons: buttons, ClickCount: 1})
}

func origin(t *testing.T, tab context.Context) (x, y float64) {
	t.Helper()
	var at []float64
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`(() => { const r = document.querySelector('canvas').getBoundingClientRect(); return [r.x, r.y]; })()`, &at))
	return at[0], at[1]
}

const rowsJS = `document.querySelector('#rows').innerText.trim()`

func TestDragSelectsAcrossAnUpdate(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	chromedptest.MustDo(t, tab,
		mouse(input.DispatchMouseEventTypeMousePressed, x+60, y+80), mouse(input.DispatchMouseEventTypeMouseMoved, x+100, y+40),
		poll(`!document.querySelector('.canvas-area > span').hidden`),
		// A poll's answer lands while the reader drags.
		swapSlide(slide(0, "", canvas.Rect{})),
		poll(`!document.querySelector('.canvas-area > span').hidden`),
		mouse(input.DispatchMouseEventTypeMouseMoved, x+140, y+30), mouse(input.DispatchMouseEventTypeMouseReleased, x+140, y+30),
		poll(rowsJS+` === '60 30 80 50'`))
	var mark string
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`(() => { const s = document.querySelector('.canvas-area > span').style; return [s.left, s.top, s.width, s.height].join(' '); })()`, &mark))
	if mark != "30% 30% 40% 50%" {
		t.Errorf("the box is drawn at %s", mark)
	}
}

// A page's iframe would take the pointer from a drag that crosses it, after an
// update too.
func TestDragCrossesAFrame(t *testing.T) {
	t.Parallel()
	for name, between := range map[string]chromedp.Action[chromedp.Void]{
		"with an update": swapSlide(slide(0, "", canvas.Rect{})),
		"with none":      chromedp.Sleep(0),
	} {
		t.Run(name, func(t *testing.T) {
			tab := slideTab(t)
			x, y := origin(t, tab)
			chromedptest.MustDo(t, tab, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
				const frame = document.body.appendChild(document.createElement('iframe'));
				Object.assign(frame.style, { position: 'fixed', left: '%vpx', top: '%vpx', width: '300px', height: '100px' });
			})()`, x+120, y)),
				mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), between, mouse(moved, x+140, y+30), mouse(released, x+140, y+30),
				poll(rowsJS+` === '60 30 80 50'`))
		})
	}
}

// The click that a drag ends in does nothing to what holds the drawing, and
// the one of a press does.
func TestADragIsNotAClick(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab, run(`(() => {
		const region = document.querySelector('#region'), holder = document.createElement('details');
		region.replaceWith(holder);
		holder.appendChild(document.createElement('summary')).append(region);
		window.clicks = 0;
		holder.addEventListener('click', () => clicks++);
	})()`))
	x, y := origin(t, tab)
	const state = `document.querySelector('details').open + ' ' + clicks`
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), mouse(released, x+140, y+30), poll(rowsJS+` === '60 40 40 40'`))
	if got := ask(t, tab, state); got != "false 0" {
		t.Errorf("after a drag what holds the drawing is open and was clicked: %s", got)
	}
	chromedptest.MustDo(t, tab, mouse(pressed, x+60, y+80), mouse(released, x+60, y+80))
	if got := ask(t, tab, state); got != "true 1" {
		t.Errorf("after a press what holds the drawing is open and was clicked: %s", got)
	}
}

func TestAPressIsNotASelection(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	x, y := origin(t, tab)
	var hidden bool
	chromedptest.MustDo(t, tab,
		mouse(input.DispatchMouseEventTypeMousePressed, x+60, y+80), mouse(input.DispatchMouseEventTypeMouseMoved, x+62, y+81), mouse(input.DispatchMouseEventTypeMouseReleased, x+62, y+81),
		chromedptest.EvalInto(`document.querySelector('.canvas-area > span').hidden`, &hidden))
	if !hidden {
		t.Error("a press marked an area")
	}
	// The link over the drawing still gets its own click.
	chromedptest.MustDo(t, tab, mouse(input.DispatchMouseEventTypeMousePressed, x+10, y+10), mouse(input.DispatchMouseEventTypeMouseReleased, x+10, y+10), poll(`location.pathname === '/every'`))
}

func TestKeysSelect(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.canvas-area').focus()`),
		// The first arrow places the box, the rest move or resize it. With
		// Ctrl it is the browser's.
		chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight, chromedp.KeyModifiers(chromedp.ModifierCtrl)), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.ArrowRight, chromedp.KeyModifiers(chromedp.ModifierShift)),
		chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '84 42 44 20'`))
	var hidden bool
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Escape), chromedptest.EvalInto(`document.querySelector('.canvas-area > span').hidden`, &hidden))
	if !hidden {
		t.Error("Escape left the box")
	}
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{})), poll(`document.activeElement.id === 'slide-select'`))
}

func TestTheServersAreaIsShown(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	const mark = `(() => { const s = document.querySelector('.canvas-area > span'); return s.hidden ? '' : s.style.left + ' ' + s.style.width; })()`
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), poll(mark+` === '10% 20%'`))
	var got string
	chromedptest.MustDo(t, tab, swapSlide(slide(0, "", canvas.Rect{})), chromedptest.EvalInto(mark, &got))
	if got != "" {
		t.Errorf("the server dropped the area and the page still shows it at %s", got)
	}
}

// The keys move the server's box on, not the one the reader sent before it.
func TestKeysMoveTheServersArea(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	chromedptest.MustDo(t, tab,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.canvas-area').focus()`),
		chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`),
		swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})),
		chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '24 10 40 40'`))
}

func TestLinksAreReachable(t *testing.T) {
	t.Parallel()
	tab := slideTab(t)
	var got struct {
		Tag, Text string
		Tip       bool
	}
	chromedptest.MustDo(t, tab,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.canvas-area').focus()`), chromedp.KeyEvent(kb.Tab),
		poll(`document.activeElement.tagName === 'A'`),
		poll(`[...document.querySelectorAll('[role="tooltip"]')].some((e) => e.checkVisibility() && getComputedStyle(e).opacity === '1')`),
		chromedptest.EvalInto(`({ Tag: document.activeElement.tagName, Text: document.activeElement.textContent, Tip: true })`, &got))
	if got.Text != "Bar at 0" {
		t.Errorf("focus is on %+v", got)
	}
	violations, err := axetest.ScanSchemes(tab, axetest.Schemes, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range violations {
		t.Errorf("%s: %s: %v", v.Scheme, v.ID, v.Nodes)
	}
}

func TestLinksWithoutJavaScript(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab, cancel := nojstest.NewTab(t, axetest.NewBrowser(t))
	defer cancel()
	problems, err := nojstest.Check(tab, base+"/slide")
	if err != nil {
		t.Fatal(err)
	}
	nojstest.Report(t, "/slide", problems)
	var text string
	var area bool
	var link string
	chromedptest.MustDo(t, tab,
		chromedptest.EvalInto(`(() => { const s = getComputedStyle(document.querySelector('.canvas-link')); return s.position + ' ' + s.textIndent; })()`, &link),
		chromedptest.EvalInto(`document.querySelector('#slide').innerText`, &text),
		chromedptest.EvalInto(`document.querySelector('.canvas-area').checkVisibility()`, &area))
	if !strings.Contains(text, "Slide") || !strings.Contains(text, "Bar at 0") || area || link != "static 0px" {
		t.Errorf("without JavaScript the drawing reads %q and its selection area shows = %v and the link is %s", text, area, link)
	}
}
