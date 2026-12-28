package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// TabItem is a single tab with a label and content.
type TabItem struct {
	Label   string
	Content render.HTML
	// Href overrides the default fragment href with a same-origin deep link.
	Href string
	// Disabled renders the tab with aria-disabled="true", omits its href and
	// signal write, keeps its panel plainly hidden, and skips it during arrow-key roving.
	Disabled bool
}

// TabsConfig configures a signal-driven tab strip.
type TabsConfig struct {
	SignalName string            // required unless Slice is set
	Slice      *store.Slice[int] // optional; supplies the signal name + initial active index, takes precedence
	Tabs       []TabItem         // required, at least 1
	Class      string            // optional extra CSS class

	// StateAttrs adds data-state="active"/"inactive" to every tab.
	StateAttrs bool
	// ID is the tab and panel id prefix; empty derives it from the signal.
	ID string
	// VacateHidden ships hidden panels empty, their content in a JSON stash.
	VacateHidden bool
	// ExtraAttrs land on the root; class, id, data-hui-* and data-active are dropped.
	ExtraAttrs html.Attrs
	// Ctx scopes a derived id prefix to the page and reads a Slice's value.
	Ctx context.Context
}

var tabsStyle = registry.LazyStyle{Name: "fui-tabs", CSS: tabsCSS}

var tabsMaxPanels = headless.TabsMaxPanels()

// Tabs renders a signal-driven tab strip through headless.Tabs.
func Tabs(cfg TabsConfig) render.HTML {
	name := cfg.SignalName
	active := 0
	if cfg.Slice != nil {
		name = cfg.Slice.Name()
		active = cfg.Slice.Value(cfg.Ctx)
	}
	if name == "" {
		panic("ui: Tabs requires SignalName or Slice")
	}
	if len(cfg.Tabs) == 0 {
		panic("ui: Tabs requires at least one TabItem")
	}
	tabs := make([]headless.Tab, len(cfg.Tabs))
	for i, t := range cfg.Tabs {
		tabs[i] = headless.Tab{Label: t.Label, Panel: t.Content, Href: t.Href, Disabled: t.Disabled}
	}
	classes := headless.Classes{
		headless.PartRoot:      "fui-tabs",
		headless.PartTabsNav:   "fui-tabs-nav",
		headless.PartTab:       "fui-tab",
		headless.PartTabPanel:  "fui-tab-panel",
		headless.PartTabsPanel: "fui-tabs-content",
	}
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	out := headless.Tabs(headless.TabsProps{
		Name:         name,
		ID:           cfg.ID,
		Tabs:         tabs,
		Active:       active,
		VacateHidden: cfg.VacateHidden,
		StateAttrs:   cfg.StateAttrs,
		ExtraAttrs:   headless.Safe(cfg.ExtraAttrs, "class", "data-active"),
		Ctx:          cfg.Ctx,
	}, classes)
	return tabsStyle.WrapHTML(out)
}

func tabsCSS(_ style.Theme) string {
	var b strings.Builder
	b.WriteString(`:where([data-cui-comp="fui-tabs"]).fui-tabs{margin:0}`)
	b.WriteString(staticCSS("tabs.css"))
	b.WriteString(staticCSS("tabs_2.css"))
	b.WriteString(`@media (hover: hover){[data-cui-comp="fui-tabs"] .fui-tab:not([aria-disabled="true"]):hover{color:var(--fui-foreground, var(--color-text, #09090B))}}`)
	b.WriteString(`[data-cui-comp="fui-tabs"] .fui-tab[aria-disabled="true"]{opacity:var(--opacity-disabled, 0.5);cursor:not-allowed}`)
	b.WriteString(`[data-cui-comp="fui-tabs"] .fui-tab:focus-visible{outline:var(--stroke-focus, 2px) solid var(--color-text-subtle);outline-offset:calc(-1 * var(--stroke-focus-offset, 2px))}`)
	b.WriteString(`@media (pointer: coarse){[data-cui-comp="fui-tabs"] .fui-tab{min-block-size:var(--spacing-touch-target, 44px)}}`)
	b.WriteString(`[data-cui-comp="fui-tabs"] .fui-tabs-content{padding-top:var(--spacing-lg, 16px)}`)
	b.WriteString(`[data-cui-comp="fui-tabs"]>.fui-tabs-nav>.fui-tab[aria-selected="true"]{color:var(--fui-foreground, var(--color-text, #09090B));background:var(--fui-surface, var(--color-surface, #FFFFFF));box-shadow:var(--shadow-xs)}`)
	for i := range tabsMaxPanels {
		b.WriteString(fmt.Sprintf(`[data-cui-comp="fui-tabs"][data-active="%d"]>.fui-tabs-nav>.fui-tab[data-cui-tab-index="%d"]{color:var(--fui-foreground, var(--color-text, #09090B));background:var(--fui-surface, var(--color-surface, #FFFFFF));box-shadow:var(--shadow-xs)}`, i, i))
	}
	// Forced colours drop the selected tab's background and shadow, so it
	// takes a Highlight underline keyed on the state assistive technology reads.
	b.WriteString(staticCSS("tabs_3.css"))
	return b.String()
}
