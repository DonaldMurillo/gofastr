package ui

import (
	"context"
	"math"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// PieSlice is one slice of the pie.
type PieSlice struct {
	// Label is the slice's <title>.
	Label string
	// Value is the slice's size, at least 0; a zero slice is skipped.
	Value float64
	// Color is a palette token, a registered status variant or a CSS color; anything else cycles the palette.
	Color string
}

// PieChartConfig configures a PieChart.
type PieChartConfig struct {
	Slices []PieSlice
	// Size is the square's side in CSS pixels. Default 160.
	Size int
	// InnerRadius, a fraction of the radius up to 0.95, cuts a donut hole.
	InnerRadius float64
	// CenterLabel and CenterSubtext are drawn in a donut's hole.
	CenterLabel   string
	CenterSubtext string
	// LabelledBy names the chart; without it the chart is aria-hidden.
	LabelledBy string
	ID         string
	Class      string
	// ExtraAttrs go on the root <svg>, less the keys the chart derives.
	ExtraAttrs html.Attrs
	// Ctx sets the locale of numbers and words; nil is English.
	Ctx context.Context
}

// PieChart renders a pie or donut chart.
func PieChart(cfg PieChartConfig) render.HTML {
	if len(cfg.Slices) == 0 {
		return chartEmpty(cfg.Ctx, cfg.ID, cfg.LabelledBy, cfg.Class, "", cfg.ExtraAttrs)
	}
	total := pieTotal(cfg.Slices)
	if total == 0 || !finite(total) {
		return chartEmpty(cfg.Ctx, cfg.ID, cfg.LabelledBy, cfg.Class, "", cfg.ExtraAttrs)
	}

	size := defaultSize(cfg.Size, 160)
	g := pieGeom{cx: float64(size) / 2, cy: float64(size) / 2, r: float64(size)/2 - 2, ir: min(max(cfg.InnerRadius, 0), 0.95)}

	var sb strings.Builder
	chartRoot{w: size, h: size, class: cls("fui-pie-chart", cfg.Class), id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-pie-chart", extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...)}.write(&sb)
	g.writeSlices(&sb, cfg.Slices, total)
	if g.ir > 0 && cfg.CenterLabel != "" {
		g.writeCenterText(&sb, 0, "fui-pie-chart__center-label", cfg.CenterLabel)
		if cfg.CenterSubtext != "" {
			g.writeCenterText(&sb, 16, "fui-pie-chart__center-sub", cfg.CenterSubtext)
		}
	}
	sb.WriteString(`</svg>`)
	return pieChartStyle.WrapHTML(render.HTML(sb.String()))
}

// pieTotal sums the finite slice values and panics on a negative one.
func pieTotal(slices []PieSlice) float64 {
	var total float64
	for _, s := range slices {
		if !finite(s.Value) {
			continue
		}
		if s.Value < 0 {
			panic("ui: PieChart Slice.Value must be ≥0")
		}
		total += s.Value
	}
	return total
}

type pieGeom struct{ cx, cy, r, ir float64 }

func (g pieGeom) writeSlices(sb *strings.Builder, slices []PieSlice, total float64) {
	start := -math.Pi / 2
	paletteIdx := 0
	for _, s := range slices {
		if s.Value == 0 || !finite(s.Value) {
			continue
		}
		frac := s.Value / total
		end := start + frac*2*math.Pi
		tone := seriesTone(s.Color, paletteIdx)
		if tone.palette != "" && tone.palette != s.Color {
			paletteIdx++
		}
		writeChartPath(sb, g.slicePath(start, end, frac), tone.class("fui-pie-chart__slice"), tone, "fill", s.Label)
		start = end
	}
}

func (g pieGeom) slicePath(start, end, frac float64) string {
	large := "0"
	if frac > 0.5 {
		large = "1"
	}
	x1, y1 := g.cx+g.r*math.Cos(start), g.cy+g.r*math.Sin(start)
	x2, y2 := g.cx+g.r*math.Cos(end), g.cy+g.r*math.Sin(end)
	outer := " A" + ftoa(g.r) + "," + ftoa(g.r) + " 0 " + large + " 1 " + ftoa(x2) + "," + ftoa(y2)

	switch {
	case frac > 0.5 && ftoa(x1) == ftoa(x2) && ftoa(y1) == ftoa(y2):
		d := pieFullCircle(g.cx, g.cy, g.r, 1)
		if g.ir > 0 {
			d += " " + pieFullCircle(g.cx, g.cy, g.r*g.ir, 0)
		}
		return d
	case g.ir > 0:
		rin := g.r * g.ir
		ix1, iy1 := g.cx+rin*math.Cos(start), g.cy+rin*math.Sin(start)
		ix2, iy2 := g.cx+rin*math.Cos(end), g.cy+rin*math.Sin(end)
		return "M" + ftoa(x1) + "," + ftoa(y1) + outer +
			" L" + ftoa(ix2) + "," + ftoa(iy2) +
			" A" + ftoa(rin) + "," + ftoa(rin) + " 0 " + large + " 0 " + ftoa(ix1) + "," + ftoa(iy1) + " Z"
	default:
		return "M" + ftoa(g.cx) + "," + ftoa(g.cy) + " L" + ftoa(x1) + "," + ftoa(y1) + outer + " Z"
	}
}

func (g pieGeom) writeCenterText(sb *strings.Builder, dy float64, class, body string) {
	openChartShape(sb, "text", svgNum{"x", g.cx}, svgNum{"y", g.cy + dy})
	sb.WriteString(` class="` + class + `" data-cui-internal="" text-anchor="middle" dominant-baseline="central">` + render.Escape(body) + `</text>`)
}

// pieFullCircle is a circle as two half arcs from 12 o'clock, clockwise
// for sweep 1.
func pieFullCircle(cx, cy, r float64, sweep int) string {
	arc := " A" + ftoa(r) + "," + ftoa(r) + " 0 1 " + strconv.Itoa(sweep) + " "
	top := ftoa(cx) + "," + ftoa(cy-r)
	return "M" + top + arc + ftoa(cx) + "," + ftoa(cy+r) + arc + top + " Z"
}

var pieChartStyle = registerStaticStyle("ui-pie-chart", `[data-cui-comp="ui-pie-chart"] { display: inline-block; vertical-align: middle; }
[data-cui-comp="ui-pie-chart"] .fui-pie-chart__slice { stroke: var(--color-background, #FFFFFF); stroke-width: 1; }
`+cssChartPalette(`.fui-pie-chart__slice--%s`, "fill")+`[data-cui-comp="ui-pie-chart"] .fui-pie-chart__center-label { font-size: var(--text-xl, 1.25rem); font-weight: var(--font-weight-bold); fill: var(--color-text, #09090B); }
[data-cui-comp="ui-pie-chart"] .fui-pie-chart__center-sub { font-size: var(--text-xs, 0.75rem); fill: var(--color-text-muted, #52525B); }`)
