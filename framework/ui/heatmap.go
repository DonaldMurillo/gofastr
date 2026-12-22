package ui

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// HeatmapConfig configures a Heatmap.
type HeatmapConfig struct {
	// Rows and Cols label the grid's sides; a row label past 17
	// characters is cut, the cell titles keep it whole.
	Rows, Cols []string
	// Values holds one row per Rows entry of one value per Cols entry; a
	// mismatch panics. A NaN or Inf cell draws empty.
	Values [][]float64
	// Color is the palette token the cells shade; anything else is primary.
	Color string
	// Format writes a value in its cell's title. Default two decimals.
	Format func(float64) string
	// CellHref, when set, turns non-empty cells into clickable HTML anchor overlays inside foreignObject.
	CellHref func(row, col int) string
	// FullWidth stretches the SVG cleanly to its container width.
	FullWidth bool
	// Width in CSS pixels, default 360; the height follows the rows.
	Width int
	// ShowLegend renders a "Less … More" strip under the grid.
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
	heatTop    = 16.0
	heatGap    = 2.0
	heatCellH  = 28.0
	heatLegend = 24.0
	heatCharW  = 8.0
	heatRowMax = 17
)

// Heatmap renders a grid of values shaded by size.
func Heatmap(cfg HeatmapConfig) render.HTML {
	lo, hi := heatmapBounds(cfg.Rows, cfg.Cols, cfg.Values)
	if len(cfg.Rows) == 0 || len(cfg.Cols) == 0 || lo > hi {
		return chartEmpty(cfg.Ctx, cfg.ID, cfg.LabelledBy, cfg.Class, "", cfg.ExtraAttrs)
	}
	format := cfg.Format
	if format == nil {
		format = func(v float64) string { return chartNumber(cfg.Ctx, v) }
	}
	tone := "primary"
	if slices.Contains(chartPalette, cfg.Color) {
		tone = cfg.Color
	}

	lay := computeHeatmapLayout(cfg)
	cls := "fui-heatmap fui-heatmap--" + tone
	if cfg.FullWidth {
		cls += " fui-heatmap--full"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	var sb strings.Builder
	chartRoot{w: lay.w, h: lay.h, class: cls, id: cfg.ID, labelledBy: cfg.LabelledBy, comp: "ui-heatmap", interactive: cfg.CellHref != nil, extra: html.SafeExtraAttrs(cfg.ExtraAttrs, chartRootKeys...)}.write(&sb)
	writeHeatmapCols(&sb, cfg.Cols, lay)
	writeHeatmapRows(&sb, cfg, lay, format, lo, hi)
	if cfg.ShowLegend {
		writeHeatmapLegend(&sb, cfg.Ctx, lay)
	}
	sb.WriteString(`</svg>`)
	return heatmapStyle.WrapHTML(render.HTML(sb.String()))
}

func heatmapBounds(rows, cols []string, values [][]float64) (lo, hi float64) {
	if len(values) != len(rows) {
		panic("ui: Heatmap needs one Values row per Rows entry")
	}
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, row := range values {
		if len(row) != len(cols) {
			panic("ui: Heatmap needs one value per Cols entry in every row")
		}
		for _, v := range row {
			if finite(v) {
				lo, hi = min(lo, v), max(hi, v)
			}
		}
	}
	return lo, hi
}

type heatmapLayout struct {
	rowText []string
	left    float64
	cellW   float64
	gridH   float64
	w, h    int
	stride  int
}

func (l heatmapLayout) colX(j int) float64 {
	return l.left + float64(j)*(l.cellW+heatGap)
}

func computeHeatmapLayout(cfg HeatmapConfig) heatmapLayout {
	rowText := make([]string, len(cfg.Rows))
	left := 0.0
	for i, r := range cfg.Rows {
		rowText[i] = r
		if rs := []rune(r); len(rs) > heatRowMax {
			rowText[i] = string(rs[:heatRowMax-1]) + "…"
		}
		left = max(left, float64(utf8.RuneCountInString(rowText[i]))*heatCharW)
	}
	left += 8
	w := cfg.Width
	if w <= 0 {
		w = 360
	}
	nc, nr := len(cfg.Cols), len(cfg.Rows)
	cellW := max((float64(w)-left-heatGap*float64(nc-1))/float64(nc), 4)
	w = max(w, int(math.Ceil(left+float64(nc)*cellW+heatGap*float64(nc-1))))
	gridH := float64(nr)*heatCellH + float64(nr-1)*heatGap
	h := heatTop + gridH
	if cfg.ShowLegend {
		h += heatLegend
	}
	widest := 0.0
	for _, c := range cfg.Cols {
		widest = max(widest, float64(utf8.RuneCountInString(c))*heatCharW)
	}
	return heatmapLayout{
		rowText: rowText,
		left:    left,
		cellW:   cellW,
		gridH:   gridH,
		w:       w,
		h:       int(math.Ceil(h)),
		stride:  max(int(math.Ceil(widest/(cellW+heatGap))), 1),
	}
}

func writeHeatmapLabel(sb *strings.Builder, x, y float64, anchor, body string) {
	writeChartText(sb, x, y, anchor, "fui-heatmap__label", body)
}

func openHeatmapRect(sb *strings.Builder, x, y, cw, ch float64, level string) {
	openChartShape(sb, "rect", svgNum{"x", x}, svgNum{"y", y}, svgNum{"width", cw}, svgNum{"height", ch})
	sb.WriteString(` rx="3" class="fui-heatmap__cell fui-heatmap__cell--`)
	sb.WriteString(level)
	sb.WriteString(`" data-cui-internal=""`)
}

func writeHeatmapCols(sb *strings.Builder, cols []string, lay heatmapLayout) {
	for j, c := range cols {
		if j%lay.stride != 0 {
			continue
		}
		lx, anchor := lay.colX(j)+lay.cellW/2, "middle"
		halfW := float64(utf8.RuneCountInString(c)) * heatCharW / 2
		if j > 0 && lx+halfW > float64(lay.w) {
			lx, anchor = float64(lay.w), "end"
		}
		writeHeatmapLabel(sb, lx, heatTop-5, anchor, c)
	}
}

func writeHeatmapRows(sb *strings.Builder, cfg HeatmapConfig, lay heatmapLayout, format func(float64) string, lo, hi float64) {
	for i := range cfg.Rows {
		y := heatTop + float64(i)*(heatCellH+heatGap)
		writeHeatmapLabel(sb, lay.left-6, y+heatCellH/2+4, "end", lay.rowText[i])
		for j := range cfg.Values[i] {
			writeHeatmapCell(sb, cfg, lay, format, lo, hi, i, j, y)
		}
	}
}

func writeHeatmapCell(sb *strings.Builder, cfg HeatmapConfig, lay heatmapLayout, format func(float64) string, lo, hi float64, i, j int, y float64) {
	v := cfg.Values[i][j]
	level, value := "empty", i18nui.HeatmapNoData.Text(cfg.Ctx)
	if finite(v) {
		level, value = strconv.Itoa(heatLevel(v, lo, hi)), format(v)
	}
	href := ""
	if cfg.CellHref != nil && finite(v) && v > 0 {
		href = urlsafe.CleanAnchor(cfg.CellHref(i, j))
	}
	label := i18nui.HeatmapCell.Text(cfg.Ctx, map[string]any{"row": cfg.Rows[i], "col": cfg.Cols[j], "value": value})
	x := lay.colX(j)
	openHeatmapRect(sb, x, y, lay.cellW, heatCellH, level)
	sb.WriteString(`><title>`)
	sb.WriteString(render.Escape(label))
	sb.WriteString(`</title></rect>`)
	if href != "" {
		openChartShape(sb, "foreignObject", svgNum{"x", x}, svgNum{"y", y}, svgNum{"width", lay.cellW}, svgNum{"height", heatCellH})
		sb.WriteString(` data-cui-internal=""><a href="`)
		sb.WriteString(render.Escape(href))
		sb.WriteString(`" class="fui-heatmap__link" aria-label="`)
		sb.WriteString(render.Escape(label))
		sb.WriteString(`" title="`)
		sb.WriteString(render.Escape(label))
		sb.WriteString(`" xmlns="http://www.w3.org/1999/xhtml" data-cui-internal=""></a></foreignObject>`)
	}
}

func writeHeatmapLegend(sb *strings.Builder, ctx context.Context, lay heatmapLayout) {
	y := heatTop + lay.gridH + 10
	x := float64(lay.w) - 4*12 - 32
	writeHeatmapLabel(sb, x-6, y+9, "end", i18nui.HeatmapLess.Text(ctx))
	for k := 1; k <= 4; k++ {
		openHeatmapRect(sb, x+float64(k-1)*12, y, 10, 10, strconv.Itoa(k))
		sb.WriteString(`/>`)
	}
	writeHeatmapLabel(sb, x+4*12+2, y+9, "start", i18nui.HeatmapMore.Text(ctx))
}

// heatLevel places v on steps 1 to 4 between lo and hi; no spread is 4.
func heatLevel(v, lo, hi float64) int {
	if hi == lo {
		return 4
	}
	return 1 + min(int((v/2-lo/2)/(hi/2-lo/2)*4), 3)
}

var heatmapStyle = registry.RegisterStyle("ui-heatmap", heatmapCSS)

func heatmapCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-heatmap"] {
  display: block;
  max-inline-size: 100%;
  block-size: auto;
}
:where([data-cui-comp="ui-heatmap"].fui-heatmap--full) {
  inline-size: 100%;
}
[data-cui-comp="ui-heatmap"] .fui-heatmap__link {
  display: block;
  inline-size: 100%;
  block-size: 100%;
  border-radius: calc(var(--radii-sm, 6px) * 0.5);
  box-sizing: border-box;
}
[data-cui-comp="ui-heatmap"] .fui-heatmap__link:hover,
[data-cui-comp="ui-heatmap"] .fui-heatmap__link:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text, #09090B);
  outline-offset: calc(-1 * var(--stroke-focus, 2px));
}
[data-cui-comp="ui-heatmap"] .fui-heatmap__label {
  font-size: var(--text-xs, 0.75rem);
  fill: var(--color-text-muted, #52525B);
}
.fui-heatmap--primary .fui-heatmap__cell { fill: var(--color-primary, #18181B); }
.fui-heatmap--info    .fui-heatmap__cell { fill: var(--color-info, #1D4ED8); }
.fui-heatmap--success .fui-heatmap__cell { fill: var(--color-success, #166534); }
.fui-heatmap--warning .fui-heatmap__cell { fill: var(--color-warning, #854D0E); }
.fui-heatmap--danger  .fui-heatmap__cell { fill: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-heatmap"] .fui-heatmap__cell--1 { fill-opacity: 0.25; }
[data-cui-comp="ui-heatmap"] .fui-heatmap__cell--2 { fill-opacity: 0.5; }
[data-cui-comp="ui-heatmap"] .fui-heatmap__cell--3 { fill-opacity: 0.75; }
[data-cui-comp="ui-heatmap"] .fui-heatmap__cell--4 { fill-opacity: 1; }
[data-cui-comp="ui-heatmap"] .fui-heatmap__cell.fui-heatmap__cell--empty { fill: var(--color-border, #E4E4E7); }`
}
