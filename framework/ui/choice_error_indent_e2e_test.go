package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestChoiceErrorLinesUpWithTheLabel(t *testing.T) {
	page := string(Checkbox(ToggleConfig{ID: "box", Name: "box", Label: "Accept", Error: "Accept to go on."})) +
		string(Radio(ToggleConfig{ID: "dot", Name: "dot", Value: "a", Label: "Canary", Error: "Pick another."})) +
		// The runtime places a refusal after the group's last option.
		strings.Replace(string(CheckboxGroup(CheckboxGroupConfig{ID: "grp", Name: "grp", Legend: "Regions", Options: []CheckboxGroupOption{{Value: "us", Label: "US"}}})),
			"</fieldset>", `<p id="grp-live" data-hui-field-error="live">Select a region.</p></fieldset>`, 1)
	th := theme.Default()
	css := th.CSSCustomProperties() + toggleStyle.Entry().CSSFor(th)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><meta charset=utf-8><style>%s</style></head><body>%s</body></html>`, css, page)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedp.WaitVisible(chromedp.ID("dot-error"))); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"box", "dot"} {
		var x []float64
		if err := chromedp.Do(ctx, chromedptest.EvalInto(fmt.Sprintf(`(() => { const f = document.getElementById(%q).closest('.fui-choice-field');
			return ['.fui-choice__text', '[data-hui-field-error]'].map(s => f.querySelector(s).getBoundingClientRect().left); })()`, id), &x)); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if diff := x[0] - x[1]; diff > 0.5 || diff < -0.5 {
			t.Errorf("%s: the label starts at x=%v and its error at x=%v", id, x[0], x[1])
		}
	}
	var x []float64
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`['legend', '#grp-live'].map(s => document.querySelector('.fui-choice-group ' + s).getBoundingClientRect().left)`, &x)); err != nil {
		t.Fatal(err)
	}
	if x[0] != x[1] {
		t.Errorf("the group's legend starts at x=%v and its error at x=%v", x[0], x[1])
	}
}
