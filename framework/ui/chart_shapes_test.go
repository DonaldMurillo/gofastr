package ui

import (
	"regexp"
	"strings"
	"testing"
)

// The heatmap and the scatter chart write their labels, cells and grid
// lines through writeChartText and openChartShape: numbers through ftoa,
// every label internal and escaped.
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
		if !regexp.MustCompile(c.pattern).MatchString(c.html) {
			t.Errorf("%s: no match for %s in\n%s", c.name, c.pattern, c.html)
		}
	}
}
