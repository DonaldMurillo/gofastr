package ui_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// TestChartLabelsEscapeLikeRender runs one table through a pie slice's
// <title> and the chart's id attribute, requiring render.Escape's
// spelling in both.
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
