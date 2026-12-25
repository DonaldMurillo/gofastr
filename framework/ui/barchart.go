package ui

import (
	"context"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/nicenum"
)

// BarChartBar is one bar.
type BarChartBar struct {
	// Label is the category label and the bar's <title>.
	Label string
	// Value is the bar's height, at least 0.
	Value float64
	// Color is a palette token, a registered status variant, or a CSS
	// color as hex, rgb(), hsl(), oklch(), color() or var(--…); anything
	// else is the theme primary.
	Color string
}

// BarChartConfig configures a BarChart.
type BarChartConfig struct {
	Bars []BarChartBar
	// Width and Height in CSS pixels. Default 320×200.
	Width  int
	Height int
	// ShowAxis draws gridlines and value labels down a left gutter.
	ShowAxis bool
	// ShowLabels draws the category labels, wrapped onto two lines.
	ShowLabels bool
	// Max fixes the top of the scale (100 for a percentage); zero rounds
	// up from the data, and a taller bar grows it.
	Max float64
	// HideValues drops the value label above each bar.
	HideValues bool
	// FitHeight sizes the SVG so the tallest bar is 96px, unless Height is set.
	FitHeight bool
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
	axisLabelHalf  = 10.0
	axisPhoneScale = 16.0 / 12.0
)

type barLayout struct {
	w, h                                int
	axisGutter, plotH, baseY            float64
	barW, drawW, slotW, lineH, labelGap float64
	wrapped                             [][]string
}

// BarChart renders a categorical bar chart.
func BarChart(cfg BarChartConfig) render.HTML {
	if len(cfg.Bars) == 0 {
		return chartEmpty(cfg.Ctx, cfg.ID, cfg.LabelledBy, cfg.Class, "", cfg.ExtraAttrs)
	}
	dataMax, valueMax := barChartMax(cfg)
	lay := computeBarLayout(cfg, dataMax, valueMax)

	var sb strings.Builder
	chartRoot{
		w: lay.w, h: lay.h, class: cls("fui-bar-chart", cfg.Class),
		id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-bar-chart",
		extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...),
	}.write(&sb)
	if cfg.ShowAxis {
		writeBarAxis(&sb, cfg, lay, valueMax)
	}
	writeChartLine(&sb, lay.axisGutter, lay.baseY, float64(lay.w), lay.baseY, "fui-bar-chart__baseline")
	for i, b := range cfg.Bars {
		writeBarItem(&sb, cfg, lay, valueMax, i, b)
	}
	sb.WriteString(`</svg>`)
	return barChartStyle.WrapHTML(render.HTML(sb.String()))
}

func barChartMax(cfg BarChartConfig) (dataMax, valueMax float64) {
	for _, b := range cfg.Bars {
		if !finite(b.Value) {
			continue
		}
		if b.Value < 0 {
			panic("ui: BarChart Bar.Value must be ≥0")
		}
		dataMax = max(dataMax, b.Value)
	}
	valueMax = niceCeil(dataMax / 0.85)
	if !finite(valueMax) || valueMax <= 0 {
		valueMax = dataMax
	}
	if finite(cfg.Max) && cfg.Max > 0 {
		valueMax = math.Max(cfg.Max, dataMax)
	}
	if valueMax == 0 {
		valueMax = 1
	}
	return dataMax, valueMax
}

func computeBarLayout(cfg BarChartConfig, dataMax, valueMax float64) barLayout {
	w, h := defaultSize(cfg.Width, 320), defaultSize(cfg.Height, 200)
	axisGutter := barAxisGutter(cfg, valueMax)
	topGutter := 0.0
	if !cfg.HideValues {
		topGutter = 15
	}
	provBarW, barGap := barSlots(float64(w)-axisGutter, len(cfg.Bars))
	slotChars := int(math.Floor((provBarW + barGap - 4) / 7))
	wrapped, maxLines := wrapBarLabels(cfg, slotChars)

	const lineH, labelGap, maxBarW = 12.0, 6.0, 56.0
	bottomGutter := 0.0
	if cfg.ShowLabels {
		bottomGutter = float64(maxLines)*lineH + labelGap + 4
	}
	if cfg.ShowAxis {
		topGutter = max(topGutter, axisLabelHalf)
		bottomGutter = max(bottomGutter, axisLabelHalf)
	}
	plotH := float64(h) - topGutter - bottomGutter
	if cfg.FitHeight && cfg.Height == 0 {
		plotH = fitBarPlotH(dataMax, valueMax)
		h = int(math.Round(topGutter + plotH + bottomGutter))
	}
	plotH = max(plotH, 8)
	return barLayout{
		w: w, h: h, axisGutter: axisGutter, plotH: plotH, baseY: topGutter + plotH,
		barW: provBarW, drawW: min(provBarW, maxBarW), slotW: provBarW + barGap,
		lineH: lineH, labelGap: labelGap, wrapped: wrapped,
	}
}

func barAxisGutter(cfg BarChartConfig, valueMax float64) float64 {
	if !cfg.ShowAxis {
		return 0
	}
	gutter := 30.0
	for _, tv := range niceTicks(valueMax) {
		need := float64(utf8.RuneCountInString(chartNumber(cfg.Ctx, tv)))*7*axisPhoneScale + 8
		gutter = max(gutter, math.Ceil(need))
	}
	return gutter
}

func wrapBarLabels(cfg BarChartConfig, slotChars int) ([][]string, int) {
	if !cfg.ShowLabels {
		return nil, 1
	}
	wrapped := make([][]string, len(cfg.Bars))
	maxLines := 1
	for i, b := range cfg.Bars {
		lines := wrapChartLabel(b.Label, slotChars)
		wrapped[i] = lines
		maxLines = max(maxLines, len(lines))
	}
	return wrapped, maxLines
}

func fitBarPlotH(dataMax, valueMax float64) float64 {
	const fitTallestBar = 96.0
	if dataMax > 0 {
		return fitTallestBar * (valueMax / dataMax)
	}
	return fitTallestBar
}

func writeBarAxis(sb *strings.Builder, cfg BarChartConfig, lay barLayout, valueMax float64) {
	for _, tv := range niceTicks(valueMax) {
		ty := lay.baseY - (tv/valueMax)*lay.plotH
		writeChartLine(sb, lay.axisGutter, ty, float64(lay.w), ty, "fui-bar-chart__grid")
		writeChartText(sb, lay.axisGutter-5, ty+3, "end", "fui-bar-chart__axis-label", chartNumber(cfg.Ctx, tv))
	}
}

func writeBarItem(sb *strings.Builder, cfg BarChartConfig, lay barLayout, valueMax float64, i int, b BarChartBar) {
	slotX := lay.axisGutter + float64(i)*lay.slotW
	x := slotX + (lay.barW-lay.drawW)/2
	cx := x + lay.drawW/2
	barH := (b.Value / valueMax) * lay.plotH
	if b.Value > 0 && barH < 2 {
		barH = 2
	}
	y := lay.baseY - barH

	if finite(b.Value) {
		tone := seriesTone(b.Color, 0)
		title := ""
		if b.Label != "" {
			title = i18nui.ChartValue.Text(cfg.Ctx, map[string]any{"label": b.Label, "value": chartNumber(cfg.Ctx, b.Value)})
		}
		writeChartRect(sb, x, y, lay.drawW, barH, 4, tone.class("fui-bar-chart__bar"), tone.fill, title)
		if !cfg.HideValues {
			writeChartText(sb, cx, y-4, "middle", "fui-bar-chart__value", chartNumber(cfg.Ctx, b.Value))
		}
	}
	if cfg.ShowLabels && b.Label != "" {
		writeBarLabel(sb, cx, lay.baseY+lay.lineH+lay.labelGap, lay.lineH, lay.wrapped[i])
	}
}

func writeBarLabel(sb *strings.Builder, cx, ly, lineH float64, lines []string) {
	openChartShape(sb, "text", svgNum{"x", cx}, svgNum{"y", ly})
	sb.WriteString(` class="fui-bar-chart__label" data-cui-internal="" text-anchor="middle">`)
	for li, ln := range lines {
		dy := 0.0
		if li > 0 {
			dy = lineH
		}
		openChartShape(sb, "tspan", svgNum{"x", cx}, svgNum{"dy", dy})
		sb.WriteByte('>')
		sb.WriteString(render.Escape(ln))
		sb.WriteString(`</tspan>`)
	}
	sb.WriteString(`</text>`)
}

// barSlots divides plotW among n bars: each bar's width and the gap between two.
func barSlots(plotW float64, n int) (barW, gap float64) {
	const fullGap, minBar = 8.0, 3.0
	gap = fullGap
	barW = (plotW - gap*float64(n-1)) / float64(n)
	if barW >= minBar || n < 2 || plotW <= 0 {
		return max(barW, minBar), gap
	}
	barW = minBar
	gap = (plotW - minBar*float64(n)) / float64(n-1)
	if gap < 1 {
		slot := plotW / float64(n)
		barW = slot * 0.75
		gap = slot - barW
	}
	return barW, gap
}

// chartLog10 is math.Log10 that holds for subnormals too.
func chartLog10(v float64) float64 { return nicenum.Log10(v) }

var niceCeilSteps = [...]float64{1, 1.5, 2, 2.5, 3, 4, 5, 6, 8}

// niceCeil rounds v up to 1, 1.5, 2, 2.5, 3, 4, 5, 6 or 8 times a power of ten.
func niceCeil(v float64) float64 {
	if v <= 0 {
		return 1
	}
	base := math.Pow(10, math.Floor(chartLog10(v)))
	f := v / base
	for _, s := range niceCeilSteps {
		if f <= s {
			return s * base
		}
	}
	return 10 * base
}

// niceTicks returns 0, max/2 and max.
func niceTicks(max float64) []float64 {
	return []float64{0, max / 2, max}
}

var cssColorPrefixes = [...]string{"var(--", "rgb(", "rgba(", "hsl(", "hsla(", "oklch(", "color("}

// plausibleCSSColor reports whether s is shaped like a hex color, a color
// function or var(--…); a bare word is not.
func plausibleCSSColor(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '#' {
		return isHexColor(s[1:])
	}
	if !strings.HasSuffix(s, ")") {
		return false
	}
	low := strings.ToLower(s)
	for _, p := range cssColorPrefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isHexColor(hex string) bool {
	switch len(hex) {
	case 3, 4, 6, 8:
	default:
		return false
	}
	for i := range len(hex) {
		c := hex[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// wrapChartLabel word-wraps label to at most two lines of maxChars runes,
// ellipsizing what does not fit.
func wrapChartLabel(label string, maxChars int) []string {
	maxChars = max(maxChars, 1)
	if len([]rune(label)) <= maxChars {
		return []string{label}
	}
	words := strings.Fields(label)
	if len(words) == 0 {
		words = []string{label}
	}
	lines := wrapWords(words, maxChars)
	for i := range lines {
		lines[i] = clampChartLine(lines[i], maxChars)
	}
	if len(lines) > 2 {
		second := []rune(lines[1])
		if len(second) > maxChars-1 {
			second = second[:maxChars-1]
		}
		return []string{lines[0], string(second) + "…"}
	}
	return lines
}

func wrapWords(words []string, maxChars int) []string {
	var lines []string
	cur := ""
	for _, wd := range words {
		cand := wd
		if cur != "" {
			cand = cur + " " + wd
		}
		if len([]rune(cand)) <= maxChars {
			cur = cand
			continue
		}
		if cur != "" {
			lines = append(lines, cur)
		}
		cur = wd
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

func clampChartLine(s string, maxChars int) string {
	r := []rune(s)
	if len(r) > maxChars {
		return string(r[:maxChars-1]) + "…"
	}
	return s
}

var barChartStyle = registerStaticStyle("ui-bar-chart", `[data-cui-comp="ui-bar-chart"] { display: block; max-inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-bar-chart"] .fui-bar-chart__bar { transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
[data-cui-comp="ui-bar-chart"] .fui-bar-chart__bar:hover { opacity: var(--ui-bar-chart-bar-hover-opacity, 0.85); }
`+cssChartPalette(`.fui-bar-chart__bar--%s`, "fill")+`[data-cui-comp="ui-bar-chart"] .fui-bar-chart__baseline { stroke: var(--color-border, #E4E4E7); stroke-width: 1; }
[data-cui-comp="ui-bar-chart"] .fui-bar-chart__grid { stroke: var(--color-border, #E4E4E7); stroke-width: 1; opacity: var(--opacity-muted, 0.6); }
[data-cui-comp="ui-bar-chart"] .fui-bar-chart__value { font-size: var(--text-xs, 0.75rem); font-weight: var(--font-weight-medium); fill: var(--color-text-muted, #52525B); font-variant-numeric: tabular-nums; }
[data-cui-comp="ui-bar-chart"] .fui-bar-chart__label { font-size: var(--text-xs, 0.75rem); fill: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-bar-chart"] .fui-bar-chart__axis-label { font-size: var(--text-xs, 0.75rem); fill: var(--color-text-subtle, #71717A); font-variant-numeric: tabular-nums; }
@media (max-width: 480px) {
  [data-cui-comp="ui-bar-chart"] .fui-bar-chart__axis-label { font-size: var(--text-base, 1rem); }
}`)
