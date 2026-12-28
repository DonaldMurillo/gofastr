package ui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func TestChartLabelsEscapeLikeRender(t *testing.T) {
	t.Parallel()
	for _, in := range []string{`a&b`, `x<y>z`, `say "hi"`, `it's`, `&amp;`, `'"<>&`} {
		want := render.Escape(in)
		got := string(ui.PieChart(ui.PieChartConfig{ID: in, Slices: []ui.PieSlice{{Label: in, Value: 1}}}))
		if !strings.Contains(got, "<title>"+want+"</title>") || !strings.Contains(got, `id="`+want+`"`) {
			t.Errorf("label and id %q rendered %q, want %q in the title and id", in, got, want)
		}
	}
}

func TestChartsNeverWriteNaN(t *testing.T) {
	t.Parallel()
	nonFinite := regexp.MustCompile(`\bNaN\b|[+-]?\bInf\b`)
	nan, inf := math.NaN(), math.Inf(1)
	cases := map[string]func() string{
		"line one label": func() string {
			return string(ui.LineChart(ui.LineChartConfig{Labels: []string{"Mon"}, Series: []ui.LineSeries{{Name: "s", Values: []float64{1, 2}}}}))
		},
		"line nan": func() string {
			return string(ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "s", Values: []float64{1, nan, 3}}}}))
		},
		"line inf area": func() string {
			return string(ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "s", Values: []float64{inf, 1, 3}, Area: true}}}))
		},
		"line nan first": func() string {
			return string(ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "s", Values: []float64{nan, 1, 3}}}}))
		},
		"line wide span": func() string {
			return string(ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "s", Values: []float64{-math.MaxFloat64, math.MaxFloat64}}}}))
		},
		"bar nan": func() string {
			return string(ui.BarChart(ui.BarChartConfig{Bars: []ui.BarChartBar{{Label: "a", Value: 1}, {Label: "b", Value: nan}}}))
		},
		"bar inf": func() string {
			return string(ui.BarChart(ui.BarChartConfig{Bars: []ui.BarChartBar{{Label: "a", Value: 1}, {Label: "b", Value: inf}}}))
		},
		"pie nan": func() string {
			return string(ui.PieChart(ui.PieChartConfig{Slices: []ui.PieSlice{{Label: "a", Value: 1}, {Label: "b", Value: nan}}}))
		},
		"pie inf": func() string {
			return string(ui.PieChart(ui.PieChartConfig{Slices: []ui.PieSlice{{Label: "a", Value: 1}, {Label: "b", Value: inf}}}))
		},
		"sparkline nan": func() string { return string(ui.Sparkline(ui.SparklineConfig{Values: []float64{1, nan, 3}})) },
		"sparkline inf area": func() string {
			return string(ui.Sparkline(ui.SparklineConfig{Values: []float64{1, inf, 3}, Shape: ui.SparklineArea}))
		},
		"sparkline wide span": func() string {
			return string(ui.Sparkline(ui.SparklineConfig{Values: []float64{-math.MaxFloat64, math.MaxFloat64}}))
		},
		"gauge nan": func() string { return string(ui.Gauge(ui.GaugeConfig{Label: "g", Value: nan})) },
		"heatmap nan": func() string {
			return string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: []string{"a", "b"}, Values: [][]float64{{1, nan}}}))
		},
		"scatter inf": func() string {
			return string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: 1}, {X: inf, Y: 2}}}}}))
		},
	}
	for name, render := range cases {
		t.Run(name, func(t *testing.T) {
			out := render()
			mustEq(t, nonFinite.FindString(out), "")
		})
	}
}

func TestChartsDrawTheReadingsThatArrived(t *testing.T) {
	t.Parallel()
	nan := math.NaN()
	line := string(ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "s", Values: []float64{1, nan, 3}}}}))
	mustContainS(t, line, `class="fui-line-chart__line`)
	mustCount(t, line, " L", 1)
	lone := string(ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "s", Values: []float64{nan, 2}}}}))
	mustNotContainS(t, lone, "<path")
	bar := string(ui.BarChart(ui.BarChartConfig{ShowLabels: true, Bars: []ui.BarChartBar{{Label: "a", Value: 1}, {Label: "b", Value: nan}}}))
	mustCount(t, bar, `class="fui-bar-chart__bar`, 1)
	mustContainS(t, bar, ">b<")
	height := regexp.MustCompile(`class="fui-bar-chart__bar[^"]*"`)
	barOf := func(v float64) string {
		h := string(ui.BarChart(ui.BarChartConfig{Bars: []ui.BarChartBar{{Label: "a", Value: 1}, {Label: "b", Value: v}}}))
		i := height.FindStringIndex(h)
		fatalIf(t, i == nil, "no bar rendered:\n%s", h)
		return h[strings.LastIndex(h[:i[0]], "<rect"):i[0]]
	}
	if got, want := barOf(math.Inf(1)), barOf(0); got != want {
		t.Errorf("beside an Inf reading the finite bar is %s, want %s", got, want)
	}
	pie := string(ui.PieChart(ui.PieChartConfig{Slices: []ui.PieSlice{{Label: "a", Value: 1}, {Label: "b", Value: nan}}}))
	failIf(t, !strings.Contains(pie, "<path") && !strings.Contains(pie, "<circle"), "the finite slice did not render:\n%s", pie)
	mustNotContain(t, ui.Sparkline(ui.SparklineConfig{Values: []float64{nan, 2}}), "<svg")
}

func TestLineChartLabelsSitOnPoints(t *testing.T) {
	t.Parallel()
	h := string(ui.LineChart(ui.LineChartConfig{Width: 300, Series: []ui.LineSeries{{Name: "S", Values: []float64{1, 2, 3, 4}}}, Labels: []string{"Q1", "Q2"}}))
	mustContainS(t, h, `<text x="100" `)
	mustNotContainS(t, h, `text-anchor="end">Q2`)
	mustNotContain(t, ui.LineChart(ui.LineChartConfig{Series: []ui.LineSeries{{Name: "S", Values: []float64{1, 2}}}, Labels: []string{"a", "b", "c"}}), ">c<")
}

func attrOf(t *testing.T, h, name string) string {
	t.Helper()
	m := regexp.MustCompile(` ` + regexp.QuoteMeta(name) + `="([^"]*)"`).FindStringSubmatch(h)
	fatalIf(t, m == nil, "no %s attribute in %s", name, h)
	return m[1]
}

func TestGaugeIsANamedMeter(t *testing.T) {
	t.Parallel()
	h := string(ui.Gauge(ui.GaugeConfig{Label: "CPU", Value: 42, ValueText: "42%"}))
	for name, want := range map[string]string{"role": "meter", "aria-label": "CPU", "aria-valuemin": "0", "aria-valuemax": "100", "aria-valuenow": "42", "aria-valuetext": "42%"} {
		mustEq(t, attrOf(t, h, name), want)
	}
	mustContainS(t, h, ">42%</text>", ">CPU</span>")
}

func TestGaugeClampsValue(t *testing.T) {
	t.Parallel()
	h := string(ui.Gauge(ui.GaugeConfig{Label: "Load", Value: 150, ValueText: "150%"}))
	mustEq(t, attrOf(t, h, "aria-valuenow"), "100")
	mustEq(t, attrOf(t, h, "aria-valuetext"), "150%")
	h = string(ui.Gauge(ui.GaugeConfig{Label: "Load", Value: -5, Min: 0, Max: 10}))
	mustEq(t, attrOf(t, h, "aria-valuenow"), "0")
	mustNotContainS(t, h, "fui-gauge__value")
}

func TestGaugeArcEndsAtValue(t *testing.T) {
	t.Parallel()
	end := func(v float64) string {
		h := string(ui.Gauge(ui.GaugeConfig{Label: "x", Value: v, Size: 200}))
		m := regexp.MustCompile(`class="fui-gauge__value[^"]*" d="M[^A]+A[0-9.]+,[0-9.]+ 0 0 1 ([0-9.]+,[0-9.]+)"`).FindStringSubmatch(h)
		fatalIf(t, m == nil, "no value arc for %v: %s", v, h)
		return m[1]
	}
	mustEq(t, end(50), "100,11")
	mustEq(t, end(100), "189,100")
}

func TestGaugeBandPicksTone(t *testing.T) {
	t.Parallel()
	bands := []ui.GaugeBand{{From: 90, Tone: ui.GaugeDanger}, {From: 0, Tone: ui.GaugeSuccess}, {From: 70, Tone: ui.GaugeWarning}}
	for v, want := range map[float64]string{10: "success", 70: "warning", 89.9: "warning", 95: "danger"} {
		h := string(ui.Gauge(ui.GaugeConfig{Label: "x", Value: v, Bands: bands}))
		mustClass(t, h, "fui-gauge__value--"+want)
	}
	h := string(ui.Gauge(ui.GaugeConfig{Label: "x", Value: 50}))
	mustClass(t, h, "fui-gauge__value--primary")
}

func TestGaugeNonFiniteIsEmpty(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{math.NaN(), math.Inf(1)} {
		h := string(ui.Gauge(ui.GaugeConfig{Label: "CPU", Value: v}))
		mustContainS(t, h, `data-cui-comp="ui-chart-empty"`)
	}
}

func TestGaugeRefusesBadConfig(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]ui.GaugeConfig{
		"inverted":  {Label: "x", Min: 10, Max: 5},
		"tone":      {Label: "x", Bands: []ui.GaugeBand{{From: 0, Tone: "chartreuse"}}},
		"label":     {Value: 1},
		"nan-range": {Label: "x", Max: math.NaN()},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				mustTrue(t, recover() != nil, "no panic")
			}()
			ui.Gauge(cfg)
		})
	}
}

func TestGaugeRefusesOverflowingRange(t *testing.T) {
	t.Parallel()
	mustPanic(t, "expected panic", func() { ui.Gauge(ui.GaugeConfig{Label: "x", Min: -1e308, Max: 1e308}) })
}

func TestGaugeDefaultTextIsRounded(t *testing.T) {
	t.Parallel()
	a, b := 0.1, 0.2 // variables: a constant 0.1 + 0.2 folds to exactly 0.3
	h := string(ui.Gauge(ui.GaugeConfig{Label: "Load", Value: a + b}))
	mustEq(t, attrOf(t, h, "aria-valuetext"), "0.3")
}

func TestGaugeTextScalesWithSize(t *testing.T) {
	t.Parallel()
	for size, want := range map[int]string{64: "8", 160: "20", 320: "40"} {
		h := string(ui.Gauge(ui.GaugeConfig{Label: "x", Value: 1, Size: size}))
		m := regexp.MustCompile(`<text class="fui-gauge__text"[^>]* font-size="([0-9.]+)"`).FindStringSubmatch(h)
		failIf(t, m == nil || m[1] != want, "size %d: font-size %v, want %s", size, m, want)
	}
}

func TestChartEmptyKeepsID(t *testing.T) {
	t.Parallel()
	for _, h := range map[string]string{
		"gauge": string(ui.Gauge(ui.GaugeConfig{Label: "CPU", Value: math.NaN(), ID: "c1"})),
		"bar":   string(ui.BarChart(ui.BarChartConfig{ID: "c1"})),
		"line":  string(ui.LineChart(ui.LineChartConfig{ID: "c1"})),
		"pie":   string(ui.PieChart(ui.PieChartConfig{ID: "c1"})),
	} {
		mustContainS(t, h, `id="c1"`)
	}
}

var heatCell = regexp.MustCompile(`<rect [^>]*class="fui-heatmap__cell fui-heatmap__cell--([a-z0-9]+)"[^>]*><title>([^<]*)</title>`)

func heatCells(h string) [][]string { return heatCell.FindAllStringSubmatch(h, -1) }

func TestHeatmapCellPerValue(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"Mon", "Tue"}, Cols: []string{"9am", "noon", "5pm"}, Values: [][]float64{{3, 1, 0}, {2, 5, 4}}}))
	cells := heatCells(h)
	fatalIf(t, len(cells) != 6, "drew %d cells, want 6: %s", len(cells), h)
	failIf(t, cells[0][2] != "Mon, 9am: 3" || cells[4][2] != "Tue, noon: 5", "titles = %q, %q", cells[0][2], cells[4][2])
	mustContainS(t, h, ">Mon</text>", ">Tue</text>", ">9am</text>", ">5pm</text>")
}

func TestHeatmapLevelsByValue(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: []string{"a", "b", "c", "d", "e"}, Values: [][]float64{{0, 1, 2, 3, 4}}}))
	var got []string
	for _, c := range heatCells(h) {
		got = append(got, c[1])
	}
	mustTrue(t, strings.Join(got, ",") == "1,2,3,4,4", "levels = %v, want 1,2,3,4,4", got)
}

func TestHeatmapHugeSpanKeepsLevels(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: []string{"a", "b", "c"}, Values: [][]float64{{-1e308, 0, 1e308}}}))
	var got []string
	for _, c := range heatCells(h) {
		got = append(got, c[1])
	}
	mustTrue(t, strings.Join(got, ",") == "1,3,4", "levels = %v, want 1,3,4", got)
}

func TestHeatmapSameValuesAreFull(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: []string{"a", "b"}, Values: [][]float64{{7, 7}}}))
	if n := len(heatCells(h)); n != 2 {
		t.Fatalf("drew %d cells, want 2: %s", n, h)
	}
	for _, c := range heatCells(h) {
		mustTrue(t, c[1] == "4", "level %s, want 4: %s", c[1], h)
	}
	mustNotContainS(t, h, "NaN")
}

func TestHeatmapNaNCellIsEmpty(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: []string{"a", "b"}, Values: [][]float64{{1, math.NaN()}}}))
	cells := heatCells(h)
	failIf(t, len(cells) != 2 || cells[1][1] != "empty" || cells[1][2] != "r, b: no data", "NaN cell = %v", cells)
	for _, cfg := range []ui.HeatmapConfig{{}, {Rows: []string{"r"}, Cols: []string{"a"}, Values: [][]float64{{math.NaN()}}}} {
		mustContainS(t, string(ui.Heatmap(cfg)), `data-cui-comp="ui-chart-empty"`)
	}
}

func TestHeatmapFormatsTitles(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{
		Rows: []string{"r"}, Cols: []string{"a"}, Values: [][]float64{{1250}},
		Format: func(v float64) string { return "$" + strconv.FormatFloat(v, 'f', 2, 64) },
	}))
	if c := heatCells(h); len(c) != 1 || c[0][2] != "r, a: $1250.00" {
		t.Errorf("cells = %v", c)
	}
}

func TestHeatmapToneAndName(t *testing.T) {
	t.Parallel()
	grid := ui.HeatmapConfig{Rows: []string{"r"}, Cols: []string{"a"}, Values: [][]float64{{1}}, LabelledBy: "t1"}
	grid.Color = "success"
	h := string(ui.Heatmap(grid))
	failIf(t, !classTokenPresent(h, "fui-heatmap--success") || attrOf(t, h, "aria-labelledby") != "t1" || attrOf(t, h, "role") != "img", "tone or name missing: %s", h)
	grid.Color = "tomato"
	mustClass(t, string(ui.Heatmap(grid)), "fui-heatmap--primary")
}

func TestHeatmapRefusesRaggedValues(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]ui.HeatmapConfig{
		"rows": {Rows: []string{"a"}, Cols: []string{"x"}, Values: [][]float64{{1}, {2}}},
		"cols": {Rows: []string{"a"}, Cols: []string{"x", "y"}, Values: [][]float64{{1}}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				mustTrue(t, recover() != nil, "no panic")
			}()
			ui.Heatmap(cfg)
		})
	}
}

func TestHeatmapCellHrefAndSanitization(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{
		Rows:      []string{"<10ms", ">1s"},
		Cols:      []string{"t0"},
		Values:    [][]float64{{3}, {1}},
		FullWidth: true,
		CellHref: func(r, _ int) string {
			if r == 0 {
				return "/telemetry/requests?max_ms=10"
			}
			return "javascript:alert(1)"
		},
	}))
	mustContainS(t, h, "fui-heatmap--full", `href="/telemetry/requests?max_ms=10"`)
	mustNotContainS(t, h, "javascript:")
	if !strings.Contains(h, `role="group"`) || strings.Contains(h, `role="img"`) || strings.Contains(h, `aria-hidden="true"`) {
		t.Errorf("interactive heatmap must expose role=\"group\" rather than img/aria-hidden:\n%s", h)
	}
	wantOverlay := regexp.MustCompile(`<foreignObject\b[^>]*><a href="/telemetry/requests\?max_ms=10" class="fui-heatmap__link" aria-label="&lt;10ms, t0: 3"[^>]*xmlns="http://www.w3.org/1999/xhtml"`)
	mustTrue(t, wantOverlay.MatchString(h), "interactive heatmap cell must use an HTML anchor inside foreignObject with per-cell aria-label:\n%s", h)
}

func TestHeatmapRowLabelsFit(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"Wed"}, Cols: []string{"a"}, Values: [][]float64{{1}}}))
	m := regexp.MustCompile(`<text x="([0-9.]+)"[^>]*text-anchor="end">Wed<`).FindStringSubmatch(h)
	fatalIf(t, m == nil, "no Wed label: %s", h)
	if x, _ := strconv.ParseFloat(m[1], 64); x < 3*8 {
		t.Errorf("Wed label ends at x=%v, want at least 24", x)
	}
}

func TestHeatmapWidensForColumns(t *testing.T) {
	t.Parallel()
	cols := make([]string, 40)
	vals := make([]float64, 40)
	for i := range cols {
		cols[i], vals[i] = strconv.Itoa(i), float64(i)
	}
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: cols, Values: [][]float64{vals}, Width: 200}))
	width, _ := strconv.ParseFloat(attrOf(t, h, "width"), 64)
	m := regexp.MustCompile(`<rect x="([0-9.]+)" y="[0-9.]+" width="([0-9.]+)"`).FindAllStringSubmatch(h, -1)
	last := m[len(m)-1]
	x, _ := strconv.ParseFloat(last[1], 64)
	cw, _ := strconv.ParseFloat(last[2], 64)
	failIf(t, x+cw > width || cw != 4, "last cell is %vpx wide ending at %v; want 4px within the chart's width %v", cw, x+cw, width)
}

func TestHeatmapThinsColumnLabels(t *testing.T) {
	t.Parallel()
	cols := make([]string, 24)
	vals := make([]float64, 24)
	for i := range cols {
		cols[i] = "Hour " + strconv.Itoa(10+i)
	}
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"r"}, Cols: cols, Values: [][]float64{vals}}))
	n := strings.Count(h, `text-anchor="middle">Hour `)
	if !strings.Contains(h, `text-anchor="middle">Hour 10<`) || n == 0 || n >= 24 {
		t.Errorf("drew %d of 24 column labels, want the first and fewer than all: %s", n, h)
	}
}

func TestHeatmapTruncatesLongRows(t *testing.T) {
	t.Parallel()
	h := string(ui.Heatmap(ui.HeatmapConfig{Rows: []string{"payments-webhook-worker"}, Cols: []string{"a"}, Values: [][]float64{{1}}}))
	m := regexp.MustCompile(`<text x="([0-9.]+)"[^>]*text-anchor="end">([^<]*)<`).FindStringSubmatch(h)
	fatalIf(t, m == nil || !strings.HasSuffix(m[2], "…"), "label not truncated: %s", h)
	if x, _ := strconv.ParseFloat(m[1], 64); x-float64(len([]rune(m[2])))*8 < 0 {
		t.Errorf("label %q at x=%v starts off the chart", m[2], x)
	}
	if c := heatCells(h); len(c) != 1 || c[0][2] != "payments-webhook-worker, a: 1" {
		t.Errorf("title lost the full name: %v", c)
	}
}

var reKnobDecl = regexp.MustCompile(`(?:^|[;{\s])(--ui-[a-z0-9-]+)\s*:`)

func TestComponentsDoNotShadowKnobs(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	entries := registry.All()
	fatalIf(t, len(entries) == 0, "no registered stylesheets: the walk is vacuous")
	var found []string
	for _, e := range entries {
		css := cssComment.ReplaceAllString(e.CSSFor(th), "")
		for _, r := range innermostRules(css) {
			knobs := reKnobDecl.FindAllStringSubmatch(r.body, -1)
			if len(knobs) == 0 || !selectsComponentRoot(r.selector) {
				continue
			}
			for _, k := range knobs {
				found = append(found, e.Name+": "+strings.Join(strings.Fields(r.selector), " ")+" sets "+k[1])
			}
		}
	}
	slices.Sort(found)
	mustTrue(t, len(found) <= 0, "components set --ui-* knobs on their own root, where a theme's value cannot reach:\n%s", strings.Join(found, "\n"))
}

type cssRule struct{ selector, body string }

func innermostRules(css string) []cssRule {
	var out []cssRule
	var starts []int
	selStart := 0
	for i, c := range css {
		switch c {
		case '{':
			starts = append(starts, i)
			selStart = i + 1
		case '}':
			if len(starts) == 0 {
				continue
			}
			open := starts[len(starts)-1]
			starts = starts[:len(starts)-1]
			body := css[open+1 : i]
			if !strings.Contains(body, "{") {
				pre := css[:open]
				from := max(strings.LastIndexAny(pre, "{};")+1, 0)
				out = append(out, cssRule{selector: strings.TrimSpace(pre[from:]), body: body})
			}
			selStart = i + 1
		}
	}
	_ = selStart
	return out
}

var reBareComponentRoot = regexp.MustCompile(`^(?::where\()?\[data-cui-comp="[a-z0-9-]+"\]\)?$`)

func selectsComponentRoot(list string) bool {
	for _, sel := range strings.Split(list, ",") {
		sel = strings.TrimSpace(sel)
		if i := strings.LastIndexAny(sel, " >+~"); i >= 0 {
			sel = sel[i+1:]
		}
		if reBareComponentRoot.MatchString(sel) {
			return true
		}
	}
	return false
}

func TestUIDoesNotImportImagePipeline(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	fatalIf(t, err != nil, "go list -deps .: %v\n%s", err, out)
	for _, banned := range []string{"github.com/DonaldMurillo/gofastr/framework/image"} {
		for line := range strings.SplitSeq(string(out), "\n") {
			mustTrue(t, strings.TrimSpace(line) != banned, "framework/ui depends on %q — decode placeholders in the caller "+"and pass framework/ui a finished data URL instead", banned)
		}
	}
}

func iconMenu(cfg ui.MenuConfig) string {
	cfg.Label = "Columns"
	cfg.Items = []ui.MenuItem{{Label: "Amount", Href: "/x"}}
	return string(ui.Menu(cfg))
}

func TestMenuIconDressesTheTrigger(t *testing.T) {
	t.Parallel()
	out := iconMenu(ui.MenuConfig{ID: "c", Icon: "columns"})
	open := strings.Index(out, `<summary aria-controls="c-panel" aria-haspopup="menu" class="fui-menu__trigger"`)
	end := strings.Index(out, "</summary>")
	fatalIf(t, open < 0 || end < open, "no summary trigger:\n%s", out)
	trigger := out[open:end]
	svg := strings.Index(trigger, "<svg")
	label := strings.Index(trigger, `<span data-cui-internal="">Columns</span>`)
	failIf(t, svg < 0 || label < svg, "the trigger is not icon then label:\n%s", trigger)
}

func TestMenuIconRefusals(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]ui.MenuConfig{
		"unknown icon":    {Icon: "no-such-icon"},
		"trigger html":    {Icon: "columns", TriggerHTML: render.Text("x")},
		"trigger element": {Icon: "columns", TriggerElement: render.HTML(`<button type="button">x</button>`)},
		"icon only":       {Icon: "columns", IconOnly: true},
		"avatar":          {Icon: "columns", Avatar: &ui.AvatarConfig{Name: "Ada"}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				fatalIf(t, recover() == nil, "expected a panic")
			}()
			iconMenu(cfg)
		})
	}
}

func TestMenuLazyPanelWrapsRowsInTemplate(t *testing.T) {
	t.Parallel()
	items := []ui.MenuItem{
		{Label: "Profile", Href: "/me"},
		{Label: "Palette", Children: []ui.MenuItem{{Label: "Light", Radio: "theme"}, {Label: "Dark", Radio: "theme", Checked: true}}},
	}
	summary := string(ui.Menu(ui.MenuConfig{ID: "lm", Label: "View", LazyPanel: true, Items: items}))
	mustContainS(t, summary, `<div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="lm-panel" role="menu"><template data-hui-menu-lazy="">`, `</template></div></details>`, `<template data-hui-menu-lazy=""><a class="fui-menu__item" href="/me" role="menuitem" tabindex="-1">`)
	mustCount(t, summary, "<template", 1)
	trigger := string(ui.Menu(ui.MenuConfig{ID: "lmt", TriggerElement: render.HTML(`<button type="button" class="rounded-full">Open</button>`), LazyPanel: true, Items: items}))
	mustContainS(t, trigger, `<div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="lmt-panel" role="menu"><template data-hui-menu-lazy="">`, `</template></div></details></div>`)
}

func TestMenuLazyPanelFalseIsByteIdentical(t *testing.T) {
	t.Parallel()
	for _, g := range goldenMenus {
		t.Run(g.name, func(t *testing.T) {
			cfg := g.cfg
			cfg.LazyPanel = false
			mustEq(t, string(ui.Menu(cfg)), g.want)
			mustNotContainS(t, string(ui.Menu(cfg)), "<template")
		})
	}
}

func TestMenuRendersTriggerAndItems(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{
		Label: "Actions",
		Items: []ui.MenuItem{{Label: "Edit"}, {Separator: true}, {Label: "Delete", Danger: true, RPC: "/delete", RPCMethod: "POST"}},
	}))
	mustContainS(t, out, `data-cui-comp="ui-menu"`, `data-hui-disclosure`, `data-hui-menu="`, `<summary`, `aria-haspopup="menu"`, `role="menu"`, `role="menuitem"`, `>Edit<`, `<hr class="fui-menu__sep" role="separator">`, `fui-menu__item--danger`, `data-cui-rpc="/delete"`)
}

func TestMenuHrefRendersAnchor(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.Menu(ui.MenuConfig{Label: "Go", Items: []ui.MenuItem{{Label: "Home", Href: "/"}}}), `<a class="fui-menu__item" href="/"`)
}

func TestMenuPositionClass(t *testing.T) {
	t.Parallel()
	cases := map[ui.MenuPosition]string{ui.MenuBottomEnd: "fui-menu--bottom-end", ui.MenuTopStart: "fui-menu--top-start", ui.MenuTopEnd: "fui-menu--top-end"}
	for pos, cls := range cases {
		out := string(ui.Menu(ui.MenuConfig{Label: "x", Position: pos, Items: []ui.MenuItem{{Label: "a"}}}))
		mustContainS(t, out, cls)
	}
}

func TestMenuCustomTriggerHTML(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{TriggerHTML: render.HTML(`<svg class="icon"></svg>`), Items: []ui.MenuItem{{Label: "Settings"}}}))
	mustContainS(t, out, `<svg class="icon"></svg>`)
	mustNotContainS(t, out, `fui-menu__caret`)
}

func TestMenuBlocksSmuggledAttrKeys(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{
		Label: "Actions",
		Items: []ui.MenuItem{{Label: "Edit", ExtraAttrs: map[string]string{`x onclick`: "alert(1)", "onmouseover": "alert(2)", "data-ok": "yes"}}},
	}))
	failIf(t, strings.Contains(out, "onclick") || strings.Contains(out, "onmouseover") || strings.Contains(out, "alert("), "smuggled event-handler attr leaked into Menu html:\n%s", out)
	mustContainS(t, out, `data-ok="yes"`)
}

func TestMenuPanicsOnEmpty(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic on empty Items")
		}
	}()
	_ = ui.Menu(ui.MenuConfig{Label: "x"})
}

func TestMenuEscapesApostrophes(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: `it's here`, PanelClass: `pan'el`, TriggerClass: `trig'ger`, Items: []ui.MenuItem{{Label: `don't`, RPC: "/api/x'y"}}}))
	mustContainS(t, out, `it&#39;s here`, `pan&#39;el`, `trig&#39;ger`, `don&#39;t`, `/api/x&#39;y`)
	mustNotContainS(t, out, `it's`, `pan'el`, `trig'ger`, `don't`, `/api/x'y`)
}

func TestMenuExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{Label: "Edit"}}, ExtraAttrs: map[string]string{"data-test": "hook"}}))
	root := out[:strings.Index(out, ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestMenuItemConfirmEmitsOnRPCItems(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{
		Label: "Actions",
		Items: []ui.MenuItem{
			{Label: "Delete", RPC: "/api/items/1", RPCMethod: "DELETE",
				Confirm: "Delete this item?", Danger: true},
			{Label: "Open", Href: "/x", Confirm: "ignored without RPC"},
		},
	}))
	mustContainS(t, out, `data-cui-confirm="Delete this item?"`)
	mustNotContainS(t, out, "ignored without RPC")
}

func TestMenuItemExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{
		Label: "Actions",
		Items: []ui.MenuItem{
			{Label: "Open", Href: "/x", ExtraAttrs: map[string]string{"data-test": "hook-a", "href": "javascript:evil()", "Class": "evil"}},
			{Label: "Delete", ExtraAttrs: map[string]string{"data-test": "hook-b", "role": "evil", "tabindex": "evil"}},
		},
	}))
	mustContainS(t, out, `data-test="hook-a"`, `data-test="hook-b"`, `href="/x"`, `role="menuitem"`, `tabindex="-1"`, `type="button"`)
	mustNotContainS(t, out, "evil")
}

func TestMenuItemZeroValueByteIdentical(t *testing.T) {
	t.Parallel()
	for _, g := range goldenMenus {
		t.Run(g.name, func(t *testing.T) { mustEq(t, string(ui.Menu(g.cfg)), g.want) })
	}
}

var goldenMenus = []struct {
	name string
	cfg  ui.MenuConfig
	want string
}{
	{
		name: "plain-button",
		cfg:  ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{Label: "Edit"}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-57ac0b74" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-57ac0b74-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Actions<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-57ac0b74-panel" role="menu"><button class="fui-menu__item" role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">Edit</span></button></div></details>`,
	},
	{
		name: "href-anchor",
		cfg:  ui.MenuConfig{Label: "Go", Items: []ui.MenuItem{{Label: "Home", Href: "/"}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-96810e5c" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-96810e5c-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Go<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-96810e5c-panel" role="menu"><a class="fui-menu__item" href="/" role="menuitem" tabindex="-1"><span class="fui-menu__label">Home</span></a></div></details>`,
	},
	{
		name: "href-refused-scheme",
		cfg:  ui.MenuConfig{Label: "Go", Items: []ui.MenuItem{{Label: "Evil", Href: "javascript:alert(1)"}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-90970f37" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-90970f37-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Go<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-90970f37-panel" role="menu"><a class="fui-menu__item" href="#" role="menuitem" tabindex="-1"><span class="fui-menu__label">Evil</span></a></div></details>`,
	},
	{
		name: "danger-disabled-icon-class",
		cfg:  ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{Label: "Delete", Danger: true, Disabled: true, Class: "extra-cls", Icon: render.HTML(`<svg width="12"></svg>`)}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-020cb409" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-020cb409-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Actions<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-hui-menu-panel="" id="hui-menu-020cb409-panel" role="menu"><button aria-disabled="true" class="fui-menu__item fui-menu__item--danger fui-menu__item--disabled" disabled="" role="menuitem" tabindex="-1" type="button"><span aria-hidden="true" class="fui-menu__icon"><svg width="12"></svg></span><span class="fui-menu__label" data-cui-internal="">Delete</span></button></div></details>`,
	},
	{
		name: "disabled-anchor",
		cfg:  ui.MenuConfig{Label: "Go", Items: []ui.MenuItem{{Label: "Locked", Href: "/x", Disabled: true}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-a636a70b" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-a636a70b-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Go<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-a636a70b-panel" role="menu"><a aria-disabled="true" class="fui-menu__item fui-menu__item--disabled" role="menuitem" tabindex="-1"><span class="fui-menu__label">Locked</span></a></div></details>`,
	},
	{
		name: "rpc-confirm-method",
		cfg: ui.MenuConfig{Label: "Row", Items: []ui.MenuItem{
			{Label: "Delete", RPC: "/api/items/1", RPCMethod: "DELETE", Confirm: "Delete this item?", Danger: true},
			{Label: "Save", RPC: "/api/save"},
			{Label: "Open", Href: "/x", Confirm: "inert without rpc"},
		}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-af395ced" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-af395ced-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Row<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-af395ced-panel" role="menu"><button class="fui-menu__item fui-menu__item--danger" data-cui-confirm="Delete this item?" data-cui-rpc="/api/items/1" data-cui-rpc-method="DELETE" role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">Delete</span></button><button class="fui-menu__item" data-cui-rpc="/api/save" data-cui-rpc-method="POST" role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">Save</span></button><a class="fui-menu__item" href="/x" role="menuitem" tabindex="-1"><span class="fui-menu__label">Open</span></a></div></details>`,
	},
	{
		name: "extraattrs-item",
		cfg: ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{
			Label: "Edit",
			ExtraAttrs: map[string]string{
				"data-test": "hook", "id": "smuggled", "ID": "smuggled2", "Class": "evil", "role": "evil", "tabindex": "evil",
				"aria-label": "Edit thing", "x onclick": "alert(1)", "onmouseover": "alert(2)",
			},
		}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-57ac0b74" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-57ac0b74-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Actions<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-57ac0b74-panel" role="menu"><button aria-label="Edit thing" class="fui-menu__item" data-test="hook" role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">Edit</span></button></div></details>`,
	},
	{
		name: "separator-and-mixed",
		cfg:  ui.MenuConfig{ID: "user-menu", Label: "Account", Items: []ui.MenuItem{{Label: "Profile", Href: "/me"}, {Separator: true}, {Label: "it's <b>escaped</b>", Icon: render.HTML("⚙")}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="user-menu" data-cui-comp="ui-menu"><summary aria-controls="user-menu-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Account<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-hui-menu-panel="" id="user-menu-panel" role="menu"><a class="fui-menu__item" data-cui-internal="" href="/me" role="menuitem" tabindex="-1"><span class="fui-menu__label">Profile</span></a><hr class="fui-menu__sep" data-cui-internal="" role="separator"><button class="fui-menu__item" role="menuitem" tabindex="-1" type="button"><span aria-hidden="true" class="fui-menu__icon">⚙</span><span class="fui-menu__label" data-cui-internal="">it&#39;s &lt;b&gt;escaped&lt;/b&gt;</span></button></div></details>`,
	},
	{
		name: "trigger-html-position-classes",
		cfg: ui.MenuConfig{
			TriggerHTML: render.HTML(`<svg class="icon"></svg>`), Position: ui.MenuTopEnd, TriggerClass: `trig'ger`, PanelClass: `pan'el`,
			ExtraAttrs: map[string]string{"data-root": "yes", "id": "smuggled-root"},
			Items:      []ui.MenuItem{{Label: "Settings"}},
		},
		want: `<details class="fui-menu fui-menu--top-end" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-6db4093c" data-root="yes" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-6db4093c-panel" aria-haspopup="menu" class="fui-menu__trigger trig&#39;ger"><svg class="icon"></svg></summary><div class="fui-menu__panel pan&#39;el" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-6db4093c-panel" role="menu"><button class="fui-menu__item" role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">Settings</span></button></div></details>`,
	},
	{
		name: "position-bottom-end",
		cfg:  ui.MenuConfig{Label: "P", Items: []ui.MenuItem{{Label: "a"}}, Position: ui.MenuBottomEnd},
		want: `<details class="fui-menu fui-menu--bottom-end" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-c65b0be2" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-c65b0be2-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">P<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-c65b0be2-panel" role="menu"><button class="fui-menu__item" role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">a</span></button></div></details>`,
	},
	{
		name: "submenu-with-radio-children",
		cfg: ui.MenuConfig{Label: "Account", Items: []ui.MenuItem{
			{Label: "Profile", Href: "/me"},
			{Label: "Palette", Children: []ui.MenuItem{{Label: "Light", Radio: "theme"}, {Label: "Dark", Radio: "theme", Checked: true}}},
		}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="hui-menu-cc40fdbe" data-cui-comp="ui-menu"><summary aria-controls="hui-menu-cc40fdbe-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">Account<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="hui-menu-cc40fdbe-panel" role="menu"><a class="fui-menu__item" href="/me" role="menuitem" tabindex="-1"><span class="fui-menu__label">Profile</span></a><details class="fui-menu__sub" data-hui-disclosure="" data-hui-menu="hui-menu-cc40fdbe-panel-sub-1"><summary aria-controls="hui-menu-cc40fdbe-panel-sub-1-panel" aria-haspopup="menu" class="fui-menu__item fui-menu__item--hassub" role="menuitem" tabindex="-1"><span class="fui-menu__label">Palette</span></summary><div class="fui-menu__panel" data-hui-menu-panel="" id="hui-menu-cc40fdbe-panel-sub-1-panel" role="menu"><button aria-checked="false" class="fui-menu__item" data-hui-menu-radio="theme" role="menuitemradio" tabindex="-1" type="button"><span class="fui-menu__label">Light</span></button><button aria-checked="true" class="fui-menu__item" data-hui-menu-radio="theme" role="menuitemradio" tabindex="-1" type="button"><span class="fui-menu__label">Dark</span></button></div></details></div></details>`,
	},
	{
		name: "radio-group",
		cfg:  ui.MenuConfig{ID: "view-menu", Label: "View", Items: []ui.MenuItem{{Label: "Compact", Radio: "density", Checked: true}, {Label: "Cozy", Radio: "density", RPC: "/api/density", RPCMethod: "POST"}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="view-menu" data-cui-comp="ui-menu"><summary aria-controls="view-menu-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">View<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="view-menu-panel" role="menu"><button aria-checked="true" class="fui-menu__item" data-hui-menu-radio="density" role="menuitemradio" tabindex="-1" type="button"><span class="fui-menu__label">Compact</span></button><button aria-checked="false" class="fui-menu__item" data-cui-rpc="/api/density" data-cui-rpc-method="POST" data-hui-menu-radio="density" role="menuitemradio" tabindex="-1" type="button"><span class="fui-menu__label">Cozy</span></button></div></details>`,
	},
	{
		name: "disabled-radio",
		cfg:  ui.MenuConfig{ID: "view-menu", Label: "View", Items: []ui.MenuItem{{Label: "Compact", Radio: "density", Disabled: true}}},
		want: `<details class="fui-menu fui-menu--bottom-start" data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="view-menu" data-cui-comp="ui-menu"><summary aria-controls="view-menu-panel" aria-haspopup="menu" class="fui-menu__trigger" data-cui-internal="">View<span aria-hidden="true" class="fui-menu__caret">▾</span></summary><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="view-menu-panel" role="menu"><button aria-checked="false" aria-disabled="true" class="fui-menu__item fui-menu__item--disabled" data-hui-menu-radio="density" disabled="" role="menuitemradio" tabindex="-1" type="button"><span class="fui-menu__label">Compact</span></button></div></details>`,
	},
}

func TestMenuItemIDEmittedOnRows(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Account", Items: []ui.MenuItem{
		{Label: "Help mode", ID: "help-toggle"},
		{Label: "Profile", ID: "profile-link", Href: "/me"},
		{Label: "Delete", ID: "del", RPC: "/api/del", RPCMethod: "DELETE", Danger: true, Disabled: true},
	}}))
	mustContainS(t, out, `<button class="fui-menu__item" id="help-toggle" role="menuitem" tabindex="-1" type="button">`, `<a class="fui-menu__item" href="/me" id="profile-link" role="menuitem" tabindex="-1">`, `<button aria-disabled="true" class="fui-menu__item fui-menu__item--danger fui-menu__item--disabled" data-cui-rpc="/api/del" data-cui-rpc-method="DELETE" disabled="" id="del" role="menuitem" tabindex="-1" type="button">`)
	if n := strings.Count(out, `id="`); n != 4 { // 3 rows + the panel div
		t.Errorf("got %d id attributes, want 4 (3 rows + panel):\n%s", n, out)
	}
}

func TestMenuItemIDEscaped(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "x", Items: []ui.MenuItem{{Label: "Evil", ID: `a'b<c>"d" id="x`}}}))
	mustContainS(t, out, `id="a&#39;b&lt;c&gt;&quot;d&quot; id=&quot;x"`)
	mustNotContainS(t, out, `id="a'b`)
}

func TestMenuItemExtraAttrsIDStillDropped(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{Label: "Edit", ID: "real-id", ExtraAttrs: map[string]string{"id": "smuggled", "ID": "smuggled2", "Id": "smuggled3"}}}}))
	mustContainS(t, out, `id="real-id"`)
	mustNotContainS(t, out, "smuggled")
	if n := strings.Count(out, `id="`); n != 2 { // the row + the panel div
		t.Errorf("got %d id attributes, want 2 (row + panel):\n%s", n, out)
	}
}

func TestMenuSubmenuMarkup(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{ID: "acct", Label: "Account", Items: []ui.MenuItem{
		{Label: "Profile"},
		{Label: "Palette", ID: "palette-row", Children: []ui.MenuItem{{Label: "Light"}, {Separator: true}, {Label: "Dark", ID: "dark-row"}}},
	}}))
	mustContainS(t, out, `<details class="fui-menu__sub" data-hui-disclosure="" data-hui-menu="acct-panel-sub-1">`, `<summary aria-controls="acct-panel-sub-1-panel" aria-haspopup="menu" class="fui-menu__item fui-menu__item--hassub" id="palette-row" role="menuitem" tabindex="-1">`, `<div class="fui-menu__panel" data-hui-menu-panel="" id="acct-panel-sub-1-panel" role="menu">`, `<button class="fui-menu__item" id="dark-row" role="menuitem" tabindex="-1" type="button">`, `<hr class="fui-menu__sep" role="separator">`)
	mustCount(t, out, `role="menu"`, 2)
}

func TestMenuSubmenuExtraAttrsDropsIDAtDepth(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "A", Items: []ui.MenuItem{
		{Label: "Sub", ID: "real-sub", Children: []ui.MenuItem{{Label: "Inner", ID: "real-inner", ExtraAttrs: map[string]string{"id": "smuggled"}}}, ExtraAttrs: map[string]string{"id": "smuggled-outer"}},
	}}))
	mustContainS(t, out, `<summary aria-controls="hui-menu-67e18b9e-panel-sub-0-panel" aria-haspopup="menu" class="fui-menu__item fui-menu__item--hassub" id="real-sub"`, `id="real-inner"`)
	mustNotContainS(t, out, "smuggled")
}

func TestMenuDisabledParentRendersInertChildrenPresent(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "A", Items: []ui.MenuItem{{Label: "Locked", Disabled: true, Children: []ui.MenuItem{{Label: "Inner"}}}}}))
	mustContainS(t, out, `fui-menu__item--disabled`, `aria-controls="hui-menu-912b70c2-panel-sub-0-panel" aria-disabled="true"`, `<span class="fui-menu__label">Inner</span>`)
	mustNotContainS(t, out, `<summary aria-haspopup="menu" aria-controls="NOPE`)
}

func TestMenuItemRadioWithChildrenPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic on Radio + Children")
		}
	}()
	_ = ui.Menu(ui.MenuConfig{Label: "x", Items: []ui.MenuItem{{Label: "Bad", Radio: "theme", Children: []ui.MenuItem{{Label: "Inner"}}}}})
}

func TestMenuItemChildrenWithActionPanics(t *testing.T) {
	t.Parallel()
	for name, it := range map[string]ui.MenuItem{
		"href": {Label: "Bad", Href: "/x", Children: []ui.MenuItem{{Label: "Inner"}}},
		"rpc":  {Label: "Bad", RPC: "/api/x", Children: []ui.MenuItem{{Label: "Inner"}}},
	} {
		caught := func() (r any) {
			defer func() { r = recover() }()
			_ = ui.Menu(ui.MenuConfig{Label: "x", Items: []ui.MenuItem{it}})
			return nil
		}()
		mustTrue(t, caught != nil, "%s: expected panic on Children + action", name)
	}
}

func TestMenuRadioRows(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Theme", Items: []ui.MenuItem{
		{Label: "Light", Radio: "theme"},
		{Label: "Dark", Radio: "theme", Checked: true, Icon: render.HTML("◐")},
		{Label: "Plain"},                // mixed panel: radio rows + plain row coexist
		{Label: "Ghost", Checked: true}, // Checked without Radio: inert
	}}))
	mustContainS(t, out, `aria-checked="false" class="fui-menu__item" data-cui-internal="" data-hui-menu-radio="theme" role="menuitemradio"`, `aria-checked="true" class="fui-menu__item" data-hui-menu-radio="theme" role="menuitemradio"`, `<span class="fui-menu__label" data-cui-internal="">Dark</span>`, `role="menuitem" tabindex="-1" type="button"><span class="fui-menu__label">Ghost</span>`)
	mustCount(t, out, `aria-checked`, 2)
}

func TestMenuRadioExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Theme", Items: []ui.MenuItem{{Label: "Light", Radio: "theme", ExtraAttrs: map[string]string{"aria-checked": "true", "data-hui-menu-radio": "evil", "data-test": "ok"}}}}))
	mustContainS(t, out, `aria-checked="false" class="fui-menu__item" data-hui-menu-radio="theme"`, `data-test="ok"`)
	mustNotContainS(t, out, "evil")
}

func TestMenuPlainRowExtraAttrsCannotSmuggleAriaChecked(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{
		Label: "Edit", Checked: true, // inert without Radio, like Confirm without RPC
		ExtraAttrs: map[string]string{"aria-checked": "true", "data-test": "ok"},
	}}}))
	mustNotContainS(t, out, "aria-checked")
	mustContainS(t, out, `data-test="ok"`)
}

func TestMenuItemIDIgnoredOnSeparator(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "Actions", Items: []ui.MenuItem{{Separator: true, ID: "sep-id", Label: "also ignored"}}}))
	mustContainS(t, out, `<hr class="fui-menu__sep" role="separator">`)
	mustNotContainS(t, out, "sep-id", "also ignored")
}

func TestMenuActionRowMarkup(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{
		ID: "acts", Label: "Acts",
		Items: []ui.MenuItem{{
			Label: "Stop Impersonating", ID: "stop-imp",
			Action: &ui.MenuAction{Path: "/admin/stop-impersonating", Fields: map[string]string{"csrf": "tok-1"}},
		}},
	}))
	mustContainS(t, out, `<form action="/admin/stop-impersonating" class="fui-menu__form" method="POST" role="none">`, `<input name="csrf" type="hidden" value="tok-1">`, `<button class="fui-menu__item" id="stop-imp" role="menuitem" tabindex="-1" type="submit">`, `<span class="fui-menu__label">Stop Impersonating</span></button></form>`)
}

func TestMenuActionWithoutFieldsPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "no-Fields Action without Unsafe must panic")
		if msg, ok := r.(string); ok && !strings.Contains(msg, "CSRF") {
			t.Errorf("panic should name the CSRF contract, got: %v", r)
		}
	}()
	_ = ui.Menu(ui.MenuConfig{Label: "m", Items: []ui.MenuItem{{Label: "x", Action: &ui.MenuAction{Path: "/go"}}}})
}

func TestMenuActionUnsafeExplicit(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{Label: "m", Items: []ui.MenuItem{{Label: "x", Action: &ui.MenuAction{Path: "/go", Unsafe: true}}}}))
	if !strings.Contains(out, `action="/go"`) || strings.Contains(out, `type="hidden"`) {
		t.Fatal("Unsafe action should render a bare form")
	}
}

func TestMenuActionWithHrefPanics(t *testing.T) {
	t.Parallel()
	defer func() { _ = recover() }()
	_ = ui.Menu(ui.MenuConfig{Label: "m", Items: []ui.MenuItem{{Label: "x", Href: "/a", Action: &ui.MenuAction{Path: "/b", Fields: map[string]string{"t": "1"}}}}})
	t.Fatal("Action + Href must panic")
}

const triggerBtn = `<button type="button" class="rounded-full">Open user menu</button>`

func triggerMenu(cfg ui.MenuConfig) render.HTML {
	if cfg.TriggerElement == "" {
		cfg.TriggerElement = render.HTML(triggerBtn)
	}
	if len(cfg.Items) == 0 {
		cfg.Items = []ui.MenuItem{{Label: "Profile", Href: "/me"}}
	}
	return ui.Menu(cfg)
}

func TestMenuTriggerElementMarkup(t *testing.T) {
	t.Parallel()
	out := string(triggerMenu(ui.MenuConfig{ID: "um"}))
	mustContainS(t, out, `<div class="fui-menu fui-menu--bottom-start" data-cui-comp="ui-menu">`, `<div data-hui-menu-trigger="um" role="presentation">`+triggerBtn+`</div>`, `<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="um">`, `<div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="um-panel" role="menu">`, `role="menuitem"`)
	mustNotContainS(t, out, "<summary class=\"fui-menu__trigger\"")
	wrapperAt := strings.Index(out, `data-hui-menu-trigger="um"`)
	detailsAt := strings.Index(out, `<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="um">`)
	failIf(t, wrapperAt < 0 || detailsAt < 0 || wrapperAt > detailsAt, "wrapper must precede the details sibling:\n%s", out)
}

func TestMenuTriggerElementNoNesting(t *testing.T) {
	t.Parallel()
	out := string(triggerMenu(ui.MenuConfig{ID: "um"}))
	btnAt := strings.Index(out, `<button type="button" class="rounded-full">`)
	endAt := strings.Index(out, `</button>`)
	fatalIf(t, btnAt < 0 || endAt < 0, "caller button not rendered verbatim:\n%s", out)
	if slice := out[btnAt:endAt]; strings.Contains(slice, "<summary") || strings.Contains(slice, "<details") {
		t.Errorf("caller button nested inside another element's markup: %q", slice)
	}
}

func TestMenuTriggerElementOverridesLabelAndHTML(t *testing.T) {
	t.Parallel()
	out := string(ui.Menu(ui.MenuConfig{
		ID: "um", Label: "Actions", TriggerHTML: render.HTML(`<em>old</em>`), TriggerElement: render.HTML(triggerBtn),
		Items: []ui.MenuItem{{Label: "Profile"}},
	}))
	mustContainS(t, out, triggerBtn)
	mustNotContainS(t, out, ">Actions<", "fui-menu__trigger", "<em>old</em>", "fui-menu__caret")
}

func TestMenuTriggerIDEscaped(t *testing.T) {
	t.Parallel()
	out := string(triggerMenu(ui.MenuConfig{ID: `it's "x"`}))
	mustContainS(t, out, `data-hui-menu-trigger="it&#39;s &quot;x&quot;"`, `data-hui-menu="it&#39;s &quot;x&quot;"`)
	mustNotContainS(t, out, `it's`, `"x"`)
}

func TestMenuTriggerAutoIDIncludesTrigger(t *testing.T) {
	t.Parallel()
	items := []ui.MenuItem{{Label: "x"}}
	a := string(ui.Menu(ui.MenuConfig{TriggerElement: render.HTML(`<button type="button" class="a">A</button>`), Items: items}))
	b := string(ui.Menu(ui.MenuConfig{TriggerElement: render.HTML(`<button type="button" class="b">B</button>`), Items: items}))
	idA := menuTriggerID(t, a)
	idB := menuTriggerID(t, b)
	fatalIf(t, idA == "" || idB == "", "auto id not emitted:\n%s\n%s", a, b)
	fatalIf(t, idA == idB, "identical items + different triggers collided on %q — the second trigger would toggle the first menu", idA)
	for _, out := range []string{a, b} {
		mustContainS(t, out, `data-hui-menu="`+menuTriggerID(t, out)+`"`)
	}
}

func menuTriggerID(t *testing.T, out string) string {
	t.Helper()
	const marker = `data-hui-menu-trigger="`
	i := strings.Index(out, marker)
	if i < 0 {
		return ""
	}
	rest := out[i+len(marker):]
	j := strings.Index(rest, `"`)
	fatalIf(t, j < 0, "unterminated data-hui-menu-trigger in:\n%s", out)
	return rest[:j]
}

func TestMenuTriggerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	out := string(triggerMenu(ui.MenuConfig{ID: "um", ExtraAttrs: map[string]string{"data-test": "hook", "data-hui-menu": "smuggled", "id": "smuggled"}}))
	root := out[:strings.Index(out, ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	mustNotContainS(t, root, "smuggled")
}

func TestMenuTriggerGoldenBytes(t *testing.T) {
	t.Parallel()
	got := string(ui.Menu(ui.MenuConfig{
		ID: "um", TriggerElement: render.HTML(`<button type="button" class="rounded-full">Open user menu</button>`),
		Items: []ui.MenuItem{{Label: "Profile", Href: "/me"}, {Label: "Palette", Children: []ui.MenuItem{{Label: "Dark", Radio: "theme", Checked: true}}}},
	}))
	want := `<div class="fui-menu fui-menu--bottom-start" data-cui-comp="ui-menu"><div data-hui-menu-trigger="um" role="presentation"><button type="button" class="rounded-full">Open user menu</button></div><details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="um"><div class="fui-menu__panel" data-cui-internal="" data-hui-menu-panel="" id="um-panel" role="menu"><a class="fui-menu__item" href="/me" role="menuitem" tabindex="-1"><span class="fui-menu__label">Profile</span></a><details class="fui-menu__sub" data-hui-disclosure="" data-hui-menu="um-panel-sub-1"><summary aria-controls="um-panel-sub-1-panel" aria-haspopup="menu" class="fui-menu__item fui-menu__item--hassub" role="menuitem" tabindex="-1"><span class="fui-menu__label">Palette</span></summary><div class="fui-menu__panel" data-hui-menu-panel="" id="um-panel-sub-1-panel" role="menu"><button aria-checked="true" class="fui-menu__item" data-hui-menu-radio="theme" role="menuitemradio" tabindex="-1" type="button"><span class="fui-menu__label">Dark</span></button></div></details></div></details></div>`
	mustTrue(t, got == want, "trigger menu bytes drifted:\n--got--\n%s\n--want--\n%s", got, want)
}

func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("ui_ext_test."+key, s)
}

var scatterPoint = regexp.MustCompile(`<circle cx="([-0-9.]+)" cy="([-0-9.]+)" r="4" class="fui-scatter-chart__point[^"]*"`)

func TestScatterPlotsEachPoint(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{
		{Name: "Plans", Points: []ui.ScatterPoint{{X: 1, Y: 2, Label: "Basic"}, {X: 3, Y: 4}}},
		{Name: "Trials", Points: []ui.ScatterPoint{{X: 5, Y: 6}}},
	}}))
	if got := len(scatterPoint.FindAllString(h, -1)); got != 3 {
		t.Fatalf("drew %d points, want 3: %s", got, h)
	}
	mustContainS(t, h, "<title>Plans: Basic (1, 2)</title>", "<title>Plans: (3, 4)</title>", "<title>Trials: (5, 6)</title>")
}

func TestScatterPlacesPointsOnAxes(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Width: 200, Height: 100, Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 0, Y: 0}, {X: 10, Y: 10}}}}}))
	m := scatterPoint.FindAllStringSubmatch(h, -1)
	fatalIf(t, len(m) != 2, "want 2 points: %s", h)
	failIf(t, m[0][1] != "36" || m[0][2] != "80" || m[1][1] != "192" || m[1][2] != "8", "points at (%s,%s) and (%s,%s), want (36,80) and (192,8)", m[0][1], m[0][2], m[1][1], m[1][2])
}

func TestScatterTicksSpanNegatives(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: -3, Y: 1}, {X: 7, Y: 2}}}}}))
	mustContainS(t, h, ">-5</text>", ">0</text>", ">7.5</text>")
}

func TestScatterSameValuesDrawSafely(t *testing.T) {
	t.Parallel()
	for _, pts := range [][]ui.ScatterPoint{{{X: 5, Y: 5}}, {{X: 0, Y: 0}, {X: 0, Y: 0}}} {
		h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: pts}}}))
		failIf(t, strings.Contains(h, "NaN") || strings.Contains(h, "Inf") || len(scatterPoint.FindAllString(h, -1)) != len(pts), "points %v drew badly: %s", pts, h)
	}
}

func TestScatterSkipsNonFinite(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: 1}, {X: math.NaN(), Y: 2}, {X: 3, Y: math.Inf(1)}}}}}))
	mustCount(t, h, "<circle", 1)
	mustNotContainS(t, h, "NaN", "Inf")
	for _, cfg := range []ui.ScatterChartConfig{{}, {Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: math.NaN(), Y: 1}}}}}} {
		mustContainS(t, string(ui.ScatterChart(cfg)), `data-cui-comp="ui-chart-empty"`)
	}
}

func TestScatterColorFallsBack(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{
		{Name: "a", Color: "danger", Points: []ui.ScatterPoint{{X: 1, Y: 1}}},
		{Name: "b", Color: "#ff0000", Points: []ui.ScatterPoint{{X: 2, Y: 2}}},
		{Name: "c", Color: "tomato", Points: []ui.ScatterPoint{{X: 3, Y: 3}}},
	}}))
	if !classTokenPresent(h, "fui-scatter-chart__point--danger") || !strings.Contains(h, `fill="#ff0000"`) {
		t.Errorf("palette or CSS color not honored: %s", h)
	}
	mustNotContainS(t, h, `fill="tomato"`)
}

func TestScatterTinyChartKeepsPlot(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Width: 20, Height: 20, XLabel: "x", YLabel: "y", ShowLegend: true,
		Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: 1}, {X: 2, Y: 2}}}}}))
	m := regexp.MustCompile(`<line x1="([-0-9.]+)" y1="([-0-9.]+)" x2="([-0-9.]+)" y2="([-0-9.]+)" class="fui-scatter-chart__axis"`).FindAllStringSubmatch(h, -1)
	fatalIf(t, len(m) != 2, "want 2 axis lines: %s", h)
	n := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
	if w, ht := n(m[0][3])-n(m[0][1]), n(m[1][4])-n(m[1][2]); w != 8 || ht != 8 {
		t.Errorf("plot is %v×%v, want 8×8", w, ht)
	}
}

func TestScatterNeedsSeriesName(t *testing.T) {
	t.Parallel()
	mustPanic(t, "expected panic", func() {
		ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Points: []ui.ScatterPoint{{X: 1, Y: 1}}}}})
	})
}

func TestScatterNamedByLabelledBy(t *testing.T) {
	t.Parallel()
	pts := []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: 1}}}}
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: pts, LabelledBy: "t1", XLabel: "Seats", YLabel: "MRR"}))
	failIf(t, attrOf(t, h, "role") != "img" || attrOf(t, h, "aria-labelledby") != "t1", "labelled chart not a named image: %s", h)
	mustContainS(t, h, ">Seats</text>", ">MRR</text>")
	h = string(ui.ScatterChart(ui.ScatterChartConfig{Series: pts}))
	mustTrue(t, attrOf(t, h, "aria-hidden") == "true", "unlabelled chart not hidden: %s", h)
}

func checkScatterHugeCase(t *testing.T, pts []ui.ScatterPoint) {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		done <- string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: pts}}}))
	}()
	select {
	case h := <-done:
		failIf(t, strings.Contains(h, "NaN") || strings.Contains(h, "Inf") || strings.Count(h, "<circle") != 2, "points %v drew badly: %s", pts, h)
		if pts[0].X < 1e308 && pts[1].X < 1e308 {
			assertUniqueMatches(t, scatterXTick.FindAllStringSubmatch(h, -1), 1, "X ticks")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("points %v never finished", pts)
	}
}

func assertUniqueMatches(t *testing.T, matches [][]string, idx int, label string) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range matches {
		mustTrue(t, !seen[m[idx]], "%s repeat %q", label, m[idx])
		seen[m[idx]] = true
	}
}

func TestScatterHugeValuesFinish(t *testing.T) {
	for _, pts := range [][]ui.ScatterPoint{
		{{X: 1e17, Y: 100}, {X: 1e17 + 32, Y: 200}},
		{{X: -1e308, Y: 1e308}, {X: 1e308, Y: -1e308}},
		{{X: 1, Y: 100}, {X: math.Nextafter(1, 2), Y: 200}},
		{{X: 0, Y: 100}, {X: 1e-323, Y: 200}},
	} {
		checkScatterHugeCase(t, pts)
	}
}

var scatterXTick = regexp.MustCompile(`class="fui-scatter-chart__tick" data-cui-internal="" text-anchor="(?:middle|end)">([^<]*)</text>`)

var scatterTick = regexp.MustCompile(`<text x="([-0-9.]+)" y="[-0-9.]+" class="fui-scatter-chart__tick" data-cui-internal="" text-anchor="end">([^<]*)<`)

func checkScatterTickLabels(t *testing.T, ys []float64) {
	t.Helper()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: ys[0]}, {X: 2, Y: ys[1]}}}}}))
	matches := scatterTick.FindAllStringSubmatch(h, -1)
	assertUniqueMatches(t, matches, 2, fmt.Sprintf("ticks for %v", ys))
	mustTrue(t, len(matches) >= 3, "ticks for %v: got %d", ys, len(matches))
	gutterX := scatterTick.FindStringSubmatch(h)[1]
	var vals []float64
	for _, m := range matches {
		v, err := strconv.ParseFloat(m[2], 64)
		fatalIf(t, err != nil, "tick %q: %v", m[2], err)
		if m[1] == gutterX {
			vals = append(vals, v)
		}
		failIf(t, len(m[2]) > 12 || strings.Contains(m[2], "NaN") || strings.Contains(m[2], "Inf"), "ticks for %v print %q", ys, m[2])
	}
	for i := 2; i < len(vals); i++ {
		if gap, first := vals[i]-vals[i-1], vals[1]-vals[0]; math.Abs(gap-first) > 1e-9*math.Abs(first) {
			t.Errorf("ticks for %v read unevenly: %v", ys, vals)
			return
		}
	}
}

func TestScatterTickLabelsDiffer(t *testing.T) {
	for _, ys := range [][]float64{{0.01, 0.03}, {0, 0.004}, {0, 1e-310}, {0, 1e300}, {1e-7, 1.0001e-7}} {
		checkScatterTickLabels(t, ys)
	}
	h := string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 0.0025, Y: 1}}}}}))
	mustContainS(t, h, "<title>s: (0.0025, 1)</title>")
	h = string(ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: math.Copysign(0, -1)}, {X: 2, Y: 6e9}}}}}))
	mustContainS(t, h, ">0</text>", ">6e+09</text>")
	mustNotContainS(t, h, "-0")
}

func TestScatterGutterFitsLabels(t *testing.T) {
	t.Parallel()
	h := string(ui.ScatterChart(ui.ScatterChartConfig{YLabel: "MRR", Series: []ui.ScatterSeries{{Name: "s", Points: []ui.ScatterPoint{{X: 1, Y: 100}, {X: 2, Y: 12500}}}}}))
	for _, m := range scatterTick.FindAllStringSubmatch(h, -1) {
		x, _ := strconv.ParseFloat(m[1], 64)
		if start := x - float64(len(m[2]))*7; start < 18 {
			t.Errorf("tick %q starts at x=%v, inside the Y title", m[2], start)
		}
	}
}

var scatterLegend = regexp.MustCompile(`<text x="([-0-9.]+)" y="([-0-9.]+)" class="fui-scatter-chart__legend"[^>]*>([^<]*)<`)

func TestScatterLegendWraps(t *testing.T) {
	t.Parallel()
	var series []ui.ScatterSeries
	for i, name := range []string{"Enterprise annual", "Enterprise monthly", "Team annual", "Team monthly", "Starter"} {
		series = append(series, ui.ScatterSeries{Name: name, Points: []ui.ScatterPoint{{X: float64(i), Y: float64(i)}}})
	}
	h := string(ui.ScatterChart(ui.ScatterChartConfig{ShowLegend: true, Series: series}))
	height, _ := strconv.ParseFloat(attrOf(t, h, "height"), 64)
	rows := map[string]bool{}
	for _, m := range scatterLegend.FindAllStringSubmatch(h, -1) {
		x, _ := strconv.ParseFloat(m[1], 64)
		y, _ := strconv.ParseFloat(m[2], 64)
		if end := x + float64(len([]rune(m[3])))*7; end > 360 || y > height {
			t.Errorf("legend %q ends at (%v, %v), outside 360×%v", m[3], end, y, height)
		}
		rows[m[2]] = true
	}
	mustTrue(t, len(rows) >= 2, "legend did not wrap: %s", h)
	top := height
	for _, m := range scatterLegend.FindAllStringSubmatch(h, -1) {
		y, _ := strconv.ParseFloat(m[2], 64)
		top = min(top, y-12)
	}
	plotted := regexp.MustCompile(`<circle cx="[-0-9.]+" cy="([-0-9.]+)" r="4" class="[^"]*"[^>]*><title>`)
	for _, m := range plotted.FindAllStringSubmatch(h, -1) {
		if cy, _ := strconv.ParseFloat(m[1], 64); cy+4 > top {
			t.Errorf("point at cy=%v runs into the legend at %v", cy, top)
		}
	}
	ticks := regexp.MustCompile(`y="([-0-9.]+)" class="fui-scatter-chart__tick"`)
	for _, m := range ticks.FindAllStringSubmatch(h, -1) {
		if y, _ := strconv.ParseFloat(m[1], 64); y > top {
			t.Errorf("tick label at y=%v runs into the legend at %v", y, top)
		}
	}
	axis := regexp.MustCompile(`<line x1="[-0-9.]+" y1="([-0-9.]+)"[^>]*class="fui-scatter-chart__axis"`)
	plotBottom := func(name string) string {
		h := string(ui.ScatterChart(ui.ScatterChartConfig{ShowLegend: true, Series: []ui.ScatterSeries{{Name: name, Points: []ui.ScatterPoint{{X: 1, Y: 1}}}}}))
		return axis.FindStringSubmatch(h)[1]
	}
	if long, short := plotBottom(strings.Repeat("Long series name ", 4)), plotBottom("s"); long != short {
		t.Errorf("one long entry took a second legend line: plot bottom %s, want %s", long, short)
	}
}

func TestSidebarCountEndsTheRow(t *testing.T) {
	t.Parallel()
	out := string(component.RenderComponent(ui.Sidebar(ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "Invoices", Href: "/invoices", Count: render.Text("12")}}})))
	mustContainS(t, out, `Invoices</span><span class="fui-sidebar__count">12</span></a>`)
}

func TestSidebarRendersInlineAndHamburger(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Title:       "App",
		Items:       []ui.SidebarItem{{Label: "Dashboard", Href: "/"}, {Label: "Customers", Href: "/customers"}},
		CurrentPath: "/customers",
	})
	out := string(c.Render())
	mustContainS(t, out, `data-cui-comp="ui-sidebar"`, `fui-sidebar--persistent`, `data-cui-open="ui-sidebar-drawer"`, `aria-label="Open navigation"`, `<h2 class="fui-sidebar__title">App</h2>`, `href="/customers"`, `aria-current="page"`)
}

func TestSidebarNestedItemsUseDisclosure(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Items:       []ui.SidebarItem{{Label: "Settings", Children: []ui.SidebarItem{{Label: "Profile", Href: "/settings/profile"}, {Label: "Team", Href: "/settings/team"}}}},
		CurrentPath: "/settings/profile",
	})
	out := string(c.Render())
	mustContainS(t, out, `<details class="fui-sidebar__group" data-hui-disclosure="" data-hui-disclosure-persist="ui-sidebar-drawer-inline-g1" open="">`, `>Settings</span></summary>`, `href="/settings/profile"`, `aria-current="page"`)
}

func TestSidebarBodyExposesSharedContent(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{NavLabel: "Workspace", Items: []ui.SidebarItem{{Label: "Home", Href: "/"}}}
	body := string(ui.SidebarBody(cfg))
	mustContainS(t, body, `aria-label="Workspace"`, `class="fui-sidebar__nav"`)
	mustNotContainS(t, body, "data-cui-open")
}

func TestSidebarSuppressDrawerTrigger(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "x", Href: "/"}}, SuppressDrawerTrigger: true})
	out := string(c.Render())
	mustNotContainS(t, out, `data-cui-open=`)
}

func TestSidebarCollapsibleEmitsPersistedToggleContract(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Variant: ui.SidebarCollapsible, DrawerName: "workspace-nav", CollapseStorageKey: "app.sidebar.collapsed",
		Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	})
	out := string(c.Render())
	mustContainS(t, out, `fui-sidebar--collapsible`, `data-hui-sidebar-storage="app.sidebar.collapsed"`, `data-hui-sidebar-toggle`, `aria-controls="workspace-nav-inline"`, `aria-expanded="true"`, `aria-label="Collapse navigation"`, `fui-sidebar__icon--fallback`)
}

func TestSidebarCollapsibleAutoMatchesLegacyBytes(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{Variant: ui.SidebarCollapsible, DrawerName: "workspace-nav", Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}}}).Render())
	mustContainS(t, out, `data-hui-sidebar-collapse="auto" data-hui-sidebar-storage="gofastr.sidebar.workspace-nav.collapsed"`)
	mustNotContainS(t, out, "data-collapsed")
	want := `<button aria-controls="workspace-nav-inline" aria-expanded="true" aria-label="Collapse navigation" ` +
		`class="fui-sidebar__collapse" data-hui-sidebar-collapse-label="Collapse navigation" ` +
		`data-hui-sidebar-expand-label="Expand navigation" data-hui-sidebar-toggle="" type="button">` +
		`<span aria-hidden="true"><svg `
	mustContainS(t, out, want)
	if i, j := strings.Index(out, "</nav>"), strings.Index(out, "fui-sidebar__collapse"); i < 0 || j < i {
		t.Errorf("the collapse toggle sits above the list:\n%s", out)
	}
	mustContainS(t, out, `<span class="fui-sidebar__label">Collapse</span></button>`)
}

func TestSidebarServerCollapsedRendersRailState(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant: ui.SidebarCollapsible, DrawerName: "workspace-nav", Collapse: ui.SidebarCollapseCollapsed,
		Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	mustContainS(t, out, `data-collapsed="true"`)
	mustNotContainS(t, out, "data-hui-sidebar-storage")
	want := `aria-expanded="false" aria-label="Expand navigation"`
	mustContainS(t, out, want)
}

func TestSidebarServerExpandedRendersColumnState(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant: ui.SidebarCollapsible, DrawerName: "workspace-nav", Collapse: ui.SidebarCollapseExpanded,
		Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	mustContainS(t, out, `data-collapsed="false"`)
	mustNotContainS(t, out, "data-hui-sidebar-storage")
	mustContainS(t, out, `aria-expanded="true" aria-label="Collapse navigation"`)
}

func TestSidebarCollapseLabelsConfigurableBothStates(t *testing.T) {
	t.Parallel()
	base := ui.SidebarConfig{
		Variant: ui.SidebarCollapsible, DrawerName: "workspace-nav", CollapseLabel: "Collapse sidebar", ExpandLabel: "Expand sidebar",
		Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}
	expanded := string(ui.Sidebar(base).Render())
	mustContainS(t, expanded, `aria-expanded="true" aria-label="Collapse sidebar"`)
	base2 := base
	base2.Collapse = ui.SidebarCollapseCollapsed
	collapsed := string(ui.Sidebar(base2).Render())
	mustContainS(t, collapsed, `aria-expanded="false" aria-label="Expand sidebar"`)
	for _, want := range []string{`data-hui-sidebar-collapse-label="Collapse sidebar"`, `data-hui-sidebar-expand-label="Expand sidebar"`} {
		failIf(t, !strings.Contains(collapsed, want) || !strings.Contains(expanded, want), "custom labels must be emitted as button data attributes in both states, missing %q", want)
	}
}

func TestSidebarCollapseLabelsUseI18n(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("en", i18nui.HuiSidebarCollapse.Key(), i18n.Message{Text: "PROBE-COLLAPSE"})
	cat.Set("en", i18nui.HuiSidebarExpand.Key(), i18n.Message{Text: "PROBE-EXPAND"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "en"))
	t.Cleanup(func() { i18n.SetDefault(prev) })
	out := string(ui.Sidebar(ui.SidebarConfig{Variant: ui.SidebarCollapsible, DrawerName: "workspace-nav", Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}}}).Render())
	mustContainS(t, out, `data-hui-sidebar-collapse-label="PROBE-COLLAPSE"`, `data-hui-sidebar-expand-label="PROBE-EXPAND"`, `aria-label="PROBE-COLLAPSE"`)
}

func TestSidebarGroupButtonDialectContract(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		DrawerName: "workspace-nav", GroupMarkup: ui.SidebarGroupButton,
		Items: []ui.SidebarItem{
			{Label: "Settings", Children: []ui.SidebarItem{{Label: "Profile", Href: "/settings/profile"}}},
			{Label: "Inactive", Children: []ui.SidebarItem{{Label: "Other", Href: "/other"}}},
		},
		CurrentPath: "/settings/profile",
	}).Render())
	mustContainS(t, out, `<button aria-controls="workspace-nav-inline-g1" aria-expanded="true" class="fui-sidebar__link fui-sidebar__group-toggle" data-hui-sidebar-group-toggle="" type="button">`)
	mustContainS(t, out, `<ul class="fui-sidebar__sublist" id="workspace-nav-inline-g1">`)
	mustContainS(t, out, `aria-controls="workspace-nav-inline-g2" aria-expanded="false"`, `<ul class="fui-sidebar__sublist" hidden="" id="workspace-nav-inline-g2">`)
	mustNotContainS(t, out, "<details", "<summary")
}

func TestSidebarGroupDefaultDialectUnchanged(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{DrawerName: "workspace-nav", Items: []ui.SidebarItem{{Label: "Settings", Children: []ui.SidebarItem{{Label: "Profile", Href: "/p"}}}}}).Render())
	mustContainS(t, out, `<details class="fui-sidebar__group" data-hui-disclosure="" data-hui-disclosure-persist="workspace-nav-inline-g1">`)
	mustNotContainS(t, out, "data-hui-sidebar-group-toggle", "aria-controls=")
}

func TestSidebarGroupButtonDialectIdsDisambiguated(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{
		DrawerName: "workspace-nav", GroupMarkup: ui.SidebarGroupButton,
		Items: []ui.SidebarItem{{Label: "G", Children: []ui.SidebarItem{{Label: "C", Href: "/c"}}}},
	}
	inline := string(ui.Sidebar(cfg).Render())
	body := string(ui.SidebarBody(cfg))
	mustContainS(t, inline, `aria-controls="workspace-nav-inline-g1"`)
	mustContainS(t, body, `aria-controls="workspace-nav-body-g1"`)
}

func TestSidebarAutoHideVariantClassHook(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{Variant: ui.SidebarAutoHide, Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}}}).Render())
	mustContainS(t, out, `class="fui-sidebar fui-sidebar--auto-hide" data-hui-sidebar="" data-hui-sidebar-variant="auto-hide"`)
	mustNotContainS(t, out, "data-hui-sidebar-collapse")
}

func TestSidebarBadCollapseAndGroupMarkupPanic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		msg  string
		fn   func()
	}{
		{
			name: "collapse",
			msg:  "Sidebar unknown Collapse",
			fn: func() {
				_ = ui.Sidebar(ui.SidebarConfig{Variant: ui.SidebarCollapsible, Collapse: ui.SidebarCollapse("collpased")}).Render()
			},
		},
		{
			name: "group markup",
			msg:  "Sidebar unknown GroupMarkup",
			fn: func() {
				_ = ui.SidebarBody(ui.SidebarConfig{GroupMarkup: ui.SidebarGroupMarkup("div")})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				fatalIf(t, r == nil, "expected panic %q, got none", tc.msg)
				mustContainS(t, fmt.Sprint(r), tc.msg)
			}()
			tc.fn()
		})
	}
}

func TestSidebarOffCanvasEmitsDrawerOnlyVariant(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{Variant: ui.SidebarOffCanvas, DrawerName: "workspace-nav", Items: []ui.SidebarItem{{Label: "Dashboard", Href: "/"}}})
	out := string(c.Render())
	mustContainS(t, out, `fui-sidebar--off-canvas`, `data-cui-open="workspace-nav"`, `id="workspace-nav-inline"`)
	mustNotContainS(t, out, `data-hui-sidebar-collapse`)
}

func TestSidebarExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, variant := range map[string]ui.SidebarVariant{"persistent": ui.SidebarPersistent, "collapsible": ui.SidebarCollapsible} {
		out := string(ui.Sidebar(ui.SidebarConfig{Variant: variant, DrawerName: "x", Items: []ui.SidebarItem{{Label: "A", Href: "/a"}}, ExtraAttrs: extra}).Render())
		root := out[:strings.Index(out, ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestSidebarExtraAttrsDataCollapsedDropped(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant: ui.SidebarCollapsible, Collapse: ui.SidebarCollapseCollapsed, DrawerName: "x",
		Items:      []ui.SidebarItem{{Label: "A", Href: "/a"}},
		ExtraAttrs: map[string]string{"data-collapsed": "false"},
	}).Render())
	root := out[:strings.Index(out, ">")+1]
	if strings.Count(root, "data-collapsed") != 1 || !strings.Contains(root, `data-collapsed="true"`) {
		t.Errorf("caller data-collapsed must be dropped in favour of the component's own value:\n%s", root)
	}
}

func TestSidebarBodySingleScopedRoot(t *testing.T) {
	t.Parallel()
	out := string(ui.SidebarBody(ui.SidebarConfig{NavLabel: "Dashboard", Footer: render.HTML(`<a href="/x">x</a>`), Items: []ui.SidebarItem{{Label: "Home", Href: "/"}}}))
	if !strings.HasPrefix(out, `<div class="fui-sidebar fui-sidebar__body" data-cui-comp="ui-sidebar">`) {
		t.Fatalf("SidebarBody root missing scope: %.120s", out)
	}
	if strings.Count(out, "data-hui-sidebar\"") != 0 || strings.Count(out, "data-hui-sidebar ") != 0 {
		mustNotContainS(t, out, `data-hui-sidebar`)
	}
	mustContainS(t, out, `aria-label="Dashboard"`, `fui-sidebar__footer`, `>x</a>`)
}

func TestSidebarShellStillSingleRoot(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "Home", Href: "/"}}})
	out := string(component.RenderComponent(c))
	if got := strings.Count(out, `data-hui-sidebar=""`); got != 1 {
		t.Fatalf("full Sidebar must emit exactly one data-hui-sidebar root, got %d", got)
	}
	mustNotClass(t, out, "fui-sidebar__body")
}

func TestSidebarGroupOpenByDefault(t *testing.T) {
	t.Parallel()
	out := string(ui.SidebarBody(ui.SidebarConfig{
		GroupMarkup: ui.SidebarGroupButton,
		Items: []ui.SidebarItem{
			{Label: "Pinned", Open: true, Children: []ui.SidebarItem{{Label: "Child", Href: "/c"}}},
			{Label: "Shut", Children: []ui.SidebarItem{{Label: "Other", Href: "/o"}}},
		},
	}))
	mustContainS(t, out, `aria-expanded="true"`)
	if got := strings.Count(out, `aria-expanded="true"`); got != 1 {
		t.Fatalf("want exactly one expanded group, got %d", got)
	}
}

func TestSidebarPrependSitsBetweenTitleAndNav(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{
		Title: "Docs", Prepend: app.NewStaticComponent(render.HTML(`<select id="section"><option>Guides</option></select>`)),
		Items: []ui.SidebarItem{{Label: "Home", Href: "/"}},
	}
	for name, out := range map[string]string{"inline": string(component.RenderComponent(ui.Sidebar(cfg))), "body": string(ui.SidebarBody(cfg))} {
		title := classTokenIndex(out, "fui-sidebar__title")
		pre := strings.Index(out, `<div class="fui-sidebar__prepend"><select id="section">`)
		nav := strings.Index(out, `class="fui-sidebar__nav"`)
		failIf(t, title < 0 || pre < 0 || nav < 0 || !(title < pre && pre < nav), "%s: prepend must sit between title and nav (title=%d prepend=%d nav=%d):\n%s", name, title, pre, nav, out)
	}
	mustNotClass(t, string(ui.SidebarBody(ui.SidebarConfig{Items: cfg.Items})), "fui-sidebar__prepend")
}

func TestSidebarEmitsMatchPrefixForActiveLink(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		NavLabel: "Primary",
		Items:    []ui.SidebarItem{{Label: "Billing", Href: "/projects/billing", MatchPath: "/projects/billing"}, {Label: "Plain", Href: "/plain"}},
	}).Render())
	mustContainS(t, out, `data-cui-match-prefix="/projects/billing"`)
	mustNotContainS(t, out, `data-cui-match-prefix="/plain"`)
	mustCount(t, out, `data-cui-activelink`, 2)
}

func TestSidebarDrawerTriggerMatchesShellTrigger(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "Home", Href: "/"}}}
	trigger := string(ui.SidebarDrawerTrigger(cfg))
	mustContainS(t, trigger, `class="fui-sidebar__hamburger fui-sidebar__hamburger--persistent"`, `data-cui-open="ui-sidebar-drawer"`, `aria-label="Open navigation"`, `type="button"`)
	shell := string(ui.Sidebar(cfg).Render())
	i := strings.Index(shell, `<button`)
	j := strings.Index(shell[i:], `</button>`) + i
	mustContainS(t, shell[i:j], `fui-sidebar__hamburger--persistent`)
	cfg.NativeMobile = true
	mustContainS(t, string(ui.SidebarDrawerTrigger(cfg)), "fui-sidebar__hamburger--native")
}

func TestSidebarResolvesCurrentPathFromContext(t *testing.T) {
	t.Parallel()
	ctx := render.WithRequestPath(context.Background(), "/settings/security")
	out := string(component.RenderComponentCtx(ctx, ui.Sidebar(ui.SidebarConfig{
		Items: []ui.SidebarItem{
			{Label: "Settings", Children: []ui.SidebarItem{{Label: "Profile", Href: "/settings/profile"}, {Label: "Security", Href: "/settings/security"}}},
		},
	})))
	mustContainS(t, out, `href="/settings/security"`, `aria-current="page"`, `open=""`)
}

var (
	sliceSeedQty    = store.New("sliceseed").Int("qty", 0)
	sliceSeedTab    = store.New("sliceseed").Int("tab", 0)
	sliceSeedToggle = store.New("sliceseed").Bool("on", false)
)

var counterValueRe = regexp.MustCompile(`data-cui-signal="sliceseed\.qty"[^>]*>([^<]*)<`)

func TestCounterSliceStampsTheRequestSeed(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	sliceSeedQty.Seed(ctx, 7)
	out := string(render.SettleIDs(ctx, string(ui.Counter(ui.CounterConfig{Slice: sliceSeedQty, Ctx: ctx}))))
	m := counterValueRe.FindStringSubmatch(out)
	fatalIf(t, m == nil, "no counter value span bound to sliceseed.qty: %s", out)
	fatalIf(t, m[1] != "7", "a request that seeds 7 renders the counter as %q, want 7: first paint shows the slice default while + steps from the seed\n%s", m[1], out)
	if got := store.ResolveSeed(ctx, []string{sliceSeedQty.Name()})[sliceSeedQty.Name()]; got != 7 {
		t.Fatalf("the page seed carries %v, want 7", got)
	}
}

func TestCounterSliceWithoutSeedStampsTheDefault(t *testing.T) {
	t.Parallel()
	for name, ctx := range map[string]context.Context{"no ctx": nil, "no value bag": context.Background(), "unseeded bag": store.WithValues(context.Background())} {
		out := string(ui.Counter(ui.CounterConfig{Slice: sliceSeedQty, Ctx: ctx}))
		m := counterValueRe.FindStringSubmatch(out)
		fatalIf(t, m == nil || m[1] != "0", "%s: counter text = %v, want the default 0\n%s", name, m, out)
	}
}

func TestTabsSliceSelectsTheRequestSeed(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	sliceSeedTab.Seed(ctx, 2)
	out := string(ui.Tabs(ui.TabsConfig{Slice: sliceSeedTab, Ctx: ctx, Tabs: []ui.TabItem{{Label: "One", Content: "1"}, {Label: "Two", Content: "2"}, {Label: "Three", Content: "3"}}}))
	if !strings.Contains(out, `data-active="2"`) {
		t.Fatalf("a request that seeds tab 2 renders a strip without data-active=\"2\": the slice default won the first paint\n%s", out)
	}
	sel := regexp.MustCompile(`aria-selected="true"[^>]*data-cui-tab-index="(\d+)"|data-cui-tab-index="(\d+)"[^>]*aria-selected="true"`).FindStringSubmatch(out)
	fatalIf(t, sel == nil || (sel[1] != "2" && sel[2] != "2"), "the selected tab is %v, want index 2\n%s", sel, out)
}

func TestTabsSliceOutOfRangeSeedPaintsTabZero(t *testing.T) {
	t.Parallel()
	for _, seed := range []int{5, 3, -1} {
		ctx := store.WithValues(context.Background())
		sliceSeedTab.Seed(ctx, seed)
		out := string(ui.Tabs(ui.TabsConfig{Slice: sliceSeedTab, Ctx: ctx, Tabs: []ui.TabItem{{Label: "One", Content: "1"}, {Label: "Two", Content: "2"}, {Label: "Three", Content: "3"}}}))
		if !strings.Contains(out, `data-active="0"`) || strings.Count(out, `aria-selected="true"`) != 1 {
			t.Fatalf("seed %d: the strip does not paint tab 0 alone\n%s", seed, out)
		}
		if !regexp.MustCompile(`aria-selected="true"[^>]*data-cui-tab-index="0"`).MatchString(out) {
			t.Fatalf("seed %d: the selected tab is not index 0\n%s", seed, out)
		}
	}
}

func TestSignalToggleSliceStampsTheRequestSeed(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	sliceSeedToggle.Seed(ctx, true)
	out := string(ui.SignalToggle(ui.SignalToggleConfig{Slice: sliceSeedToggle, Ctx: ctx}))
	mustContainS(t, out, `aria-checked="true"`)
	if !strings.Contains(out, `data-cui-signal="sliceseed.on">true<`) {
		t.Fatalf("the toggle's label does not show the seeded true\n%s", out)
	}
	mustContain(t, ui.SignalToggle(ui.SignalToggleConfig{Slice: sliceSeedToggle}), `aria-checked="false"`)
}

func TestToastHeaderIsASCII(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToastSuccess(rec, "Creación guardada", "日本語 😀", 0)
	ui.AddToastSuccess(rec, "Segundo ✓", "", 0)
	h := rec.Header().Get("X-Gofastr-Toast")
	for i := 0; i < len(h); i++ {
		fatalIf(t, h[i] >= 0x80, "header byte %d is %#x, not ASCII: %q", i, h[i], h)
	}
	var got []ui.ToastTrigger
	mustNoErr(t, json.Unmarshal([]byte(h), &got))
	fatalIf(t, len(got) != 2 || got[0].Title != "Creación guardada" || got[0].Body != "日本語 😀" || got[1].Title != "Segundo ✓", "round trip = %+v", got)
}

func TestInvalidateHeaderIsASCII(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.InvalidateScreens(rec, "/café")
	h := rec.Header().Get("X-Gofastr-Invalidate")
	for i := 0; i < len(h); i++ {
		fatalIf(t, h[i] >= 0x80, "header byte %d is %#x, not ASCII: %q", i, h[i], h)
	}
	var got []string
	if err := json.Unmarshal([]byte(h), &got); err != nil || len(got) != 1 || got[0] != "/café" {
		t.Fatalf("round trip = %v (%v)", got, err)
	}
}

func TestAddToastSetsJSONArrayHeader(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToast(rec, ui.ToastTrigger{Variant: ui.StatusSuccess, Title: "Saved", Body: "Your changes are persisted.", TTL: 5000})
	h := rec.Header().Get("X-Gofastr-Toast")
	fatalIf(t, h == "", "expected X-Gofastr-Toast header to be set")
	var arr []ui.ToastTrigger
	if err := json.Unmarshal([]byte(h), &arr); err != nil {
		t.Fatalf("header should be a JSON array: %v\ngot: %s", err, h)
	}
	failIf(t, len(arr) != 1 || arr[0].Title != "Saved" || arr[0].Variant != ui.StatusSuccess || arr[0].TTL != 5000, "payload mismatch: %+v", arr)
}

func TestAddToastAccumulatesMultipleCalls(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToast(rec, ui.ToastTrigger{Title: "First", Variant: ui.StatusInfo})
	ui.AddToast(rec, ui.ToastTrigger{Title: "Second", Variant: ui.StatusDanger})
	ui.AddToast(rec, ui.ToastTrigger{Title: "Third"})
	h := rec.Header().Get("X-Gofastr-Toast")
	var arr []ui.ToastTrigger
	if err := json.Unmarshal([]byte(h), &arr); err != nil {
		t.Fatalf("invalid JSON: %v\nheader: %s", err, h)
	}
	fatalIf(t, len(arr) != 3, "want 3 triggers, got %d: %+v", len(arr), arr)
	failIf(t, arr[0].Title != "First" || arr[1].Title != "Second" || arr[2].Title != "Third", "order or content wrong: %+v", arr)
	mustTrue(t, arr[1].Variant == ui.StatusDanger, "variant on second toast: %s", arr[1].Variant)
	mustTrue(t, arr[2].Variant == ui.StatusInfo, "default variant should be info, got %s", arr[2].Variant)
}

func TestAddToastIgnoresEmptyTitle(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToast(rec, ui.ToastTrigger{Title: ""})
	mustTrue(t, rec.Header().Get("X-Gofastr-Toast") == "", "empty-title trigger should not emit a header")
}

func TestAddToastSuccessSetsHeader(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToastSuccess(rec, "Saved", "All good.", 3000)
	h := rec.Header().Get("X-Gofastr-Toast")
	if !strings.Contains(h, `"variant":"success"`) ||
		!strings.Contains(h, `"title":"Saved"`) ||
		!strings.Contains(h, `"ttl":3000`) {
		t.Errorf("AddToastSuccess payload: %s", h)
	}
}

func TestAddToastErrorIsPersistent(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToastError(rec, "Upload failed", "Retry?")
	h := rec.Header().Get("X-Gofastr-Toast")
	mustContainS(t, h, `"variant":"danger"`)
	mustNotContainS(t, h, `"ttl"`)
}

func TestToastSlotRendersEmptyContainer(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.ToastSlot("site-toasts").Render(), `data-cui-comp="ui-toast-stack"`, `data-cui-toast-stack="site-toasts"`)
}

func TestToastTemplateCarriesTheKitSkin(t *testing.T) {
	t.Parallel()
	tpl, ok := registry.Template(context.Background(), preset.ToastTemplate)
	fatalIf(t, !ok, "framework/ui registers no toast row template")
	mustContain(t, tpl, `<template data-hui-toast-dismiss-label="Dismiss: {{title}}"`, `data-hui-toast-template=""`, `data-hui-toast-glyph-success="✓"`, `data-hui-toast-variant-danger="fui-notification--danger"`, `data-hui-toast-tone-warning="Warning"`, `class="fui-toast-stack__item" data-cui-internal="" data-hui-toast-item=""`, `class="fui-notification" data-cui-comp="ui-notification" data-hui-toast=""`, `class="fui-notification__title" data-cui-internal="" data-hui-toast-title=""`, `class="fui-notification__dismiss" data-cui-internal="" data-hui-toast-dismiss="" type="button">×</button>`)
	slot := string(ui.ToastSlot("site-toasts").Render())
	mustContainS(t, slot, string(tpl))
	if !strings.HasPrefix(slot, `<div data-cui-comp="ui-toast-stack" data-cui-toast-stack="site-toasts">`) {
		t.Errorf("the stack container carries more than the kernel name and the style id; the sheet keys on data-cui-comp:\n%s", slot)
	}
}

func TestAddToastCarriesAction(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	ui.AddToast(rec, ui.ToastTrigger{Title: "2 deleted", Action: interactive.NewToastAction("Undo", interactive.Post("/api/notes/_bulk").WithBody(`{"ids":["a"]}`))})
	var list []struct {
		Action struct {
			Label string            `json:"label"`
			Attrs map[string]string `json:"attrs"`
		} `json:"action"`
	}
	if err := json.Unmarshal([]byte(rec.Header().Get("X-Gofastr-Toast")), &list); err != nil || len(list) != 1 {
		t.Fatalf("header = %q (%v)", rec.Header().Get("X-Gofastr-Toast"), err)
	}
	a := list[0].Action
	if a.Label != "Undo" || a.Attrs["data-cui-rpc"] != "/api/notes/_bulk" || a.Attrs["data-cui-rpc-body"] != `{"ids":["a"]}` {
		t.Fatalf("action = %+v", a)
	}
	plain := httptest.NewRecorder()
	ui.AddToast(plain, ui.ToastTrigger{Title: "Saved"})
	mustNotContainS(t, plain.Header().Get("X-Gofastr-Toast"), `"action"`)
}

func TestToggleGroupOptionTypesAreDistinct(t *testing.T) {
	t.Parallel()
	kind := func(option any) string {
		switch option.(type) {
		case ui.RadioGroupOption:
			return "radio"
		case ui.CheckboxGroupOption:
			return "checkbox"
		default:
			return ""
		}
	}
	mustEq(t, kind(ui.RadioGroupOption{}), "radio")
	mustEq(t, kind(ui.CheckboxGroupOption{}), "checkbox")
}

var waterfallBar = regexp.MustCompile(`<rect class="fui-waterfall__bar([^"]*)" x="([^"]*)" y="0" width="([^"]*)" height="10"/>`)

func waterfallSteps() []ui.WaterfallStep {
	return []ui.WaterfallStep{
		{Label: "GET /orders/{id}", Dur: 20 * time.Millisecond},
		{Label: "SELECT", Detail: "SELECT id FROM orders", Start: 5 * time.Millisecond, Dur: 10 * time.Millisecond, Depth: 1},
		{Label: "POST api.example.com", Start: 15 * time.Millisecond, Dur: 5 * time.Millisecond, Depth: 2, Tone: ui.WaterfallDanger},
	}
}

func TestWaterfallIsATableOfSteps(t *testing.T) {
	t.Parallel()
	h := string(ui.Waterfall(ui.WaterfallConfig{Label: "Request steps", Steps: waterfallSteps()}))
	mustContainS(t, h, `<caption class="fui-waterfall__caption">Request steps</caption>`, `<th scope="col">Step</th>`, `>Starts at</th>`, `>Took</th>`, `>Timeline</span></th>`, `<th scope="row" class="fui-waterfall__step fui-waterfall__step--d0"><span class="fui-waterfall__name">GET /orders/{id}</span></th>`, `fui-waterfall__step--d1"><span class="fui-waterfall__name">SELECT</span><span class="fui-waterfall__detail">SELECT id FROM orders</span>`, `<td class="fui-waterfall__num fui-waterfall__start">5 ms</td><td class="fui-waterfall__num">10 ms</td>`, `<td class="fui-waterfall__num fui-waterfall__start">15 ms</td><td class="fui-waterfall__num">5 ms</td>`)
	mustCount(t, h, `<svg aria-hidden="true"`, 3)
	mustNotContainS(t, h, "style=")
}

func TestWaterfallBarsSitOnTheSharedAxis(t *testing.T) {
	t.Parallel()
	bars := waterfallBar.FindAllStringSubmatch(string(ui.Waterfall(ui.WaterfallConfig{Label: "x", Steps: waterfallSteps()})), -1)
	want := [][3]string{{"", "0", "1000"}, {"", "250", "500"}, {" fui-waterfall__bar--danger", "750", "250"}}
	fatalIf(t, len(bars) != len(want), "%d bars, want %d", len(bars), len(want))
	for i, w := range want {
		mustEq(t, [3]string{bars[i][1], bars[i][2], bars[i][3]}, w)
	}
	bars = waterfallBar.FindAllStringSubmatch(string(ui.Waterfall(ui.WaterfallConfig{Label: "x", Total: 40 * time.Millisecond, Steps: waterfallSteps()})), -1)
	failIf(t, bars[1][2] != "125" || bars[1][3] != "250", "with Total 40ms the second bar is x=%s width=%s, want 125 and 250", bars[1][2], bars[1][3])
}

func checkWaterfallBars(t *testing.T, name string, total time.Duration, steps []ui.WaterfallStep) {
	t.Helper()
	h := string(ui.Waterfall(ui.WaterfallConfig{Label: "x", Total: total, Steps: steps}))
	bars := waterfallBar.FindAllStringSubmatch(h, -1)
	fatalIf(t, len(bars) != len(steps), "%s: %d bars for %d steps", name, len(bars), len(steps))
	for i, b := range bars {
		x, w := atof(t, b[2]), atof(t, b[3])
		failIf(t, x < 0 || w < 4 || x+w > 1000.001, "%s: bar %d at x=%v width=%v outside 0..1000", name, i, x, w)
	}
	mustNotContainS(t, h, "NaN", "Inf")
}

func TestWaterfallKeepsEveryBarInsideTheAxis(t *testing.T) {
	cases := map[string][]ui.WaterfallStep{
		"tiny":     {{Label: "whole", Dur: time.Second}, {Label: "blip", Start: 999*time.Millisecond + 999*time.Microsecond, Dur: time.Microsecond}},
		"past":     {{Label: "late", Start: 2 * time.Second, Dur: time.Second}},
		"negative": {{Label: "odd", Start: -time.Second, Dur: -time.Second}},
		"all zero": {{Label: "a"}, {Label: "b"}},
		"deep":     {{Label: "deep", Dur: time.Second, Depth: 40}, {Label: "under", Dur: time.Second, Depth: -3}},
	}
	for name, steps := range cases {
		total := time.Duration(0)
		if name == "past" {
			total = time.Second
		}
		checkWaterfallBars(t, name, total, steps)
	}
	h := string(ui.Waterfall(ui.WaterfallConfig{Label: "x", Steps: cases["deep"]}))
	mustContainS(t, h, "fui-waterfall__step--d6", "fui-waterfall__step--d0")
	mustNotContainS(t, h, "--d40", "--d-3")
}

func atof(t *testing.T, s string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(s, 64)
	fatalIf(t, err != nil, "not a number: %q", s)
	return f
}

func TestWaterfallEmptyAndRefusals(t *testing.T) {
	t.Parallel()
	h := string(ui.Waterfall(ui.WaterfallConfig{Label: "Request steps"}))
	failIf(t, !strings.Contains(h, "No steps recorded") || strings.Contains(h, "<table"), "empty waterfall: %s", h)
	for name, cfg := range map[string]ui.WaterfallConfig{
		"no label":      {Steps: waterfallSteps()},
		"no step label": {Label: "x", Steps: []ui.WaterfallStep{{Dur: time.Second}}},
		"unknown tone":  {Label: "x", Steps: []ui.WaterfallStep{{Label: "a", Tone: "pink"}}},
	} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "%s: no panic", name)
			}()
			ui.Waterfall(cfg)
		}()
	}
}

func TestWaterfallEscapesText(t *testing.T) {
	t.Parallel()
	h := string(ui.Waterfall(ui.WaterfallConfig{Label: `a"<b>`, Steps: []ui.WaterfallStep{{Label: `<script>x</script>`, Detail: `"><img src=x>`, Dur: time.Second}}}))
	failIf(t, strings.Contains(h, "<script>") || strings.Contains(h, "<img") || strings.Contains(h, "<b>"), "markup in a label reached the page: %s", h)
}

func TestWaterfallInteractiveLinksAndSanitization(t *testing.T) {
	t.Parallel()
	h := string(ui.Waterfall(ui.WaterfallConfig{
		Label: "Request steps",
		Steps: []ui.WaterfallStep{
			{Label: "SELECT", Dur: 10 * time.Millisecond, Tone: ui.WaterfallInfo, Href: "/telemetry/requests?trace=abc&span=01", Selected: true},
			{Label: "BAD", Dur: 5 * time.Millisecond, Tone: ui.WaterfallSuccess, Href: "javascript:alert(1)"},
		},
	}))
	mustContainS(t, h, "fui-waterfall__row--selected", "fui-waterfall__bar--info", "fui-waterfall__bar--success", `href="/telemetry/requests?trace=abc&amp;span=01"`)
	mustNotContainS(t, h, "javascript:")
}

func TestDurationText(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		0:                       "0 µs",
		412 * time.Microsecond:  "412 µs",
		3100 * time.Microsecond: "3.1 ms",
		999 * time.Millisecond:  "999 ms",
		time.Second:             "1 s",
		1240 * time.Millisecond: "1.24 s",
		90 * time.Second:        "90 s",
		-time.Second:            "0 µs",
	} {
		mustEq(t, ui.DurationText(context.Background(), d), want)
	}
}

func TestWaterfallNoteSaysTheToneInWords(t *testing.T) {
	t.Parallel()
	out := string(ui.Waterfall(ui.WaterfallConfig{Label: "steps", Steps: []ui.WaterfallStep{
		{Label: "charge card", Dur: time.Second, Tone: ui.WaterfallDanger, Note: "Failed <b>"},
		{Label: "render", Dur: time.Second},
		{Label: "wait", Dur: time.Second, Note: "Queued"},
	}}))
	mustContainS(t, out, `<span class="fui-waterfall__name">charge card <span class="fui-waterfall__note fui-waterfall__note--danger">Failed &lt;b&gt;</span></span>`)
	mustContainS(t, out, `<span class="fui-waterfall__note">Queued</span>`)
	mustCount(t, out, `class="fui-waterfall__note`, 2)
	linked := string(ui.Waterfall(ui.WaterfallConfig{Label: "steps", Steps: []ui.WaterfallStep{{Label: "db.query", Dur: time.Second, Href: "/trace?span=abc"}, {Label: "unsafe", Dur: time.Second, Href: "javascript:alert(1)"}}}))
	mustContainS(t, linked, `<span class="fui-waterfall__name"><a class="fui-waterfall__link" href="/trace?span=abc">db.query</a></span>`, `<span class="fui-waterfall__name">unsafe</span>`)
}

// The catalog of a process that has rendered nothing: package variables are set before any test
// runs, and a component a test renders registers itself.
var kitStylesAtStartup, kitBehaviorsAtStartup = registry.All(), registry.Behaviors()

//gofastr:test-reads /core-ui/interactive/
//gofastr:test-reads /framework/headless/
func TestCatalogHoldsTheWholeKitBeforeAnyRender(t *testing.T) {
	var styles, behaviors []string
	for _, dir := range []string{"../../core-ui/interactive", "../headless", "."} {
		src := packageSource(t, dir)
		styles = append(styles, declaredNames(src, "Name", `registry\.LazyStyle\{Name: |registry\.RegisterStyle\(|= registerStatic(?:CSS|Style)\(`)...)
		behaviors = append(behaviors, declaredNames(src, "BehaviorName", `registry\.RegisterBehavior\(\s*`)...)
	}
	if len(styles) < 100 || len(behaviors) < 40 {
		t.Errorf("found %d styles and %d behaviors declared in the kit's source; the patterns above no longer match how it declares them", len(styles), len(behaviors))
	}
	for _, name := range styles {
		if !slices.ContainsFunc(kitStylesAtStartup, func(e *registry.Entry) bool { return e.Name == name }) {
			t.Errorf("style %q is not in the catalog until something renders it, so the first manifest leaves it out; add it to its package's EnsureRegistered", name)
		}
	}
	for _, name := range behaviors {
		if !slices.ContainsFunc(kitBehaviorsAtStartup, func(b *registry.BehaviorEntry) bool { return b.Name == name }) {
			t.Errorf("behavior %q is not in the catalog until something renders it, so the first manifest leaves it out; add it to its package's EnsureRegistered", name)
		}
		if !registry.ResolveBehavior(name) {
			t.Errorf("behavior %q does not resolve by name; add it to its package's resolveBuiltinBehavior", name)
		}
	}
}

//gofastr:test-reads framework/ui/styles/*.css
func TestEveryStylesheetIsServed(t *testing.T) {
	files, err := filepath.Glob("styles/*.css")
	if err != nil || len(files) == 0 {
		t.Fatalf("styles/*.css = %v, %v", files, err)
	}
	src := packageSource(t, ".")
	for _, f := range files {
		name := filepath.Base(f)
		if !strings.Contains(src, `staticCSS("`+name+`")`) && !regexp.MustCompile(`= registerStaticCSS\("[^"]+", "`+regexp.QuoteMeta(name)+`"\)`).MatchString(src) {
			t.Errorf("%s: nothing reads it, so an edit to it changes no page; serve it with registerStaticCSS or staticCSS(%q), or delete it", f, name)
		}
	}
}

func packageSource(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	return src.String()
}

func declaredNames(src, constSuffix, before string) []string {
	consts := map[string]string{}
	for _, m := range regexp.MustCompile(`\b(\w*`+constSuffix+`)\s*=\s*"([^"]+)"`).FindAllStringSubmatch(src, -1) {
		consts[m[1]] = m[2]
	}
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:`+before+`)(?:"([^"]+)"|(\w+))`).FindAllStringSubmatch(src, -1) {
		name := m[1]
		if name == "" {
			name = consts[m[2]]
		}
		if name == "" {
			name = "the constant " + m[2]
		}
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
}
