package ui

import (
	"context"
	stdhtml "html"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/nicenum"
)

func TestBarChartEmptyRendersEmptyState(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{}))
	mustContainS(t, h, `data-cui-comp="ui-chart-empty"`)
	mustNotContainS(t, h, "<rect ")
}

func TestBarChartRejectsNegative(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: -1}}}) })
}

func TestBarChartEmitsRectPerBar(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "A", Value: 10}, {Label: "B", Value: 20}, {Label: "C", Value: 30}}}))
	mustCount(t, h, "<rect ", 3)
}

func TestBarChartLabelEmitsTitle(t *testing.T) {
	t.Parallel()
	mustContain(t, BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "Q1", Value: 100}}}), "<title>", "Q1: 100")
}

func TestBarChartShowLabelsEmitsText(t *testing.T) {
	t.Parallel()
	mustClass(t, string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "Q1", Value: 1}}, ShowLabels: true})), "fui-bar-chart__label")
}

func TestBarChartShowAxisEmitsValueLabels(t *testing.T) {
	t.Parallel()
	mustClass(t, string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 100}}, ShowAxis: true})), "fui-bar-chart__axis-label")
}

func TestBarChartColorOverridesViaPalette(t *testing.T) {
	t.Parallel()
	mustClass(t, string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 1, Color: "danger"}}})), "fui-bar-chart__bar--danger")
}

func TestBarChartValueLabelsOnByDefault(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "A", Value: 8}, {Label: "B", Value: 12}}}))
	mustClass(t, h, "fui-bar-chart__value")
	mustContainS(t, h, ">12<")
}

func TestBarChartHideValuesOptOut(t *testing.T) {
	t.Parallel()
	mustNotClass(t, string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "A", Value: 8}}, HideValues: true})), "fui-bar-chart__value")
}

func TestBarChartUniformDataHasHeadroom(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "A", Value: 8}, {Label: "B", Value: 8}, {Label: "C", Value: 8}, {Label: "D", Value: 8}}, Height: 180}))
	before, _, ok := strings.Cut(h, `class="fui-bar-chart__bar`)
	fatalIf(t, !ok, "no bar rendered:\n%s", h)
	hi := strings.LastIndex(before, ` height="`)
	fatalIf(t, hi < 0, "bar has no height:\n%s", h)
	rest := h[hi+len(` height="`):]
	val := rest[:strings.Index(rest, `"`)]
	bh, err := strconv.ParseFloat(val, 64)
	fatalIf(t, err != nil, "unparseable bar height %q: %v", val, err)
	mustTrue(t, bh <= 140, "uniform bar height %v looks like a full-height slab (no headroom)", bh)
}

func TestBarChartFitHeightHugsTallestBar(t *testing.T) {
	t.Parallel()
	bars := []BarChartBar{{Label: "Open", Value: 4}, {Label: "In progress", Value: 2}, {Label: "Blocked", Value: 1}, {Label: "Done", Value: 6}}
	fit := string(BarChart(BarChartConfig{Bars: bars, FitHeight: true, ShowLabels: true}))
	mustContainS(t, fit, `height="165"`, ` height="96"`, `viewBox="0 0 320 165"`)
	fixed := string(BarChart(BarChartConfig{Bars: bars, FitHeight: true, Height: 200}))
	mustContainS(t, fixed, `height="200"`)
	zero := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 0}}, FitHeight: true}))
	if !strings.Contains(zero, `height="111"`) { // 15 + 96 + 0 (no labels)
		t.Errorf("all-zero FitHeight should still size sanely (want 111):\n%s", zero)
	}
}

func TestBarChartAlwaysDrawsBaseline(t *testing.T) {
	t.Parallel()
	mustClass(t, string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "A", Value: 3}}})), "fui-bar-chart__baseline")
}

func TestBarChartLongLabelsWrap(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{
			{Label: "Waiting On The Customer To Reply", Value: 5},
			{Label: "Resolved", Value: 8},
			{Label: "In Progress", Value: 6},
			{Label: "Escalated", Value: 4},
		},
		ShowLabels: true, Width: 320,
	}))
	mustContainS(t, h, "<tspan", "Waiting On The Customer To Reply")
	for _, m := range regexp.MustCompile(`(?s)<text[^>]*fui-bar-chart__label[^>]*>(.*?)</text>`).FindAllStringSubmatch(h, -1) {
		if n := strings.Count(m[1], "<tspan"); n > 2 {
			t.Errorf("a category label runs to %d lines, want at most two: %s", n, m[1])
		}
	}
}

func TestBarChartLabelsFitSlot(t *testing.T) {
	t.Parallel()
	labels := []string{"Trialing", "Active", "Past due", "Canceled"}
	for _, n := range []int{4, 12, 20} {
		var bars []BarChartBar
		for i := range n {
			bars = append(bars, BarChartBar{Label: i18nui.Pseudo(labels[i%len(labels)]), Value: 3})
		}
		h := string(BarChart(BarChartConfig{Bars: bars, ShowLabels: true, Width: 320}))
		room := (320.0-float64(n-1)*8)/float64(n) + 8 - 4
		for _, m := range regexp.MustCompile(`<tspan[^>]*>([^<]*)</tspan>`).FindAllStringSubmatch(h, -1) {
			if w := float64(utf8.RuneCountInString(stdhtml.UnescapeString(m[1]))) * 6.5; w > room {
				t.Errorf("%d bars: label line %q is about %.0fpx, over the %.0fpx its slot leaves", n, m[1], w, room)
			}
		}
	}
}

func TestBarChartInvalidColorFallsBack(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 1, Color: "draft"}}}))
	mustClass(t, h, "fui-bar-chart__bar--primary")
	mustNotContainS(t, h, `fill="draft"`)
}

func TestBarChartHexColorPassesThrough(t *testing.T) {
	t.Parallel()
	mustContain(t, BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 1, Color: "#ff6b35"}}}), `fill="#ff6b35"`)
}

func TestBarChartVarColorPassesThrough(t *testing.T) {
	t.Parallel()
	mustContain(t, BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 1, Color: "var(--color-success)"}}}), `fill="var(--color-success)"`)
}

func TestBarChartStatusVariantColor(t *testing.T) {
	t.Parallel()
	mustContain(t, BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 1, Color: string(testBetaStatus)}}}), `fill="var(--color-primary)"`)
}

func TestBarChartExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 1}}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "svg root")
}

func TestChartExtraAttrsOnEmptyPlaceholder(t *testing.T) {
	t.Parallel()
	h := BarChart(BarChartConfig{ExtraAttrs: map[string]string{"data-test": "hook", "role": "spoofed"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `role="img"`)
}

func checkBarPlotBounds(t *testing.T, rect *regexp.Regexp, axis bool, n int) {
	t.Helper()
	bars := make([]BarChartBar, n)
	for i := range bars {
		bars[i] = BarChartBar{Label: "b", Value: float64(i + 1)}
	}
	rects := rect.FindAllStringSubmatch(string(BarChart(BarChartConfig{Bars: bars, ShowAxis: axis})), -1)
	fatalIf(t, len(rects) != n, "%d bars: found %d rects", n, len(rects))
	prevEnd := 0.0
	for i, m := range rects {
		x, _ := strconv.ParseFloat(m[1], 64)
		w, _ := strconv.ParseFloat(m[2], 64)
		if w <= 0 || x < prevEnd-0.011 || x+w > 320.011 {
			t.Errorf("%d bars (axis %v): bar %d spans %v..%v", n, axis, i, x, x+w)
			return
		}
		prevEnd = x + w
	}
}

func TestBarChartManyBarsStayInsideThePlot(t *testing.T) {
	rect := regexp.MustCompile(`<rect x="([-0-9.]+)" y="[-0-9.]+" width="([-0-9.]+)"`)
	for _, axis := range []bool{false, true} {
		for _, n := range []int{1, 2, 29, 30, 40, 60, 200, 1000} {
			checkBarPlotBounds(t, rect, axis, n)
		}
	}
}

func TestBarChartAxisGutterFitsItsLongestLabel(t *testing.T) {
	t.Parallel()
	label := regexp.MustCompile(`<text x="([0-9.]+)"[^>]*fui-bar-chart__axis-label[^>]*>([^<]+)</text>`)
	for _, peak := range []float64{8, 1300, 2_400_000} {
		h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: peak}, {Label: "b", Value: peak / 2}}, ShowAxis: true, Width: 480}))
		found := label.FindAllStringSubmatch(h, -1)
		fatalIf(t, len(found) < 2, "peak %v: no axis labels in %s", peak, h)
		for _, m := range found {
			x, err := strconv.ParseFloat(m[1], 64)
			mustNoErr(t, err)
			if need := float64(utf8.RuneCountInString(m[2])) * 7; x < need {
				t.Errorf("peak %v: label %q ends at x=%v and needs %v: it starts off the chart", peak, m[2], x, need)
			}
		}
	}
}

func TestBarChartAxisLabelsStayInsideTheDrawing(t *testing.T) {
	t.Parallel()
	label := regexp.MustCompile(`<text x="[0-9.]+" y="(-?[0-9.]+)"[^>]*fui-bar-chart__axis-label`)
	height := regexp.MustCompile(`<svg width="\d+" height="(\d+)"`)
	bars := []BarChartBar{{Label: "a", Value: 96}, {Label: "b", Value: 40}}
	for name, cfg := range map[string]BarChartConfig{
		"values hidden":     {Bars: bars, ShowAxis: true, HideValues: true, Height: 180},
		"values and labels": {Bars: bars, ShowAxis: true, ShowLabels: true, Height: 180},
		"hugging its bars":  {Bars: bars, ShowAxis: true, HideValues: true, FitHeight: true},
		"a short chart":     {Bars: bars, ShowAxis: true, HideValues: true, Height: 40},
	} {
		h := string(BarChart(cfg))
		total, _ := strconv.ParseFloat(height.FindStringSubmatch(h)[1], 64)
		found := label.FindAllStringSubmatch(h, -1)
		fatalIf(t, len(found) < 2, "%s: no axis labels", name)
		for _, m := range found {
			y, _ := strconv.ParseFloat(m[1], 64)
			failIf(t, y-9 < 0 || y+3 > total, "%s: a label with its baseline at y=%v leaves a drawing %v high", name, y, total)
		}
	}
}

func barChartTicks(cfg BarChartConfig) []string {
	cfg.ShowAxis = true
	var out []string
	for _, m := range regexp.MustCompile(`fui-bar-chart__axis-label[^>]*>([^<]+)</text>`).FindAllStringSubmatch(string(BarChart(cfg)), -1) {
		out = append(out, m[1])
	}
	return out
}

func barChartFirstHeight(t *testing.T, cfg BarChartConfig) float64 {
	t.Helper()
	m := regexp.MustCompile(`<rect[^>]*height="([0-9.]+)"[^>]*fui-bar-chart__bar`).FindStringSubmatch(string(BarChart(cfg)))
	fatalIf(t, m == nil, "no bar in %s", BarChart(cfg))
	v, _ := strconv.ParseFloat(m[1], 64)
	return v
}

func maxTickFloat(ticks []string) float64 {
	top := 0.0
	for _, tick := range ticks {
		if v, err := strconv.ParseFloat(tick, 64); err == nil && v > top {
			top = v
		}
	}
	return top
}

func TestBarChartMaxFixesTheScale(t *testing.T) {
	bars := []BarChartBar{{Label: "a", Value: 96}, {Label: "b", Value: 40}}
	if got := barChartTicks(BarChartConfig{Bars: bars}); !slices.Contains(got, "150") {
		t.Fatalf("no Max scale: %v", got)
	}
	if got := barChartTicks(BarChartConfig{Bars: bars, Max: 100}); !slices.Contains(got, "100") || slices.Contains(got, "150") {
		t.Fatalf("Max 100: ticks %v", got)
	}
	if top := maxTickFloat(barChartTicks(BarChartConfig{Bars: bars, Max: 50})); top < 96 {
		t.Fatalf("Max 50 scale tops out at %v, under 96", top)
	}
	for _, bad := range []float64{-5, math.NaN(), math.Inf(1)} {
		if got := barChartTicks(BarChartConfig{Bars: bars, Max: bad}); !slices.Contains(got, "150") {
			t.Fatalf("Max %v changed scale: %v", bad, got)
		}
	}
	half := []BarChartBar{{Label: "a", Value: 50}}
	free, fixed := barChartFirstHeight(t, BarChartConfig{Bars: half, HideValues: true, Height: 200}), barChartFirstHeight(t, BarChartConfig{Bars: half, HideValues: true, Height: 200, Max: 100})
	fatalIf(t, fixed < 95 || fixed > 105 || free <= fixed, "bar of 50: free=%v fixed=%v", free, fixed)
}

func TestChartsFollowLocale(t *testing.T) {
	t.Parallel()
	fr := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	for _, tc := range map[string]struct {
		got  string
		want []string
	}{
		"bar": {string(BarChart(BarChartConfig{Ctx: fr, ShowAxis: true, Bars: []BarChartBar{{Label: "A", Value: 1234.5}}})),
			[]string{">1 234,5</text>", "A: 1 234,5</title>"}},
		"gauge": {string(Gauge(GaugeConfig{Ctx: fr, Label: "Uptime", Value: 73.25})),
			[]string{">73,25</text>", `aria-valuetext="73,25"`}},
		"scatter": {string(ScatterChart(ScatterChartConfig{Ctx: fr, Series: []ScatterSeries{{Name: "S", Points: []ScatterPoint{{X: 1.5, Y: 2}, {X: 3.25, Y: 4}}}}})),
			[]string{"S: (1,5, 2)</title>", "S: (3,25, 4)</title>"}},
		"heatmap": {string(Heatmap(HeatmapConfig{Ctx: fr, Rows: []string{"r"}, Cols: []string{"c", "d"}, Values: [][]float64{{0.5, 2}}})),
			[]string{"r, c: 0,5</title>"}},
	} {
		for _, w := range tc.want {
			mustContainS(t, tc.got, w)
		}
	}
}

func TestAgoAndRatingFollowLocale(t *testing.T) {
	t.Parallel()
	fr := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	mustEq(t, Ago(fr, now, time.Date(2026, 3, 5, 9, 0, 0, 0, time.UTC)), "5 mars 2026")
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	mustContainS(t, string(Rating(RatingDisplayConfig{Ctx: ar, Value: 4})), "٤")
}

func TestChartScaleHoldsForSubnormals(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{1e-310, 3e-315, 5e-324} {
		if got := niceCeil(v); got != 0 && (got < v || got > 10*v) {
			t.Errorf("niceCeil(%g) = %g", v, got)
		}
		if got := nicenum.Step(v); got != 0 && (got < v || got > 10*v) {
			t.Errorf("nicenum.Step(%g) = %g", v, got)
		}
	}
	for _, v := range []float64{1, 7, 1000, 1.2e5, 3e-300} {
		if got, want := chartLog10(v), math.Log10(v); got != want {
			t.Errorf("chartLog10(%g) = %v, math.Log10 says %v", v, got, want)
		}
	}
}

func TestChartShapesShareOneWriter(t *testing.T) {
	t.Parallel()
	var sb strings.Builder
	writeChartText(&sb, 1.5, 2.004, "end", "c", "a<b")
	if got, want := sb.String(), `<text x="1.5" y="2" class="c" data-cui-internal="" text-anchor="end">a&lt;b</text>`; got != want {
		t.Fatalf("writeChartText = %s, want %s", got, want)
	}
	heat := string(Heatmap(HeatmapConfig{Rows: []string{"a", "b<"}, Cols: []string{"x", "y"}, Values: [][]float64{{1, 2}, {3, 4}}}))
	scatter := string(ScatterChart(ScatterChartConfig{Series: []ScatterSeries{{Name: "s", Points: []ScatterPoint{{X: 1, Y: 2}, {X: 3, Y: 4}}}}, XLabel: "x<", YLabel: "y"}))
	num := `"-?[0-9]+(\.[0-9]{1,2})?"`
	for _, c := range []struct{ name, html, pattern string }{
		{"heatmap row label", heat, `<text x=` + num + ` y=` + num + ` class="fui-heatmap__label" data-cui-internal="" text-anchor="end">b&lt;</text>`},
		{"heatmap cell", heat, `<rect x=` + num + ` y=` + num + ` width=` + num + ` height=` + num + ` rx="3" class="fui-heatmap__cell fui-heatmap__cell--[0-9]" data-cui-internal=""`},
		{"scatter grid line", scatter, `<line x1=` + num + ` y1=` + num + ` x2=` + num + ` y2=` + num + ` class="fui-scatter-chart__grid" data-cui-internal=""/>`},
		{"scatter tick", scatter, `<text x=` + num + ` y=` + num + ` class="fui-scatter-chart__tick" data-cui-internal="" text-anchor="end">`},
	} {
		mustTrue(t, regexp.MustCompile(c.pattern).MatchString(c.html), "%s: no match for %s in\n%s", c.name, c.pattern, c.html)
	}
}

func TestLineChartEmptyRendersEmptyState(t *testing.T) {
	t.Parallel()
	mustContain(t, LineChart(LineChartConfig{}), `data-cui-comp="ui-chart-empty"`)
}

func TestLineChartSeriesRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { LineChart(LineChartConfig{Series: []LineSeries{{Values: []float64{1, 2}}}}) })
}

func TestLineChartTooFewPointsRendersEmptyState(t *testing.T) {
	t.Parallel()
	mustContain(t, LineChart(LineChartConfig{Series: []LineSeries{{Name: "S", Values: []float64{1}}}}), `data-cui-comp="ui-chart-empty"`)
}

func TestLineChartEmitsOnePathPerSeries(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "A", Values: []float64{1, 2, 3}}, {Name: "B", Values: []float64{3, 2, 1}}}}))
	if c := classTokenCount(h, "fui-line-chart__line"); c < 2 {
		t.Errorf("expected 2 line classes, got %d:\n%s", c, h)
	}
}

func TestLineChartAreaEmitsAreaPath(t *testing.T) {
	t.Parallel()
	mustClass(t, string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "S", Values: []float64{1, 2, 3}, Area: true}}})), "fui-line-chart__area")
}

func TestLineChartShowLegendEmitsCircles(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{ShowLegend: true, Series: []LineSeries{{Name: "A", Values: []float64{1, 2}}}}))
	mustClass(t, h, "fui-line-chart__legend")
	mustContainS(t, h, "<circle ")
	dashed := string(LineChart(LineChartConfig{
		ShowLegend: true,
		Series:     []LineSeries{{Name: "Now", Values: []float64{1, 2}, Color: "primary"}, {Name: "Prev", Values: []float64{1, 2}, Color: "info", Dashed: true}},
	}))
	dashedLine := regexp.MustCompile(`<line\b[^>]*class="[^"]*\bfui-line-chart__line--info\b[^"]*\bfui-line-chart__line--dashed\b[^"]*"`)
	mustTrue(t, dashedLine.MatchString(dashed), "ShowLegend should emit a dashed <line> swatch for dashed series:\n%s", dashed)
}

func TestLineChartXLabelsEmitText(t *testing.T) {
	t.Parallel()
	mustContain(t, LineChart(LineChartConfig{Series: []LineSeries{{Name: "S", Values: []float64{1, 2, 3, 4}}}, Labels: []string{"Q1", "Q2", "Q3", "Q4"}}), "Q1", "Q4")
}

func TestLineChartEdgeLabelsAnchorInward(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "S", Values: []float64{1, 2, 3, 4}}}, Labels: []string{"Q1", "Q2", "Q3", "Q4"}}))
	mustContainS(t, h, `text-anchor="start">Q1`, `text-anchor="end">Q4`)
}

func TestLineChartExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := LineChart(LineChartConfig{Series: []LineSeries{{Name: "a", Values: []float64{1, 2}}}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestLineChartInsetsLineAndDrawsGrid(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{Height: 100, Series: []LineSeries{{Name: "S", Values: []float64{0, 10}}}}))
	mustEq(t, classTokenCount(h, "fui-line-chart__grid"), 3)
	mustContainS(t, h, `d="M0,96 L360,4"`)
}

func TestLineChartPaletteColorIsClass(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "s", Color: "success", Values: []float64{1, 2}}}}))
	if !strings.Contains(h, "fui-line-chart__line--success") || strings.Contains(h, `stroke="success"`) {
		t.Errorf("palette color not a class: %s", h)
	}
}

func TestLineChartShortSeriesSharesTheXAxis(t *testing.T) {
	t.Parallel()
	long := LineSeries{Name: "Plan", Values: []float64{1, 2, 3, 4, 5}}
	nan := math.NaN()
	short := string(LineChart(LineChartConfig{Series: []LineSeries{long, {Name: "Actual", Values: []float64{5, 1, 3}}}}))
	padded := string(LineChart(LineChartConfig{Series: []LineSeries{long, {Name: "Actual", Values: []float64{5, 1, 3, nan, nan}}}}))
	mustTrue(t, short == padded, "a short series is not drawn on the shared x-axis:\nshort:  %s\npadded: %s", short, padded)
	mustContainS(t, short, `d="M0,4 L90,196 L180,100"`)
}

func TestLineChartCockpitExtensions(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		Width: 600, Height: 180, FullWidth: true, ShowAxis: true, Max: 100,
		Markers:   []ChartMarker{{Index: 1, Label: "v2.4", Color: "warning"}},
		Reference: &ChartReference{Value: 50, Label: "50 ms", Color: "danger"},
		Series: []LineSeries{
			{Name: "Now", Values: []float64{10, 40, 80}, Color: "primary", Area: true},
			{Name: "Prev", Values: []float64{5, 20, 30}, Color: "info", Dashed: true},
		},
	}))
	mustContainS(t, h, "fui-line-chart--full", "fui-line-chart__line--dashed", "fui-line-chart__marker", ">v2.4<", "fui-line-chart__ref", ">50 ms<", ">100<")
}

func TestLineChartEdgeGeometryAndBounds(t *testing.T) {
	t.Parallel()
	small := string(LineChart(LineChartConfig{Height: 8, Markers: []ChartMarker{{Index: 1, Label: "v1"}}, Series: []LineSeries{{Name: "S", Values: []float64{0, 1}}}}))
	mustContainS(t, small, `viewBox="0 0 360 19"`, `d="M0,15 L360,14"`)
	narrow := string(LineChart(LineChartConfig{Width: 32, ShowAxis: true, Max: 100, Series: []LineSeries{{Name: "S", Values: []float64{0, 100}}}}))
	mustContainS(t, narrow, `viewBox="0 0 48 `)
	huge := string(LineChart(LineChartConfig{
		ShowAxis:  true,
		Reference: &ChartReference{Value: math.MaxFloat64, Label: "max"},
		Series:    []LineSeries{{Name: "S", Values: []float64{-math.MaxFloat64, math.MaxFloat64}}},
	}))
	failIf(t, strings.Contains(huge, "NaN") || strings.Contains(huge, "Inf") || strings.Contains(huge, "∞"), "huge values emitted non-finite coordinates:\n%s", huge)
	nearMax := string(LineChart(LineChartConfig{ShowAxis: true, Series: []LineSeries{{Name: "S", Values: []float64{1, 1.7e308}}}}))
	failIf(t, strings.Contains(nearMax, "NaN") || strings.Contains(nearMax, "Inf") || strings.Contains(nearMax, "∞"), "near-MaxFloat64 values emitted non-finite axis/coordinates:\n%s", nearMax)
	start := strings.Index(nearMax, `d="M`)
	fatalIf(t, start < 0, "near-MaxFloat64 missing path:\n%s", nearMax)
	end := strings.IndexByte(nearMax[start+3:], '"')
	pts := strings.Fields(nearMax[start+3 : start+3+end])
	fatalIf(t, len(pts) != 2, "near-MaxFloat64 path points = %v, want 2", pts)
	_, y0, ok0 := strings.Cut(pts[0], ",")
	_, y1, ok1 := strings.Cut(pts[1], ",")
	failIf(t, !ok0 || !ok1 || y0 == y1, "near-MaxFloat64 series collapsed to baseline (%s vs %s):\n%s", y0, y1, nearMax)
	mustNotContain(t, LineChart(LineChartConfig{Width: 200, ShowAxis: true, Series: []LineSeries{{Name: "S", Values: []float64{-1000000, 0}}}}), `x="27"`)
}

func TestPieChartEmptyRendersEmptyState(t *testing.T) {
	t.Parallel()
	mustContain(t, PieChart(PieChartConfig{}), `data-cui-comp="ui-chart-empty"`)
}

func TestPieChartAllZeroRendersEmptyState(t *testing.T) {
	t.Parallel()
	mustContain(t, PieChart(PieChartConfig{Slices: []PieSlice{{Value: 0}, {Value: 0}}}), `data-cui-comp="ui-chart-empty"`)
}

func TestPieChartRejectsNegative(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { PieChart(PieChartConfig{Slices: []PieSlice{{Value: -1}, {Value: 2}}}) })
}

func TestPieChartEmitsOnePathPerSlice(t *testing.T) {
	t.Parallel()
	h := string(PieChart(PieChartConfig{Slices: []PieSlice{{Label: "A", Value: 30}, {Label: "B", Value: 20}, {Label: "C", Value: 50}}}))
	mustCount(t, h, "<path ", 3)
}

func TestPieChartLabelEmitsTitle(t *testing.T) {
	t.Parallel()
	mustContain(t, PieChart(PieChartConfig{Slices: []PieSlice{{Label: "Sales", Value: 1}, {Value: 1}}}), "<title>Sales</title>")
}

func TestPieChartDonutAddsCenterLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, PieChart(PieChartConfig{Slices: []PieSlice{{Value: 3}, {Value: 7}}, InnerRadius: 0.6, CenterLabel: "70%", CenterSubtext: "Adoption"}), "70%", "Adoption")
}

func TestPieChartDefaultAriaHidden(t *testing.T) {
	t.Parallel()
	mustContain(t, PieChart(PieChartConfig{Slices: []PieSlice{{Value: 1}, {Value: 1}}}), `aria-hidden="true"`)
}

func TestPieChartLabelledByAddsRole(t *testing.T) {
	t.Parallel()
	mustContain(t, PieChart(PieChartConfig{Slices: []PieSlice{{Value: 1}, {Value: 1}}, LabelledBy: "kpi-1"}), `role="img"`, `aria-labelledby="kpi-1"`)
}

func TestPieChartExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PieChart(PieChartConfig{Slices: []PieSlice{{Label: "A", Value: 2}, {Label: "B", Value: 1}}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestPieChartWholePieSliceDrawsACircle(t *testing.T) {
	t.Parallel()
	const disc = `d="M80,2 A78,78 0 1 1 80,158 A78,78 0 1 1 80,2 Z"`
	for _, slices := range map[string][]PieSlice{
		"one slice":             {{Label: "All", Value: 10}},
		"one slice has a value": {{Value: 0}, {Label: "All", Value: 10}, {Value: 0}},
		"a sliver beside it":    {{Label: "Most", Value: 1e6}, {Label: "Rest", Value: 1}},
	} {
		h := string(PieChart(PieChartConfig{Slices: slices}))
		mustContainS(t, h, disc)
	}
	h := string(PieChart(PieChartConfig{InnerRadius: 0.5, Slices: []PieSlice{{Label: "All", Value: 10}}}))
	const ring = `d="M80,2 A78,78 0 1 1 80,158 A78,78 0 1 1 80,2 Z M80,41 A39,39 0 1 0 80,119 A39,39 0 1 0 80,41 Z"`
	mustContainS(t, h, ring)
	h = string(PieChart(PieChartConfig{Slices: []PieSlice{{Value: 1}, {Value: 1}}}))
	failIf(t, strings.Count(h, "<path ") != 2 || strings.Contains(h, disc), "two equal slices must stay two half-pie paths:\n%s", h)
}

func TestSparklineTooFewPointsRendersDash(t *testing.T) {
	t.Parallel()
	h := string(Sparkline(SparklineConfig{Values: []float64{1}}))
	mustNotContainS(t, h, "<svg ")
	mustContainS(t, h, `data-cui-comp="ui-sparkline"`)
}

func TestSparklineEmitsSVGPath(t *testing.T) {
	t.Parallel()
	mustContain(t, Sparkline(SparklineConfig{Values: []float64{1, 4, 2, 5, 3, 6, 4, 7}}), "<svg ", "<path ", `data-cui-comp="ui-sparkline"`)
}

func TestSparklineAreaShapeAddsAreaPath(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Sparkline(SparklineConfig{Values: []float64{1, 2, 3}, Shape: SparklineArea})), "fui-sparkline__area")
}

func TestSparklineDefaultIsAriaHidden(t *testing.T) {
	t.Parallel()
	mustContain(t, Sparkline(SparklineConfig{Values: []float64{1, 2}}), `aria-hidden="true"`)
}

func TestSparklineLabelledByEmitsAriaLabelledby(t *testing.T) {
	t.Parallel()
	mustContain(t, Sparkline(SparklineConfig{Values: []float64{1, 2}, LabelledBy: "kpi-1"}), `role="img"`, `aria-labelledby="kpi-1"`)
}

func TestSparklineColorPreset(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Sparkline(SparklineConfig{Values: []float64{1, 2}, Color: "danger"})), "fui-sparkline--danger")
}

func TestSparklineRefusesUnknownColor(t *testing.T) {
	t.Parallel()
	for _, c := range []SparklineColor{"#ff0000", "red", "danger extra", "Danger"} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "Color %q accepted", c)
			}()
			_ = Sparkline(SparklineConfig{Values: []float64{1, 2}, Color: c})
		}()
	}
}

func TestSparklineExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, out := range map[string]string{
		"svg":    string(Sparkline(SparklineConfig{Values: []float64{1, 2, 3}, ExtraAttrs: extra})),
		"nodata": string(Sparkline(SparklineConfig{Values: []float64{1}, ExtraAttrs: extra})),
	} {
		root := out[:strings.Index(out, ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestSparklineFullWidthEmitsPercentWidth(t *testing.T) {
	t.Parallel()
	h := string(Sparkline(SparklineConfig{Values: []float64{1, 3, 2, 5}, Width: 220, Height: 36, FullWidth: true}))
	mustContainS(t, h, `width="100%"`, `height="36"`, `preserveAspectRatio="none"`, `viewBox="0 0 220 36"`)
	mustContain(t, Sparkline(SparklineConfig{Values: []float64{1, 3, 2, 5}, Width: 220, Height: 36}), `width="220"`)
}

func TestSparklineTooFewPointsKeepsID(t *testing.T) {
	t.Parallel()
	h := string(Sparkline(SparklineConfig{Values: []float64{1}, ID: "mrr-trend"}))
	mustContainS(t, h, `id="mrr-trend"`)
	mustContain(t, Sparkline(SparklineConfig{Values: []float64{1, 2}, ID: "mrr-trend"}), `id="mrr-trend"`)
}

func TestSweepChartsBarThicknessIsCapped(t *testing.T) {
	t.Parallel()
	mustContain(t, BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: 3}}}), `width="56"`)
}

func TestSweepChartsTinyBarKeepsANub(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: 100000}, {Label: "b", Value: 1}}}))
	heights := regexp.MustCompile(`<rect [^>]*height="([0-9.]+)"`).FindAllStringSubmatch(h, -1)
	fatalIf(t, len(heights) != 2, "want two bars, got %d:\n%s", len(heights), h)
	if got, _ := strconv.ParseFloat(heights[1][1], 64); got < 2 {
		t.Errorf("a tiny non-zero bar is %vpx tall, want at least 2:\n%s", got, h)
	}
}

func TestSweepChartsDonutHoleIsClamped(t *testing.T) {
	t.Parallel()
	slices := []PieSlice{{Label: "a", Value: 1}, {Label: "b", Value: 2}}
	big := string(PieChart(PieChartConfig{Slices: slices, InnerRadius: 3}))
	mustContainS(t, big, " A74.1,74.1 ")
	mustContain(t, PieChart(PieChartConfig{Slices: slices, InnerRadius: -1}), `<path d="M80,80 L`)
}

func TestSweepChartsSparklineKeepsStrokeInside(t *testing.T) {
	t.Parallel()
	h := string(Sparkline(SparklineConfig{Values: []float64{0, 10, 0}}))
	for _, m := range regexp.MustCompile(`[ML][0-9.]+,([0-9.]+)`).FindAllStringSubmatch(h, -1) {
		if y, _ := strconv.ParseFloat(m[1], 64); y < 1 || y > 31 {
			t.Errorf("a line point at y=%v leaves the 1px margin of a 32px sparkline:\n%s", y, h)
		}
	}
}

func TestSweepChartsCounterHandsNoSecondSeed(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Counter(CounterConfig{SignalName: "qty"}), "data-hui-counter-value")
}

func TestSweepChartsAgoFutureIsNowAndDatesAreUTC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	if got, want := Ago(ctx, now, now.Add(3*time.Hour)), Ago(ctx, now, now); got != want {
		t.Errorf("a time after now reads %q, want %q", got, want)
	}
	kiritimati := time.FixedZone("LINT", 14*3600)
	old := time.Date(2026, 3, 5, 23, 0, 0, 0, time.UTC).In(kiritimati)
	mustEq(t, Ago(ctx, now, old), "Mar 5, 2026")
}

func TestSweepChartsWriteNoStyleAttribute(t *testing.T) {
	t.Parallel()
	raw := "#123456"
	out := map[string]string{
		"bar":     string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: 1, Color: raw}}, ShowAxis: true, ShowLabels: true})),
		"line":    string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "s", Values: []float64{1, 2}, Color: raw, Area: true}}, ShowLegend: true, Labels: []string{"a", "b"}})),
		"pie":     string(PieChart(PieChartConfig{Slices: []PieSlice{{Label: "a", Value: 1, Color: raw}, {Label: "b", Value: 1}}, InnerRadius: 0.5, CenterLabel: "x"})),
		"scatter": string(ScatterChart(ScatterChartConfig{Series: []ScatterSeries{{Name: "s", Points: []ScatterPoint{{X: 1, Y: 2}}, Color: raw}}, ShowLegend: true})),
		"heatmap": string(Heatmap(HeatmapConfig{Rows: []string{"r"}, Cols: []string{"c"}, Values: [][]float64{{1}}, ShowLegend: true})),
		"spark":   string(Sparkline(SparklineConfig{Values: []float64{1, 2}, FullWidth: true, Shape: SparklineArea})),
		"gauge":   string(Gauge(GaugeConfig{Label: "CPU", Value: 50})),
		"water":   string(Waterfall(WaterfallConfig{Label: "req", Steps: []WaterfallStep{{Label: "a", Dur: time.Millisecond}}})),
	}
	for _, h := range out {
		mustNotContainS(t, h, " style=")
	}
}

func TestSweepChartsSVGRootParity(t *testing.T) {
	extra := html.Attrs{"data-test": "hook", "role": "button", "aria-hidden": "false"}
	charts := map[string]func(labelledBy string) string{
		"bar": func(l string) string {
			return string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: 1}}, LabelledBy: l, ID: "c", ExtraAttrs: extra}))
		},
		"line": func(l string) string {
			return string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "s", Values: []float64{1, 2}}}, LabelledBy: l, ID: "c", ExtraAttrs: extra}))
		},
		"pie": func(l string) string {
			return string(PieChart(PieChartConfig{Slices: []PieSlice{{Label: "a", Value: 1}}, LabelledBy: l, ID: "c", ExtraAttrs: extra}))
		},
		"scatter": func(l string) string {
			return string(ScatterChart(ScatterChartConfig{Series: []ScatterSeries{{Name: "s", Points: []ScatterPoint{{X: 1, Y: 1}}}}, LabelledBy: l, ID: "c", ExtraAttrs: extra}))
		},
		"heatmap": func(l string) string {
			return string(Heatmap(HeatmapConfig{Rows: []string{"r"}, Cols: []string{"c"}, Values: [][]float64{{1}}, LabelledBy: l, ID: "c", ExtraAttrs: extra}))
		},
		"spark": func(l string) string {
			return string(Sparkline(SparklineConfig{Values: []float64{1, 2}, LabelledBy: l, ID: "c", ExtraAttrs: extra}))
		},
	}
	for _, draw := range charts {
		for _, l := range []string{"", "title"} {
			h := draw(l)
			root := h[strings.Index(h, "<svg"):]
			root = root[:strings.Index(root, ">")+1]
			want := `aria-hidden="true"`
			if l != "" {
				want = `role="img" aria-labelledby="title"`
			}
			mustContainS(t, root, want, `id="c"`, `data-test="hook"`, `xmlns="http://www.w3.org/2000/svg"`)
			mustNotContainS(t, root, `role="button"`, `aria-hidden="false"`)
		}
	}
}

func TestSweepChartsSeriesColorParity(t *testing.T) {
	t.Parallel()
	marks := func(color string) map[string]string {
		return map[string]string{
			"bar":     string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: 1, Color: color}}})),
			"scatter": string(ScatterChart(ScatterChartConfig{Series: []ScatterSeries{{Name: "s", Points: []ScatterPoint{{X: 1, Y: 1}}, Color: color}}})),
			"line":    string(LineChart(LineChartConfig{Series: []LineSeries{{Name: "s", Values: []float64{1, 2}, Color: color}}})),
			"pie":     string(PieChart(PieChartConfig{Slices: []PieSlice{{Label: "a", Value: 1, Color: color}}})),
		}
	}
	for _, h := range marks("info") {
		mustContainS(t, h, "--info")
	}
	for name, h := range marks("#123456") {
		if !strings.Contains(h, `="#123456"`) || strings.Contains(h, "--primary") {
			t.Errorf("%s: a hex Color is not written as the raw fill or stroke:\n%s", name, h)
		}
	}
	for name, h := range marks(string(testBetaStatus)) {
		if !strings.Contains(h, `="var(--color-primary)"`) || strings.Contains(h, `="`+string(testBetaStatus)+`"`) {
			t.Errorf("%s: a registered status variant is not its accent color:\n%s", name, h)
		}
	}
	for name, h := range marks("draft") {
		if !strings.Contains(h, "--primary") || strings.Contains(h, `="draft"`) {
			t.Errorf("%s: an invalid Color does not fall back to the palette:\n%s", name, h)
		}
	}
}

func TestSweepChartsAxisGutterFitsPhoneText(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: 1500}}, ShowAxis: true}))
	m := regexp.MustCompile(`<line x1="([0-9.]+)"[^>]*class="fui-bar-chart__grid"`).FindStringSubmatch(h)
	fatalIf(t, m == nil, "no gridline:\n%s", h)
	if x, _ := strconv.ParseFloat(m[1], 64); x < 5*7*16.0/12+8 {
		t.Errorf("the axis gutter is %vpx, too narrow for \"2,000\" at the phone's larger text:\n%s", x, h)
	}
}

func TestSweepChartsLabelFloorIsOneRune(t *testing.T) {
	t.Parallel()
	if got := wrapChartLabel("abcdef", 0); len(got) != 1 || got[0] != "…" {
		t.Errorf("a slot too narrow for a rune gets the ellipsis alone, got %q", got)
	}
}

func TestSweepChartsLabelWrapsToTwoLines(t *testing.T) {
	t.Parallel()
	if got := wrapChartLabel("aa bb cc", 2); len(got) != 2 || got[1] != "b…" {
		t.Errorf("a label wraps to two lines, the second ellipsized, got %q", got)
	}
}

func TestSweepChartsScatterSameLargeValuesHaveTwoEnds(t *testing.T) {
	t.Parallel()
	ticks, _ := axisTicks([]float64{1e18, 1e18})
	failIf(t, len(ticks) < 2 || ticks[0] >= ticks[len(ticks)-1], "an axis of equal large values must still have two ends, got %v", ticks)
}

func TestSweepChartsLineAreaClosesUnderDrawnPoints(t *testing.T) {
	t.Parallel()
	nan := math.NaN()
	mustContain(t, LineChart(LineChartConfig{Series: []LineSeries{{Name: "s", Values: []float64{nan, 1, 2, nan}, Area: true}}}), ` L240,200 L120,200 Z"`)
}

// A reference line is a limit, and a limit the data has not reached is the
// case worth drawing. Without an axis the chart scaled to the data alone and
// dropped the line.
func TestLineChartDrawsReferenceOutsideData(t *testing.T) {
	for _, axis := range []bool{false, true} {
		for _, ref := range []float64{50, 500, 5, -20} {
			html := string(LineChart(LineChartConfig{ShowAxis: axis, Series: []LineSeries{{Name: "a", Values: []float64{10, 40, 100}}},
				Reference: &ChartReference{Value: ref, Label: "limit"}}))
			if !strings.Contains(html, "limit") {
				t.Errorf("ShowAxis=%v reference=%v: the line is not drawn", axis, ref)
			}
		}
	}
}
