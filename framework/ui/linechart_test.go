package ui

import (
	"math"
	"regexp"
	"strings"
	"testing"
)

func TestLineChartEmptyRendersEmptyState(t *testing.T) {
	t.Parallel()
	// No series is a normal data-bound zero state, not misuse.
	h := string(LineChart(LineChartConfig{}))
	if !strings.Contains(h, `data-cui-comp="ui-chart-empty"`) {
		t.Errorf("empty LineChart should render the chart empty state:\n%s", h)
	}
}

func TestLineChartSeriesRequiresName(t *testing.T) {
	t.Parallel()
	// A missing series name is a programmer error: still a panic.
	defer func() {
		if recover() == nil {
			t.Fatal("LineSeries without Name should panic")
		}
	}()
	LineChart(LineChartConfig{Series: []LineSeries{{Values: []float64{1, 2}}}})
}

func TestLineChartTooFewPointsRendersEmptyState(t *testing.T) {
	t.Parallel()
	// A series with <2 points can't draw a trend yet: empty state, no crash.
	h := string(LineChart(LineChartConfig{Series: []LineSeries{
		{Name: "S", Values: []float64{1}},
	}}))
	if !strings.Contains(h, `data-cui-comp="ui-chart-empty"`) {
		t.Errorf("sparse LineChart should render the chart empty state:\n%s", h)
	}
}

func TestLineChartEmitsOnePathPerSeries(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		Series: []LineSeries{
			{Name: "A", Values: []float64{1, 2, 3}},
			{Name: "B", Values: []float64{3, 2, 1}},
		},
	}))
	// 2 line paths, no area paths (Area false).
	if c := classTokenCount(h, "fui-line-chart__line"); c < 2 {
		t.Errorf("expected 2 line classes, got %d:\n%s", c, h)
	}
}

func TestLineChartAreaEmitsAreaPath(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		Series: []LineSeries{{Name: "S", Values: []float64{1, 2, 3}, Area: true}},
	}))
	if !classTokenPresent(h, "fui-line-chart__area") {
		t.Errorf("Series.Area=true should emit area path:\n%s", h)
	}
}

func TestLineChartShowLegendEmitsCircles(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		ShowLegend: true,
		Series:     []LineSeries{{Name: "A", Values: []float64{1, 2}}},
	}))
	if !classTokenPresent(h, "fui-line-chart__legend") {
		t.Errorf("ShowLegend should emit legend text:\n%s", h)
	}
	if !strings.Contains(h, "<circle ") {
		t.Errorf("ShowLegend should emit a swatch <circle>:\n%s", h)
	}
	dashed := string(LineChart(LineChartConfig{
		ShowLegend: true,
		Series: []LineSeries{
			{Name: "Now", Values: []float64{1, 2}, Color: "primary"},
			{Name: "Prev", Values: []float64{1, 2}, Color: "info", Dashed: true},
		},
	}))
	dashedLine := regexp.MustCompile(`<line\b[^>]*class="[^"]*\bfui-line-chart__line--info\b[^"]*\bfui-line-chart__line--dashed\b[^"]*"`)
	if !dashedLine.MatchString(dashed) {
		t.Errorf("ShowLegend should emit a dashed <line> swatch for dashed series:\n%s", dashed)
	}
}

func TestLineChartXLabelsEmitText(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		Series: []LineSeries{{Name: "S", Values: []float64{1, 2, 3, 4}}},
		Labels: []string{"Q1", "Q2", "Q3", "Q4"},
	}))
	if !strings.Contains(h, "Q1") || !strings.Contains(h, "Q4") {
		t.Errorf("Labels should render as <text>:\n%s", h)
	}
}

// Edge x-axis labels anchor inward (start/end) so they don't clip against
// the SVG boundary at x=0 / x=plotW.
func TestLineChartEdgeLabelsAnchorInward(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		Series: []LineSeries{{Name: "S", Values: []float64{1, 2, 3, 4}}},
		Labels: []string{"Q1", "Q2", "Q3", "Q4"},
	}))
	if !strings.Contains(h, `text-anchor="start">Q1`) {
		t.Errorf("first label should anchor start:\n%s", h)
	}
	if !strings.Contains(h, `text-anchor="end">Q4`) {
		t.Errorf("last label should anchor end:\n%s", h)
	}
}

func TestLineChartExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := LineChart(LineChartConfig{
		Series:     []LineSeries{{Name: "a", Values: []float64{1, 2}}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("line chart root missing data-test:\n%s", root)
	}
}

// The peak and trough sit a stroke's width inside the plot, so the
// viewBox does not shave them, and three hairlines give the scale.
func TestLineChartInsetsLineAndDrawsGrid(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{Height: 100, Series: []LineSeries{
		{Name: "S", Values: []float64{0, 10}},
	}}))
	if c := classTokenCount(h, "fui-line-chart__grid"); c != 3 {
		t.Errorf("want 3 gridlines, got %d:\n%s", c, h)
	}
	if !strings.Contains(h, `d="M0,96 L360,4"`) {
		t.Errorf("line should run from y=96 to y=4 inside a 100px plot:\n%s", h)
	}
}

// TestLineChartPaletteColorIsClass: a palette key picks the theme class,
// never a raw stroke the theme can't restyle.
func TestLineChartPaletteColorIsClass(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{Series: []LineSeries{
		{Name: "s", Color: "success", Values: []float64{1, 2}},
	}}))
	if !strings.Contains(h, "fui-line-chart__line--success") || strings.Contains(h, `stroke="success"`) {
		t.Errorf("palette color not a class: %s", h)
	}
}

// Every series shares one x-axis indexed by position: a series with
// fewer values than the longest ends early, drawn exactly as the same
// series padded with readings that never arrived. Scaled to its own
// length it stretched across the plot, its points under the wrong labels.
func TestLineChartShortSeriesSharesTheXAxis(t *testing.T) {
	t.Parallel()
	long := LineSeries{Name: "Plan", Values: []float64{1, 2, 3, 4, 5}}
	nan := math.NaN()
	short := string(LineChart(LineChartConfig{Series: []LineSeries{long,
		{Name: "Actual", Values: []float64{5, 1, 3}}}}))
	padded := string(LineChart(LineChartConfig{Series: []LineSeries{long,
		{Name: "Actual", Values: []float64{5, 1, 3, nan, nan}}}}))
	if short != padded {
		t.Errorf("a short series is not drawn on the shared x-axis:\nshort:  %s\npadded: %s", short, padded)
	}
	// Its last point sits over label 2 of 5 (x=180 of 360), not the plot's edge.
	if !strings.Contains(short, `d="M0,4 L90,196 L180,100"`) {
		t.Errorf("the short series' points are not at x 0, 90, 180:\n%s", short)
	}
}

func TestLineChartCockpitExtensions(t *testing.T) {
	t.Parallel()
	h := string(LineChart(LineChartConfig{
		Width:     600,
		Height:    180,
		FullWidth: true,
		ShowAxis:  true,
		Max:       100,
		Markers:   []ChartMarker{{Index: 1, Label: "v2.4", Color: "warning"}},
		Reference: &ChartReference{Value: 50, Label: "50 ms", Color: "danger"},
		Series: []LineSeries{
			{Name: "Now", Values: []float64{10, 40, 80}, Color: "primary", Area: true},
			{Name: "Prev", Values: []float64{5, 20, 30}, Color: "info", Dashed: true},
		},
	}))
	for _, want := range []string{
		"fui-line-chart--full",
		"fui-line-chart__line--dashed",
		"fui-line-chart__marker",
		">v2.4<",
		"fui-line-chart__ref",
		">50 ms<",
		">100<",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in:\n%s", want, h)
		}
	}
}

func TestLineChartEdgeGeometryAndBounds(t *testing.T) {
	t.Parallel()
	// Small height with marker must expand height to reserve topPad + bottomPad without inverting scale.
	small := string(LineChart(LineChartConfig{
		Height:  8,
		Markers: []ChartMarker{{Index: 1, Label: "v1"}},
		Series:  []LineSeries{{Name: "S", Values: []float64{0, 1}}},
	}))
	if !strings.Contains(small, `viewBox="0 0 360 19"`) || !strings.Contains(small, `d="M0,15 L360,14"`) {
		t.Errorf("small height with marker inverted or clipped:\n%s", small)
	}
	// Narrow width with axis must expand SVG width so plot stays inside viewBox.
	narrow := string(LineChart(LineChartConfig{
		Width:    32,
		ShowAxis: true,
		Max:      100,
		Series:   []LineSeries{{Name: "S", Values: []float64{0, 100}}},
	}))
	if !strings.Contains(narrow, `viewBox="0 0 48 `) {
		t.Errorf("narrow width with axis did not expand viewBox:\n%s", narrow)
	}
	// Near-MaxFloat64 values and ±MaxFloat64 reference must keep finite coordinates without NaN/Inf/∞ or scale collapse.
	huge := string(LineChart(LineChartConfig{
		ShowAxis:  true,
		Reference: &ChartReference{Value: math.MaxFloat64, Label: "max"},
		Series:    []LineSeries{{Name: "S", Values: []float64{-math.MaxFloat64, math.MaxFloat64}}},
	}))
	if strings.Contains(huge, "NaN") || strings.Contains(huge, "Inf") || strings.Contains(huge, "∞") {
		t.Errorf("huge values emitted non-finite coordinates:\n%s", huge)
	}
	nearMax := string(LineChart(LineChartConfig{
		ShowAxis: true,
		Series:   []LineSeries{{Name: "S", Values: []float64{1, 1.7e308}}},
	}))
	if strings.Contains(nearMax, "NaN") || strings.Contains(nearMax, "Inf") || strings.Contains(nearMax, "∞") {
		t.Errorf("near-MaxFloat64 values emitted non-finite axis/coordinates:\n%s", nearMax)
	}
	// Extract the two plotted readings' Y coordinates and verify they do not collapse to one baseline.
	start := strings.Index(nearMax, `d="M`)
	if start < 0 {
		t.Fatalf("near-MaxFloat64 missing path:\n%s", nearMax)
	}
	end := strings.IndexByte(nearMax[start+3:], '"')
	pts := strings.Fields(nearMax[start+3 : start+3+end])
	if len(pts) != 2 {
		t.Fatalf("near-MaxFloat64 path points = %v, want 2", pts)
	}
	_, y0, ok0 := strings.Cut(pts[0], ",")
	_, y1, ok1 := strings.Cut(pts[1], ",")
	if !ok0 || !ok1 || y0 == y1 {
		t.Errorf("near-MaxFloat64 series collapsed to baseline (%s vs %s):\n%s", y0, y1, nearMax)
	}
	// Negative ticks must be measured for axis gutter width.
	neg := string(LineChart(LineChartConfig{
		Width:    200,
		ShowAxis: true,
		Series:   []LineSeries{{Name: "S", Values: []float64{-1000000, 0}}},
	}))
	if strings.Contains(neg, `x="27"`) {
		t.Errorf("negative axis ticks kept default 32px gutter instead of measuring -1000000:\n%s", neg)
	}
}
