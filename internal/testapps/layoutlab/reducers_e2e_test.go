package main

import (
	"encoding/json"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// The JS reducers recompute what crumbsFor and mixFor paint on the
// server; one table runs through both.
func TestReducersMatchTheirFirstPaint(t *testing.T) {
	t.Parallel()
	ctx := labBrowserCtx(t)
	cases := []struct {
		Path string `json:"path"`
		ID   string `json:"id"`
	}{
		{"/", ""}, {"/inbox", ""}, {"/inbox/42", "42"}, {"/items/3?view=list", "3"}, {"/slow3/x", ""}, {"/first/tag-1", ""},
	}
	in, _ := json.Marshal(cases)
	var got []struct{ Crumbs, Mix string }
	expr := labReducersJS + `; JSON.parse(` + "`" + string(in) + "`" + `).map(c => {
		const r = window.__gofastr._reducers, deps = {'route.path': c.path, 'route.params.id': c.id};
		return {Crumbs: r['lab.crumbs'](deps), Mix: r['lab.mix'](deps)};
	})`
	if err := chromedp.Do(ctx, chromedp.Navigate("about:blank"), chromedptest.EvalInto(expr, &got)); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		if want := crumbsFor(c.Path); got[i].Crumbs != want {
			t.Errorf("crumbs %q: reducer %q, first paint %q", c.Path, got[i].Crumbs, want)
		}
		if want := mixFor(c.Path, c.ID); got[i].Mix != want {
			t.Errorf("mix %q: reducer %q, first paint %q", c.Path, got[i].Mix, want)
		}
	}
}
