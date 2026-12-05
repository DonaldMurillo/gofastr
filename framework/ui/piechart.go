package ui

import (
	"context"
	"math"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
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

	size := cfg.Size
	if size == 0 {
		size = 160
	}
	g := pieGeom{
		cx: float64(size) / 2,
		cy: float64(size) / 2,
		r:  float64(size)/2 - 2,
		ir: min(max(cfg.InnerRadius, 0), 0.95),
	}

	cls := "fui-pie-chart"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	var sb strings.Builder
	chartRoot{w: size, h: size, class: cls, id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-pie-chart", extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...)}.write(&sb)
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

// pieGeom is a pie of radius r centred on (cx, cy), with a hole of ir
// times r.
type pieGeom struct{ cx, cy, r, ir float64 }

// writeSlices draws each non-zero finite slice clockwise from 12
// o'clock; a raw-colored slice does not use up a palette step.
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
		sb.WriteString(`<path d="`)
		sb.WriteString(g.slicePath(start, end, frac))
		sb.WriteString(`" class="`)
		sb.WriteString(tone.class("fui-pie-chart__slice"))
		sb.WriteString(`" data-cui-internal=""`)
		tone.writePaint(sb, "fill")
		if s.Label != "" {
			sb.WriteString(`><title>`)
			sb.WriteString(render.Escape(s.Label))
			sb.WriteString(`</title></path>`)
		} else {
			sb.WriteString(`/>`)
		}
		start = end
	}
}

// slicePath is the path data of the slice from angle start to end, a
// full ring when the slice closes on itself.
func (g pieGeom) slicePath(start, end, frac float64) string {
	large := 0
	if frac > 0.5 {
		large = 1
	}
	x1 := g.cx + g.r*math.Cos(start)
	y1 := g.cy + g.r*math.Sin(start)
	x2 := g.cx + g.r*math.Cos(end)
	y2 := g.cy + g.r*math.Sin(end)
	outer := " A" + ftoa(g.r) + "," + ftoa(g.r) + " 0 " + strconv.Itoa(large) + " 1 " + ftoa(x2) + "," + ftoa(y2)

	switch {
	case frac > 0.5 && ftoa(x1) == ftoa(x2) && ftoa(y1) == ftoa(y2):
		d := pieFullCircle(g.cx, g.cy, g.r, 1)
		if g.ir > 0 {
			d += " " + pieFullCircle(g.cx, g.cy, g.r*g.ir, 0)
		}
		return d
	case g.ir > 0:
		rin := g.r * g.ir
		ix1 := g.cx + rin*math.Cos(start)
		iy1 := g.cy + rin*math.Sin(start)
		ix2 := g.cx + rin*math.Cos(end)
		iy2 := g.cy + rin*math.Sin(end)
		return "M" + ftoa(x1) + "," + ftoa(y1) + outer +
			" L" + ftoa(ix2) + "," + ftoa(iy2) +
			" A" + ftoa(rin) + "," + ftoa(rin) + " 0 " + strconv.Itoa(large) + " 0 " + ftoa(ix1) + "," + ftoa(iy1) + " Z"
	default:
		return "M" + ftoa(g.cx) + "," + ftoa(g.cy) + " L" + ftoa(x1) + "," + ftoa(y1) + outer + " Z"
	}
}

// writeCenterText writes body centred in the donut's hole, dy below its
// middle.
func (g pieGeom) writeCenterText(sb *strings.Builder, dy float64, class, body string) {
	sb.WriteString(`<text x="`)
	sb.WriteString(ftoa(g.cx))
	sb.WriteString(`" y="`)
	sb.WriteString(ftoa(g.cy + dy))
	sb.WriteString(`" class="`)
	sb.WriteString(class)
	sb.WriteString(`" data-cui-internal="" text-anchor="middle" dominant-baseline="central">`)
	sb.WriteString(render.Escape(body))
	sb.WriteString(`</text>`)
}

// pieFullCircle is a circle as two half arcs from 12 o'clock, clockwise
// for sweep 1.
func pieFullCircle(cx, cy, r float64, sweep int) string {
	arc := " A" + ftoa(r) + "," + ftoa(r) + " 0 1 " + strconv.Itoa(sweep) + " "
	top := ftoa(cx) + "," + ftoa(cy-r)
	return "M" + top + arc + ftoa(cx) + "," + ftoa(cy+r) + arc + top + " Z"
}

var pieChartStyle = registry.RegisterStyle("ui-pie-chart", pieChartCSS)

func pieChartCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-pie-chart"] {
  display: inline-block;
  vertical-align: middle;
}
[data-cui-comp="ui-pie-chart"] .fui-pie-chart__slice {
  stroke: var(--color-background, #FFFFFF);
  stroke-width: 1;
}
.fui-pie-chart__slice--primary { fill: var(--color-primary, #18181B); }
.fui-pie-chart__slice--info    { fill: var(--color-info, #1D4ED8); }
.fui-pie-chart__slice--success { fill: var(--color-success, #166534); }
.fui-pie-chart__slice--warning { fill: var(--color-warning, #854D0E); }
.fui-pie-chart__slice--danger  { fill: var(--color-danger, #B91C1C); }

[data-cui-comp="ui-pie-chart"] .fui-pie-chart__center-label {
  font-size: var(--text-xl, 1.25rem);
  font-weight: var(--font-weight-bold);
  fill: var(--color-text, #09090B);
}
[data-cui-comp="ui-pie-chart"] .fui-pie-chart__center-sub {
  font-size: var(--text-xs, 0.75rem);
  fill: var(--color-text-muted, #52525B);
}`
}
