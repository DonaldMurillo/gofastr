package ui

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/nicenum"
)

// ScatterPoint is one point.
type ScatterPoint struct {
	X, Y float64
	// Label names the point in its <title>. Optional.
	Label string
}

// ScatterSeries is one group of points, drawn in one color.
type ScatterSeries struct {
	// Name is the legend label and each point's title prefix. Required.
	Name   string
	Points []ScatterPoint
	// Color takes the forms BarChartBar.Color takes; anything else is the
	// palette's pick.
	Color string
}

// ScatterChartConfig configures a ScatterChart.
type ScatterChartConfig struct {
	// Series are the point groups; a point with a NaN or Inf coordinate
	// is skipped.
	Series []ScatterSeries
	// XLabel and YLabel title the axes. Optional.
	XLabel, YLabel string
	// Width and Height in CSS pixels. Default 360×220.
	Width, Height int
	// ShowLegend renders the series names under the plot.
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

const (
	scatterLeft       = 36.0
	scatterRight      = 8.0
	scatterTop        = 8.0
	scatterBottom     = 20.0
	scatterTitle      = 16.0
	scatterLegend     = 22.0
	scatterLegendLine = 16.0
	scatterCharW      = 7.0
)

type scatterLayout struct {
	w, h                       int
	xTicks, yTicks             []float64
	xStep                      float64
	yText                      []string
	plotL, plotR, plotT, plotB float64
	xLo, xHi, yLo, yHi         float64
	slots                      []chartLegendSlot
	lines                      int
}

func (l scatterLayout) px(x float64) float64 {
	return l.plotL + (x/2-l.xLo/2)/(l.xHi/2-l.xLo/2)*(l.plotR-l.plotL)
}

func (l scatterLayout) py(y float64) float64 {
	return l.plotB - (y/2-l.yLo/2)/(l.yHi/2-l.yLo/2)*(l.plotB-l.plotT)
}

// ScatterChart renders points on two numeric axes, both always drawn.
func ScatterChart(cfg ScatterChartConfig) render.HTML {
	xs, ys := scatterData(cfg.Series)
	if len(xs) == 0 {
		return chartEmpty(cfg.Ctx, cfg.ID, cfg.LabelledBy, cfg.Class, "", cfg.ExtraAttrs)
	}
	lay := computeScatterLayout(cfg, xs, ys)

	var sb strings.Builder
	chartRoot{
		w: lay.w, h: lay.h, class: cls("fui-scatter-chart", cfg.Class),
		id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-scatter-chart",
		extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...),
	}.write(&sb)
	writeScatterAxes(&sb, cfg, lay)
	tones := writeScatterPoints(&sb, cfg, lay)
	if cfg.ShowLegend {
		writeScatterLegend(&sb, cfg, lay, tones)
	}
	sb.WriteString(`</svg>`)
	return scatterChartStyle.WrapHTML(render.HTML(sb.String()))
}

func scatterData(series []ScatterSeries) (xs, ys []float64) {
	for _, s := range series {
		if s.Name == "" {
			panic("ui: ScatterChart Series.Name required")
		}
		for _, p := range s.Points {
			if finite(p.X) && finite(p.Y) {
				xs, ys = append(xs, p.X), append(ys, p.Y)
			}
		}
	}
	return xs, ys
}

func computeScatterLayout(cfg ScatterChartConfig, xs, ys []float64) scatterLayout {
	w, h := defaultSize(cfg.Width, 360), defaultSize(cfg.Height, 220)
	xTicks, xStep := axisTicks(xs)
	yTicks, yStep := axisTicks(ys)
	yText := make([]string, len(yTicks))
	widest := 0
	for i, t := range yTicks {
		yText[i] = tickText(cfg.Ctx, t, yStep)
		widest = max(widest, utf8.RuneCountInString(yText[i]))
	}
	left, bottom := max(scatterLeft, float64(widest)*scatterCharW+10), scatterBottom
	if cfg.YLabel != "" {
		left += scatterTitle
	}
	if cfg.XLabel != "" {
		bottom += scatterTitle
	}
	var slots []chartLegendSlot
	lines := 0
	if cfg.ShowLegend {
		names := make([]string, len(cfg.Series))
		for i, s := range cfg.Series {
			names[i] = s.Name
		}
		slots, lines = wrapLegendSlots(names, left, float64(w)-scatterRight, scatterCharW, 12, 12)
		bottom += scatterLegend + float64(lines-1)*scatterLegendLine
	}
	plotL, plotR := left, max(float64(w)-scatterRight, left+8)
	plotT, plotB := scatterTop, max(float64(h)-bottom, scatterTop+8)
	return scatterLayout{
		w: w, h: h, xTicks: xTicks, yTicks: yTicks, xStep: xStep, yText: yText,
		plotL: plotL, plotR: plotR, plotT: plotT, plotB: plotB,
		xLo: xTicks[0], xHi: xTicks[len(xTicks)-1], yLo: yTicks[0], yHi: yTicks[len(yTicks)-1],
		slots: slots, lines: lines,
	}
}

func writeScatterAxes(sb *strings.Builder, cfg ScatterChartConfig, lay scatterLayout) {
	for i, t := range lay.yTicks {
		y := lay.py(t)
		writeChartLine(sb, lay.plotL, y, lay.plotR, y, "fui-scatter-chart__grid")
		writeChartText(sb, lay.plotL-5, y+3, "end", "fui-scatter-chart__tick", lay.yText[i])
	}
	for i, t := range lay.xTicks {
		x := lay.px(t)
		writeChartLine(sb, x, lay.plotT, x, lay.plotB, "fui-scatter-chart__grid")
		anchor := "middle"
		if i == len(lay.xTicks)-1 {
			anchor = "end"
		}
		writeChartText(sb, x, lay.plotB+14, anchor, "fui-scatter-chart__tick", tickText(cfg.Ctx, t, lay.xStep))
	}
	writeChartLine(sb, lay.plotL, lay.plotB, lay.plotR, lay.plotB, "fui-scatter-chart__axis")
	writeChartLine(sb, lay.plotL, lay.plotT, lay.plotL, lay.plotB, "fui-scatter-chart__axis")
	if cfg.XLabel != "" {
		writeChartText(sb, (lay.plotL+lay.plotR)/2, lay.plotB+30, "middle", "fui-scatter-chart__title", cfg.XLabel)
	}
	if cfg.YLabel != "" {
		mid := ftoa((lay.plotT + lay.plotB) / 2)
		sb.WriteString(`<text x="12" y="` + mid + `" transform="rotate(-90 12 ` + mid + `)" class="fui-scatter-chart__title" data-cui-internal="" text-anchor="middle">` + render.Escape(cfg.YLabel) + `</text>`)
	}
}

func writeScatterPoints(sb *strings.Builder, cfg ScatterChartConfig, lay scatterLayout) []chartTone {
	tones := make([]chartTone, len(cfg.Series))
	for i, s := range cfg.Series {
		tones[i] = seriesTone(s.Color, i)
		writeScatterSeries(sb, cfg.Ctx, lay, s, tones[i])
	}
	return tones
}

func writeScatterSeries(sb *strings.Builder, ctx context.Context, lay scatterLayout, s ScatterSeries, tone chartTone) {
	for _, p := range s.Points {
		if !finite(p.X) || !finite(p.Y) {
			continue
		}
		msg := i18nui.ScatterPoint
		if p.Label == "" {
			msg = i18nui.ScatterPointBare
		}
		title := msg.Text(ctx, map[string]any{
			"series": s.Name, "label": p.Label,
			"x": exactText(ctx, p.X), "y": exactText(ctx, p.Y),
		})
		writeChartCircle(sb, lay.px(p.X), lay.py(p.Y), 4, "fui-scatter-chart__point", tone, title)
	}
}

func writeScatterLegend(sb *strings.Builder, cfg ScatterChartConfig, lay scatterLayout, tones []chartTone) {
	for i, s := range cfg.Series {
		x := lay.slots[i].x
		y := float64(lay.h) - 8 - float64(lay.lines-1-lay.slots[i].line)*scatterLegendLine
		writeChartCircle(sb, x+4, y-4, 4, "fui-scatter-chart__point", tones[i], "")
		writeChartText(sb, x+12, y, "start", "fui-scatter-chart__legend", s.Name)
	}
}

// axisTicks rounds the values' range out to about four clean steps and
// returns the ticks and the step, or the data's two ends and step 0 when
// no clean step fits in a float64.
func axisTicks(vs []float64) ([]float64, float64) {
	lo, hi := slices.Min(vs), slices.Max(vs)
	span := hi - lo
	if span == 0 {
		span = math.Abs(hi)
		if span == 0 {
			span = 1
		}
	}
	step := nicenum.Step(span / 4)
	kLo, kHi := math.Floor(lo/step), math.Ceil(hi/step)
	if kHi == kLo {
		kLo, kHi = kLo-1, kHi+1
	}
	const exact = 1 << 52
	if math.Abs(kLo) > exact || math.Abs(kHi) > exact || !finite(kLo*step) || !finite(kHi*step) {
		return []float64{lo, hi}, 0
	}
	n := int(kHi - kLo)
	ticks := make([]float64, 0, n+1)
	for i := 0; i <= n; i++ {
		ticks = append(ticks, (kLo+float64(i))*step)
	}
	return ticks, step
}

// tickText writes a tick with the decimals its step needs.
func tickText(ctx context.Context, t, step float64) string {
	if step == 0 {
		return exactText(ctx, t)
	}
	if math.Abs(t) >= 1e9 || step < 1e-9 {
		return strconv.FormatFloat(t, 'g', decExp(t)-decExp(step)+2, 64)
	}
	d := 0
	if s := strconv.FormatFloat(step, 'f', -1, 64); strings.Contains(s, ".") {
		d = len(s) - strings.IndexByte(s, '.') - 1
	}
	p := math.Pow(10, float64(d))
	return i18n.Number(ctx, math.Round(t*p)/p, i18n.MaxFraction(d))
}

// decExp is v's power of ten: 2 for 250, -12 for 2.5e-12.
func decExp(v float64) int {
	s := strconv.FormatFloat(v, 'e', -1, 64)
	e, _ := strconv.Atoi(s[strings.IndexByte(s, 'e')+1:])
	return e
}

// exactText is v's shortest exact form in the reader's locale, or Go's
// exponent form past plain decimals.
func exactText(ctx context.Context, v float64) string {
	if a := math.Abs(v); a >= 1e15 || (a != 0 && a < 1e-6) {
		return strconv.FormatFloat(v+0, 'g', -1, 64)
	}
	s, _ := i18n.Decimal(ctx, strconv.FormatFloat(v+0, 'f', -1, 64), i18n.MaxFraction(20))
	return s
}

var scatterChartStyle = registerStaticStyle("ui-scatter-chart", `[data-cui-comp="ui-scatter-chart"] { display: block; max-inline-size: 100%; }
[data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__grid { stroke: var(--color-border, #E4E4E7); stroke-width: 1; opacity: var(--opacity-muted, 0.6); }
[data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__axis { stroke: var(--color-border, #E4E4E7); stroke-width: 1; }
[data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__tick, [data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__legend { font-size: var(--text-xs, 0.75rem); font-variant-numeric: tabular-nums; fill: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__title { font-size: var(--text-xs, 0.75rem); font-weight: var(--font-weight-medium); fill: var(--color-text, #09090B); }
[data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__point { stroke: var(--color-surface, #FFFFFF); stroke-width: 1; }
`+cssChartPalette(`[data-cui-comp="ui-scatter-chart"] .fui-scatter-chart__point--%s`, "fill"))
