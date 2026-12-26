package headless

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A seed past the strip's last tab (5 on a three-tab strip) is painted
// as tab 0 (TabsProps.Active: out of range takes 0), and headless-tabs
// writes that index back into the signal, so the store, every other
// node bound to the signal, and the selected tab agree. Before, the
// store kept 5: a text binding read 5 beside tab 0 selected. An
// in-range seed and an unset signal are left as they are.
func TestE2E_TabsOutOfRangeSeedSettlesToPaintedTab(t *testing.T) {
	t.Parallel()
	strip := func(name string, active int) string {
		return string(Tabs(TabsProps{Name: name, Active: active, Tabs: []Tab{
			{Label: "One", Panel: render.Text("One panel")},
			{Label: "Two", Panel: render.Text("Two panel")},
			{Label: "Three", Panel: render.Text("Three panel")},
		}}, nil))
	}
	page := `<script type="application/json" id="gofastr-signals">{"oor":5,"neg":-1,"ok":1}</script>` +
		strip("oor", 5) + `<span id="oor-text" data-cui-signal="oor">5</span>` +
		strip("neg", -1) + strip("ok", 1) + strip("unset", 0)
	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, tabsLoaded) {
		t.Fatal("the strip marker never loaded headless-tabs")
	}
	if !pollTrue(ctx, `String(window.__gofastr.getSignal('oor')) === '0'`) {
		var v string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`String(window.__gofastr.getSignal('oor'))`, &v))
		t.Fatalf("an out-of-range seed stayed %s in the store; the strip paints tab 0", v)
	}
	var raw string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const strip = (id) => document.getElementById(id + '-tab-0').closest('[data-hui-tabs]');
		const sel = (id) => strip(id).querySelector('[aria-selected="true"]').textContent;
		return JSON.stringify({
			oorActive: strip('oor').getAttribute('data-active'),
			oorSelected: sel('oor'),
			oorText: document.getElementById('oor-text').textContent,
			neg: String(window.__gofastr.getSignal('neg')),
			negSelected: sel('neg'),
			ok: String(window.__gofastr.getSignal('ok')),
			okSelected: sel('ok'),
			unset: String(window.__gofastr.getSignal('unset')),
		});
	})()`, &raw)); err != nil {
		t.Fatal(err)
	}
	var got struct {
		OorActive, OorSelected, OorText string
		Neg, NegSelected                string
		Ok, OkSelected                  string
		Unset                           string
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.OorActive != "0" || got.OorSelected != "One" || got.OorText != "0" {
		t.Errorf("seed 5: data-active %q, selected %q, bound text %q; want 0, One, 0", got.OorActive, got.OorSelected, got.OorText)
	}
	if got.Neg != "0" || got.NegSelected != "One" {
		t.Errorf("seed -1: signal %q, selected %q; want 0, One", got.Neg, got.NegSelected)
	}
	if got.Ok != "1" || got.OkSelected != "Two" {
		t.Errorf("in-range seed 1: signal %q, selected %q; want 1, Two (left alone)", got.Ok, got.OkSelected)
	}
	if got.Unset != "undefined" {
		t.Errorf("an unset signal became %q; the module must not invent one", got.Unset)
	}
}

func TestE2E_TabsLiveIndexSettlesToExistingTab(t *testing.T) {
	t.Parallel()
	strip := Tabs(TabsProps{Name: "live", Active: 2, VacateHidden: true, Tabs: []Tab{
		{Label: "One", Panel: render.Text("One panel")},
		{Label: "Two", Panel: render.Text("Two panel"), Disabled: true},
		{Label: "Three", Panel: render.Text("Three panel")},
	}}, nil)
	b := startBehaviorServer(t, string(strip)+`<span id="live-value" data-cui-signal="live"></span>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, tabsLoaded) {
		t.Fatal("the strip marker never loaded headless-tabs")
	}
	for _, tc := range []struct {
		name  string
		value float64
		index int
		panel string
	}{
		{name: "past last tab", value: 7, index: 0, panel: "One panel"},
		{name: "disabled index", value: 1, index: 1, panel: "Two panel"},
		{name: "negative index", value: -1, index: 0, panel: "One panel"},
		{name: "fractional index", value: 1.5, index: 0, panel: "One panel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`window.__gofastr.setSignal('live', %g)`, tc.value)))
			if !pollTrue(ctx, fmt.Sprintf(`(() => {
				const index = %d;
				const tab = document.getElementById('live-tab-' + index);
				const panel = document.getElementById('live-panel-' + index);
				const strip = tab.closest('[data-hui-tabs]');
				return window.__gofastr.getSignal('live') === index &&
					document.getElementById('live-value').textContent === String(index) &&
					strip.getAttribute('data-active') === String(index) &&
					strip.querySelectorAll('[role="tab"][tabindex="0"]').length === 1 &&
					tab.tabIndex === 0 && tab.getAttribute('aria-selected') === 'true' &&
					strip.querySelectorAll('[role="tabpanel"]:not([hidden])').length === 1 &&
					!panel.hasAttribute('hidden') && !panel.hasAttribute('aria-hidden') &&
					panel.textContent === %q;
			})()`, tc.index, tc.panel)) {
				t.Fatalf("signal %g did not settle on tab %d and show %q", tc.value, tc.index, tc.panel)
			}
		})
	}
}
