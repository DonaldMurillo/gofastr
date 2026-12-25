package headless

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// The browser proof: a step moves the input's value (what the form
// submits), and the input keeps its spinbutton role.
func TestE2E_NamedCounterStepMovesTheSubmittedValue(t *testing.T) {
	body := `<form id="cf">` + string(Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 4}, nil)) + `</form>`
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	// The page's store seed (a store.Slice in the styled layer) is
	// what the step reads; this page has none, so seed it the way the
	// SSR seed would.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.setSignal('seats', 4); document.querySelector('[data-cui-signal-inc="seats"]').click()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `new FormData(document.getElementById('cf')).get('seats') === '5'`) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`String(new FormData(document.getElementById('cf')).get('seats')) + ' text=' + document.querySelector('input[name=seats]').textContent`, &got))
		t.Fatalf("after one step the form submits seats=%s, want 5", got)
	}
	var role string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('input[name=seats]').getAttribute('role') || ''`, &role)); err != nil {
		t.Fatal(err)
	}
	if role != "" {
		t.Fatalf("the counter's input was given role=%q over its spinbutton role", role)
	}
}
