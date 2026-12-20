package headless

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func renderTabs(p TabsProps) string { return string(Tabs(p, nil)) }

func TestTabsRendersRovingTabindexAndPanels(t *testing.T) {
	h := renderTabs(TabsProps{Name: "cfg", Tabs: []Tab{
		{Label: "General", Panel: render.Text("The general panel.")},
		{Label: "Secrets", Panel: render.Text("The secrets panel.")},
	}})
	for _, want := range []string{
		`<nav data-cui-internal="" role="tablist">`,
		`<a aria-selected="true" data-cui-signal-set="cfg:0" data-cui-tab-index="0" href="#cfg-panel-0" id="cfg-tab-0" role="tab" tabindex="0">General</a>`,
		`<a aria-selected="false" data-cui-signal-set="cfg:1" data-cui-tab-index="1" href="#cfg-panel-1" id="cfg-tab-1" role="tab" tabindex="-1">Secrets</a>`,
		`<div aria-labelledby="cfg-tab-0" data-cui-tab-index="0" id="cfg-panel-0" role="tabpanel" tabindex="0">The general panel.</div>`,
		`<div aria-labelledby="cfg-tab-1" data-cui-tab-index="1" hidden="until-found" id="cfg-panel-1" role="tabpanel" tabindex="-1">The secrets panel.</div>`,
		`data-active="0" data-cui-signal="cfg" data-cui-signal-attr="data-active" data-cui-signal-mode="attr" data-hui-tabs=""`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("tabs missing %q:\n%s", want, h)
		}
	}
	// Exactly one tab and its panel are in the tab order.
	if n := strings.Count(h, `tabindex="0"`); n != 2 {
		t.Errorf("%d tabindex=0 attrs, want 2 (the active tab and its panel):\n%s", n, h)
	}
	if strings.Contains(h, "aria-controls") {
		t.Errorf("a tab carries aria-controls; the panel names its tab through aria-labelledby alone:\n%s", h)
	}
}

func TestTabsVacateStashAndState(t *testing.T) {
	h := renderTabs(TabsProps{Name: "vac", Active: 1, VacateHidden: true, StateAttrs: true, Tabs: []Tab{
		{Label: "One", Panel: render.Text("First")},
		{Label: "Two", Panel: render.Text("Second")},
	}})
	for _, want := range []string{
		`data-hui-tabs-state="" data-hui-tabs-vacate=""`,
		`data-state="inactive"`,
		`data-state="active"`,
		`<div aria-labelledby="vac-tab-0" data-cui-internal="" data-cui-tab-index="0" hidden="until-found" id="vac-panel-0" role="tabpanel" tabindex="-1"></div>`,
		`<div aria-labelledby="vac-tab-1" data-cui-tab-index="1" id="vac-panel-1" role="tabpanel" tabindex="0">Second</div>`,
		`<script data-cui-internal="" data-hui-tabs-stash="true" type="application/json">`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("vacated tabs missing %q:\n%s", want, h)
		}
	}
	// The stash is JSON: index → HTML, with </ escaped.
	i := strings.Index(h, `data-hui-tabs-stash="true" type="application/json">`)
	rest := h[i+len(`data-hui-tabs-stash="true" type="application/json">`):]
	body := rest[:strings.Index(rest, "</script>")]
	var m map[string]string
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("the stash is not JSON: %v\n%s", err, body)
	}
	if m["0"] != "First" {
		t.Fatalf("stash[0] = %q, want First", m["0"])
	}
}

func TestTabsUnsafeHrefDegradesToFragment(t *testing.T) {
	for _, bad := range []string{
		"javascript:alert(1)",
		"#",
		"#a\r\n",
		"#a\x00",
		"#a%0d%0a",
		`#a\b`,
		"https://evil.example/tab",
		"//evil.example/tab",
		"mailto:test@example.com",
	} {
		h := renderTabs(TabsProps{Name: "ev", Tabs: []Tab{
			{Label: "A", Panel: render.Text("a"), Href: bad},
		}})
		if strings.Contains(h, `href=""`) {
			t.Errorf("href %q degraded to an empty anchor:\n%s", bad, h)
		}
		if !strings.Contains(h, `href="#ev-panel-0"`) {
			t.Errorf("href %q must degrade to the tab's fragment:\n%s", bad, h)
		}
	}
	for _, good := range []string{"#details", "?tab=1", "./details?tab=2", "details?tab=2", "/services/api#limits"} {
		h := renderTabs(TabsProps{Name: "ev", Tabs: []Tab{
			{Label: "A", Panel: render.Text("a"), Href: good},
		}})
		if !strings.Contains(h, `href="`+good+`"`) {
			t.Errorf("same-origin href %q did not survive:\n%s", good, h)
		}
	}
}

func TestTabsRefusesBrokenConfiguration(t *testing.T) {
	many := make([]Tab, 25)
	for i := range many {
		many[i] = Tab{Label: string(rune('A' + i)), Panel: render.Text("p")}
	}
	cases := []struct {
		name string
		p    TabsProps
	}{
		{"no name", TabsProps{Tabs: []Tab{{Label: "A", Panel: render.Text("a")}}}},
		{"no tabs", TabsProps{Name: "x"}},
		{"labelless tab", TabsProps{Name: "x", Tabs: []Tab{{Panel: render.Text("a")}}}},
		{"reserved signal name", TabsProps{Name: "__proto__", Tabs: []Tab{{Label: "A", Panel: render.Text("a")}}}},
		{"too many tabs", TabsProps{Name: "x", Tabs: many}},
	}
	for _, tc := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: rendering should have been refused", tc.name)
				}
			}()
			Tabs(tc.p, nil)
		}()
	}
	// Active out of range takes 0, not a refusal (carried state).
	h := renderTabs(TabsProps{Name: "x", Active: 9, Tabs: []Tab{{Label: "A", Panel: render.Text("a")}}})
	if !strings.Contains(h, `aria-selected="true"`) {
		t.Errorf("an out-of-range Active left no tab selected:\n%s", h)
	}
}

func TestTabsScrubbedCarriedLabels(t *testing.T) {
	h := renderTabs(TabsProps{Name: "x", Tabs: []Tab{{Label: "Set\r\ntings", Panel: render.Text("p")}}})
	if !strings.Contains(h, ">Settings<") {
		t.Errorf("a CR LF in a carried label reached the reader:\n%s", h)
	}
}

// A disabled tab's panel is plainly hidden: find-in-page and fragment
// links reveal a hidden="until-found" panel, and a search must not open
// what a click cannot.
func TestTabsDisabledPanelIsPlainlyHidden(t *testing.T) {
	h := renderTabs(TabsProps{Name: "lk", Tabs: []Tab{
		{Label: "Open", Panel: render.Text("open")},
		{Label: "Locked", Panel: render.Text("locked"), Disabled: true},
	}})
	want := `<div aria-labelledby="lk-tab-1" data-cui-tab-index="1" hidden="" id="lk-panel-1" role="tabpanel" tabindex="-1">locked</div>`
	if !strings.Contains(h, want) {
		t.Errorf("the disabled tab's panel is not plainly hidden; want %s in:\n%s", want, h)
	}
	if n := strings.Count(h, `until-found`); n != 0 {
		t.Errorf("%d until-found panels, want 0 (the only inactive tab is disabled):\n%s", n, h)
	}
}
