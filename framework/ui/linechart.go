package ui

import (
	"context"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// ChartMarker marks one x-index on a LineChart with a vertical dashed line and
// optional short label (e.g., a deployment or release boundary).
type ChartMarker struct {
	Index int
	Label string
	Color string
}

// ChartReference draws a horizontal dashed threshold line on a LineChart
// (e.g., a slow-request threshold or SLO target).
type ChartReference struct {
	Value float64
	Label string
	Color string
}

// LineSeries is one series.
type LineSeries struct {
	// Name is the legend label. Required.
	Name   string
	Values []float64
	// Color is a palette token, a registered status variant or a CSS color; anything else cycles the palette.
	Color string
	// Area fills under the line.
	Area bool
	// Dashed strokes the line as a dashed comparison curve (e.g., prior period).
	Dashed bool
}

// LineChartConfig configures a LineChart.
type LineChartConfig struct {
	// Series are the lines, each with at least two finite Values; value
	// i sits at the same x in every series.
	Series []LineSeries
	// Labels are optional x-axis labels, label i over point i.
	Labels []string
	// Width and Height in CSS pixels. Default 360×200.
	Width  int
	Height int
	// FullWidth stretches the SVG cleanly to its container width while
	// preserving aspect ratio.
	FullWidth bool
	// ShowAxis draws Y-axis tick labels down a left gutter.
	ShowAxis bool
	// FormatY formats Y-axis tick values when ShowAxis is set; defaults to chartNumber.
	FormatY func(float64) string
	// Max fixes the top of the Y-axis scale (e.g. 100 for percentages); zero
	// derives bounds from the data.
	Max float64
	// Markers draw vertical dashed lines at specific point indices (e.g., deploys).
	Markers []ChartMarker
	// Reference draws an optional horizontal dashed threshold line.
	Reference  *ChartReference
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
	formatY := cfg.FormatY
	if formatY == nil {
		formatY = func(v float64) string { return chartNumber(cfg.Ctx, v) }
	}
	lay := computeLineChartLayout(cfg, formatY)

	var sb strings.Builder
	chartRoot{w: lay.w, h: lay.h, class: lineChartClass(cfg), id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-line-chart", extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...)}.write(&sb)
	lay.plot.writeGrid(&sb)
	if cfg.ShowAxis {
		lay.plot.writeAxis(&sb, formatY)
	}
	if cfg.Reference != nil && finite(cfg.Reference.Value) {
		lay.plot.writeReference(&sb, *cfg.Reference)
	}
	for i, s := range cfg.Series {
		lay.plot.writeSeries(&sb, s, seriesTone(s.Color, i))
	}
	lay.plot.writeMarkers(&sb, cfg.Markers)
	lay.plot.writeLabels(&sb, cfg.Labels)
	if cfg.ShowLegend {
		writeLineLegend(&sb, cfg.Series, lay.legendSlots, lay.plot.h+float64(lay.bottomGutter)+14)
	}
	sb.WriteString(`</svg>`)
	return lineChartStyle.WrapHTML(render.HTML(sb.String()))
}

type lineChartLayout struct {
	w, h         int
	bottomGutter int
	legendSlots  []lineLegendSlot
	plot         linePlot
}

func computeLineChartLayout(cfg LineChartConfig, formatY func(float64) string) lineChartLayout {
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
	lo, hi, longest := lineChartBounds(cfg)
	leftGutter := lineChartLeftGutter(cfg.ShowAxis, lo, hi, formatY)
	topPad := linePad
	if cfg.ShowAxis || len(cfg.Markers) > 0 {
		topPad = 14
	}
	h = max(h, bottomGutter+legendGutter+int(topPad+linePad)+1)
	w = max(w, int(math.Ceil(leftGutter))+16)
	return lineChartLayout{
		w:            w,
		h:            h,
		bottomGutter: bottomGutter,
		legendSlots:  legendSlots,
		plot: linePlot{
			x0:      leftGutter,
			topPad:  topPad,
			w:       max(float64(w)-leftGutter, 16),
			h:       float64(h - bottomGutter - legendGutter),
			lo:      lo,
			hi:      hi,
			longest: longest,
		},
	}
}

func lineChartBounds(cfg LineChartConfig) (lo, hi float64, longest int) {
	lo, hi, longest = lineSeriesBounds(cfg.Series)
	hasMax := finite(cfg.Max) && cfg.Max > 0
	if !cfg.ShowAxis && !hasMax {
		return lo, hi, longest
	}
	if lo > 0 {
		lo = 0
	}
	if hasMax {
		hi = math.Max(cfg.Max, hi)
	} else if hi > 0 {
		if padded := niceCeil(hi / 0.9); finite(padded) {
			hi = padded
		}
	}
	if cfg.Reference != nil && finite(cfg.Reference.Value) && cfg.Reference.Value > hi {
		if padded := niceCeil(cfg.Reference.Value * 1.1); finite(padded) {
			hi = padded
		} else {
			hi = cfg.Reference.Value
		}
	}
	return lo, hi, longest
}

func lineChartLeftGutter(showAxis bool, lo, hi float64, formatY func(float64) string) float64 {
	if !showAxis {
		return 0
	}
	leftGutter := 32.0
	for _, tv := range []float64{lo, lo/2 + hi/2, hi} {
		need := float64(utf8.RuneCountInString(formatY(tv)))*7 + 10
		leftGutter = math.Max(leftGutter, math.Ceil(need))
	}
	return leftGutter
}

func lineChartClass(cfg LineChartConfig) string {
	cls := "fui-line-chart"
	if cfg.FullWidth {
		cls += " fui-line-chart--full"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	return cls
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
	x0, topPad, w, h, lo, hi float64
	longest                  int
}

func (p linePlot) inner() float64 { return p.h - p.topPad - linePad }

func (p linePlot) yFor(v float64) float64 {
	if p.hi <= p.lo {
		return p.h - linePad
	}
	return p.topPad + (1-chartFrac(v, p.lo, p.hi))*p.inner()
}

func (p linePlot) writeGrid(sb *strings.Builder) {
	for _, gy := range []float64{p.topPad, p.topPad + p.inner()/2, p.h - linePad} {
		sb.WriteString(`<line x1="`)
		sb.WriteString(ftoa(p.x0))
		sb.WriteString(`" y1="`)
		sb.WriteString(ftoa(gy))
		sb.WriteString(`" x2="`)
		sb.WriteString(ftoa(p.x0 + p.w))
		sb.WriteString(`" y2="`)
		sb.WriteString(ftoa(gy))
		sb.WriteString(`" class="fui-line-chart__grid" data-cui-internal=""/>`)
	}
}

func (p linePlot) writeAxis(sb *strings.Builder, format func(float64) string) {
	ticks := []struct {
		v float64
		y float64
	}{
		{p.lo, p.h - linePad},
		{p.lo/2 + p.hi/2, p.topPad + p.inner()/2},
		{p.hi, p.topPad},
	}
	for _, tk := range ticks {
		writeChartText(sb, p.x0-5, tk.y+3, "end", "fui-line-chart__axis-label", format(tk.v))
	}
}

func (p linePlot) writeReference(sb *strings.Builder, ref ChartReference) {
	if ref.Value < p.lo || ref.Value > p.hi {
		return
	}
	ry := p.yFor(ref.Value)
	tone := seriesTone(ref.Color, 3)
	sb.WriteString(`<line x1="`)
	sb.WriteString(ftoa(p.x0))
	sb.WriteString(`" y1="`)
	sb.WriteString(ftoa(ry))
	sb.WriteString(`" x2="`)
	sb.WriteString(ftoa(p.x0 + p.w))
	sb.WriteString(`" y2="`)
	sb.WriteString(ftoa(ry))
	sb.WriteString(`" class="`)
	sb.WriteString(tone.class("fui-line-chart__ref"))
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, "stroke")
	sb.WriteString(`/>`)
	if ref.Label != "" {
		writeChartText(sb, p.x0+p.w-2, max(ry-4, 10), "end", "fui-line-chart__ref-label", ref.Label)
	}
}

func (p linePlot) writeMarkers(sb *strings.Builder, markers []ChartMarker) {
	if len(markers) == 0 || p.longest < 2 {
		return
	}
	// Draw lines for every valid marker, but suppress overlapping labels
	// prioritizing the latest (rightmost) release marker.
	labeled := make([]bool, len(markers))
	lastX := math.Inf(1)
	for i := len(markers) - 1; i >= 0; i-- {
		m := markers[i]
		if m.Index < 0 || m.Index >= p.longest || m.Label == "" {
			continue
		}
		mx := p.x0 + float64(m.Index)*p.w/float64(p.longest-1)
		if math.Abs(lastX-mx) >= 64 {
			labeled[i] = true
			lastX = mx
		}
	}
	for i, m := range markers {
		if !labeled[i] {
			m.Label = ""
		}
		p.writeMarker(sb, m)
	}
}

func (p linePlot) writeMarker(sb *strings.Builder, m ChartMarker) {
	if m.Index < 0 || p.longest < 2 || m.Index >= p.longest {
		return
	}
	mx := p.x0 + float64(m.Index)*p.w/float64(p.longest-1)
	tone := seriesTone(m.Color, 3)
	sb.WriteString(`<line x1="`)
	sb.WriteString(ftoa(mx))
	sb.WriteString(`" y1="`)
	sb.WriteString(ftoa(p.topPad))
	sb.WriteString(`" x2="`)
	sb.WriteString(ftoa(mx))
	sb.WriteString(`" y2="`)
	sb.WriteString(ftoa(p.h - linePad))
	sb.WriteString(`" class="`)
	sb.WriteString(tone.class("fui-line-chart__marker"))
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, "stroke")
	sb.WriteString(`/>`)
	if m.Label != "" {
		anchor := "start"
		lx := mx + 4
		if mx > p.x0+p.w*0.75 {
			anchor = "end"
			lx = mx - 4
		}
		writeChartText(sb, lx, p.topPad-3, anchor, "fui-line-chart__marker-label", m.Label)
	}
}

func (p linePlot) writeSeries(sb *strings.Builder, s LineSeries, tone chartTone) {
	pts, firstX, lastX := chartPoints(s.Values, p.longest-1, p.w, p.topPad, p.inner(), p.lo, p.hi)
	if p.x0 > 0 {
		firstX += p.x0
		lastX += p.x0
		for i, pt := range pts {
			xs, ys, ok := strings.Cut(pt, ",")
			if ok {
				if xv, err := parseFtoa(xs); err == nil {
					pts[i] = ftoa(xv+p.x0) + "," + ys
				}
			}
		}
	}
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

	lineCls := tone.class("fui-line-chart__line")
	if s.Dashed {
		lineCls += " fui-line-chart__line--dashed"
	}
	sb.WriteString(`<path d="`)
	sb.WriteString(pathD.String())
	sb.WriteString(`" class="`)
	sb.WriteString(lineCls)
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, "stroke")
	sb.WriteString(`><title>`)
	sb.WriteString(render.Escape(s.Name))
	sb.WriteString(`</title></path>`)
}

func parseFtoa(s string) (float64, error) {
	var v float64
	neg := false
	i := 0
	if len(s) > 0 && s[0] == '-' {
		neg = true
		i = 1
	}
	dot := false
	frac := 0.1
	for ; i < len(s); i++ {
		c := s[i]
		if c == '.' && !dot {
			dot = true
			continue
		}
		if c < '0' || c > '9' {
			return 0, context.Canceled
		}
		if !dot {
			v = v*10 + float64(c-'0')
		} else {
			v += float64(c-'0') * frac
			frac *= 0.1
		}
	}
	if neg {
		v = -v
	}
	return v, nil
}

// writeLabels writes label i under point i, dropping labels past the
// longest series.
func (p linePlot) writeLabels(sb *strings.Builder, labels []string) {
	ny := p.h + 12
	for i, lbl := range labels {
		if i >= p.longest {
			break
		}
		x := p.x0 + float64(i)*p.w/float64(p.longest-1)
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
		if s.Dashed {
			sb.WriteString(`<line x1="`)
			sb.WriteString(ftoa(x))
			sb.WriteString(`" y1="`)
			sb.WriteString(ftoa(legY))
			sb.WriteString(`" x2="`)
			sb.WriteString(ftoa(x + 8))
			sb.WriteString(`" y2="`)
			sb.WriteString(ftoa(legY))
			sb.WriteString(`" class="`)
			sb.WriteString(tone.class("fui-line-chart__line"))
			sb.WriteString(` fui-line-chart__line--dashed" data-cui-internal=""`)
			tone.writePaint(sb, "stroke")
			sb.WriteString(`/>`)
		} else {
			sb.WriteString(`<circle cx="`)
			sb.WriteString(ftoa(x + 4))
			sb.WriteString(`" cy="`)
			sb.WriteString(ftoa(legY))
			sb.WriteString(`" r="4" class="`)
			sb.WriteString(tone.class("fui-line-chart__legend-swatch"))
			sb.WriteString(`" data-cui-internal=""`)
			tone.writePaint(sb, "fill")
			sb.WriteString(`/>`)
		}
		writeChartText(sb, x+12, legY+4, "start", "fui-line-chart__legend", s.Name)
	}
}

var lineChartStyle = registry.RegisterStyle("ui-line-chart", lineChartCSS)

func lineChartCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-line-chart"] {
  display: block;
  max-inline-size: 100%;
  block-size: auto;
}
:where([data-cui-comp="ui-line-chart"].fui-line-chart--full) {
  inline-size: 100%;
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__line {
  fill: none;
  stroke-width: 2;
  stroke-linejoin: round;
  stroke-linecap: round;
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__line--dashed {
  stroke-dasharray: 4 3;
  stroke-width: 1.5;
  opacity: var(--opacity-muted, 0.6);
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__ref,
[data-cui-comp="ui-line-chart"] .fui-line-chart__marker {
  stroke-width: 1.25;
  stroke-dasharray: 3 3;
}
.fui-line-chart__ref--primary, .fui-line-chart__marker--primary { stroke: var(--color-primary, #18181B); }
.fui-line-chart__ref--info, .fui-line-chart__marker--info       { stroke: var(--color-info, #1D4ED8); }
.fui-line-chart__ref--success, .fui-line-chart__marker--success { stroke: var(--color-success, #166534); }
.fui-line-chart__ref--warning, .fui-line-chart__marker--warning { stroke: var(--color-warning, #854D0E); }
.fui-line-chart__ref--danger, .fui-line-chart__marker--danger   { stroke: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-line-chart"] .fui-line-chart__ref-label,
[data-cui-comp="ui-line-chart"] .fui-line-chart__marker-label,
[data-cui-comp="ui-line-chart"] .fui-line-chart__axis-label {
  font-size: var(--text-xs, 0.75rem);
  fill: var(--color-text-subtle, #71717A);
  font-variant-numeric: tabular-nums;
}
[data-cui-comp="ui-line-chart"] .fui-line-chart__ref-label {
  paint-order: stroke;
  stroke: var(--color-surface, #fff);
  stroke-width: 3px;
  stroke-linejoin: round;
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
