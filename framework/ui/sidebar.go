package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// SidebarVariant selects the sidebar's wide-screen form; below the drawer breakpoint every variant is a drawer.
type SidebarVariant string

const (
	SidebarPersistent  SidebarVariant = "persistent"
	SidebarCollapsible SidebarVariant = "collapsible"
	SidebarOffCanvas   SidebarVariant = "off-canvas"
	SidebarAutoHide    SidebarVariant = "auto-hide"
)

func checkSidebarVariant(v SidebarVariant) {
	switch v {
	case "", SidebarPersistent, SidebarCollapsible, SidebarOffCanvas, SidebarAutoHide:
	default:
		panic("ui: Sidebar unknown Variant " + string(v) +
			`. Pick one of: "" (persistent), "collapsible", "off-canvas", "auto-hide"`)
	}
}

// SidebarCollapse selects who owns the collapsed rail: the runtime's localStorage (Auto) or the server.
type SidebarCollapse string

const (
	SidebarCollapseAuto      SidebarCollapse = ""
	SidebarCollapseCollapsed SidebarCollapse = "collapsed"
	SidebarCollapseExpanded  SidebarCollapse = "expanded"
)

func checkSidebarCollapse(c SidebarCollapse) {
	switch c {
	case SidebarCollapseAuto, SidebarCollapseCollapsed, SidebarCollapseExpanded:
	default:
		panic("ui: Sidebar unknown Collapse " + string(c) +
			`. Pick one of: "" (auto), "collapsed", "expanded"`)
	}
}

// SidebarGroupMarkup selects the group dialect: details (the zero value) or a script-driven button.
type SidebarGroupMarkup string

const (
	SidebarGroupDetails SidebarGroupMarkup = ""
	SidebarGroupButton  SidebarGroupMarkup = "button"
)

func checkSidebarGroupMarkup(m SidebarGroupMarkup) {
	switch m {
	case SidebarGroupDetails, SidebarGroupButton:
	default:
		panic("ui: Sidebar unknown GroupMarkup " + string(m) +
			`. Pick one of: "" (details), "button"`)
	}
}

// StackBreakpoint is the width a responsive piece switches posture at.
type StackBreakpoint string

const (
	// StackBelowMD switches below md (48rem); the zero value.
	StackBelowMD StackBreakpoint = ""
	// StackBelowLG switches below lg (64rem), tablets with phones.
	StackBelowLG StackBreakpoint = "lg"
)

func checkStackBreakpoint(b StackBreakpoint) {
	switch b {
	case StackBelowMD, StackBelowLG:
	default:
		panic("ui: unknown StackBreakpoint " + string(b) + `. Pick one of: "" (below md), "lg" (below lg)`)
	}
}

// SidebarItem is one navigation entry; Children form a nested group.
type SidebarItem struct {
	Label    string
	Href     string
	Icon     render.HTML
	Children []SidebarItem
	// Roles limits the item to users holding one of them (SetRolesExtractor).
	Roles []string
	// Active marks the item current whatever the path.
	Active bool
	// MatchPath replaces the exact Href match with a section prefix.
	MatchPath string
	// Count is a muted figure at the row's end, hidden in the collapsed rail.
	Count render.HTML
	// Open renders a group expanded on first paint.
	Open bool
}

// SidebarConfig describes a navigation sidebar.
type SidebarConfig struct {
	// Ctx is the language of a standalone SidebarDrawerTrigger; nil is English.
	Ctx context.Context

	// Title is the sidebar's top heading. Empty omits it.
	Title string

	// NavLabel names the navigation landmark. Defaults to "Primary".
	NavLabel string

	// Items is the navigation tree. None left after the role filter renders nothing.
	Items []SidebarItem

	// CurrentPath marks the current link on the server; when empty, Sidebar
	// falls back to render.RequestPath(ctx) and then leaves updates to the runtime.
	CurrentPath string

	// Variant defaults to SidebarPersistent.
	Variant SidebarVariant
	// Compact is a documentation rail: tighter links and a thin current marker.
	Compact bool
	// SectionLabels draws group headers as small uppercase section labels.
	SectionLabels bool
	// RaisedCurrent draws the current link as a raised pill, not a grey fill.
	RaisedCurrent bool

	// DrawerBreakpoint is the width below which the column becomes the drawer.
	DrawerBreakpoint StackBreakpoint

	// Collapse picks who owns the collapsible variant's state.
	Collapse SidebarCollapse

	// GroupMarkup selects the dialect used for items with Children.
	GroupMarkup SidebarGroupMarkup

	// Prepend renders between the title and the nav on every body path, with the request where there is one.
	Prepend component.Component

	// Footer is optional content at the bottom.
	Footer render.HTML

	// DrawerTitle is the drawer header's brand; empty falls back to Title.
	DrawerTitle string
	// DrawerCloseLabel names the drawer's dismiss button; empty is the i18nui phrase.
	DrawerCloseLabel string

	// DrawerName is the drawer widget's name. Defaults to "ui-sidebar-drawer".
	DrawerName string

	// CollapseStorageKey overrides the SidebarCollapseAuto localStorage key.
	CollapseStorageKey string

	// CollapseLabel names the collapse button while expanded.
	CollapseLabel string

	// ExpandLabel names the collapse button while collapsed.
	ExpandLabel string

	// CollapseText is the collapse button's visible word; keep it inside CollapseLabel.
	CollapseText string

	// SuppressDrawerTrigger omits the hamburger, for a SidebarDrawerTrigger elsewhere.
	SuppressDrawerTrigger bool

	// NativeMobile adds a native disclosure for when scripting is disabled.
	NativeMobile bool

	// ExtraAttrs land on the root; class, id, aria-label, data-collapsed and the wiring are dropped.
	ExtraAttrs html.Attrs
}

var sidebarStyle = registry.LazyStyle{Name: "ui-sidebar", CSS: sidebarCSS, Load: registry.LoadPrewarm}

func sidebarClasses(variant SidebarVariant) headless.Classes {
	return headless.Classes{
		headless.PartRoot:                  "fui-sidebar fui-sidebar--" + string(variant),
		headless.PartSidebarDrawer:         "fui-sidebar__hamburger fui-sidebar__hamburger--" + string(variant),
		headless.PartSidebarInline:         "fui-sidebar__inline",
		headless.PartSidebarToggle:         "fui-sidebar__collapse",
		headless.PartTitle:                 "fui-sidebar__title",
		headless.PartSidebarPrepend:        "fui-sidebar__prepend",
		headless.PartSidebarNav:            "fui-sidebar__nav",
		headless.PartBody:                  "fui-sidebar__list",
		headless.PartSidebarItem:           "fui-sidebar__item",
		headless.Part("sidebar-item--sub"): "fui-sidebar__item--sub",
		headless.PartControl:               "fui-sidebar__link",
		headless.PartSidebarGroup:          "fui-sidebar__group",
		headless.PartSidebarGroupToggle:    "fui-sidebar__group-toggle",
		headless.PartSidebarGroupList:      "fui-sidebar__sublist",
		headless.PartIcon:                  "fui-sidebar__icon",
		headless.Part("icon--fallback"):    "fui-sidebar__icon--fallback",
		headless.PartText:                  "fui-sidebar__label",
		headless.PartSidebarCount:          "fui-sidebar__count",
		headless.PartFooter:                "fui-sidebar__footer",
	}
}

// withDefaults fills the empty Variant and DrawerName, so a trigger, a
// body and the mounted drawer resolve the same widget name.
func (c SidebarConfig) withDefaults() SidebarConfig {
	if c.Variant == "" {
		c.Variant = SidebarPersistent
	}
	if c.DrawerName == "" {
		c.DrawerName = "ui-sidebar-drawer"
	}
	return c
}

// Sidebar renders the inline nav column and the hamburger that opens the MountSidebar drawer.
func Sidebar(cfg SidebarConfig) component.Component {
	return sidebarComponent{cfg: cfg.withDefaults()}
}

var rolesExtractor func(ctx context.Context) []string

// SidebarDrawerTrigger renders the hamburger alone, for a header beside SuppressDrawerTrigger.
func SidebarDrawerTrigger(cfg SidebarConfig) render.HTML {
	cfg = cfg.withDefaults()
	checkSidebarVariant(cfg.Variant)
	checkStackBreakpoint(cfg.DrawerBreakpoint)
	classes := drawerTriggerClasses(cfg.Variant)
	if cfg.DrawerBreakpoint == StackBelowLG {
		classes[headless.PartRoot] += " fui-sidebar__hamburger--drawer-below-lg"
	}
	drawerLabel := i18nui.SidebarOpenDrawer.Text(cfg.Ctx)
	if cfg.Compact {
		drawerLabel = cfg.navLabel(cfg.Ctx)
		classes[headless.PartRoot] += " fui-sidebar__hamburger--labelled"
	}
	if cfg.NativeMobile {
		classes[headless.PartRoot] += " fui-sidebar__hamburger--native"
	}
	return sidebarStyle.WrapHTML(headless.SidebarDrawerTrigger(headless.SidebarProps{
		DrawerName:  cfg.DrawerName,
		DrawerLabel: drawerLabel,
		Variant:     string(cfg.Variant),
	}, classes))
}

func drawerTriggerClasses(variant SidebarVariant) headless.Classes {
	return headless.Classes{
		headless.PartRoot: "fui-sidebar__hamburger fui-sidebar__hamburger--" + string(variant),
	}
}

// SetRolesExtractor installs the request's roles for SidebarItem.Roles; nil disables it.
func SetRolesExtractor(f func(ctx context.Context) []string) { rolesExtractor = f }

func sidebarVisible(ctx context.Context, it SidebarItem) bool {
	if len(it.Roles) == 0 || rolesExtractor == nil {
		return true
	}
	for _, r := range rolesExtractor(ctx) {
		for _, want := range it.Roles {
			if r == want {
				return true
			}
		}
	}
	return false
}

func filterSidebarItems(ctx context.Context, items []SidebarItem) []SidebarItem {
	if rolesExtractor == nil {
		return items
	}
	out := make([]SidebarItem, 0, len(items))
	for _, it := range items {
		if !sidebarVisible(ctx, it) {
			continue
		}
		if len(it.Children) > 0 {
			it.Children = filterSidebarItems(ctx, it.Children)
			if len(it.Children) == 0 && it.Href == "" {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func (c SidebarConfig) withFilteredItems(ctx context.Context) SidebarConfig {
	c.Items = filterSidebarItems(ctx, c.Items)
	return c
}

type sidebarComponent struct{ cfg SidebarConfig }

// RenderCtx renders the sidebar with the items ctx's roles may see.
func (s sidebarComponent) RenderCtx(ctx context.Context) render.HTML {
	cfg := s.cfg.withFilteredItems(ctx)
	if len(cfg.Items) == 0 && len(s.cfg.Items) > 0 {
		return ""
	}
	return sidebarComponent{cfg: cfg}.render(ctx)
}

func (s sidebarComponent) Render() render.HTML { return s.RenderCtx(context.Background()) }

func (s sidebarComponent) render(ctx context.Context) render.HTML {
	cfg := s.cfg
	if cfg.CurrentPath == "" {
		cfg.CurrentPath = render.RequestPath(ctx)
	}
	checkSidebarVariant(cfg.Variant)
	checkSidebarCollapse(cfg.Collapse)
	checkSidebarGroupMarkup(cfg.GroupMarkup)
	checkStackBreakpoint(cfg.DrawerBreakpoint)
	if len(cfg.Items) == 0 {
		return ""
	}
	classes, drawerLabel := sidebarRenderClasses(ctx, cfg)
	collapse, storageKey, serverCollapsed := sidebarCollapseState(cfg)
	collapseLabel, expandLabel, collapseText := sidebarCollapseLabels(ctx, cfg)

	out := headless.Sidebar(headless.SidebarProps{
		NavLabel:           cfg.navLabel(ctx),
		Title:              cfg.Title,
		Items:              sidebarNavItems(cfg),
		Variant:            string(cfg.Variant),
		Collapse:           collapse,
		ServerCollapsed:    serverCollapsed,
		DrawerName:         cfg.DrawerName,
		DrawerLabel:        drawerLabel,
		CollapseStorageKey: storageKey,
		HideDrawerTrigger:  cfg.SuppressDrawerTrigger,
		CollapseLabel:      collapseLabel,
		ExpandLabel:        expandLabel,
		ToggleIcon:         Icon("panel-left", IconConfig{Size: "16"}),
		ToggleText:         collapseText,
		GroupMarkup:        string(cfg.GroupMarkup),
		GroupIDPrefix:      cfg.DrawerName + "-inline",
		Prepend:            sidebarPrepend(ctx, cfg),
		Footer:             cfg.Footer,
		ExtraAttrs:         headless.Safe(cfg.ExtraAttrs),
	}, classes)
	if !cfg.NativeMobile {
		return sidebarStyle.WrapHTML(out)
	}
	return wrapSidebarNativeMobile(ctx, cfg, out)
}

func sidebarRenderClasses(ctx context.Context, cfg SidebarConfig) (headless.Classes, string) {
	classes := sidebarClasses(cfg.Variant)
	drawerLabel := i18nui.SidebarOpenDrawer.Text(ctx)
	if cfg.SectionLabels {
		classes[headless.PartRoot] += " fui-sidebar--section-labels"
	}
	if cfg.RaisedCurrent {
		classes[headless.PartRoot] += " fui-sidebar--raised-current"
	}
	if cfg.Compact {
		classes[headless.PartRoot] += " fui-sidebar--compact"
		drawerLabel = cfg.navLabel(ctx)
		classes[headless.PartSidebarDrawer] += " fui-sidebar__hamburger--labelled"
	}
	if cfg.DrawerBreakpoint == StackBelowLG {
		classes[headless.PartRoot] += " fui-sidebar--drawer-below-lg"
		classes[headless.PartSidebarDrawer] += " fui-sidebar__hamburger--drawer-below-lg"
	}
	return classes, drawerLabel
}

func sidebarCollapseState(cfg SidebarConfig) (collapse, storageKey string, serverCollapsed *bool) {
	if cfg.Variant != SidebarCollapsible {
		return "none", "", nil
	}
	switch cfg.Collapse {
	case SidebarCollapseAuto:
		storageKey = cfg.CollapseStorageKey
		if storageKey == "" {
			storageKey = "gofastr.sidebar." + cfg.DrawerName + ".collapsed"
		}
		return "auto", storageKey, nil
	case SidebarCollapseCollapsed:
		v := true
		return "none", "", &v
	case SidebarCollapseExpanded:
		v := false
		return "none", "", &v
	default:
		return "none", "", nil
	}
}

func sidebarCollapseLabels(ctx context.Context, cfg SidebarConfig) (collapseLabel, expandLabel, collapseText string) {
	collapseLabel = cfg.CollapseLabel
	if collapseLabel == "" {
		collapseLabel = i18nui.HuiSidebarCollapse.Text(ctx)
	}
	expandLabel = cfg.ExpandLabel
	if expandLabel == "" {
		expandLabel = i18nui.HuiSidebarExpand.Text(ctx)
	}
	collapseText = cfg.CollapseText
	if collapseText == "" {
		collapseText = i18nui.HuiSidebarCollapseText.Text(ctx)
	}
	return collapseLabel, expandLabel, collapseText
}

func wrapSidebarNativeMobile(ctx context.Context, cfg SidebarConfig, out render.HTML) render.HTML {
	nativeClass := "fui-sidebar-native"
	if cfg.DrawerBreakpoint == StackBelowLG {
		nativeClass += " fui-sidebar-native--drawer-below-lg"
	}
	return html.Div(html.DivConfig{Class: nativeClass},
		sidebarStyle.WrapHTML(out),
		html.Div(html.DivConfig{Class: "fui-sidebar-native__mobile"},
			Collapsible(CollapsibleConfig{Summary: cfg.navLabel(ctx)},
				sidebarStyle.WrapHTML(sidebarBodyRegion(ctx, cfg, cfg.DrawerName+"-mobile", "fui-sidebar__body")))),
	)
}

func (c SidebarConfig) navLabel(ctx context.Context) string {
	if c.NavLabel == "" {
		return i18nui.NavPrimary.Text(ctx)
	}
	return c.NavLabel
}

func sidebarPrepend(ctx context.Context, cfg SidebarConfig) render.HTML {
	if cfg.Prepend == nil {
		return ""
	}
	return component.RenderComponentCtx(ctx, cfg.Prepend)
}

func sidebarNavItems(cfg SidebarConfig) []headless.SidebarItem {
	var walk func(items []SidebarItem) []headless.SidebarItem
	walk = func(items []SidebarItem) []headless.SidebarItem {
		out := make([]headless.SidebarItem, 0, len(items))
		for _, it := range items {
			mapped := headless.SidebarItem{
				Label: it.Label, Href: it.Href, Icon: it.Icon, Count: it.Count,
				MatchPrefix: it.MatchPath,
			}
			if len(it.Children) > 0 {
				kids := walk(it.Children)
				open := it.Open || sidebarActive(cfg.CurrentPath, it) || sidebarHasActiveDescendant(it, cfg.CurrentPath)
				mapped.Open = open
				mapped.Children = kids
			} else {
				mapped.Active = sidebarActive(cfg.CurrentPath, it)
			}
			out = append(out, mapped)
		}
		return out
	}
	return walk(cfg.Items)
}

func sidebarActive(currentPath string, it SidebarItem) bool {
	if it.Active {
		return true
	}
	if currentPath == "" {
		return false
	}
	if it.MatchPath != "" {
		return pathMatches(currentPath, it.MatchPath)
	}
	if it.Href != "" {
		return currentPath == it.Href
	}
	return false
}

// SidebarBody renders the navigation content alone, for a host's own drawer, without a request.
func SidebarBody(cfg SidebarConfig) render.HTML {
	cfg = cfg.withDefaults()
	checkSidebarGroupMarkup(cfg.GroupMarkup)
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	filtered := cfg.withFilteredItems(ctx)
	if len(filtered.Items) == 0 && len(cfg.Items) > 0 {
		return ""
	}
	return sidebarBodyRegion(ctx, filtered, filtered.DrawerName+"-body", "fui-sidebar fui-sidebar__body")
}

func sidebarBodyRegion(ctx context.Context, cfg SidebarConfig, idPrefix, rootClass string) render.HTML {
	if cfg.CurrentPath == "" {
		cfg.CurrentPath = render.RequestPath(ctx)
	}
	checkSidebarGroupMarkup(cfg.GroupMarkup)
	if len(cfg.Items) == 0 {
		return ""
	}
	classes := sidebarClasses(cfg.Variant)
	classes[headless.PartRoot] = rootClass
	if cfg.SectionLabels {
		classes[headless.PartRoot] += " fui-sidebar--section-labels"
	}
	if cfg.Compact {
		classes[headless.PartRoot] += " fui-sidebar--compact"
	}
	if cfg.RaisedCurrent {
		classes[headless.PartRoot] += " fui-sidebar--raised-current"
	}
	out := headless.SidebarRegion(headless.SidebarProps{
		NavLabel:      cfg.navLabel(ctx),
		Title:         cfg.Title,
		Items:         sidebarNavItems(cfg),
		GroupMarkup:   string(cfg.GroupMarkup),
		GroupIDPrefix: idPrefix,
		Prepend:       sidebarPrepend(ctx, cfg),
		Footer:        cfg.Footer,
	}, classes)
	return sidebarStyle.WrapHTML(out)
}

func pathMatches(currentPath, prefix string) bool {
	bare := func(p string) string {
		if len(p) > 1 {
			return strings.TrimSuffix(p, "/")
		}
		return p
	}
	cur, pre := bare(currentPath), bare(prefix)
	if pre == "/" || pre == "" {
		return cur == "/"
	}
	return cur == pre || strings.HasPrefix(cur, pre+"/")
}

func sidebarHasActiveDescendant(it SidebarItem, currentPath string) bool {
	for _, c := range it.Children {
		if sidebarActive(currentPath, c) || sidebarHasActiveDescendant(c, currentPath) {
			return true
		}
	}
	return false
}

type sidebarDrawerSlot struct {
	cfg     SidebarConfig
	resolve func(context.Context) SidebarConfig
}

func (s sidebarDrawerSlot) config(ctx context.Context) SidebarConfig {
	if s.resolve == nil {
		return s.cfg
	}
	cfg := s.resolve(ctx)
	cfg.DrawerName, cfg.Variant = s.cfg.DrawerName, s.cfg.Variant
	return cfg
}

// RenderCtx renders the drawer body with the items ctx's roles may see.
func (s sidebarDrawerSlot) RenderCtx(ctx context.Context) render.HTML {
	base := s.config(ctx)
	cfg := base.withFilteredItems(ctx)
	if len(cfg.Items) == 0 && len(base.Items) > 0 {
		return ""
	}
	return sidebarDrawerSlot{cfg: cfg}.render(ctx)
}

func (s sidebarDrawerSlot) Render() render.HTML {
	return s.RenderCtx(context.Background())
}

func (s sidebarDrawerSlot) render(ctx context.Context) render.HTML {
	cfg := s.cfg
	checkSidebarGroupMarkup(cfg.GroupMarkup)
	return sidebarBodyRegion(ctx, cfg, cfg.DrawerName+"-drawer", "fui-sidebar fui-sidebar--drawer-body cui-slot-bare")
}

type sidebarDrawerHeader struct {
	title, closeLabel string
	labelID           string
	compact           bool
	resolve           func(context.Context) SidebarConfig
}

func (h sidebarDrawerHeader) Render() render.HTML {
	return h.RenderCtx(context.Background())
}

func (h sidebarDrawerHeader) RenderCtx(ctx context.Context) render.HTML {
	name := html.Span(html.TextConfig{ID: h.labelID, ExtraAttrs: html.Attrs{"hidden": ""}},
		render.Text(i18nui.SidebarDrawerLabel.Text(ctx)))
	label, compact := h.closeLabel, h.compact
	if h.resolve != nil {
		cfg := h.resolve(ctx)
		label, compact = cfg.DrawerCloseLabel, cfg.Compact
	}
	if label == "" {
		label = i18nui.SidebarCloseDrawer.Text(ctx)
	}
	class := "fui-sidebar__drawer-head"
	if compact {
		class += " fui-sidebar__drawer-head--compact"
	}
	var kids []render.HTML
	if h.title != "" {
		kids = append(kids, html.Span(html.TextConfig{Class: "fui-sidebar__drawer-brand"}, render.Text(h.title)))
	}
	kids = append(kids, Button(ButtonConfig{Ctx: ctx, Label: label, Icon: "close", IconOnly: true,
		Variant: ButtonGhost, Class: "fui-sidebar__drawer-close",
		ExtraAttrs: html.Attrs{"data-cui-action": "close"}}))
	return html.Div(html.DivConfig{Class: "cui-slot-bare"},
		name,
		sidebarStyle.WrapHTML(html.Div(html.DivConfig{Class: class}, kids...)),
	)
}

// MountSidebar mounts the sidebar's drawer widget on r at startup, with the cfg the screens pass to Sidebar.
func MountSidebar(r WidgetMounter, cfg SidebarConfig, pages ...string) widget.Definition {
	return mountSidebar(r, cfg, nil, pages)
}

// MountSidebarFunc is MountSidebar for a sidebar that build makes per request.
func MountSidebarFunc(r WidgetMounter, build func(ctx context.Context) SidebarConfig, pages ...string) widget.Definition {
	if build == nil {
		panic("ui.MountSidebarFunc: build is nil")
	}
	return mountSidebar(r, build(context.Background()), build, pages)
}

func mountSidebar(r WidgetMounter, cfg SidebarConfig, build func(context.Context) SidebarConfig, pages []string) widget.Definition {
	sidebarStyle.Register()
	cfg = cfg.withDefaults()
	title := cfg.DrawerTitle
	if title == "" {
		title = cfg.Title
	}
	labelID := cfg.DrawerName + "-label"
	b := preset.Drawer(cfg.DrawerName).
		Hidden().
		LabelledBy(labelID).
		Slot("header", sidebarDrawerHeader{title: title, closeLabel: cfg.DrawerCloseLabel, labelID: labelID, compact: cfg.Compact, resolve: build}).
		Slot("body", sidebarDrawerSlot{cfg: cfg, resolve: build})
	if len(pages) > 0 {
		b = b.Pages(pages...)
	}
	def := b.Build()
	r.MountWidget(&def)
	return def
}

// WidgetMounter hosts a widget on a router, through widget.Mount.
type WidgetMounter interface {
	MountWidget(def *widget.Definition)
}

func sidebarCSS(_ style.Theme) string {
	return staticCSS("sidebar.css")
}
