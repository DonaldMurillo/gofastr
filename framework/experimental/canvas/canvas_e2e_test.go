package canvas_test

import (
	"bytes"
	"context"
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
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/testkit/nojstest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// probe is a drawing whose pixels the tests read, on a 200×100 grid.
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

type screen struct {
	component.ContextOnly
	body func() render.HTML
}

func (s screen) RenderCtx(context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Canvas"}), s.body())
}

var hostStyle = ownstyle.Must("canvas-host", ownstyle.KindScoped, `
.mine { color: rgb(0, 128, 0); }
.narrow { max-inline-size: 60px; }
`)

func styled() render.HTML {
	return canvas.Render(canvas.Config{Width: 200, Height: 100, Label: "Styled", Class: "narrow", Draw: func(c *canvas.Context) {
		c.Place(hostStyle.Scope(html.Div(html.DivConfig{}, html.Span(html.TextConfig{Class: "mine"}, render.Text("P")))), 0, 0, 20, 20)
	}})
}

func TestTheHostStylesWhatIsItsOwn(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab, chromedp.Navigate(base+"/"), poll(`!!window.__gofastr?.navigate`), run(`window.__gofastr.navigate('/styled')`), poll(`!!document.querySelector('.narrow canvas')?.style.width`))
	const want = "60px rgb(0, 128, 0) grid"
	const got = `getComputedStyle(document.querySelector('.narrow')).width + ' ' + getComputedStyle(document.querySelector('.mine')).color + ' ' + getComputedStyle(document.querySelector('.narrow')).display`
	chromedptest.MustDo(t, tab, poll(got+` === '`+want+`'`))
}

func startHost(t *testing.T) string {
	t.Helper()
	var dot bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	imagedraw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 255, G: 255, A: 255}), image.Point{}, imagedraw.Src)
	if err := png.Encode(&dot, img); err != nil {
		t.Fatal(err)
	}
	site := uiapp.NewApp("canvas-e2e").WithTheme(theme.Default())
	for path, body := range map[string]func() render.HTML{
		"/": probeHTML,
		"/every": func() render.HTML {
			return canvas.Render(canvas.Config{Width: 20, Height: 20, Label: "Every", ID: "every", Draw: everything})
		},
		"/swap": func() render.HTML {
			return ui.Stack(ui.StackConfig{},
				ui.Button(ui.ButtonConfig{Label: "Draw", ExtraAttrs: interactive.Get("/probe.html").OnSuccess(interactive.SetSignal("probe")).Attrs()}),
				html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-signal": "probe", "data-cui-signal-mode": "html"}}))
		},
		"/slide":   slideRegion,
		"/popover": opener("chart"),
		"/modal":   opener("dialog"),
		"/wide": func() render.HTML {
			return canvas.Render(canvas.Config{Width: 3000, Height: 1000, Label: "Wide", Draw: probe})
		},
	} {
		site.RegisterScreen(uiapp.NewScreen(path, &screen{body: body}), nil)
	}
	site.RegisterScreen(uiapp.NewScreen("/styled", &screen{body: styled}).WithStyle(hostStyle), nil)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "canvas-e2e"}))
	app.Router().Get("/dot.png", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Later than the module, so the drawing has to notice the load.
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(dot.Bytes())
	}))
	app.Router().Get("/probe.html", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(probeHTML()))
	}))
	mountSlide(app)
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

// pixel is the "r,g,b,a" of the canvas at (x, y) in CSS pixels.
const pixelJS = `window.pixel = (x, y) => {
	const c = document.querySelector('canvas'), k = c.width / parseFloat(c.style.width);
	return [...c.getContext('2d').getImageData(Math.floor(x * k), Math.floor(y * k), 1, 1).data].join();
};`

func poll(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))
}

func expectPixels(t *testing.T, tab context.Context, want map[string]string) {
	t.Helper()
	for at, rgba := range want {
		var got string
		chromedptest.MustDo(t, tab, chromedptest.EvalInto("pixel("+at+")", &got))
		if got != rgba {
			t.Errorf("pixel (%s) = %s, want %s", at, got, rgba)
		}
	}
}

// marks is what probe leaves at each spot whatever the theme or pixel ratio.
var marks = map[string]string{
	"60, 20":  "255,0,0,255",
	"100, 20": "0,0,255,128",
	"140, 20": "255,255,0,255",
	"20, 70":  "0,255,0,255",
	"70, 60":  "0,0,0,255",
	"110, 60": "255,0,255,255",
	"150, 70": "0,0,0,255",
	"170, 70": "0,0,0,0",
	"190, 70": "0,0,0,255",
}

const drawn = `typeof pixel === 'function' && !!document.querySelector('canvas')?.style.width && pixel(140, 20) === '255,255,0,255'`

func TestReplay(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab,
		chromedp.Navigate(base+"/"), chromedp.Evaluate[chromedp.Void](pixelJS), poll(drawn))
	expectPixels(t, tab, marks)

	// The app's own transition must not leave the old scheme's color behind.
	chromedptest.MustDo(t, tab, chromedp.Evaluate[chromedp.Void](`(() => {
		const sheet = new CSSStyleSheet();
		sheet.replaceSync('canvas { transition: all 60s }');
		document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
		__gofastr_colorScheme.set('light');
	})()`), poll(`pixel(20, 20) === '255,255,255,255'`),
		chromedp.Evaluate[chromedp.Void](`__gofastr_colorScheme.set('dark')`), poll(`pixel(20, 20) === '9,9,11,255'`))
	expectPixels(t, tab, marks)
}

func TestRedraws(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab,
		chromedp.Navigate(base+"/"), chromedp.Evaluate[chromedp.Void](pixelJS), poll(drawn))
	for name, event := range map[string]string{
		"the browser gave the canvas's memory back": `c.dispatchEvent(new Event('contextrestored'))`,
		"a web font arrived":                        `document.fonts.dispatchEvent(new Event('loadingdone'))`,
		"a page theme was picked":                   `document.documentElement.classList.toggle('cui-theme-1')`,
	} {
		chromedptest.MustDof(t, tab, name, chromedp.Evaluate[chromedp.Void](`(() => {
			const c = document.querySelector('canvas');
			c.width = c.width;
			`+event+`;
		})()`), poll(drawn))
		expectPixels(t, tab, marks)
	}
}

func TestForcedColorsKeepTheDrawing(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab,
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "forced-colors", Value: "active"}}}),
		chromedp.Navigate(base+"/"), chromedp.Evaluate[chromedp.Void](pixelJS), poll(drawn))
	expectPixels(t, tab, marks)
}

func TestReplayFollowsThePixelRatio(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	// Chrome reports a later emulated ratio only when the size changes too.
	ratio := func(r float64) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 800 + int64(r), Height: 600, DeviceScaleFactor: r})
	}
	chromedptest.MustDo(t, tab, ratio(2),
		chromedp.Navigate(base+"/"), chromedp.Evaluate[chromedp.Void](pixelJS), poll(drawn))
	size := func() (s string) {
		chromedptest.MustDo(t, tab, chromedptest.EvalInto(
			`(() => { const c = document.querySelector('canvas'), r = c.getBoundingClientRect(); return [c.width, c.height, r.width, r.height].join(); })()`, &s))
		return s
	}
	if got := size(); got != "400,200,200,100" {
		t.Errorf("at ratio 2 the canvas is %s, want 400,200 pixels in 200,100", got)
	}
	expectPixels(t, tab, marks)

	chromedptest.MustDo(t, tab, ratio(3), poll(`document.querySelector('canvas').width === 600`), poll(drawn))
	if got := size(); got != "600,300,200,100" {
		t.Errorf("at ratio 3 the canvas is %s, want 600,300 pixels in 200,100", got)
	}
	expectPixels(t, tab, marks)
	chromedptest.MustDo(t, tab, ratio(1), poll(`document.querySelector('canvas').width === 200`), poll(drawn))
}

func TestReplayOfSwappedMarkup(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab,
		chromedp.Navigate(base+"/swap"), chromedp.Evaluate[chromedp.Void](pixelJS),
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc]`)), poll(drawn))
	expectPixels(t, tab, marks)

	// The second answer arrives with the module already on the page.
	chromedptest.MustDo(t, tab,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('canvas').setAttribute('data-old', '')`),
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc]`)), poll(`!document.querySelector('canvas[data-old]') && `+drawn))
	expectPixels(t, tab, marks)
}

func TestEveryMethodReplays(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("canvas_e2e_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for m := range reflect.TypeFor[*canvas.Context]().Methods() {
		if name := m.Name; name != "Width" && name != "Height" && !strings.Contains(string(source), "\tc."+name+"(") {
			t.Errorf("everything does not call %s", name)
		}
	}
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var unknown []string
	var loud string
	chromedptest.MustDo(t, tab,
		chromedp.Navigate(base+"/every"),
		poll(`!!document.querySelector('canvas').style.width && [...document.images].every((i) => i.complete)`),
		chromedptest.EvalInto(`JSON.parse(document.querySelector('canvas').getAttribute('data-fui-canvas')).ops
			.map((op) => op.split(' ')[0].replace('=', '')).filter((n) => !(n in CanvasRenderingContext2D.prototype) && !['fillCircles', 'polyline', 'place', 'label'].includes(n))`, &unknown),
		// Replaying again, with the console watched, reaches every call.
		chromedptest.EvalInto(`new Promise((done) => {
			let said = '';
			console.error = (...a) => { said += a.join(' '); };
			document.querySelector('canvas').dispatchEvent(new Event('contextrestored'));
			setTimeout(() => done(said), 300);
		})`, &loud, chromedp.EvalAwaitPromise))
	if len(unknown) != 0 {
		t.Errorf("the browser's context has no %v", unknown)
	}
	if loud != "" {
		t.Errorf("replay failed: %s", loud)
	}
}

func TestWideDrawingFitsThePage(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var got struct{ Page, View, W, H, Pixels float64 }
	chromedptest.MustDo(t, tab,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 700, DeviceScaleFactor: 3, Mobile: true}),
		chromedp.Navigate(base+"/wide"), poll(`!!document.querySelector('canvas').style.width`),
		chromedptest.EvalInto(`(() => {
			const c = document.querySelector('canvas'), r = c.getBoundingClientRect();
			return { Page: document.documentElement.scrollWidth, View: innerWidth, W: r.width, H: r.height, Pixels: c.width * c.height };
		})()`, &got))
	if got.Page > got.View || got.W > got.View || math.Abs(got.W/got.H-3) > 0.05 {
		t.Errorf("3000×1000 drawing on a phone: %+v", got)
	}
	if got.Pixels > 16777216 {
		t.Errorf("at ratio 3 the canvas holds %v pixels, more than iOS Safari draws", got.Pixels)
	}
}

func TestWithoutJavaScript(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab, cancel := nojstest.NewTab(t, axetest.NewBrowser(t))
	defer cancel()
	problems, err := nojstest.Check(tab, base+"/")
	if err != nil {
		t.Fatal(err)
	}
	nojstest.Report(t, "/", problems)
	var text string
	var shown bool
	chromedptest.MustDo(t, tab,
		chromedptest.EvalInto(`document.querySelector('#probe').innerText.trim()`, &text),
		chromedptest.EvalInto(`document.querySelector('canvas').getClientRects().length > 0`, &shown))
	if text != "Probe" || shown {
		t.Errorf("without JavaScript the drawing reads %q and its blank canvas shows = %v", text, shown)
	}
}

func TestDrawingHasNoAxeViolations(t *testing.T) {
	t.Parallel()
	base := startHost(t)
	tab, cancel := chromedp.NewContext(axetest.NewBrowser(t))
	defer cancel()
	chromedptest.MustDo(t, tab, chromedp.Navigate(base+"/"), chromedp.Evaluate[chromedp.Void](pixelJS), poll(drawn))
	violations, err := axetest.ScanSchemes(tab, axetest.Schemes, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range violations {
		t.Errorf("%s: %s: %v", v.Scheme, v.ID, v.Nodes)
	}
}
