// Package canvas draws on an HTML canvas from Go: Render records typed 2D
// drawing calls on the server and a small runtime module replays them.
package canvas

import (
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	maxSide   = 16384
	maxPixels = 16777216
)

//go:embed canvas.js
var canvasJS string

var _ = registry.RegisterBehavior("canvas", canvasJS, registry.Markers("[data-fui-canvas]"))

var canvasStyle = registry.RegisterStyle("canvas", func(style.Theme) string {
	return `[data-cui-comp="canvas"] > canvas {
  display: block;
  max-inline-size: 100%;
  forced-color-adjust: none;
}
@media (scripting: none) {
  [data-cui-comp="canvas"] > canvas { display: none; }
}`
})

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
	// Draw records the drawing. Required.
	Draw func(*Context)

	ID    string
	Class string
	// ExtraAttrs go on the root <div>, less class, id and framework attributes.
	ExtraAttrs html.Attrs
}

type drawing struct {
	Width  int             `json:"w"`
	Height int             `json:"h"`
	Ops    []string        `json:"ops,omitempty"`
	Texts  []string        `json:"str,omitempty"`
	Colors []string        `json:"col,omitempty"`
	Fonts  []string        `json:"font,omitempty"`
	Grads  [][2][]float64  `json:"grad,omitempty"`
	Run    json.RawMessage `json:"run"`
}

// Render records cfg.Draw and returns the canvas that replays it. It panics
// on a missing Label or Draw, a size out of range, or a call the browser
// would refuse.
func Render(cfg Config) render.HTML {
	checkConfig(cfg)
	c := &Context{width: float64(cfg.Width), height: float64(cfg.Height)}
	cfg.Draw(c)

	payload, err := json.Marshal(drawing{
		Width: cfg.Width, Height: cfg.Height,
		Ops: c.ops.list, Texts: c.texts.list, Colors: c.colors.list, Fonts: c.fonts.list,
		Grads: c.grads, Run: append(append([]byte{'['}, c.run...), ']'),
	})
	if err != nil {
		panic("canvas: encode drawing: " + err.Error())
	}
	images := make([]render.HTML, len(c.images.list))
	for i, src := range c.images.list {
		images[i] = html.Image(html.ImageConfig{Src: src})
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
	return canvasStyle.WrapHTML(html.Div(
		html.DivConfig{ID: cfg.ID, Class: cfg.Class, ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)},
		render.Tag("canvas", attrs, images...),
		render.Tag("noscript", nil, fallback),
	))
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
	}
}
