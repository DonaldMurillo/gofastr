package canvas

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/internal/look"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type box struct {
	html render.HTML
	text *LabelText
}

// Place puts HTML over the drawing, in the rectangle at (x, y). It follows
// the current transform, moves with a Transition and shrinks with the
// canvas. Without JavaScript the placed elements are listed instead.
func (c *Context) Place(content render.HTML, x, y, w, h float64) {
	c.over(box{html: content}, "place bnnnn", x, y, w, h)
}

func (c *Context) over(b box, signature string, at ...float64) {
	before := len(c.run)
	c.op(signature, append([]float64{float64(len(c.boxes))}, at...)...)
	if len(c.run) > before {
		c.boxes = append(c.boxes, b)
	}
}

// LabelText is what a Label writes.
type LabelText struct {
	Text string
	// Align is the side of the text at x: AlignLeft, AlignCenter or AlignRight.
	Align Align
	// Baseline is the side of the text at y: TopBaseline, MiddleBaseline or
	// BottomBaseline.
	Baseline Baseline
}

// Label writes small, muted text at (x, y) as HTML over the drawing. Unlike
// FillText it keeps its size when the canvas shrinks to fit a phone. Screen
// readers skip it: Config.Label and DescribedBy say what the drawing shows.
func (c *Context) Label(text string, x, y float64, align Align, baseline Baseline) {
	class := look.Style.CanvasLabel()
	switch align {
	case AlignLeft:
	case AlignCenter:
		class += " " + look.Style.CanvasLabelCenter()
	case AlignRight:
		class += " " + look.Style.CanvasLabelRight()
	default:
		panic(fmt.Sprintf("canvas: Label: align %q is not left, center or right", align))
	}
	switch baseline {
	case TopBaseline:
	case MiddleBaseline:
		class += " " + look.Style.CanvasLabelMiddle()
	case BottomBaseline:
		class += " " + look.Style.CanvasLabelBottom()
	default:
		panic(fmt.Sprintf("canvas: Label: baseline %q is not top, middle or bottom", baseline))
	}
	c.over(box{
		html: render.Tag("span", map[string]string{"class": class, "aria-hidden": "true"}, render.Text(text)),
		text: &LabelText{Text: text, Align: align, Baseline: baseline},
	}, "label bnn", x, y)
}

// Link makes a rectangle of the drawing a link to href. Its label shows as a
// tooltip on hover and on keyboard focus. It needs Config.ID.
func (c *Context) Link(href, label string, x, y, w, h float64) {
	if label == "" {
		panic("canvas: Link: label is required: it is the link's text")
	}
	if c.id == "" {
		panic("canvas: Link needs Config.ID, which its tooltip's id is made from")
	}
	c.Place(ui.Tooltip(
		ui.TooltipConfig{Text: label, ID: c.id + "-tip-" + strconv.Itoa(len(c.boxes))},
		html.Link(html.LinkConfig{Href: href, Text: label, Class: look.Style.CanvasLink()}),
	), x, y, w, h)
}

// Select lets a reader mark an area of a drawing, by dragging a box or with
// the arrow keys, and sends it to the server.
type Select struct {
	// Label says what marking an area does, such as "Choose requests to
	// list". Required.
	Label string
	// Action receives the area, which its handler reads with SelectedArea. It
	// is a GET without WithConfirm, because it reads. Required.
	Action interactive.Action
	// Area is the area already marked, if any, cut to the drawing. Another one
	// the server took from the reader goes when a new drawing replaces this one,
	// unless the server says it here.
	Area Rect
	// Ctx resolves the text that tells a screen reader user the keys and where
	// the box is; nil uses English.
	Ctx context.Context
}

var (
	selectHelp = i18n.Define("canvas.select_help", "Arrow keys move a box over the drawing, Shift and the arrow keys resize it, Enter chooses what is in it and Escape clears it.")
	selectBox  = i18n.Define("canvas.select_box", "Box from {{left}}% to {{right}}% across, {{top}}% to {{bottom}}% down.")
)

var areaFields = []string{"x0", "y0", "x1", "y1"}

func (s *Select) check(cfg Config) {
	switch {
	case cfg.ID == "":
		panic("canvas: Config.Select needs Config.ID, which finds the drawing again after an update")
	case s.Label == "":
		panic("canvas: Select.Label is required: it is the area's name for a screen reader")
	case s.Action.Attrs()["data-cui-rpc-method"] != http.MethodGet:
		panic("canvas: Select.Action must be an interactive.Get")
	case s.Action.Attrs()["data-cui-confirm"] != "":
		panic("canvas: Select.Action cannot have WithConfirm: it would ask after every drag")
	}
}

func (s *Select) render(cfg Config) render.HTML {
	helpID := cfg.ID + "-select-help"
	parts := []render.HTML{
		render.Tag("div", map[string]string{
			"class": look.Style.CanvasArea(), "id": cfg.ID + "-select", "role": "application", "tabindex": "0",
			"aria-label": s.Label, "aria-describedby": helpID,
		}, render.Tag("span", map[string]string{"hidden": ""})),
		render.Tag("p", map[string]string{"id": helpID, "hidden": ""}, render.Text(selectHelp.Text(s.Ctx))),
		render.Tag("p", map[string]string{"class": look.Style.CanvasStatus(), "role": "status", "data-fui-canvas-select-text": selectBox.Text(s.Ctx)}),
	}
	var values [4]string
	x0, y0 := max(s.Area.X, 0), max(s.Area.Y, 0)
	x1, y1 := min(s.Area.X+s.Area.W, float64(cfg.Width)), min(s.Area.Y+s.Area.H, float64(cfg.Height))
	if x0 < x1 && y0 < y1 {
		for i, v := range []float64{x0, y0, x1, y1} {
			values[i] = strconv.FormatFloat(v, 'f', -1, 32)
		}
	}
	var fields []render.HTML
	for i, name := range areaFields {
		fields = append(fields, render.VoidTag("input", map[string]string{"type": "hidden", "name": name, "value": values[i]}))
	}
	form := interactive.OnSubmit(render.Tag("form", map[string]string{"hidden": ""}, fields...), s.Action)
	return render.Tag("div", map[string]string{
		"class":                  look.Style.CanvasForm(),
		"data-fui-canvas-select": fmt.Sprintf("%d %d", cfg.Width, cfg.Height),
	}, append(parts, render.Tag("template", nil, form))...)
}

// SelectedArea reads the area a Select sent, in the drawing's CSS pixels. It is
// the zero Rect when the reader cleared a box the server had. An area that is
// missing, empty or not made of finite numbers is a 400.
func SelectedArea(r *http.Request) (Rect, error) {
	q := r.URL.Query()
	if !slices.ContainsFunc(areaFields, func(name string) bool { return !q.Has(name) || q.Get(name) != "" }) {
		return Rect{}, nil
	}
	var in struct {
		X0 *float64 `query:"x0"`
		Y0 *float64 `query:"y0"`
		X1 *float64 `query:"x1"`
		Y1 *float64 `query:"y1"`
	}
	if err := handler.Bind(r, &in); err != nil {
		return Rect{}, err
	}
	for _, v := range []*float64{in.X0, in.Y0, in.X1, in.Y1} {
		if v == nil {
			return Rect{}, errNoArea()
		}
	}
	x0, x1 := min(*in.X0, *in.X1), max(*in.X0, *in.X1)
	y0, y1 := min(*in.Y0, *in.Y1), max(*in.Y0, *in.Y1)
	area := Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
	if area.W == 0 || area.H == 0 || math.IsInf(area.W, 0) || math.IsInf(area.H, 0) {
		return Rect{}, errNoArea()
	}
	return area, nil
}

func errNoArea() error {
	return handler.Fail(http.StatusBadRequest, handler.ReasonInvalidParams, map[string]any{"detail": "x0, y0, x1 and y1 must mark an area"})
}
