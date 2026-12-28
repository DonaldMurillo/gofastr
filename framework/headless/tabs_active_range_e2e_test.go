package headless

import (
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestE2E_TabsOutOfRangeSeedSettlesToPaintedTab(t *testing.T) {
	t.Parallel()
	strip := func(name string, active int) string {
		return string(Tabs(TabsProps{Name: name, Active: active, Tabs: []Tab{
			{Label: "One", Panel: render.Text("One panel")},
			{Label: "Two", Panel: render.Text("Two panel")},
			{Label: "Three", Panel: render.Text("Three panel")},
		}}, nil))
	}
	ctx := openBehavior(t,
		`<script type="application/json" id="gofastr-signals">{"oor":5,"neg":-1,"ok":1}</script>`+
			strip("oor", 5)+`<span id="oor-text" data-cui-signal="oor">5</span>`+
			strip("neg", -1)+strip("ok", 1)+strip("unset", 0),
		TabsBehaviorName)
	mustPoll(t, ctx, `String(window.__gofastr.getSignal('oor')) === '0'`, "out-of-range seed did not settle to 0")
	got := evalInto[struct {
		OorActive, OorSelected, OorText string
		Neg, NegSelected                string
		Ok, OkSelected, Unset           string
	}](t, ctx, `(() => {
		const strip = (id) => document.getElementById(id + '-tab-0').closest('[data-hui-tabs]');
		const sel = (id) => strip(id).querySelector('[aria-selected="true"]').textContent;
		return {
			oorActive: strip('oor').getAttribute('data-active'), oorSelected: sel('oor'),
			oorText: document.getElementById('oor-text').textContent,
			neg: String(window.__gofastr.getSignal('neg')), negSelected: sel('neg'),
			ok: String(window.__gofastr.getSignal('ok')), okSelected: sel('ok'),
			unset: String(window.__gofastr.getSignal('unset')),
		};
	})()`)
	if got.OorActive != "0" || got.OorSelected != "One" || got.OorText != "0" {
		t.Errorf("seed 5: active=%q selected=%q text=%q", got.OorActive, got.OorSelected, got.OorText)
	}
	if got.Neg != "0" || got.NegSelected != "One" {
		t.Errorf("seed -1: signal=%q selected=%q", got.Neg, got.NegSelected)
	}
	if got.Ok != "1" || got.OkSelected != "Two" {
		t.Errorf("in-range seed 1: signal=%q selected=%q", got.Ok, got.OkSelected)
	}
	if got.Unset != "undefined" {
		t.Errorf("unset signal became %q", got.Unset)
	}
}

func TestE2E_TabsLiveIndexSettlesToExistingTab(t *testing.T) {
	t.Parallel()
	strip := Tabs(TabsProps{Name: "live", Active: 2, VacateHidden: true, Tabs: []Tab{
		{Label: "One", Panel: render.Text("One panel")},
		{Label: "Two", Panel: render.Text("Two panel"), Disabled: true},
		{Label: "Three", Panel: render.Text("Three panel")},
	}}, nil)
	ctx := openBehavior(t, string(strip)+`<span id="live-value" data-cui-signal="live"></span>`, TabsBehaviorName)
	for _, tc := range []struct {
		name  string
		value float64
		index int
		panel string
	}{
		{"past last tab", 7, 0, "One panel"},
		{"disabled index", 1, 1, "Two panel"},
		{"negative index", -1, 0, "One panel"},
		{"fractional index", 1.5, 0, "One panel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustEval(t, ctx, fmt.Sprintf(`window.__gofastr.setSignal('live', %g)`, tc.value))
			mustPollf(t, ctx, fmt.Sprintf(`(() => {
				const index = %d, tab = document.getElementById('live-tab-' + index), panel = document.getElementById('live-panel-' + index), strip = tab.closest('[data-hui-tabs]');
				return window.__gofastr.getSignal('live') === index && document.getElementById('live-value').textContent === String(index) &&
					strip.getAttribute('data-active') === String(index) && strip.querySelectorAll('[role="tab"][tabindex="0"]').length === 1 &&
					tab.tabIndex === 0 && tab.getAttribute('aria-selected') === 'true' && strip.querySelectorAll('[role="tabpanel"]:not([hidden])').length === 1 &&
					!panel.hasAttribute('hidden') && !panel.hasAttribute('aria-hidden') && panel.textContent === %q;
			})()`, tc.index, tc.panel), "signal %g did not settle on tab %d (%q)", tc.value, tc.index, tc.panel)
		})
	}
}
