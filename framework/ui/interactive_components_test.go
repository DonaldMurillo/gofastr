package ui

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestTabsRendersSignalSetOnButtons(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "activeTab",
		Tabs: []TabItem{
			{Label: "First"},
			{Label: "Second"},
			{Label: "Third"},
		},
	}
	html := Tabs(cfg)

	for i, tab := range cfg.Tabs {
		want := `data-cui-signal-set="activeTab:` + strconv.Itoa(i) + `"`
		if !strings.Contains(string(html), want) {
			t.Errorf("button %d (%q): expected %q in HTML\n%s", i, tab.Label, want, html)
		}
	}
}

func TestTabsWrapperHasSignalAttr(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "tab",
		Tabs:       []TabItem{{Label: "A"}},
	}
	html := Tabs(cfg)

	// The signal binding must live on the OUTER wrapper (the common
	// ancestor of nav + panels) so a single data-active attribute drives
	// BOTH the active button highlight and the visible panel.
	mustContain(t, html, `data-cui-signal="tab"`)
	mustContain(t, html, `data-cui-signal-mode="attr"`)
	mustContain(t, html, `data-cui-signal-attr="data-active"`)
	mustContain(t, html, `data-active="0"`)

	// The content wrapper must NOT carry the signal binding. If it did,
	// the binding couldn't reach the sibling nav buttons.
	if !strings.Contains(string(html), `<div class="fui-tabs-content" data-cui-internal="">`) {
		t.Errorf("content wrapper should be bare (no signal binding), got:\n%s", html)
	}
}

func TestTabsRendersAllPanels(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "p",
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("Content A")},
			{Label: "B", Content: render.Text("Content B")},
		},
	}
	html := Tabs(cfg)

	mustContain(t, html, "Content A")
	mustContain(t, html, "Content B")
	mustContain(t, html, `data-cui-tab-index="0"`)
	mustContain(t, html, `data-cui-tab-index="1"`)
}

func TestTabsFirstButtonActive(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "t",
		Tabs: []TabItem{
			{Label: "First"},
			{Label: "Second"},
		},
	}
	html := Tabs(cfg)

	// The initial active tab is expressed by the wrapper's data-active="0"
	// (CSS highlights the matching button), NOT a static class that would
	// stay stuck on the first tab after switching.
	mustContain(t, html, `data-active="0"`)
	mustContain(t, html, `aria-selected="true"`)

	count := strings.Count(string(html), `aria-selected="true"`)
	if count != 1 {
		t.Errorf("expected 1 aria-selected=\"true\", got %d", count)
	}

	// Regression: no always-on static active class. That was the bug
	// that froze the highlight on tab 0 after switching.
	if strings.Contains(string(html), `fui-tab--active`) {
		t.Errorf("static fui-tab--active class would freeze the highlight; active state must be data-driven:\n%s", html)
	}
}

// TestTabsActiveHighlightFollowsSignal pins the fix for the frozen
// highlight: the CSS must light up the active BUTTON (not just the
// panel) for each tab index, keyed off the wrapper's data-active.
func TestTabsActiveHighlightFollowsSignal(t *testing.T) {
	t.Parallel()
	css := tabsStyle.Entry().CSSFor(style.Theme{})
	for i := range 3 {
		btnRule := fmt.Sprintf(`[data-cui-comp="fui-tabs"][data-active="%d"]>.fui-tabs-nav>.fui-tab[data-cui-tab-index="%d"]`, i, i)
		if !strings.Contains(css, btnRule) {
			t.Errorf("missing active-button rule for tab %d (highlight won't move):\n%s", i, btnRule)
		}
	}
	// Panel visibility is the hidden attribute alone (headless.Tabs paints
	// it, headless-tabs keeps it in step): a display rule on a panel would
	// beat hidden="until-found" and stop find-in-page reaching it.
	if strings.Contains(css, ".fui-tab-panel{display") || strings.Contains(css, ".fui-tab-panel[data-cui-tab-index") {
		t.Errorf("the tabs sheet sets a panel's display:\n%s", css)
	}
}

// TestTabsPanelRuleCoversManyTabs pins the fix for the silent 6-tab cap:
// the CSS must cover every supported index, not a hardcoded 0..5.
func TestTabsPanelRuleCoversManyTabs(t *testing.T) {
	t.Parallel()
	css := tabsStyle.Entry().CSSFor(style.Theme{})
	last := tabsMaxPanels - 1
	rule := fmt.Sprintf(`[data-cui-comp="fui-tabs"][data-active="%d"]>.fui-tabs-nav>.fui-tab[data-cui-tab-index="%d"]`, last, last)
	if !strings.Contains(css, rule) {
		t.Errorf("CSS does not cover tab index %d (tabs beyond the cap never light up):\n%s", last, css)
	}
}

// TestTabsStripScrollsRatherThanWraps: a long strip stays one row and
// scrolls inside its box, as the tabs guide asks.
func TestTabsStripScrollsRatherThanWraps(t *testing.T) {
	t.Parallel()
	css := tabsStyle.Entry().CSSFor(style.Theme{})
	i := strings.Index(css, `.fui-tabs-nav{`)
	if i < 0 {
		t.Fatalf("no tab strip rule:\n%s", css)
	}
	rule := css[i : i+strings.Index(css[i:], "}")]
	for _, want := range []string{"flex-wrap:nowrap", "overflow-x:auto", "max-inline-size:100%"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the tab strip lost %q: %s", want, rule)
		}
	}
}

// TestTabsRejectsTooManyTabs guards the cap loudly instead of silently
// hiding panels past the CSS rule count.
func TestTabsRejectsTooManyTabs(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic for too many tabs")
		}
		if !strings.Contains(fmt.Sprintf("%v", r), "at most") {
			t.Fatalf("panic should explain the cap: %v", r)
		}
	}()
	tabs := make([]TabItem, tabsMaxPanels+1)
	for i := range tabs {
		tabs[i] = TabItem{Label: strconv.Itoa(i)}
	}
	Tabs(TabsConfig{SignalName: "t", Tabs: tabs})
}

func TestTabsSecondButtonNotActive(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "t",
		Tabs: []TabItem{
			{Label: "A"},
			{Label: "B"},
		},
	}
	html := Tabs(cfg)

	count := strings.Count(string(html), `aria-selected="false"`)
	if count != 1 {
		t.Errorf("expected 1 aria-selected=\"false\", got %d", count)
	}
}

func TestTabsPanicMissingSignalName(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic for empty SignalName")
		}
		if !strings.Contains(fmt.Sprintf("%v", r), "SignalName") {
			t.Fatalf("unexpected panic message: %v", r)
		}
	}()
	Tabs(TabsConfig{Tabs: []TabItem{{Label: "X"}}})
}

func TestTabsPanicEmptyTabs(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic for empty Tabs")
		}
		if !strings.Contains(fmt.Sprintf("%v", r), "TabItem") {
			t.Fatalf("unexpected panic message: %v", r)
		}
	}()
	Tabs(TabsConfig{SignalName: "x"})
}

func TestTabsCustomClass(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "t",
		Tabs:       []TabItem{{Label: "A"}},
		Class:      "my-extra",
	}
	html := Tabs(cfg)

	mustContain(t, html, `class="fui-tabs my-extra"`)
}

func TestTabsHasCompMarker(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "t",
		Tabs:       []TabItem{{Label: "A"}},
	}
	html := Tabs(cfg)

	mustContain(t, html, `data-cui-comp="fui-tabs"`)
}

func TestTabsRoleSemantics(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "t",
		Tabs: []TabItem{
			{Label: "A"},
			{Label: "B"},
		},
	}
	html := Tabs(cfg)

	mustContain(t, html, `role="tablist"`)
	if strings.Count(string(html), `role="tab"`) != 2 {
		t.Errorf("expected 2 role=tab, got %d", strings.Count(string(html), `role="tab"`))
	}
	if strings.Count(string(html), `role="tabpanel"`) != 2 {
		t.Errorf("expected 2 role=tabpanel, got %d", strings.Count(string(html), `role="tabpanel"`))
	}
}

func TestTabsSingleTab(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{
		SignalName: "t",
		Tabs:       []TabItem{{Label: "Only"}},
	}
	html := Tabs(cfg)

	mustContain(t, html, `data-cui-signal-set="t:0"`)
	mustContain(t, html, "Only")
	// The single tab is active via data-active="0" on the wrapper, not a
	// static class.
	mustContain(t, html, `data-active="0"`)
}

func TestTabsExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	html := Tabs(TabsConfig{
		SignalName: "t",
		Tabs:       []TabItem{{Label: "A"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(html)[:strings.Index(string(html), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("tabs root missing data-test:\n%s", root)
	}
}
