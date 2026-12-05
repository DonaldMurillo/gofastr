package ui

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// LineSeries is one series.
type LineSeries struct {
	// Name is the legend label. Required.
	Name   string
	Values []float64
	// Color is a palette token, a registered status variant or a CSS color; anything else cycles the palette.
	Color string
	// Area fills under the line.
	Area bool
}

// LineChartConfig configures a LineChart.
type LineChartConfig struct {
	// Series are the lines, each with at least two finite Values; value
	// i sits at the same x in every series.
	Series []LineSeries
	// Labels are optional x-axis labels, label i over point i.
	Labels []string
	// Width and Height in CSS pixels. Default 360×200.
	Width      int
	Height     int
	ShowLegend bool
	// LabelledBy names the chart; without it the chart is aria-hidden.
	LabelledBy string
	ID         string
	Class      string
	// ExtraAttrs go on the root <svg>, less the keys the chart derives.
	ExtraAttrs html.Attrs
	// Ctx sets the locale of numbers and words; nil is English.
	Ctx context.Context
}

// LineChart renders a multi-series line chart.
func LineChart(cfg LineChartConfig) render.HTML {
	if msg, empty := lineChartGap(cfg); empty {
		return chartEmpty(cfg.Ctx, cfg.ID, cfg.LabelledBy, cfg.Class, msg, cfg.ExtraAttrs)
	}
	w := cfg.Width
	if w == 0 {
		w = 360
	}
	h := cfg.Height
	if h == 0 {
		h = 200
	}
	bottomGutter := 0
	if len(cfg.Labels) > 0 {
		bottomGutter = 16
	}
	var legendSlots []lineLegendSlot
	legendGutter := 0
	if cfg.ShowLegend {
		legendSlots, legendGutter = lineLegendLayout(cfg.Series, w)
	}
	h = max(h, bottomGutter+legendGutter+8)
	plot := linePlot{w: float64(w), h: float64(h - bottomGutter - legendGutter)}
	plot.lo, plot.hi, plot.longest = lineSeriesBounds(cfg.Series)

	cls := "fui-line-chart"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	var sb strings.Builder
	chartRoot{w: w, h: h, class: cls, id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-line-chart", extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...)}.write(&sb)
	plot.writeGrid(&sb)
	for i, s := range cfg.Series {
		plot.writeSeries(&sb, s, seriesTone(s.Color, i))
	}
	plot.writeLabels(&sb, cfg.Labels)
	if cfg.ShowLegend {
		writeLineLegend(&sb, cfg.Series, legendSlots, plot.h+float64(bottomGutter)+14)
	}
	sb.WriteString(`</svg>`)
	return lineChartStyle.WrapHTML(render.HTML(sb.String()))
}

// lineChartGap reports whether cfg has nothing to draw and the message
// the placeholder shows; it panics on a series without a name.
func lineChartGap(cfg LineChartConfig) (msg string, empty bool) {
	if len(cfg.Series) == 0 {
		return "", true
	}
	for _, s := range cfg.Series {
		if s.Name == "" {
			panic("ui: LineChart Series.Name required")
		}
		if _, _, n := finiteRange(s.Values); n < 2 {
			return i18nui.ChartNotEnoughData.Text(cfg.Ctx), true
		}
	}
	return "", false
}

type lineLegendSlot struct {
	x    float64
	line int
}

// lineLegendLayout places each series' legend entry, wrapping to a new
// line when an entry would overflow w, and returns the legend's height.
func lineLegendLayout(series []LineSeries, w int) ([]lineLegendSlot, int) {
	slots := make([]lineLegendSlot, len(series))
	x, line := 0.0, 0
	for index, s := range series {
		width := 12 + float64(utf8.RuneCountInString(s.Name))*7
		if x > 0 && x+width > float64(w) {
			x, line = 0, line+1
		}
		slots[index] = lineLegendSlot{x: x, line: line}
		x += width + 12
	}
	return slots, (line + 1) * 22
}

// lineSeriesBounds returns the finite range across every series and the
// length of the longest one.
func lineSeriesBounds(series []LineSeries) (lo, hi float64, longest int) {
	for i, s := range series {
		slo, shi, _ := finiteRange(s.Values)
		if i == 0 || slo < lo {
			lo = slo
		}
		if i == 0 || shi > hi {
			hi = shi
		}
		longest = max(longest, len(s.Values))
	}
	return lo, hi, longest
}

const linePad = 4.0

// linePlot is the line chart's drawing area: w by h, values lo to hi,
// longest points across.
type linePlot struct {
	w, h, lo, hi float64
	longest      int
}

func (p linePlot) inner() float64 { return p.h - 2*linePad }

func (p linePlot) writeGrid(sb *strings.Builder) {
	for _, gy := range []float64{linePad, linePad + p.inner()/2, p.h - linePad} {
		sb.WriteString(`<line x1="0" y1="`)
		sb.WriteString(ftoa(gy))
		sb.WriteString(`" x2="`)
		sb.WriteString(ftoa(p.w))
		sb.WriteString(`" y2="`)
		sb.WriteString(ftoa(gy))
		sb.WriteString(`" class="fui-line-chart__grid" data-cui-internal=""/>`)
	}
}

func (p linePlot) writeSeries(sb *strings.Builder, s LineSeries, tone chartTone) {
	pts, firstX, lastX := chartPoints(s.Values, p.longest-1, p.w, linePad, p.inner(), p.lo, p.hi)
	var pathD strings.Builder
	pathD.WriteString("M" + pts[0])
	for j := 1; j < len(pts); j++ {
		pathD.WriteString(" L" + pts[j])
	}

	if s.Area {
		areaD := pathD.String() + " L" + ftoa(lastX) + "," + ftoa(p.h) +
			" L" + ftoa(firstX) + "," + ftoa(p.h) + " Z"
		sb.WriteString(`<path d="`)
		sb.WriteString(areaD)
		sb.WriteString(`" class="`)
		sb.WriteString(tone.class("fui-line-chart__area"))
		sb.WriteString(`" data-cui-internal=""`)
		tone.writePaint(sb, "fill")
		sb.WriteString(`/>`)
	}

	sb.WriteString(`<path d="`)
	sb.WriteString(pathD.String())
	sb.WriteString(`" class="`)
	sb.WriteString(tone.class("fui-line-chart__line"))
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, "stroke")
	sb.WriteString(`><title>`)
	sb.WriteString(render.Escape(s.Name))
	sb.WriteString(`</title></path>`)
}

// writeLabels writes label i under point i, dropping labels past the
// longest series.
func (p linePlot) writeLabels(sb *strings.Builder, labels []string) {
	ny := p.h + 12
	for i, lbl := range labels {
		if i >= p.longest {
			break
		}
		x := float64(i) * p.w / float64(p.longest-1)
		anchor := "middle"
		switch i {
		case 0:
			anchor = "start"
		case p.longest - 1:
			anchor = "end"
		}
		writeChartText(sb, x, ny, anchor, "fui-line-chart__label", lbl)
	}
}

// writeLineLegend writes a swatch and name per series at its slot, with
// the first legend line's baseline at top.
func writeLineLegend(sb *strings.Builder, series []LineSeries, slots []lineLegendSlot, top float64) {
	for i, s := range series {
		x := slots[i].x
		legY := top + float64(slots[i].line)*22
		tone := seriesTone(s.Color, i)
		sb.WriteString(`<circle cx="`)
		sb.WriteString(ftoa(x + 4))
		sb.WriteString(`" cy="`)
		sb.WriteString(ftoa(legY))
		sb.WriteString(`" r="4" class="`)
		sb.WriteString(tone.class("fui-line-chart__legend-swatch"))
		sb.WriteString(`" data-cui-internal=""`)
		tone.writePaint(sb, "fill")
		sb.WriteString(`/>`)
		writeChartText(sb, x+12, legY+4, "start", "fui-line-chart__legend", s.Name)
	}
}

var lineChartStyle = registry.RegisterStyle("ui-line-chart", lineChartCSS)

func lineChartCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-line-chart"] {
  display: block;
  max-inline-size: 100%;
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__line {
  fill: none;
  stroke-width: 2;
  stroke-linejoin: round;
  stroke-linecap: round;
}
.fui-line-chart__line--primary { stroke: var(--color-primary, #18181B); }
.fui-line-chart__line--info    { stroke: var(--color-info, #1D4ED8); }
.fui-line-chart__line--success { stroke: var(--color-success, #166534); }
.fui-line-chart__line--warning { stroke: var(--color-warning, #854D0E); }
.fui-line-chart__line--danger  { stroke: var(--color-danger, #B91C1C); }

[data-cui-comp="ui-line-chart"] .fui-line-chart__grid {
  stroke: var(--color-border, #E4E4E7);
  stroke-width: 1;
  opacity: var(--opacity-muted, 0.6);
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__area { opacity: var(--opacity-faint, 0.2); stroke: none; }
.fui-line-chart__area--primary { fill: var(--color-primary, #18181B); }
.fui-line-chart__area--info    { fill: var(--color-info, #1D4ED8); }
.fui-line-chart__area--success { fill: var(--color-success, #166534); }
.fui-line-chart__area--warning { fill: var(--color-warning, #854D0E); }
.fui-line-chart__area--danger  { fill: var(--color-danger, #B91C1C); }

[data-cui-comp="ui-line-chart"] .fui-line-chart__label {
  font-size: var(--text-xs, 0.75rem);
  fill: var(--color-text-muted, #52525B);
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__legend {
  font-size: var(--text-xs, 0.75rem);
  fill: var(--color-text, #09090B);
  font-weight: var(--font-weight-medium);
}
.fui-line-chart__legend-swatch--primary { fill: var(--color-primary, #18181B); }
.fui-line-chart__legend-swatch--info    { fill: var(--color-info, #1D4ED8); }
.fui-line-chart__legend-swatch--success { fill: var(--color-success, #166534); }
.fui-line-chart__legend-swatch--warning { fill: var(--color-warning, #854D0E); }
.fui-line-chart__legend-swatch--danger  { fill: var(--color-danger, #B91C1C); }`
}
