package headless

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// railPaths runs a rail test with the browser's checkVisibility() and
// without it, the way Safari before 17.4 runs the rail.
var railPaths = []struct{ name, prefix string }{
	{"native", ""},
	{"fallback", `<script>delete Element.prototype.checkVisibility</script>`},
}

func TestRailSkipsHiddenTargets(t *testing.T) {
	t.Parallel()
	for _, path := range railPaths {
		t.Run(path.name, func(t *testing.T) { testRailSkipsHiddenTargets(t, path.prefix) })
	}
}

func testRailSkipsHiddenTargets(t *testing.T, prefix string) {
	for _, hidden := range []string{
		`<section id="concealed" hidden>Hidden</section>`,
		`<section id="concealed" style="display:none">Hidden</section>`,
		`<details><summary>More</summary><section id="concealed">Hidden</section></details>`,
	} {
		t.Run(hidden, func(t *testing.T) {
			nav := Rail(RailProps{
				Label: "Sections", ObserveSelector: "#region",
				Items: []RailItem{{Anchor: "visible", Text: "Visible"}, {Anchor: "concealed", Text: "Hidden"}},
			}, nil)
			body := prefix + string(nav) + `<div style="height:120vh"></div><div id="region"><section id="visible" style="height:120vh">Visible</section>` + hidden + `</div><div style="height:200vh"></div>`
			ctx := behaviorPage(t, startBehaviorServer(t, body))
			if !pollTrue(ctx, controlsLoadedExpr("headless-rail")) {
				t.Fatal("rail module did not load")
			}
			var concealed bool
			if err := chromedp.Do(ctx, chromedptest.EvalInto(railActiveExpr("[data-hui-rail]", "concealed"), &concealed)); err != nil {
				t.Fatal(err)
			}
			if concealed {
				t.Error("hidden target became active above every section")
			}
			if err := chromedp.Do(ctx,
				chromedp.Evaluate[chromedp.Void](`(() => { const section = document.getElementById('visible'); scrollTo(0, section.offsetTop + section.offsetHeight + 100); })()`),
				chromedp.Poll[chromedp.Void](railActiveExpr("[data-hui-rail]", "visible"), chromedp.WithPollingTimeout(2*time.Second)),
			); err != nil {
				var state string
				_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({scrollY, targets: ['visible', 'concealed'].map(id => { const target = document.getElementById(id); return {id, rect: target.getBoundingClientRect().toJSON(), rects: target.getClientRects().length,  active: document.querySelector('a.is-active')?.getAttribute('href')}; })})`, &state))
				t.Fatalf("rail must retain the last visible section, not the hidden target: %v; state: %s", err, state)
			}
		})
	}
}

func TestRailBootSkipsHiddenTargets(t *testing.T) {
	t.Parallel()
	for _, path := range railPaths {
		t.Run(path.name, func(t *testing.T) { testRailBootSkipsHiddenTargets(t, path.prefix) })
	}
}

func testRailBootSkipsHiddenTargets(t *testing.T, prefix string) {
	for _, scenario := range []struct {
		name   string
		body   string
		active string
	}{
		{"hidden first", `<section id="concealed" hidden>Hidden</section><section id="visible">Visible</section>`, "visible"},
		{"hidden last", `<section id="visible">Visible</section><section id="concealed" hidden>Hidden</section>`, "visible"},
		{"closed details", `<details><summary>More</summary><section id="concealed">Hidden</section></details><section id="visible">Visible</section>`, "visible"},
		{"all hidden", `<section id="concealed" hidden>Hidden</section>`, ""},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			nav := Rail(RailProps{
				Label: "Sections", ObserveSelector: "#region",
				Items: []RailItem{{Anchor: "concealed", Text: "Hidden"}, {Anchor: "visible", Text: "Visible"}},
			}, nil)
			ctx := behaviorPage(t, startBehaviorServer(t, prefix+string(nav)+`<div style="height:120vh"></div><div id="region">`+scenario.body+`</div>`))
			if !pollTrue(ctx, controlsLoadedExpr("headless-rail")) {
				t.Fatal("rail module did not load")
			}
			var active string
			if err := chromedp.Do(ctx,
				chromedp.Evaluate[chromedp.Void](`new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))`, chromedp.EvalAwaitPromise),
				chromedptest.EvalInto(`document.querySelector('[data-hui-rail] a.is-active')?.getAttribute('href').slice(1) || ''`, &active),
			); err != nil {
				t.Fatal(err)
			}
			if active != scenario.active {
				t.Fatalf("initial active target = %q, want %q", active, scenario.active)
			}
		})
	}
}
