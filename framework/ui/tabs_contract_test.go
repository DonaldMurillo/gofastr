package ui

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// TestTabsZeroValueOutputPinned pins the FULL SSR output of a zero-value
// TabsConfig (no StateAttrs, no ID, no VacateHidden). The contract for the
// #320 contract knobs is that opting out keeps the bytes identical, so any
// change to the default render — a stray attribute, reordered markup, new
// wrapper marker — fails here before it ships. If you intended to change the
// default output, that is a compat decision, not a test fix: update the
// golden AND say so in the changelog.
func TestTabsZeroValueOutputPinned(t *testing.T) {
	t.Parallel()
	got := string(Tabs(TabsConfig{
		SignalName: "t",
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("alpha")},
			{Label: "B", Content: render.Text("beta")},
		},
	}))
	want := `<div class="fui-tabs" data-active="0" data-cui-signal="t" data-cui-signal-attr="data-active" data-cui-signal-mode="attr" data-hui-tabs="" data-cui-comp="fui-tabs"><nav class="fui-tabs-nav" data-cui-internal="" role="tablist"><a aria-selected="true" class="fui-tab" data-cui-signal-set="t:0" data-cui-tab-index="0" href="#t-panel-0" id="t-tab-0" role="tab" tabindex="0">A</a><a aria-selected="false" class="fui-tab" data-cui-signal-set="t:1" data-cui-tab-index="1" href="#t-panel-1" id="t-tab-1" role="tab" tabindex="-1">B</a></nav><div class="fui-tabs-content"><div aria-labelledby="t-tab-0" class="fui-tab-panel" data-cui-tab-index="0" id="t-panel-0" role="tabpanel" tabindex="0">alpha</div><div aria-labelledby="t-tab-1" class="fui-tab-panel" data-cui-tab-index="1" hidden="until-found" id="t-panel-1" role="tabpanel" tabindex="-1">beta</div></div></div>`
	if got != want {
		t.Errorf("zero-value Tabs output changed:\ngot:  %s\nwant: %s", got, want)
	}
}

// TestTabsStateAttrsOnAndOff covers both directions of the StateAttrs knob:
// on → data-state lands on every button with active/inactive tracking the
// initial index, plus the wrapper markers the runtime module keys on; off →
// no data-state anywhere and no wrapper markers (the golden test above pins
// the full zero-value shape; this asserts the specific absence so a failure
// names the regression).
func TestTabsStateAttrsOnAndOff(t *testing.T) {
	t.Parallel()
	on := string(Tabs(TabsConfig{
		SignalName: "s",
		StateAttrs: true,
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("a")},
			{Label: "B", Content: render.Text("b")},
			{Label: "C", Content: render.Text("c")},
		},
	}))
	if !strings.Contains(on, `data-cui-tab-index="0" data-state="active" href="#s-panel-0" id="s-tab-0" role="tab"`) {
		t.Errorf("active tab must carry data-state=active:\n%s", on)
	}
	for _, i := range []string{"1", "2"} {
		if !strings.Contains(on, `data-cui-tab-index="`+i+`" data-state="inactive" href="#s-panel-`+i+`" id="s-tab-`+i+`" role="tab"`) {
			t.Errorf("inactive tab %s must carry data-state=inactive:\n%s", i, on)
		}
	}
	if !strings.Contains(on, `data-hui-tabs-state=""`) {
		t.Errorf("wrapper must carry the data-hui-tabs-state marker:\n%s", on)
	}
	if !strings.Contains(on, ``) {
		t.Errorf("wrapper must demand-load the tabs module:\n%s", on)
	}

	off := string(Tabs(TabsConfig{
		SignalName: "s",
		Tabs:       []TabItem{{Label: "A"}, {Label: "B"}},
	}))
	if strings.Contains(off, "data-state") {
		t.Errorf("zero-value Tabs must not emit data-state:\n%s", off)
	}
	if strings.Contains(off, "data-hui-tabs-state") || strings.Contains(off, "data-cui-prefetch") {
		t.Errorf("zero-value Tabs must not emit the tabs module markers:\n%s", off)
	}
}

var labelledByRe = regexp.MustCompile(`aria-labelledby="([^"]+)"`)
var idRe = regexp.MustCompile(` id="([^"]+)"`)

// TestTabsPanelsNameTheirTabs asserts the pairing that survives without
// aria-controls (Modern Web Guidance's tabs guide leaves it out): every
// panel's aria-labelledby names a tab id in the same render, by index,
// and no tab carries aria-controls. This is the pairing a port's AT
// parity and test locators lean on.
func TestTabsPanelsNameTheirTabs(t *testing.T) {
	t.Parallel()
	const idBase = "settings"
	out := string(Tabs(TabsConfig{
		SignalName: "c",
		ID:         idBase,
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("a")},
			{Label: "B", Content: render.Text("b")},
			{Label: "C", Content: render.Text("c")},
		},
	}))

	if strings.Contains(out, "aria-controls") {
		t.Errorf("a tab carries aria-controls:\n%s", out)
	}
	labels := labelledByRe.FindAllStringSubmatch(out, -1)
	if len(labels) != 3 {
		t.Fatalf("expected 3 aria-labelledby (one per panel), got %d:\n%s", len(labels), out)
	}
	ids := idRe.FindAllStringSubmatch(out, -1)
	if len(ids) != 6 { // 3 tabs + 3 panels
		t.Fatalf("expected 6 id attributes (3 tabs + 3 panels), got %d:\n%s", len(ids), out)
	}
	for i, m := range labels {
		if want := idBase + "-tab-" + strconv.Itoa(i); m[1] != want {
			t.Errorf("panel %d is labelled by %q, want %q:\n%s", i, m[1], want, out)
		}
	}
	for i := range 3 {
		tabID := idBase + "-tab-" + strconv.Itoa(i)
		panelID := idBase + "-panel-" + strconv.Itoa(i)
		if !strings.Contains(out, `id="`+tabID+`"`) {
			t.Errorf("tab %d id %q missing:\n%s", i, tabID, out)
		}
		if !strings.Contains(out, `id="`+panelID+`"`) {
			t.Errorf("panel %d id %q missing:\n%s", i, panelID, out)
		}
	}
}

var stashBodyRe = regexp.MustCompile(`(?s)data-hui-tabs-stash="true"[^>]*>(.*?)</script>`)

// TestTabsVacateHiddenShipsStashOnly: with VacateHidden the ACTIVE panel's
// content ships in the DOM, every INACTIVE panel ships empty, and their
// content lives only in the adjacent JSON stash keyed by tab index.
func TestTabsVacateHiddenShipsStashOnly(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName:   "v",
		VacateHidden: true,
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("alpha-body")},
			{Label: "B", Content: render.Text("beta-body")},
			{Label: "C", Content: render.Text("gamma-body")},
		},
	}))

	if !strings.Contains(out, `data-hui-tabs-vacate=""`) {
		t.Errorf("wrapper must carry the vacate marker:\n%s", out)
	}
	// VacateHidden ALONE must arm the module loader. Without it the panels
	// ship empty and nothing ever restores them: the stash is inert data and
	// the tabs module is the only thing that reads it.
	//
	// Nothing covered this arm. TestTabsStateAttrsOnAndOff asserts the
	// attribute only under StateAttrs, TestTabsContractKnobsCompose sets all
	// three knobs at once, and the runtime e2e fixtures hand-write
	//  into their HTML — so none of them can observe
	// the component failing to emit it.
	if !strings.Contains(out, `data-cui-tab-index="0" id="v-panel-0" role="tabpanel" tabindex="0">alpha-body<`) {
		t.Errorf("active panel content must ship in the DOM:\n%s", out)
	}
	if strings.Contains(out, "beta-body") && !strings.Contains(out, `data-hui-tabs-stash`) {
		t.Errorf("inactive content leaked into the DOM:\n%s", out)
	}
	// Inactive panels are EMPTY shells.
	for _, i := range []string{"1", "2"} {
		if !strings.Contains(out, `data-cui-tab-index="`+i+`" hidden="until-found" id="v-panel-`+i+`" role="tabpanel" tabindex="-1"></div>`) {
			t.Errorf("inactive panel %s must ship empty:\n%s", i, out)
		}
	}

	m := stashBodyRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("stash script missing:\n%s", out)
	}
	var stash map[string]string
	if err := json.Unmarshal([]byte(m[1]), &stash); err != nil {
		t.Fatalf("stash is not valid JSON: %v\n%s", err, m[1])
	}
	want := map[string]string{"1": "beta-body", "2": "gamma-body"}
	if len(stash) != len(want) {
		t.Errorf("stash = %v, want %v", stash, want)
	}
	for k, v := range want {
		if stash[k] != v {
			t.Errorf("stash[%q] = %q, want %q", k, stash[k], v)
		}
	}
	if _, ok := stash["0"]; ok {
		t.Errorf("active panel must not be stashed: %v", stash)
	}
}

// TestTabsVacateStashEscapesScriptTerminator: panel content containing a
// literal </script> must not terminate the inline stash script early. The
// stash body must contain no raw "</" sequence and must JSON-decode back to
// the original content.
func TestTabsVacateStashEscapesScriptTerminator(t *testing.T) {
	t.Parallel()
	raw := `<p>alpha</p><script>alert(1)</script>`
	out := string(Tabs(TabsConfig{
		SignalName:   "e",
		VacateHidden: true,
		Tabs: []TabItem{
			{Label: "A", Content: render.HTML("safe")},
			{Label: "B", Content: render.HTML(raw)},
		},
	}))
	m := stashBodyRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("stash script missing:\n%s", out)
	}
	if strings.Contains(m[1], "</") {
		t.Errorf("stash body must escape every </ sequence, got:\n%s", m[1])
	}
	var stash map[string]string
	if err := json.Unmarshal([]byte(m[1]), &stash); err != nil {
		t.Fatalf("stash is not valid JSON: %v\n%s", err, m[1])
	}
	if stash["1"] != raw {
		t.Errorf("stash[1] = %q, want the original content %q", stash["1"], raw)
	}
}

// TestTabsVacateSingleTabNoStash: with one tab there is no hidden panel, so
// no stash script and no dead marker weight beyond the vacate opt-in.
func TestTabsVacateSingleTabNoStash(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName:   "one",
		VacateHidden: true,
		Tabs:         []TabItem{{Label: "Only", Content: render.Text("solo")}},
	}))
	if strings.Contains(out, "data-hui-tabs-stash") {
		t.Errorf("single-tab strip must not ship a stash:\n%s", out)
	}
	if !strings.Contains(out, `id="one-panel-0" role="tabpanel" tabindex="0">solo<`) {
		t.Errorf("the only panel ships its content:\n%s", out)
	}
}

// TestTabsContractKnobsCompose: all three knobs at once produce one wrapper
// carrying both markers and one prefetch attr (not two), ids on every
// button/panel, and a stash that references panels by index only.
func TestTabsContractKnobsCompose(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName:   "x",
		ID:           "allthree",
		StateAttrs:   true,
		VacateHidden: true,
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("a")},
			{Label: "B", Content: render.Text("b")},
		},
	}))
	// The prefetch bridge is gone with the retired module: the strip's
	// own data-hui-tabs marker loads headless-tabs on first paint.
	if !strings.Contains(out, `data-hui-tabs=""`) {
		t.Errorf("the strip must carry its own module marker:\n%s", out)
	}
	if !strings.Contains(out, `aria-labelledby="allthree-tab-1"`) {
		t.Errorf("the panel's aria-labelledby must survive vacate:\n%s", out)
	}
	if !strings.Contains(out, `data-cui-tab-index="1" data-state="inactive" href="#allthree-panel-1" id="allthree-tab-1"`) {
		t.Errorf("data-state must survive vacate:\n%s", out)
	}
}

func TestTabsCSSCoarseTouchTargetAndInsetFocus(t *testing.T) {
	t.Parallel()
	css := tabsCSS(style.Theme{})
	for _, want := range []string{
		`@media (hover: hover){[data-cui-comp="fui-tabs"] .fui-tab:not([aria-disabled="true"]):hover`,
		`[data-cui-comp="fui-tabs"] .fui-tab[aria-disabled="true"]{opacity:var(--opacity-disabled, 0.5);cursor:not-allowed}`,
		`[data-cui-comp="fui-tabs"]>.fui-tabs-nav>.fui-tab[aria-disabled="true"]{color:GrayText;border-color:GrayText}`,
		`[data-cui-comp="fui-tabs"]>.fui-tabs-nav>.fui-tab[aria-selected="true"][aria-disabled="true"]{color:GrayText;border-color:Highlight}`,
		`outline-offset:calc(-1 * var(--stroke-focus-offset, 2px))`,
		`@media (pointer: coarse){[data-cui-comp="fui-tabs"] .fui-tab{min-block-size:var(--spacing-touch-target, 44px)}}`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("tabsCSS missing %q:\n%s", want, css)
		}
	}
}

func TestTabsItemDisabledAndHref(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName: "svc",
		ID:         "svc",
		Tabs: []TabItem{
			{Label: "Overview", Content: render.Text("one")},
			{Label: "Limits", Href: "/services/api#limits", Content: render.Text("two")},
			{Label: "Audit", Disabled: true, Content: render.Text("three")},
		},
	}))
	if !strings.Contains(out, `href="/services/api#limits" id="svc-tab-1"`) {
		t.Errorf("TabItem.Href not forwarded:\n%s", out)
	}
	if !strings.Contains(out, `aria-disabled="true" aria-selected="false" class="fui-tab" id="svc-tab-2" role="tab" tabindex="-1">Audit</a>`) {
		t.Errorf("disabled tab must carry aria-disabled and omit href and data-cui-* wiring:\n%s", out)
	}
	if !strings.Contains(out, `data-cui-tab-index="2" hidden="" id="svc-panel-2"`) {
		t.Errorf("disabled tab panel must carry plain hidden (not until-found):\n%s", out)
	}
}
