package ui_test

import (
	"strings"
	"testing"

	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// TestChartConfigStringsEscaped pins the property that every config
// string concatenated into the raw chart SVG (slice/series/bar Color,
// chart ID, LabelledBy) is attribute-escaped so it cannot break out of
// its SVG attribute and inject a handler or element. Asserted across
// all three chart surfaces (Pie, Bar, Line), which share the same
// string-concatenation render path.
func TestChartConfigStringsEscaped(t *testing.T) {
	t.Parallel()
	const colorAttack = `red" onload="alert(1)`
	const idAttack = `x"><script>alert(1)</script>`
	const classAttack = `x" onload="alert(1)`

	// forbidden substrings that would indicate a breakout.
	assertSafe := func(t *testing.T, out string) {
		t.Helper()
		for _, bad := range []string{
			`onload="alert(1)"`,
			`<script>alert(1)</script>`,
			`"><script`,
		} {
			if strings.Contains(out, bad) {
				t.Fatalf("attribute breakout reached SVG output: %q\n%s", bad, out)
			}
		}
	}

	t.Run("pie", func(t *testing.T) {
		h := ui.PieChart(ui.PieChartConfig{
			ID:         idAttack,
			LabelledBy: idAttack,
			Class:      classAttack,
			Slices:     []ui.PieSlice{{Value: 1, Color: colorAttack}},
		})
		assertSafe(t, string(h))
	})

	t.Run("bar", func(t *testing.T) {
		h := ui.BarChart(ui.BarChartConfig{
			ID:         idAttack,
			LabelledBy: idAttack,
			Class:      classAttack,
			Bars:       []ui.BarChartBar{{Label: "a", Value: 1, Color: colorAttack}},
		})
		assertSafe(t, string(h))
	})

	t.Run("line", func(t *testing.T) {
		h := ui.LineChart(ui.LineChartConfig{
			ID:         idAttack,
			LabelledBy: idAttack,
			Class:      classAttack,
			Series:     []ui.LineSeries{{Name: "s", Values: []float64{1, 2, 3}, Color: colorAttack, Area: true}},
		})
		assertSafe(t, string(h))
	})

	t.Run("sparkline", func(t *testing.T) {
		h := ui.Sparkline(ui.SparklineConfig{
			Values:     []float64{1, 2, 3},
			ID:         idAttack,
			LabelledBy: idAttack,
			// Color is a closed set: an attack value panics
			// (TestSparklineRefusesUnknownColor), so it never renders.
			Class: idAttack,
		})
		assertSafe(t, string(h))
	})

	t.Run("gauge", func(t *testing.T) {
		h := ui.Gauge(ui.GaugeConfig{
			Label:     idAttack,
			ValueText: idAttack,
			ID:        idAttack,
			Class:     classAttack,
			Value:     1,
		})
		assertSafe(t, string(h))
	})

	t.Run("scatter", func(t *testing.T) {
		h := ui.ScatterChart(ui.ScatterChartConfig{
			Series: []ui.ScatterSeries{{Name: idAttack, Color: colorAttack,
				Points: []ui.ScatterPoint{{X: 1, Y: 2, Label: idAttack}}}},
			XLabel: idAttack, YLabel: idAttack, ShowLegend: true,
			ID: idAttack, LabelledBy: idAttack, Class: classAttack,
		})
		assertSafe(t, string(h))
	})

	t.Run("heatmap", func(t *testing.T) {
		h := ui.Heatmap(ui.HeatmapConfig{
			Rows: []string{idAttack}, Cols: []string{idAttack}, Values: [][]float64{{1}},
			Format: func(float64) string { return idAttack },
			Color:  colorAttack, ShowLegend: true,
			ID: idAttack, LabelledBy: idAttack, Class: classAttack,
		})
		assertSafe(t, string(h))
	})

	t.Run("happy-path-palette-color", func(t *testing.T) {
		h := ui.PieChart(ui.PieChartConfig{
			Slices: []ui.PieSlice{{Value: 1, Color: "primary"}},
		})
		if !classTokenPresent(string(h), "fui-pie-chart__slice--primary") {
			t.Fatalf("palette color class missing: %s", h)
		}
	})
}
