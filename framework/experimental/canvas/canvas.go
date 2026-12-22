// Package canvas draws on an HTML canvas from Go: Render records typed 2D
// drawing calls on the server and a small runtime module replays them.
package canvas

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/internal/look"
)

const (
	maxSide   = 16384
	maxPixels = 16777216
)

//go:embed canvas.js
var canvasJS string

//go:embed select.js
var selectJS string

var (
	_ = registry.RegisterBehavior("canvas", canvasJS, registry.Markers("[data-fui-canvas]"))
	_ = registry.RegisterBehavior("canvas-select", selectJS, registry.Markers("[data-fui-canvas-select]"))
)

// Config configures one drawing.
type Config struct {
	// Width and Height are the drawing's size in CSS pixels, the units Draw
	// uses. Required. Each is at most 16384, and their product 16777216.
	Width, Height int
	// Label says what the drawing shows, for screen readers and for readers
	// without JavaScript. Required.
	Label string
	// DescribedBy is the id of an element that holds the drawing's data as
	// text, such as a table.
	DescribedBy string
	// Fallback is shown instead of Label when JavaScript is off.
	Fallback render.HTML
	// Draw records the drawing. It runs once, during Render. Required.
	Draw func(*Context)

	// Transition is how long the marks take to move from the drawing this one
	// replaces to their new places. It needs ID, and two drawings that make
	// the same calls in the same order; any others switch at once, and so do
	// colors and text.
	Transition time.Duration
	// Select lets the reader mark an area of the drawing. It needs ID.
	Select *Select

	// ID is the root's id. A drawing with a Transition, a Select or a Link
	// needs one, the same each time it is rendered.
	ID    string
	Class string
	// ExtraAttrs go on the root <div>, less class, id and framework attributes.
	ExtraAttrs html.Attrs
}

type drawing struct {
	Width   int             `json:"w"`
	Height  int             `json:"h"`
	Millis  int64           `json:"ms,omitempty"`
	Ops     []string        `json:"ops,omitempty"`
	Texts   []string        `json:"str,omitempty"`
	Colors  []string        `json:"col,omitempty"`
	Fonts   []string        `json:"font,omitempty"`
	Stops   [][2][]float64  `json:"grad,omitempty"`
	Columns []column        `json:"cols,omitempty"`
	Run     json.RawMessage `json:"run"`
}

// Render records cfg.Draw and returns the canvas that replays it. It panics
// on a missing Label or Draw, a size out of range, or a call the browser
// would refuse.
func Render(cfg Config) render.HTML {
	c := record(cfg)
	payload, err := json.Marshal(drawing{
		Width: cfg.Width, Height: cfg.Height, Millis: cfg.Transition.Milliseconds(),
		Ops: c.ops.list, Texts: c.texts.list, Colors: c.colors.list, Fonts: c.fonts,
		Stops: c.stops, Columns: packColumns(c.columns), Run: runJSON(c.run),
	})
	if err != nil {
		panic("canvas: encode drawing: " + err.Error())
	}
	images := make([]render.HTML, len(c.images.list))
	for i, src := range c.images.list {
		images[i] = html.Image(html.ImageConfig{Src: src, Alt: ""})
	}
	attrs := map[string]string{
		"width":           fmt.Sprint(cfg.Width),
		"height":          fmt.Sprint(cfg.Height),
		"role":            "img",
		"aria-label":      cfg.Label,
		"data-fui-canvas": string(payload),
	}
	if cfg.DescribedBy != "" {
		attrs["aria-describedby"] = cfg.DescribedBy
	}
	fallback := cfg.Fallback
	if fallback == "" {
		fallback = render.Text(cfg.Label)
	}
	parts := []render.HTML{render.Tag("canvas", attrs, images...), render.Tag("noscript", nil, fallback)}
	if cfg.Select != nil {
		parts = append(parts, cfg.Select.render(cfg))
	}
	for _, box := range c.boxes {
		parts = append(parts, render.Tag("div", map[string]string{"class": look.Style.CanvasBox(), "data-fui-canvas-box": ""}, box.html))
	}
	return look.Style.Scope(html.Div(
		html.DivConfig{ID: cfg.ID, Class: cfg.Class, ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)},
		parts...,
	))
}

func record(cfg Config) *Context {
	checkConfig(cfg)
	c := &Context{id: cfg.ID, width: float64(cfg.Width), height: float64(cfg.Height)}
	cfg.Draw(c)
	return c
}

func runJSON(run []float64) json.RawMessage {
	out := []byte{'['}
	for i, v := range run {
		if i > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendFloat(out, v, 'g', -1, 32)
	}
	return append(out, ']')
}

func checkConfig(cfg Config) {
	switch {
	case cfg.Label == "":
		panic("canvas: Config.Label is required: it is all a screen reader gets from a canvas")
	case cfg.Draw == nil:
		panic("canvas: Config.Draw is required")
	case cfg.Width < 1 || cfg.Width > maxSide || cfg.Height < 1 || cfg.Height > maxSide:
		panic(fmt.Sprintf("canvas: Config is %d×%d: each side is 1 to %d CSS pixels", cfg.Width, cfg.Height, maxSide))
	case cfg.Width*cfg.Height > maxPixels:
		panic(fmt.Sprintf("canvas: Config is %d×%d: browsers draw nothing past %d pixels", cfg.Width, cfg.Height, maxPixels))
	case cfg.Transition < 0:
		panic(fmt.Sprintf("canvas: Config.Transition %v must not be negative", cfg.Transition))
	case cfg.Transition > 0 && cfg.ID == "":
		panic("canvas: Config.Transition needs Config.ID, which names the drawing to move on from")
	case cfg.Select != nil:
		cfg.Select.check(cfg)
	}
}
