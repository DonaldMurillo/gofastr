package canvas_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	imagedraw "image/draw"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/testkit/nojstest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

type (
	action = chromedp.Action[chromedp.Void]
	screen struct {
		component.ContextOnly
		body func() render.HTML
	}
	browser struct {
		t   *testing.T
		tab context.Context
	}
)

const (
	pressed   = input.DispatchMouseEventTypeMousePressed
	moved     = input.DispatchMouseEventTypeMouseMoved
	released  = input.DispatchMouseEventTypeMouseReleased
	pixelJS   = `window.pixel = (x, y) => { const c = document.querySelector('canvas'), k = c.width / parseFloat(c.style.width); return [...c.getContext('2d').getImageData(Math.floor(x * k), Math.floor(y * k), 1, 1).data].join(); };`
	drawn     = `typeof pixel === 'function' && !!document.querySelector('canvas')?.style.width && pixel(140, 20) === '255,255,0,255'`
	openJS    = `!!document.querySelector('#region')?.checkVisibility()`
	leftJS    = `parseFloat(document.querySelector('[data-fui-canvas-box]').style.left)`
	rowsJS    = `document.querySelector('#rows').innerText.trim()`
	othersJS  = `document.querySelector('#others').textContent.trim()`
	focusArea = `document.querySelector('.canvas-area').focus()`
	markJS    = `(() => { const s = document.querySelector('.canvas-area > span'); return s.hidden ? 'none' : [s.style.left, s.style.top, s.style.width, s.style.height].join(' '); })()`
	waitingJS = `
	const out = [], open = [], wait = (ms) => new Promise((r) => setTimeout(r, ms));
	window.__gofastr.fetch = (url, o) => new Promise((yes, no) => { open.push(yes); o.signal?.addEventListener('abort', () => no(new DOMException('', 'AbortError'))); });
	Element.prototype.setPointerCapture = () => {};
	const area = (id) => document.querySelector('#' + id + '-select');
	const key = (id, key) => { area(id).focus(); area(id).dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true })); };
	const first = Object.fromEntries(['a', 'b'].map((id) => [id, document.querySelector('#' + id).outerHTML]));
	const fresh = async (id) => { document.querySelector('#' + id).outerHTML = window.__gofastr._html(first[id]); await wait(20); };
	const send = async (id) => { key(id, 'ArrowRight'); key(id, 'Enter'); await wait(20); };
	const pointer = (type, share) => { const r = area('a').getBoundingClientRect(); area('a').dispatchEvent(new PointerEvent(type, { pointerId: 1, isPrimary: true, buttons: 1, bubbles: true, clientX: r.left + r.width * share, clientY: r.top + r.height * share })); };
	const done = async (status) => { open.pop()(new Response(status === 200 ? 'rows' : '{"error":"Too wide"}', { status, headers: { 'Content-Type': status === 200 ? 'text/html' : 'application/json' } })); await wait(50); };
	const away = async (id, during) => { const el = document.querySelector('#' + id), was = el.parentElement, next = el.nextSibling; el.remove(); await during(); was.insertBefore(el, next); await wait(20); };
	const log = () => out.push(['a', 'b'].map((id) => { const s = area(id).querySelector('span'); return s.hidden ? 'none' : s.style.left; }).join(' '));
	const said = () => out.push(document.querySelector('#a [role=status]').textContent);`
)

var (
	hostStyle = ownstyle.Must("canvas-host", ownstyle.KindScoped, `.mine { color: rgb(0, 128, 0); } .narrow { max-inline-size: 60px; }`)
	focusOn   = chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true})
	marks     = map[string]string{
		"60, 20": "255,0,0,255", "100, 20": "0,0,255,128", "140, 20": "255,255,0,255", "20, 70": "0,255,0,255",
		"70, 60": "0,0,0,255", "110, 60": "255,0,255,255", "150, 70": "0,0,0,255", "170, 70": "0,0,0,0", "190, 70": "0,0,0,255",
	}
)

func (s screen) RenderCtx(context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Canvas"}), s.body())
}

func probe(c *canvas.Context) {
	c.SetFillStyle(canvas.Background)
	c.FillRect(0, 0, 40, 40)
	c.SetFillStyle(canvas.RGB(255, 0, 0))
	c.FillRect(40, 0, 40, 40)
	c.SetFillStyle(canvas.RGB(0, 0, 255).Alpha(0.5))
	c.FillRect(80, 0, 40, 40)
	c.DrawImage("/dot.png", 120, 0, 40, 40)
	c.DrawImage("/missing.png", 120, 0, 40, 40)
	c.Save()
	c.Translate(500, 500)
	c.ResetTransform()
	c.SetFillStyle(canvas.RadialGradient(20, 70, 0, 20, 70, 100, canvas.Stop{At: 0, Color: canvas.RGB(0, 255, 0)}, canvas.Stop{At: 1, Color: canvas.RGB(0, 255, 0)}))
	c.FillRect(0, 50, 40, 40)
	c.Restore()
	c.SetFillStyle(canvas.RGB(0, 0, 0))
	c.SetShadow(canvas.Shadow{Color: canvas.RGB(255, 0, 255), X: 40})
	c.FillRect(60, 50, 30, 30)
	c.SetShadow(canvas.Shadow{})
	c.SetStrokeStyle(canvas.RGB(0, 0, 0))
	c.SetLineWidth(10)
	c.SetLineDash(20, 20)
	c.BeginPath()
	c.MoveTo(140, 70)
	c.LineTo(200, 70)
	c.Stroke()
}

// everything calls each Context method once.
func everything(c *canvas.Context) {
	c.Save()
	c.Translate(1, 1)
	c.Rotate(0.1)
	c.Scale(1, 1)
	c.Transform(1, 0, 0, 1, 0, 0)
	c.ResetTransform()
	stop := canvas.Stop{At: 0.5, Color: canvas.Danger}
	c.SetFillStyle(canvas.ConicGradient(0, 5, 5, stop))
	c.SetStrokeStyle(canvas.LinearGradient(0, 0, 5, 5, stop))
	c.SetLineWidth(2)
	c.SetLineCap(canvas.RoundCap)
	c.SetLineJoin(canvas.BevelJoin)
	c.SetMiterLimit(4)
	c.SetLineDash(1, 2)
	c.SetLineDashOffset(1)
	c.SetGlobalAlpha(0.5)
	c.SetGlobalComposite(canvas.Multiply)
	c.SetShadow(canvas.Shadow{Color: canvas.Text, Blur: 2, X: 1, Y: 1})
	c.SetFont(canvas.Font{Size: 14, Italic: true, Family: canvas.MonoFont})
	c.SetTextAlign(canvas.AlignCenter)
	c.SetTextBaseline(canvas.MiddleBaseline)
	c.BeginPath()
	c.MoveTo(0, 0)
	c.LineTo(5, 5)
	c.QuadraticCurveTo(1, 2, 3, 4)
	c.BezierCurveTo(1, 2, 3, 4, 5, 6)
	c.Arc(5, 5, 5, 0, math.Pi, canvas.Counterclockwise)
	c.ArcTo(1, 2, 3, 4, 5)
	c.Ellipse(5, 5, 5, 2, 0, 0, math.Pi, canvas.Clockwise)
	c.Rect(0, 0, 5, 5)
	c.RoundRect(0, 0, 5, 5, 1)
	c.ClosePath()
	c.Fill()
	c.FillEvenOdd()
	c.Stroke()
	c.Clip()
	c.ClipEvenOdd()
	c.FillRect(0, 0, 5, 5)
	c.StrokeRect(0, 0, 5, 5)
	c.ClearRect(0, 0, 5, 5)
	c.FillText("a", 0, 0)
	c.FillTextWithin("a", 0, 0, 5)
	c.StrokeText("a", 0, 0)
	c.DrawImage("/dot.png", 0, 0, 5, 5)
	c.DrawImageRect("/dot.png", canvas.Rect{W: 1, H: 1}, canvas.Rect{W: 5, H: 5})
	c.FillCircles([]float64{1, 2}, []float64{3, 4}, 1)
	c.Polyline([]float64{1, 2}, []float64{3, 4})
	c.Place(render.Text("P"), 0, 0, 5, 5)
	c.Link("/", "Home", 0, 0, 5, 5)
	c.Label("L", 1, 2, canvas.AlignRight, canvas.MiddleBaseline)
	c.Restore()
}

func probeHTML() render.HTML {
	return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Probe", ID: "probe", Draw: probe})
}

func slide(x float64, extra string, area canvas.Rect) render.HTML {
	reading, move := math.NaN(), 1500*time.Millisecond
	if x > 0 {
		reading = 100
	}
	if extra == "at once" {
		move = 0
	}
	return canvas.Render(canvas.Config{
		Width: 200, Height: 100, Label: "Slide", ID: "slide", Transition: move,
		Select: &canvas.Select{Label: "Choose rows", Action: interactive.Get("/rows").OnSuccess(interactive.SetSignal("rows")), Area: area},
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

func selChart(id, signal string, area canvas.Rect, extra ...interactive.Effect) render.HTML {
	acts := append([]interactive.Effect{interactive.SetSignal(signal)}, extra...)
	return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: id, ID: id, Draw: func(*canvas.Context) {},
		Select: &canvas.Select{Label: "Choose", Area: area, Action: interactive.Get("/rows").OnSuccess(acts...)}})
}

func rowsDiv(id string) render.HTML {
	return html.Div(html.DivConfig{ID: id, ExtraAttrs: html.Attrs{"data-cui-signal": id, "data-cui-signal-mode": "html"}})
}

func both(area canvas.Rect) render.HTML {
	return ui.Stack(ui.StackConfig{}, slide(0, "", area), html.Div(html.DivConfig{}, selChart("second", "others", area)), rowsDiv("others"))
}

func startHost(t *testing.T) string {
	t.Helper()
	var dot bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	imagedraw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 255, G: 255, A: 255}), image.Point{}, imagedraw.Src)
	if err := png.Encode(&dot, img); err != nil {
		t.Fatal(err)
	}
	opener := func(w string) func() render.HTML {
		return func() render.HTML {
			return ui.Stack(ui.StackConfig{}, interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "Open", ID: "open"}), w), rowsDiv("rows"))
		}
	}
	site := uiapp.NewApp("canvas-e2e").WithTheme(theme.Default())
	for path, body := range map[string]func() render.HTML{
		"/": probeHTML,
		"/every": func() render.HTML {
			return canvas.Render(canvas.Config{Width: 20, Height: 20, Label: "Every", ID: "every", Draw: everything})
		},
		"/swap": func() render.HTML {
			return ui.Stack(ui.StackConfig{}, ui.Button(ui.ButtonConfig{Label: "Draw", ExtraAttrs: interactive.Get("/probe.html").OnSuccess(interactive.SetSignal("probe")).Attrs()}), html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-signal": "probe", "data-cui-signal-mode": "html"}}))
		},
		"/slide": func() render.HTML {
			return ui.Stack(ui.StackConfig{}, html.Div(html.DivConfig{ID: "region"}, slide(0, "", canvas.Rect{})), rowsDiv("rows"))
		},
		"/popover": opener("chart"),
		"/modal":   opener("dialog"),
		"/wide": func() render.HTML {
			return canvas.Render(canvas.Config{Width: 3000, Height: 1000, Label: "Wide", Draw: probe})
		},
	} {
		site.RegisterScreen(uiapp.NewScreen(path, &screen{body: body}), nil)
	}
	site.RegisterScreen(uiapp.NewScreen("/styled", &screen{body: func() render.HTML {
		return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Styled", Class: "narrow", Draw: func(c *canvas.Context) {
			c.Place(hostStyle.Scope(html.Div(html.DivConfig{}, html.Span(html.TextConfig{Class: "mine"}, render.Text("P")))), 0, 0, 20, 20)
		}})
	}}).WithStyle(hostStyle), nil)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "canvas-e2e"}))
	app.Router().Get("/dot.png", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(dot.Bytes())
	}))
	app.Router().Get("/probe.html", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(probeHTML()))
	}))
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
		widget.MountBuilder(app.Router(), w.LabelledBy("chart-title").Hidden().Slot("body", uiapp.NewStaticComponent(ui.Stack(ui.StackConfig{},
			html.Heading(html.HeadingConfig{Level: 2, ID: "chart-title"}, render.Text("Chart")), html.Div(html.DivConfig{ID: "region"}, slide(0, "", canvas.Rect{}))))))
	}
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

func run(js string) action { return chromedp.Evaluate[chromedp.Void](js) }
func poll(js string) action {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))
}
func swapJS(h render.HTML) string {
	return fmt.Sprintf(`(() => { const r = document.querySelector('#region'); r.innerHTML = window.__gofastr._html(%q); for (const s of Object.values(window.__gofastr._moduleScanners)) s(r); })()`, string(h))
}
func swapSlide(h render.HTML) action { return run(swapJS(h)) }
func mouse(kind input.DispatchMouseEventType, x, y float64) action {
	btn := int64(1)
	if kind == released {
		btn = 0
	}
	return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: kind, X: x, Y: y, Button: input.MouseButtonLeft, Buttons: btn, ClickCount: 1})
}
func hover(x, y float64) action {
	return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: moved, X: x, Y: y, Button: input.MouseButtonNone})
}
func touch(kind input.DispatchTouchEventType, at ...float64) action {
	pts := []*input.TouchPoint{}
	if at != nil {
		pts = append(pts, &input.TouchPoint{X: at[0], Y: at[1]})
	}
	return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: pts})
}

func newBrowser(t *testing.T, before ...action) (browser, string) {
	t.Helper()
	b := browser{t, chromedptest.Context(t, chromedptest.Timeout(60*time.Second))}
	if len(before) > 0 {
		b.do(before...)
	}
	return b, startHost(t)
}
func openProbe(t *testing.T, before ...action) browser {
	t.Helper()
	b, base := newBrowser(t, before...)
	b.do(chromedp.Navigate(base+"/"), run(pixelJS), poll(drawn))
	return b
}
func openSlide(t *testing.T, before ...action) browser {
	t.Helper()
	b, base := newBrowser(t, before...)
	b.do(chromedp.Navigate(base+"/slide"), run(pixelJS), poll(`!!document.querySelector('canvas').style.width && !!window.__gofastr._moduleScanners['canvas-select'] && pixel(10, 10) === '255,0,0,255'`))
	return b
}
func openWidget(t *testing.T, path string) browser {
	t.Helper()
	b, base := newBrowser(t, focusOn)
	b.do(chromedp.Navigate(base+path), poll(`!!window.__gofastr?.openWidget`), chromedp.Click(chromedp.CSS("#open")),
		poll(`!!document.querySelector('#slide canvas')?.style.width && !!window.__gofastr._moduleScanners['canvas-select'] && `+openJS))
	return b
}
func (b browser) do(a ...action) { b.t.Helper(); chromedptest.MustDo(b.t, b.tab, a...) }
func (b browser) ask(js string) (got string) {
	b.t.Helper()
	b.do(chromedptest.EvalInto(`String(`+js+`)`, &got))
	return got
}
func (b browser) eq(js, want string) {
	b.t.Helper()
	if got := b.ask(js); got != want {
		b.t.Errorf("%s = %q, want %q", js, got, want)
	}
}
func (b browser) pixels() {
	b.t.Helper()
	for at, want := range marks {
		b.eq("pixel("+at+")", want)
	}
}
func (b browser) origin() (float64, float64) {
	b.t.Helper()
	var at []float64
	b.do(chromedptest.EvalInto(`(() => { const r = document.querySelector('canvas').getBoundingClientRect(); return [r.x, r.y]; })()`, &at))
	return at[0], at[1]
}
func (b browser) axe() {
	b.t.Helper()
	vs, err := axetest.ScanSchemes(b.tab, axetest.Schemes, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, v := range vs {
		b.t.Errorf("%s: %s: %v", v.Scheme, v.ID, v.Nodes)
	}
}
func checkNoJS(t *testing.T, path string) browser {
	t.Helper()
	tab, cancel := nojstest.NewTab(t, axetest.NewBrowser(t))
	t.Cleanup(cancel)
	probs, err := nojstest.Check(tab, startHost(t)+path)
	if err != nil {
		t.Fatal(err)
	}
	nojstest.Report(t, path, probs)
	return browser{t, tab}
}

func TestTheHostStylesWhatIsItsOwn(t *testing.T) {
	chromedptest.Parallel(t)
	b, base := newBrowser(t)
	b.do(chromedp.Navigate(base+"/"), poll(`!!window.__gofastr?.navigate`), run(`window.__gofastr.navigate('/styled')`), poll(`!!document.querySelector('.narrow canvas')?.style.width`),
		poll(`getComputedStyle(document.querySelector('.narrow')).width + ' ' + getComputedStyle(document.querySelector('.mine')).color + ' ' + getComputedStyle(document.querySelector('.narrow')).display === '60px rgb(0, 128, 0) grid'`))
}

func TestReplay(t *testing.T) {
	chromedptest.Parallel(t)
	b := openProbe(t)
	b.pixels()
	b.do(run(`(() => { const s = new CSSStyleSheet(); s.replaceSync('canvas { transition: all 60s }'); document.adoptedStyleSheets = [...document.adoptedStyleSheets, s]; __gofastr_colorScheme.set('light'); })()`),
		poll(`pixel(20, 20) === '255,255,255,255'`), run(`__gofastr_colorScheme.set('dark')`), poll(`pixel(20, 20) === '9,9,11,255'`))
	b.pixels()
}

func TestRedraws(t *testing.T) {
	chromedptest.Parallel(t)
	b := openProbe(t)
	for name, ev := range map[string]string{
		"contextrestored": `c.dispatchEvent(new Event('contextrestored'))`,
		"loadingdone":     `document.fonts.dispatchEvent(new Event('loadingdone'))`,
		"theme":           `document.documentElement.classList.toggle('cui-theme-1')`,
	} {
		chromedptest.MustDof(t, b.tab, name, run(`(() => { const c = document.querySelector('canvas'); c.width = c.width; `+ev+`; })()`), poll(drawn))
		b.pixels()
	}
}

func TestForcedColorsKeepTheDrawing(t *testing.T) {
	chromedptest.Parallel(t)
	openProbe(t, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "forced-colors", Value: "active"}}})).pixels()
}

func TestReplayFollowsThePixelRatio(t *testing.T) {
	chromedptest.Parallel(t)
	ratio := func(r float64) action {
		return chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 800 + int64(r), Height: 600, DeviceScaleFactor: r})
	}
	const sizeJS = `(() => { const c = document.querySelector('canvas'), r = c.getBoundingClientRect(); return [c.width, c.height, r.width, r.height].join(); })()`
	b := openProbe(t, ratio(2))
	b.eq(sizeJS, "400,200,200,100")
	b.pixels()
	b.do(ratio(3), poll(`document.querySelector('canvas').width === 600`), poll(drawn))
	b.eq(sizeJS, "600,300,200,100")
	b.pixels()
	b.do(ratio(1), poll(`document.querySelector('canvas').width === 200`), poll(drawn))
}

func TestReplayOfSwappedMarkup(t *testing.T) {
	chromedptest.Parallel(t)
	b, base := newBrowser(t)
	b.do(chromedp.Navigate(base+"/swap"), run(pixelJS), chromedp.Click(chromedp.CSS(`button[data-cui-rpc]`)), poll(drawn))
	b.pixels()
	b.do(run(`document.querySelector('canvas').setAttribute('data-old', '')`), chromedp.Click(chromedp.CSS(`button[data-cui-rpc]`)), poll(`!document.querySelector('canvas[data-old]') && `+drawn))
	b.pixels()
}

func TestEveryMethodReplays(t *testing.T) {
	chromedptest.Parallel(t)
	source, err := os.ReadFile("canvas_e2e_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for m := range reflect.TypeFor[*canvas.Context]().Methods() {
		if n := m.Name; n != "Width" && n != "Height" && !strings.Contains(string(source), "\tc."+n+"(") {
			t.Errorf("everything does not call %s", n)
		}
	}
	b, base := newBrowser(t)
	var unknown []string
	var loud string
	b.do(chromedp.Navigate(base+"/every"), poll(`!!document.querySelector('canvas').style.width && [...document.images].every((i) => i.complete)`),
		chromedptest.EvalInto(`JSON.parse(document.querySelector('canvas').getAttribute('data-fui-canvas')).ops.map((op) => op.split(' ')[0].replace('=', '')).filter((n) => !(n in CanvasRenderingContext2D.prototype) && !['fillCircles', 'polyline', 'place', 'label'].includes(n))`, &unknown),
		chromedptest.EvalInto(`new Promise((done) => { let said = ''; console.error = (...a) => { said += a.join(' '); }; document.querySelector('canvas').dispatchEvent(new Event('contextrestored')); setTimeout(() => done(said), 300); })`, &loud, chromedp.EvalAwaitPromise))
	if len(unknown) != 0 || loud != "" {
		t.Errorf("unknown=%v loud=%q", unknown, loud)
	}
}

func TestWideDrawingFitsThePage(t *testing.T) {
	chromedptest.Parallel(t)
	b, base := newBrowser(t, chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 700, DeviceScaleFactor: 3, Mobile: true}))
	var got struct{ Page, View, W, H, Pixels float64 }
	b.do(chromedp.Navigate(base+"/wide"), poll(`!!document.querySelector('canvas').style.width`),
		chromedptest.EvalInto(`(() => { const c = document.querySelector('canvas'), r = c.getBoundingClientRect(); return { Page: document.documentElement.scrollWidth, View: innerWidth, W: r.width, H: r.height, Pixels: c.width * c.height }; })()`, &got))
	if got.Page > got.View || got.W > got.View || math.Abs(got.W/got.H-3) > 0.05 || got.Pixels > 16777216 {
		t.Errorf("phone layout: %+v", got)
	}
}

func TestWithoutJavaScript(t *testing.T) {
	chromedptest.Parallel(t)
	b := checkNoJS(t, "/")
	b.eq(`document.querySelector('#probe').innerText.trim() + ' ' + (document.querySelector('canvas').getClientRects().length > 0)`, "Probe false")
}

func TestDrawingHasNoAxeViolations(t *testing.T) {
	chromedptest.Parallel(t)
	tab, cancel := chromedp.NewContext(axetest.NewBrowser(t))
	defer cancel()
	b := browser{t, tab}
	b.do(chromedp.Navigate(startHost(t)+"/"), run(pixelJS), poll(drawn))
	b.axe()
}

func TestTransitionMovesMarksAndLinks(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	var lefts []float64
	b.do(swapSlide(slide(180, "", canvas.Rect{})),
		chromedptest.EvalInto(`new Promise((done) => { const seen = []; (function look() { const l = `+leftJS+`; seen.push(l); l < 90 ? requestAnimationFrame(look) : done(seen); })(); })`, &lefts, chromedp.EvalAwaitPromise),
		poll(`[pixel(10, 10), pixel(190, 10), pixel(190, 50), pixel(100, 50)].join(' ') === '0,0,0,0 255,0,0,255 255,0,0,255 255,0,0,255'`))
	between := 0
	for i, v := range lefts {
		if i > 0 && v < lefts[i-1] {
			t.Errorf("link went back: %v -> %v", lefts[i-1], v)
		}
		if v > 1 && v < 89 {
			between++
		}
	}
	if between < 3 {
		t.Errorf("link jumped: %v", lefts)
	}
}

func TestTransitionStartsFromWhatIsShown(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	var lefts []float64
	b.do(swapSlide(slide(180, "", canvas.Rect{})), poll(leftJS+` > 30`),
		chromedptest.EvalInto(`(() => { const at = `+leftJS+`; `+swapJS(slide(0, "", canvas.Rect{}))+`; return [at, `+leftJS+`]; })()`, &lefts))
	if math.Abs(lefts[0]-lefts[1]) > 1 {
		t.Errorf("mid-move jump: %v", lefts)
	}
	b.do(poll(leftJS + ` === 0`))
}

func TestTransitionStartsFromADrawingWithNone(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	var left float64
	b.do(swapSlide(slide(180, "at once", canvas.Rect{})), chromedptest.EvalInto(`(() => { `+swapJS(slide(60, "", canvas.Rect{}))+`; return `+leftJS+`; })()`, &left))
	if left < 85 {
		t.Errorf("link moves from %v%%, want >= 85%%", left)
	}
}

func TestADrawingThatLeftIsFreed(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(`window.left = new WeakRef(document.querySelector('#slide canvas'))`),
		swapSlide(canvas.Render(canvas.Config{Width: 20, Height: 20, Label: "Another", ID: "another", Draw: func(*canvas.Context) {}})),
		chromedp.Sleep(100*time.Millisecond), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	b.eq(`left.deref() === undefined`, "true")
}

func TestColumnsReplay(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(swapSlide(canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Points", Draw: func(c *canvas.Context) {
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
	}})))
	got := b.ask(`(() => { const a = (x, y) => pixel(x, y).split(',')[3], s = document.querySelector('[data-fui-canvas-box]').style; return [a(20, 20), a(60, 20), a(100, 20), a(20, 60), a(80, 60), a(160, 60), s.left, s.top, s.width, s.height].join(' '); })()`)
	if want := "128 0 191 255 0 255 50% 40% 25% 20%"; got != want && got != strings.Replace(want, "191", "192", 1) {
		t.Errorf("got %s, want %s", got, want)
	}
	b.do(swapSlide(canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "No points", Draw: func(c *canvas.Context) {
		c.Rect(0, 0, 200, 100)
		c.FillCircles(nil, nil, 8)
		c.Fill()
		c.FillRect(0, 0, 10, 10)
		c.SetFillStyle(canvas.RGB(0, 0, 255).Alpha(0.5))
		c.FillCircles([]float64{100, math.NaN()}, []float64{80, 80}, 8)
		c.Fill()
	}})), poll(`pixel(5, 5).split(',')[3] === '255'`))
	b.eq(`pixel(100, 50).split(',')[3]`, "0")
	if a := b.ask(`pixel(100, 80).split(',')[3]`); a != "191" && a != "192" {
		t.Errorf("circle before gap alpha = %s", a)
	}
}

func TestTransitionJumps(t *testing.T) {
	chromedptest.Parallel(t)
	reduce := chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}})
	for name, tc := range map[string]struct {
		before []action
		extra  string
	}{
		"reduced motion": {before: []action{reduce}}, "before link": {extra: "before the link"}, "after link": {extra: "after the link"}, "outline": {extra: "an outline"},
	} {
		t.Run(name, func(t *testing.T) {
			b := openSlide(t, tc.before...)
			b.do(swapSlide(slide(180, tc.extra, canvas.Rect{})))
			b.eq(leftJS, "90")
		})
	}
}

func TestDragSelectsAcrossAnUpdate(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	b.do(mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), poll(`!document.querySelector('.canvas-area > span').hidden`),
		swapSlide(slide(0, "", canvas.Rect{})), poll(`!document.querySelector('.canvas-area > span').hidden`),
		mouse(moved, x+140, y+30), mouse(released, x+140, y+30), poll(rowsJS+` === '60 30 80 50'`))
	b.eq(markJS, "30% 30% 40% 50%")
}

func TestDragCrossesAFrame(t *testing.T) {
	chromedptest.Parallel(t)
	for name, between := range map[string]action{"with an update": swapSlide(slide(0, "", canvas.Rect{})), "with none": chromedp.Sleep(0)} {
		t.Run(name, func(t *testing.T) {
			b := openSlide(t)
			x, y := b.origin()
			b.do(run(fmt.Sprintf(`Object.assign(document.body.appendChild(document.createElement('iframe')).style, { position: 'fixed', left: '%vpx', top: '%vpx', width: '300px', height: '100px' })`, x+120, y)),
				mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), between, mouse(moved, x+140, y+30), mouse(released, x+140, y+30), poll(rowsJS+` === '60 30 80 50'`))
		})
	}
}

func TestADragIsNotAClick(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(`(() => { const r = document.querySelector('#region'), h = document.createElement('details'); r.replaceWith(h); h.appendChild(document.createElement('summary')).append(r); window.clicks = 0; h.addEventListener('click', () => clicks++); })()`))
	x, y := b.origin()
	const state = `document.querySelector('details').open + ' ' + clicks`
	b.do(mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), mouse(released, x+140, y+30), poll(rowsJS+` === '60 40 40 40'`))
	b.eq(state, "false 0")
	b.do(mouse(pressed, x+60, y+80), mouse(released, x+60, y+80))
	b.eq(state, "true 1")
}

func TestAPressIsNotASelection(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	b.do(mouse(pressed, x+60, y+80), mouse(moved, x+62, y+81), mouse(released, x+62, y+81))
	b.eq(`document.querySelector('.canvas-area > span').hidden`, "true")
	b.do(mouse(pressed, x+10, y+10), mouse(released, x+10, y+10), poll(`location.pathname === '/every'`))
}

func TestKeysSelect(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight, chromedp.KeyModifiers(chromedp.ModifierCtrl)), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.ArrowRight, chromedp.KeyModifiers(chromedp.ModifierShift)), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '84 42 44 20'`), chromedp.KeyEvent(kb.Escape))
	b.eq(`document.querySelector('.canvas-area > span').hidden`, "true")
	b.do(swapSlide(slide(0, "", canvas.Rect{})), poll(`document.activeElement.id === 'slide-select'`))
}

func TestTheServersAreaIsShown(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	const mark = `(() => { const s = document.querySelector('.canvas-area > span'); return s.hidden ? '' : s.style.left + ' ' + s.style.width; })()`
	b.do(swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), poll(mark+` === '10% 20%'`), swapSlide(slide(0, "", canvas.Rect{})))
	b.eq(mark, "")
}

func TestKeysMoveTheServersArea(t *testing.T) {
	chromedptest.Parallel(t)
	openSlide(t).do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`),
		swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '24 10 40 40'`))
}

func TestLinksAreReachable(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea), chromedp.KeyEvent(kb.Tab), poll(`document.activeElement.tagName === 'A'`),
		poll(`[...document.querySelectorAll('[role="tooltip"]')].some((e) => e.checkVisibility() && getComputedStyle(e).opacity === '1')`))
	b.eq(`document.activeElement.textContent`, "Bar at 0")
	b.axe()
}

func TestLinksWithoutJavaScript(t *testing.T) {
	chromedptest.Parallel(t)
	b := checkNoJS(t, "/slide")
	b.eq(`(() => { const s = getComputedStyle(document.querySelector('.canvas-link')); return s.position + ' ' + s.textIndent + ' ' + document.querySelector('.canvas-area').checkVisibility(); })()`, "static 0px false")
	wantContains(t, b.ask(`document.querySelector('#slide').innerText`), "Slide", "Bar at 0")
}

func TestWhatIsOverADrawingStaysOnIt(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(`document.querySelector('#region').style.cssText = 'display:grid;height:400px;width:600px'; document.querySelector('#slide').style.cssText = 'max-inline-size:none;inline-size:auto;padding:20px 30px'`))
	b.eq(`['canvas', '.canvas-area', '[data-fui-canvas-box]'].map((s) => { const r = document.querySelector(s).getBoundingClientRect(), root = document.querySelector('#slide').getBoundingClientRect(); return [r.x - root.x, r.y - root.y, r.width, r.height].join(' '); }).join(', ')`, "30 20 200 100, 30 20 200 100, 30 20 20 20")
	b.eq(`getComputedStyle(document.querySelector('.canvas-area')).touchAction`, "pan-y pinch-zoom")
}

func TestAnAnswerSurvivesAnUpdate(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	press := func(k string) string {
		return `document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key: '` + k + `', bubbles: true }));`
	}
	b.do(run(focusArea+`;`+press("ArrowRight")+press("Enter")+swapJS(slide(0, "", canvas.Rect{}))), poll(rowsJS+` === '80 40 40 20'`))
	b.eq(`document.querySelectorAll('form').length`, "1")
	b.do(run(`document.querySelector('#rows').textContent = ''`), run(`(async () => {`+focusArea+`;`+press("ArrowRight")+press("Enter")+swapJS("<p>Loading</p>")+`;await 0;await 0;`+swapJS(slide(0, "", canvas.Rect{}))+`})()`), poll(rowsJS+` === '84 40 40 20'`))
}

func TestAnUnsentBoxSurvivesAnUpdate(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight))
	b.eq(markJS, "42% 40% 20% 20%")
	b.do(swapSlide(slide(0, "", canvas.Rect{X: 1, Y: 1, W: 9, H: 9})))
	b.eq(markJS, "42% 40% 20% 20%")
}

func TestAnUnsentBoxSurvivesInAModal(t *testing.T) {
	chromedptest.Parallel(t)
	b := openWidget(t, "/modal")
	b.do(poll(`document.activeElement.id === 'slide-select'`), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowRight), swapSlide(slide(0, "", canvas.Rect{})))
	b.eq(markJS+` + ' ' + document.activeElement.id`, "42% 40% 20% 20% slide-select")
	b.do(chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === 'dialog 84 40 40 20'`), chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === 'dialog 0 0 0 0'`))
	b.eq(openJS, "true")
	b.do(chromedp.KeyEvent(kb.Escape), poll(`!(`+openJS+`)`))
}

func TestAnUnsentBoxGoesWhenTheReaderLeaves(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t, focusOn)
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), run(`document.querySelector('main a').focus()`))
	b.eq(markJS, "40% 40% 20% 20%")
	b.do(swapSlide(slide(0, "", canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.Enter), chromedp.Sleep(200*time.Millisecond))
	b.eq(markJS+` + ' ' + `+rowsJS, "none ")
	b.do(chromedp.KeyEvent(kb.ArrowRight), run(`document.querySelector('main a').focus()`), swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), run(focusArea), swapSlide(slide(0, "", canvas.Rect{X: 100, Y: 10, W: 40, H: 40})))
	b.eq(markJS, "50% 10% 20% 40%")
}

func TestAPressLeavesTheServersArea(t *testing.T) {
	chromedptest.Parallel(t)
	area := func(x float64) render.HTML { return slide(0, "", canvas.Rect{X: x, Y: 10, W: 40, H: 40}) }
	for name, tc := range map[string]struct{ before, after []action }{
		"no move":            {nil, []action{mouse(released, 150, 80)}},
		"a release not seen": {[]action{mouse(moved, 170, 90)}, []action{hover(180, 90)}},
	} {
		t.Run(name, func(t *testing.T) {
			b := openSlide(t, focusOn)
			b.do(run(`document.querySelector('#region').style.cssText = 'position:fixed;left:0;top:0'`), swapSlide(area(20)), mouse(pressed, 150, 80))
			b.do(append(append(tc.before, swapSlide(area(100))), tc.after...)...)
			b.eq(markJS, "50% 10% 20% 40%")
			b.do(swapSlide(area(120)), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '124 10 40 40'`))
		})
	}
}

func TestALostDragLeavesTheUnsentBox(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t, focusOn)
	x, y := b.origin()
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), mouse(pressed, x+60, y+80), mouse(moved, x+100, y+90), hover(x+120, y+90), swapSlide(slide(0, "", canvas.Rect{})))
	b.eq(markJS, "40% 40% 20% 20%")
}

func TestALostDragWithNoDrawing(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	b.do(run(`window.failed = []; addEventListener('error', (e) => failed.push(e.message))`),
		mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), run(`document.querySelector('#region').textContent = ''; document.dispatchEvent(new PointerEvent('pointercancel', { pointerId: 1 }))`),
		swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), mouse(moved, x+120, y+40))
	b.eq(markJS+` + ' ' + failed`, "10% 10% 20% 40% ")
}

func TestAnotherPointerEndsTheDrag(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t, chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}))
	x, y := b.origin()
	b.do(swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40),
		touch(input.DispatchTouchEventTypeTouchStart, x+150, y+90), touch(input.DispatchTouchEventTypeTouchEnd), mouse(moved, x+140, y+30), mouse(released, x+140, y+30), chromedp.Sleep(200*time.Millisecond))
	b.eq(markJS+` + ' ' + `+rowsJS, "10% 10% 20% 40% ")
}

func TestOneFormWaits(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`),
		chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '84 40 40 20'`))
	b.eq(`document.querySelectorAll('form').length`, "1")
	b.do(swapSlide(selChart("other", "rows", canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`))
	b.eq(`document.querySelectorAll('form').length`, "1")
}

func TestAnAnswerCanReplaceItsDrawing(t *testing.T) {
	chromedptest.Parallel(t)
	b, base := newBrowser(t, focusOn)
	chart := selChart("chart", "rows", canvas.Rect{}, interactive.OpenWidget("dialog"))
	b.do(chromedp.Navigate(base+"/modal"), poll(`!!window.__gofastr?._html`),
		run(fmt.Sprintf(`document.querySelector('#rows').innerHTML = window.__gofastr._html(%q)`, chart)), poll(`!!window.__gofastr._moduleScanners?.['canvas-select']`),
		run(`document.querySelector('#chart-select').focus()`), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`), poll(openJS))
}

func TestTheRequestModuleComesWithTheDrawing(t *testing.T) {
	chromedptest.Parallel(t)
	openSlide(t).do(poll(`!!window.__gofastr.loadedModules.rpc`))
}

func TestAFormGoesWithItsDrawing(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	const mark = `;for (const key of ['ArrowRight', 'Enter']) document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));`
	const state = `[document.querySelectorAll('form').length, location.pathname, ` + rowsJS + `].join(' ')`
	chart := selChart("chart", "rows", canvas.Rect{}, interactive.PushState("/pushed"))
	b.do(swapSlide(chart), run(focusArea+mark+`document.querySelector('#region').textContent = ''`), chromedp.Sleep(300*time.Millisecond))
	b.eq(state, "0 /slide ")
	b.do(swapSlide(chart), run(focusArea+mark), poll(rowsJS+` === '80 40 40 20'`))
	b.eq(state, "1 /pushed 80 40 40 20")
}

func runWaiting(t *testing.T, body render.HTML, script, want string) {
	t.Helper()
	b := openSlide(t)
	b.do(swapSlide(body), poll(`!!window.__gofastr.loadedModules.rpc`), run(`(async () => {`+waitingJS+script+`; window.log = out.join(', '); })()`), poll(`window.log !== undefined`))
	b.eq(`window.log`, want)
}

func TestABoxOnItsWay(t *testing.T) {
	chromedptest.Parallel(t)
	area := canvas.Rect{X: 20, Y: 10, W: 40, H: 40}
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
			runWaiting(t, ui.Stack(ui.StackConfig{}, selChart("a", "rows", area), selChart("b", tc.signal, area)), tc.do, tc.want)
		})
	}
}

func TestAnAnswerIsReadToItsEnd(t *testing.T) {
	chromedptest.Parallel(t)
	const answer = `let body; const text = new ReadableStream({ start(c) { body = c; } }), a = document.querySelector('#a').parentElement; await send('a'); open.pop()(new Response(text, { headers: { 'Content-Type': 'text/plain' } })); await wait(20);`
	const end = `body.enqueue(new TextEncoder().encode('all of it')); body.close(); await wait(50); out.push(document.querySelector('#rows').textContent);`
	body := ui.Stack(ui.StackConfig{}, html.Div(html.DivConfig{}, selChart("a", "rows", canvas.Rect{})), html.Div(html.DivConfig{}, selChart("b", "others", canvas.Rect{})))
	for name, tc := range map[string]struct{ do, want string }{
		"the drawing goes":  {answer + `a.remove(); await send('b');` + end, "all of it"},
		"its widget goes":   {`document.querySelector('#a').parentElement.dataset.cuiWidget = '';` + answer + `a.remove(); await wait(20);` + end, "all of it"},
		"no answer is left": {`await send('a'); await away('a', async () => { await done(200); await send('b'); }); out.push([...document.querySelectorAll('form')].length);`, "1"},
	} {
		t.Run(name, func(t *testing.T) { runWaiting(t, body, tc.do, tc.want) })
	}
}

func TestEscapeTakesBackABoxOnItsWay(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea+`;for (const key of ['ArrowRight', 'Enter', 'Escape']) document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));`), poll(rowsJS+` === '0 0 0 0'`))
	b.eq(markJS, "none")
}

func TestADrawingInAForm(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	field := func(n string) render.HTML { return render.VoidTag("input", map[string]string{"name": n, "value": n}) }
	b.do(swapSlide(render.Tag("form", map[string]string{"id": "host"}, field("before"), slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40}), field("after"))),
		run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '24 10 40 40'`))
	b.eq(`new URLSearchParams(new FormData(document.querySelector('#host')))`, "before=before&after=after")
}

func TestAThinBoxGrowsOneWay(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 1})), run(focusArea),
		chromedp.KeyEvent(kb.ArrowRight, chromedp.KeyModifiers(chromedp.ModifierShift)), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` !== ''`))
	b.eq(rowsJS, "20 10 44 1")
}

func TestOnlyItsKeysAreTaken(t *testing.T) {
	chromedptest.Parallel(t)
	openSlide(t).eq(`(() => {
		const area = document.querySelector('.canvas-area'); let heard = 0; document.addEventListener('keydown', () => heard++);
		const taken = (key, more) => +!area.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...more }));
		return [taken('Escape'), taken('Enter'), taken('a'), taken('Tab'), taken('ArrowUp', { ctrlKey: true }), taken('ArrowUp', { metaKey: true }), taken('ArrowUp', { altKey: true }),
			taken('ArrowUp', { isComposing: true }), taken('ArrowUp', { keyCode: 229 }), heard, `+markJS+`,
			taken('ArrowUp'), taken('ArrowDown'), taken('ArrowLeft'), taken('ArrowRight'), taken('Enter'), taken('Escape'), heard].join(' ');
	})()`, "0 0 0 0 0 0 0 0 0 9 none 1 1 1 1 1 1 9")
}

func TestAPopoverStaysOpen(t *testing.T) {
	chromedptest.Parallel(t)
	b := openWidget(t, "/popover")
	b.do(run(`window.clicks = []; addEventListener('click', (e) => clicks.push(e.target.id))`))
	const st = openJS + ` + ' ' + ` + markJS + ` + ' ' + clicks.splice(0)`
	x, y := b.origin()
	b.do(mouse(pressed, x+60, y+80), mouse(released, x+60, y+80), chromedp.Sleep(100*time.Millisecond))
	b.eq(st, "true none slide-select")
	b.do(mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), swapSlide(slide(0, "", canvas.Rect{})), mouse(moved, x+140, y+30), mouse(released, x+140, y+30), poll(rowsJS+` === 'chart 60 30 80 50'`))
	b.eq(st, "true 30% 30% 40% 50% ")
	b.do(mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), mouse(moved, 1, 1), mouse(released, 1, 1), poll(rowsJS+` === 'chart 0 0 60 80'`), chromedp.Sleep(100*time.Millisecond))
	b.eq(st, "true 0% 0% 30% 80% ")
	b.do(chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === 'chart 0 0 0 0'`))
	b.eq(st, "true none ")
	b.do(chromedp.KeyEvent(kb.Escape), poll(`!(`+openJS+`)`))
}

func TestAFlatDragMarksAThinArea(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	b.do(mouse(pressed, x+60, y+80), mouse(moved, x+140, y+80), mouse(released, x+140, y+80), poll(rowsJS+` === '60 80 80 1'`),
		mouse(pressed, x+199.9, y+30), mouse(moved, x+220, y+70), mouse(released, x+220, y+70), poll(rowsJS+` === '199 30 1 40'`))
}

func TestEscapeEndsADrag(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	b.do(run(`window.failed = []; addEventListener('error', (e) => failed.push(e.message))`),
		mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40), chromedp.KeyEvent(kb.Escape), mouse(moved, x+120, y+40), mouse(released, x+120, y+40))
	b.eq(markJS+` + ' ' + `+rowsJS+` + failed`, "none ")
}

func TestEscapeClearsWhatWasSent(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Escape), chromedp.Sleep(200*time.Millisecond))
	b.eq(markJS+` + `+rowsJS, "none")
	b.do(chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`),
		chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === '0 0 0 0'`),
		swapSlide(slide(0, "", canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), poll(markJS+` === '10% 10% 20% 40%'`),
		run(`document.querySelector('#rows').textContent = ''`), chromedp.KeyEvent(kb.Escape), poll(rowsJS+` === '0 0 0 0'`))
	b.eq(markJS, "none")
}

func TestKeysSayWhereTheBoxIs(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	const said = `document.querySelector('#slide [role="status"]').textContent`
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.ArrowDown))
	b.eq(said, "Box from 40% to 60% across, 42% to 62% down.")
	b.do(chromedp.KeyEvent(kb.Escape))
	b.eq(said, "")
}

func TestFocusStaysWhereTheReaderPutIt(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t, focusOn)
	const focus = `document.activeElement.id || document.activeElement.tagName`
	b.do(run(focusArea), run(`document.querySelector('#region').textContent = ''`), chromedp.Sleep(50*time.Millisecond), swapSlide(slide(0, "", canvas.Rect{})))
	b.eq(focus, "slide-select")
	b.do(run(`(() => { const a = document.body.appendChild(document.createElement('aside')); a.textContent = 'Aside'; a.style.cssText = 'position:fixed;right:0;bottom:0;width:100px;height:100px'; })()`), chromedp.KeyEvent(kb.ArrowRight))
	var sz []float64
	b.do(chromedptest.EvalInto(`[innerWidth, innerHeight]`, &sz))
	b.do(mouse(pressed, sz[0]-50, sz[1]-50), mouse(released, sz[0]-50, sz[1]-50), swapSlide(slide(0, "", canvas.Rect{})))
	b.eq(focus, "BODY")
}

func TestABoxStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	nav := func(page, id string) {
		b.do(run(`window.left = document.querySelector('canvas'); window.__gofastr.navigate('`+page+`')`),
			poll(`location.pathname + location.search === '`+page+`' && !left.isConnected && !!document.querySelector('#`+id+` canvas')?.style.width`))
	}
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(markJS+` !== 'none'`))
	nav("/every", "every")
	nav("/slide?again=1", "slide")
	b.eq(markJS, "none")
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(markJS+` !== 'none'`))
	nav("/slide?again=2", "slide")
	b.eq(markJS, "none")
}

func TestFormsGoWithTheirPage(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.Enter), poll(rowsJS+` === '80 40 40 20'`))
	b.eq(`document.querySelectorAll('body > form').length`, "1")
	b.do(run(`window.__gofastr.navigate('/every')`), poll(`!!document.querySelector('#every canvas')?.style.width`))
	b.eq(`document.querySelectorAll('body > form').length`, "0")
}

func TestAPopoverKeepsNoBoxOfAnotherPage(t *testing.T) {
	chromedptest.Parallel(t)
	b := openWidget(t, "/popover")
	b.do(run(focusArea), chromedp.KeyEvent(kb.ArrowRight), run(`window.__gofastr.navigate('/every')`), poll(`!!document.querySelector('#every canvas')?.style.width`))
	b.eq(openJS+` + ' ' + `+markJS, "true none")
}

func TestEachDrawingGetsItsAnswer(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	const mark = `;for (const key of ['ArrowRight', 'Enter']) document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));`
	second := `;document.querySelector('#second-select').focus()` + mark
	done := []action{poll(othersJS + ` === '80 40 40 20'`), poll(rowsJS + ` === '80 40 40 20'`)}
	b.do(swapSlide(both(canvas.Rect{})), run(focusArea+mark+second), done[0], done[1], poll(markJS+` === '40% 40% 20% 20%'`))
	b.do(run(`document.querySelector('#rows').textContent = ''`), swapSlide(both(canvas.Rect{})),
		run(`(async () => { const d = document.querySelector('#slide'), p = d.parentElement; `+focusArea+mark+`d.remove()`+second+`await 0; p.prepend(d); })()`), done[0], done[1])
}

func TestADragStaysOnItsDrawing(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	b.do(swapSlide(both(canvas.Rect{})), mouse(pressed, x+60, y+80), mouse(moved, x+100, y+40),
		run(`document.querySelector('#second-select').focus()`), chromedp.KeyEvent(kb.ArrowDown), mouse(moved, x+140, y+30), mouse(released, x+140, y+30), chromedp.Sleep(200*time.Millisecond))
	b.eq(markJS+` + ' ' + document.querySelector('#second-select > span').style.top + ' ' + `+rowsJS+` + `+othersJS, "none 40% ")
}

func TestASecondDrawingTakesTheBox(t *testing.T) {
	chromedptest.Parallel(t)
	const hidden = `[...document.querySelectorAll('.canvas-area > span')].map((s) => s.hidden).join(' ')`
	focusSecond := run(`document.querySelector('#second-select').focus()`)
	openSlide(t).do(swapSlide(both(canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), focusSecond, chromedp.KeyEvent(kb.Shift), poll(hidden+` === 'false true'`),
		chromedp.KeyEvent(kb.ArrowDown), poll(hidden+` === 'true false'`), chromedp.KeyEvent(kb.Enter), poll(othersJS+` === '80 40 40 20'`),
		swapSlide(both(canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), poll(markJS+` === '12% 10% 20% 40%'`),
		focusSecond, chromedp.KeyEvent(kb.ArrowDown), poll(markJS+` === '10% 10% 20% 40%'`),
		swapSlide(both(canvas.Rect{})), run(focusArea), chromedp.KeyEvent(kb.ArrowRight), focusSecond, chromedp.KeyEvent(kb.Enter),
		swapSlide(both(canvas.Rect{X: 20, Y: 10, W: 40, H: 40})), poll(hidden+` === 'false false'`))
}

func TestTouch(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t, chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}))
	b.do(run(`document.querySelector('main').style.minHeight = '3000px'`))
	x, y := b.origin()
	b.do(touch(input.DispatchTouchEventTypeTouchStart, x+60, y+30), touch(input.DispatchTouchEventTypeTouchMove, x+90, y+35), touch(input.DispatchTouchEventTypeTouchMove, x+100, y+60),
		swapSlide(slide(0, "", canvas.Rect{})), touch(input.DispatchTouchEventTypeTouchMove, x+140, y+80), touch(input.DispatchTouchEventTypeTouchEnd), poll(rowsJS+` === '60 30 80 50'`))
	before := b.ask(markJS)
	b.do(run(`window.ended = []; for (const k of ['pointercancel', 'pointerup']) addEventListener(k, () => ended.push(k))`), touch(input.DispatchTouchEventTypeTouchStart, x+20, y+90))
	for i := range 8 {
		b.do(touch(input.DispatchTouchEventTypeTouchMove, x+20, y+80-float64(i*10)), chromedp.Sleep(16*time.Millisecond))
	}
	b.do(touch(input.DispatchTouchEventTypeTouchEnd), poll(`scrollY > 0 && ended.length > 0`))
	b.eq(`ended + ' ' + `+markJS+` + ' ' + `+rowsJS, "pointercancel "+before+" 60 30 80 50")
}

func TestASecondFingerMarksNothing(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t, chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 2}))
	x, y := b.origin()
	fingers := func(kind input.DispatchTouchEventType, pts ...*input.TouchPoint) action {
		return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: pts})
	}
	first := &input.TouchPoint{X: x + 60, Y: y + 300, ID: new(1.0)}
	b.do(run(`window.marks = new Set(); addEventListener('pointermove', (e) => e.isPrimary || marks.add(`+markJS+`))`),
		fingers(input.DispatchTouchEventTypeTouchStart, first),
		fingers(input.DispatchTouchEventTypeTouchStart, first, &input.TouchPoint{X: x + 60, Y: y + 30, ID: new(2.0)}),
		fingers(input.DispatchTouchEventTypeTouchMove, first, &input.TouchPoint{X: x + 100, Y: y + 32, ID: new(2.0)}),
		fingers(input.DispatchTouchEventTypeTouchMove, first, &input.TouchPoint{X: x + 140, Y: y + 34, ID: new(2.0)}))
	b.eq(`[...marks]`, "none")
}

func TestOnlyTheMainButtonMarks(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	x, y := b.origin()
	right := func(k input.DispatchMouseEventType, x, y float64) action {
		return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: k, X: x, Y: y, Button: input.MouseButtonRight, Buttons: 2, ClickCount: 1})
	}
	b.do(right(pressed, x+60, y+80), right(moved, x+100, y+40), right(released, x+100, y+40))
	b.eq(markJS, "none")
}

func TestLabelsSitWhereTheyAreAligned(t *testing.T) {
	chromedptest.Parallel(t)
	b := openSlide(t)
	for _, tc := range []struct {
		align         canvas.Align
		baseline      canvas.Baseline
		across, along float64
	}{
		{canvas.AlignLeft, canvas.TopBaseline, 0, 0}, {canvas.AlignCenter, canvas.MiddleBaseline, 0.5, 0.5}, {canvas.AlignRight, canvas.BottomBaseline, 1, 1},
	} {
		b.do(swapSlide(canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "x", Draw: func(c *canvas.Context) { c.Label("Label", 100, 50, tc.align, tc.baseline) }})))
		b.eq(`(() => { const c = document.querySelector('canvas').getBoundingClientRect(), r = document.querySelector('.canvas-label').getBoundingClientRect(); return [(c.x + 100 - r.x) / r.width, (c.y + 50 - r.y) / r.height].map((v) => +v.toFixed(2)).join(' '); })()`, fmt.Sprint(tc.across, " ", tc.along))
	}
}
