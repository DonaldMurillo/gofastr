package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"math"
	"net/http"
	"strconv"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// mountCanvasDemo serves what /examples/canvas asks for after it loads.
func mountCanvasDemo(r *router.Router) {
	r.Get("/__site/canvas/latency", http.HandlerFunc(serveLatency))
	r.Get("/__site/canvas/latency/select", http.HandlerFunc(serveLatencySelect))
	r.Get("/__site/canvas/pages", http.HandlerFunc(serveDocsRegion))
	for path := range docsPNG {
		r.Get(path, http.HandlerFunc(serveDocsPNG))
	}
	r.Get("/__site/canvas/points", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeFragment(w, pointsRegion()) }))
}

const pointCount = 100_000

// attractor follows a Clifford attractor: each point is computed from the one
// before.
func attractor(n int) (xs, ys []float64) {
	const a, b, c, d = -1.4, 1.6, 1.0, 0.7
	xs, ys = make([]float64, n), make([]float64, n)
	x, y := 0.1, 0.1
	across, up := canvas.Scale{Min: -1.55, Max: 2.1, From: 0, To: 720}, canvas.Scale{Min: -1.4, Max: 1.63, From: 0, To: 440}
	for i := range n {
		x, y = math.Sin(a*y)+c*math.Cos(a*x), math.Sin(b*x)+d*math.Cos(b*y)
		xs[i], ys[i] = across.At(x), up.At(y)
	}
	return xs, ys
}

func drawPoints(c *canvas.Context) {
	xs, ys := attractor(pointCount)
	c.SetFillStyle(canvas.Accent.Alpha(0.25))
	c.FillCircles(xs, ys, 0.6)
}

// pointsRegion is the drawing and what it weighs, measured from its own HTML.
var pointsRegion = sync.OnceValue(func() render.HTML {
	drawing := canvas.Render(canvas.Config{
		ID: "points", Width: 720, Height: 440,
		Label: "100,000 points of a Clifford attractor, a shape computed by a two-line formula",
		Draw:  drawPoints,
	})
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write([]byte(drawing))
	_ = zw.Close()
	return ui.Stack(ui.StackConfig{}, drawing, html.Paragraph(html.TextConfig{}, ui.Muted(render.Text(
		"100,000 computed points. Their HTML is "+kilobytes(len(drawing))+", "+kilobytes(zipped.Len())+" with gzip."))))
})

func kilobytes(n int) string { return strconv.Itoa((n+500)/1000) + " KB" }

// CanvasScreen is the /examples/canvas page.
type CanvasScreen struct {
	component.ContextOnly
}

func (*CanvasScreen) ScreenTitle(context.Context) string { return "Canvas" }
func (*CanvasScreen) ScreenDescription(context.Context) string {
	return "Canvas drawings written in Go: this site's own requests, bars that move to a new order, and 100,000 points."
}

func (*CanvasScreen) RenderCtx(context.Context) render.HTML {
	signal := func(name string, inner render.HTML) render.HTML {
		return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-signal": name, "data-cui-signal-mode": "html"}}, inner)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Title:    "Canvas",
			Subtitle: "Go records these drawings on the server. The browser draws them, moves them and reads the pointer.",
			Actions:  ui.LinkButton(ui.LinkButtonConfig{Label: "Read the docs", Href: "/docs/canvas", Variant: ui.ButtonSecondary}),
		}),
		ui.Card(ui.CardConfig{Heading: "This site's requests", HeadingLevel: 2,
			Description: "What this server answered in the last 10 minutes, up to 4,096 requests, yours among them. It keeps the time, how long it took and what kind of file it was, nothing about who asked. The chart updates every 5 seconds."},
			ui.Stack(ui.StackConfig{}, signal("canvas-latency", latencyRegion(latencyArea{})), clearLatency())),
		guideCode("drawLatency", "serveLatencySelect"),
		ui.Card(ui.CardConfig{Heading: "The longest docs pages", HeadingLevel: 2,
			Description: "Each bar is a link. Change the order: the server sends a second drawing and the browser moves the bars to it. Go draws the same chart as a PNG."},
			ui.Stack(ui.StackConfig{}, docsControls(), signal("canvas-pages", docsRegion("")))),
		guideCode("docsChart", "drawDocs"),
		ui.Card(ui.CardConfig{Heading: "100,000 points", HeadingLevel: 2,
			Description: "FillCircles sends its points as two columns of 16-bit numbers."},
			signal("canvas-points", ui.Button(ui.ButtonConfig{
				Label: "Draw 100,000 points", Variant: ui.ButtonSecondary,
				ExtraAttrs: interactive.Get("/__site/canvas/points").OnSuccess(interactive.SetSignal("canvas-points")).Attrs(),
			}))),
		guideCode("attractor", "drawPoints"),
	)
}
