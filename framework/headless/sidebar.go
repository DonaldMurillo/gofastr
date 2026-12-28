package headless

import (
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	PartSidebarGroup       Part = "sidebar-group"
	PartSidebarGroupList   Part = "sidebar-group-list"
	PartSidebarGroupToggle Part = "sidebar-group-toggle"
	PartSidebarToggle      Part = "sidebar-toggle"
	PartSidebarDrawer      Part = "sidebar-drawer"
	PartSidebarInline      Part = "sidebar-inline"
	PartSidebarItem        Part = "sidebar-item"
	PartSidebarNav         Part = "sidebar-nav"
	PartSidebarPrepend     Part = "sidebar-prepend"
	PartSidebarCount       Part = "sidebar-count"
)

// SidebarItem is one nav entry: a link, or a group with children.
type SidebarItem struct {
	// Label is the entry's text. Required.
	Label string
	// Href is a leaf's destination; a group parent has none.
	Href string
	// Icon is optional inline HTML before the label.
	Icon render.HTML
	// Active marks the current page's link for first paint.
	Active bool
	// Open opens a group at SSR. Inert on leaves.
	Open bool
	// MatchPrefix is the section prefix the runtime's active-link module matches sub-paths against.
	MatchPrefix string
	// Count is caller content after the label, such as an unread total.
	Count render.HTML
	// Children make this entry a group. Mutually exclusive with Href.
	Children []SidebarItem
}

// SidebarProps configures the sidebar.
type SidebarProps struct {
	// NavLabel names the navigation landmark. Required.
	NavLabel string
	// Title is the optional heading above the list.
	Title string
	// Items, in order. Required non-empty.
	Items []SidebarItem
	// Variant is persistent (empty), collapsible, off-canvas or auto-hide.
	Variant string
	// Collapse is none (empty, server-owned) or auto (the module restores it).
	Collapse string
	// ServerCollapsed ships the server-owned collapsed state; nil leaves it unsaid.
	ServerCollapsed *bool
	// DrawerName names the widget the mobile drawer opens; empty renders no drawer trigger.
	DrawerName string
	// DrawerLabel names the drawer trigger; blank takes Strings.SidebarOpenDrawer.
	DrawerLabel string
	// CollapseStorageKey names the storage an auto collapse state persists in; empty persists nothing.
	CollapseStorageKey string
	// HideDrawerTrigger suppresses the shell's drawer trigger.
	HideDrawerTrigger bool
	// CollapseLabel / ExpandLabel name the collapse toggle in each state; empty takes NavLabel.
	CollapseLabel string
	ExpandLabel   string
	// ToggleIcon is the collapse toggle's decorative mark; empty draws ‹.
	ToggleIcon render.HTML
	// ToggleText is the collapse toggle's visible word, inside its accessible name.
	ToggleText string
	// GroupMarkup is the group dialect: details (empty) or button.
	GroupMarkup string
	// GroupIDPrefix derives each group's id as <prefix>-g<N>; empty takes DrawerName-inline or sidebar-inline.
	GroupIDPrefix string
	// Prepend / Footer are optional slots above and below the list.
	Prepend render.HTML
	Footer  render.HTML

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

func (p SidebarProps) groupIDPrefix() string {
	if p.GroupIDPrefix != "" {
		return p.GroupIDPrefix
	}
	if p.DrawerName != "" {
		return p.DrawerName + "-inline"
	}
	return "sidebar-inline"
}

// Sidebar renders the shell: the drawer trigger, the inline column with the collapse toggle, and the region.
func Sidebar(p SidebarProps, s Classes) render.HTML {
	ensureSidebarBehavior()
	validateSidebarProps(&p)
	b := p.Parts.Box(s)
	own := Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "aria-label", "data-collapsed"), "data-hui-sidebar-variant", p.Variant), "data-hui-sidebar")
	if p.Collapse != "none" {
		putKV(own, "data-hui-sidebar-collapse", p.Collapse, "data-hui-sidebar-storage", p.CollapseStorageKey)
	}
	if p.ServerCollapsed != nil {
		own["data-collapsed"] = boolWord(*p.ServerCollapsed)
	}
	var drawer render.HTML
	if p.DrawerName != "" && !p.HideDrawerTrigger {
		drawer = sidebarDrawerTrigger(b, p, PartSidebarDrawer)
	}
	inlineID := p.groupIDPrefix()
	inline, hasContent := sidebarRegionChildren(b, p, false)
	if p.Variant == "collapsible" {
		inline = append(inline, sidebarToggleEl(b, p, inlineID, hasContent))
	}
	return b.El("div", PartRoot, own, drawer, b.El("div", PartSidebarInline, internalIf(!hasContent, kv("id", inlineID)), inline...))
}

func validateSidebarProps(p *SidebarProps) {
	requireTrimmed("Sidebar", "NavLabel", p.NavLabel, "an unnamed navigation landmark is a region a screen reader cannot jump to")
	if len(p.Items) == 0 {
		panic("headless: Sidebar requires at least one item — an empty navigation is a landmark with nothing under its name")
	}
	p.Variant = orDefault(p.Variant, "persistent")
	checkEnum("Sidebar", "Variant", p.Variant, "persistent", "collapsible", "off-canvas", "auto-hide")
	p.Collapse = orDefault(p.Collapse, "none")
	checkEnum("Sidebar", "Collapse", p.Collapse, "none", "auto")
	if p.ServerCollapsed != nil && p.Collapse == "auto" {
		panic("headless: Sidebar ServerCollapsed says the state is the server's while Collapse is auto — pick the owner: the attribute pair would have the module overwrite the server's bytes on hydration")
	}
	if p.CollapseStorageKey != "" {
		checkStorageKey("Sidebar", p.CollapseStorageKey)
	}
	if p.GroupMarkup != "" {
		checkEnum("Sidebar", "GroupMarkup", p.GroupMarkup, "details", "button")
	}
	checkNoControlBytes("Sidebar", "GroupIDPrefix", p.groupIDPrefix())
}

func sidebarToggleEl(b Box, p SidebarProps, inlineID string, hasContent bool) render.HTML {
	collapsed := p.ServerCollapsed != nil && *p.ServerCollapsed
	collapseLabel, expandLabel := orDefault(p.CollapseLabel, p.NavLabel), orDefault(p.ExpandLabel, p.NavLabel)
	label := collapseLabel
	if collapsed {
		label = expandLabel
	}
	toggleAttrs := internalIf(hasContent, Mark(kv(
		"type", "button", "aria-controls", inlineID, "aria-expanded", boolWord(!collapsed),
		"aria-label", scrubControlBytes(label),
		"data-hui-sidebar-collapse-label", scrubControlBytes(collapseLabel),
		"data-hui-sidebar-expand-label", scrubControlBytes(expandLabel),
	), "data-hui-sidebar-toggle"))
	var textEl render.HTML
	if p.ToggleText != "" {
		textEl = b.El("span", PartText, nil, render.Text(scrubControlBytes(p.ToggleText)))
	}
	return b.El("button", PartSidebarToggle, toggleAttrs,
		render.Tag("span", html.Attrs{"aria-hidden": "true"}, orDefaultHTML(p.ToggleIcon, render.Text("‹"))), textEl)
}

// SidebarDrawerTrigger renders the shell's drawer trigger on its own; empty DrawerName renders nothing.
func SidebarDrawerTrigger(p SidebarProps, s Classes) render.HTML {
	if p.DrawerName == "" {
		return ""
	}
	return sidebarDrawerTrigger(p.Parts.Box(s), p, PartRoot)
}

func sidebarDrawerTrigger(b Box, p SidebarProps, part Part) render.HTML {
	label := p.DrawerLabel
	if strings.TrimSpace(label) == "" {
		label = p.Strings.readOnly().SidebarOpenDrawer
	}
	drawerAttrs := internalIf(part != PartRoot, kv("type", "button", "data-cui-open", p.DrawerName, "aria-label", scrubControlBytes(label)))
	glyphAttrs := internalIf(part == PartRoot, html.Attrs{"aria-hidden": "true"})
	return b.El("button", part, drawerAttrs, render.Tag("span", glyphAttrs, render.Text("☰")))
}

// SidebarRegion renders the navigation content alone, with no shell hooks.
func SidebarRegion(p SidebarProps, s Classes) render.HTML {
	requireTrimmed("SidebarRegion", "NavLabel", p.NavLabel, "an unnamed navigation landmark is a region a screen reader cannot jump to")
	if len(p.Items) == 0 {
		panic("headless: SidebarRegion requires at least one item — an empty navigation is a landmark with nothing under its name")
	}
	if p.GroupMarkup != "" {
		checkEnum("SidebarRegion", "GroupMarkup", p.GroupMarkup, "details", "button")
	}
	checkNoControlBytes("SidebarRegion", "GroupIDPrefix", p.groupIDPrefix())
	children, _ := sidebarRegionChildren(p.Parts.Box(s), p, true)
	return p.Parts.Box(s).El("div", PartRoot, nil, children...)
}

func sidebarItemsHaveOwnContent(items []SidebarItem) bool {
	for _, it := range items {
		if it.Icon != "" || it.Count != "" || (len(it.Children) > 0 && sidebarItemsHaveOwnContent(it.Children)) {
			return true
		}
	}
	return false
}

func sidebarRegionChildren(b Box, p SidebarProps, selfMark bool) ([]render.HTML, bool) {
	itemsContent := sidebarItemsHaveOwnContent(p.Items)
	hasContent := p.Prepend != "" || p.Footer != "" || itemsContent
	var children []render.HTML
	if p.Title != "" {
		children = append(children, b.El("h2", PartTitle, internalIf(hasContent || selfMark, nil), render.Text(scrubControlBytes(p.Title))))
	}
	if p.Prepend != "" {
		children = append(children, b.El("div", PartSidebarPrepend, nil, p.Prepend))
	}
	st := &sidebarWalk{buttons: p.GroupMarkup == "button", prefix: p.groupIDPrefix()}
	items := make([]render.HTML, len(p.Items))
	for i, it := range p.Items {
		items[i] = sidebarItem(b, it, st, 0, itemsContent)
	}
	navOwn := internalIf(!itemsContent && (hasContent || selfMark), kv("aria-label", scrubControlBytes(p.NavLabel)))
	children = append(children, b.El("nav", PartSidebarNav, navOwn, b.El("ul", PartBody, nil, items...)))
	if p.Footer != "" {
		children = append(children, b.El("div", PartFooter, nil, p.Footer))
	}
	return children, hasContent
}

type sidebarWalk struct {
	buttons bool
	prefix  string
	seq     int
}

func (st *sidebarWalk) groupID() string {
	st.seq++
	return st.prefix + "-g" + strconv.Itoa(st.seq)
}

func sidebarItemIcon(b Box, it SidebarItem, callerContent bool) render.HTML {
	if it.Icon != "" {
		return b.El("span", PartIcon, kv("aria-hidden", "true"), it.Icon)
	}
	if v := b.Classes.Variant(PartIcon, "fallback"); v != "" {
		return b.El("span", PartIcon, internalIf(callerContent, kv("aria-hidden", "true", "class", v)), render.Text(sidebarInitial(it.Label)))
	}
	return ""
}

func sidebarItem(b Box, it SidebarItem, st *sidebarWalk, depth int, mark bool) render.HTML {
	requireTrimmed("Sidebar item", "Label", it.Label, "a link with no text is not a link")
	if len(it.Children) > 0 && it.Href != "" {
		panic("headless: Sidebar item with Children cannot also set Href — a group parent is a disclosure, not a link; put the section's overview page in the group's first child link instead")
	}
	callerContent := it.Icon != "" || it.Count != ""
	var itemAttrs html.Attrs
	if depth > 0 {
		if v := b.Classes.Variant(PartSidebarItem, "sub"); v != "" {
			itemAttrs = html.Attrs{"class": v}
		}
	}
	textOwn, controlMark := internalIf(callerContent, nil), internalIf(!callerContent && mark, nil)
	var count render.HTML
	if it.Count != "" {
		count = b.El("span", PartSidebarCount, nil, it.Count)
	}
	face := []render.HTML{sidebarItemIcon(b, it, callerContent), b.El("span", PartText, textOwn, render.Text(scrubControlBytes(it.Label))), count}
	if len(it.Children) > 0 {
		return sidebarGroupItem(b, it, st, depth, mark, itemAttrs, controlMark, face)
	}
	own := Mark(kv("href", safeHref(it.Href), "data-cui-match-prefix", scrubControlBytes(it.MatchPrefix)), "data-cui-activelink")
	if it.Active {
		own["aria-current"] = "page"
	}
	return b.El("li", PartSidebarItem, itemAttrs, b.El("a", PartControl, Merge(own, controlMark), face...))
}

func sidebarGroupItem(b Box, it SidebarItem, st *sidebarWalk, depth int, mark bool, itemAttrs, controlMark html.Attrs, face []render.HTML) render.HTML {
	childMark := sidebarItemsHaveOwnContent(it.Children)
	kids := make([]render.HTML, len(it.Children))
	for i, c := range it.Children {
		kids[i] = sidebarItem(b, c, st, depth+1, childMark)
	}
	listOwn := internalIf(mark && !childMark, nil)
	if st.buttons {
		id := st.groupID()
		toggleAttrs := Mark(kv("type", "button", "aria-expanded", boolWord(it.Open), "aria-controls", id, "class", b.Classes.Class(PartSidebarGroupToggle)), "data-hui-sidebar-group-toggle")
		listAttrs := Flag(Merge(kv("id", id), listOwn), "hidden", !it.Open)
		return b.El("li", PartSidebarItem, itemAttrs,
			b.El("button", PartControl, Merge(toggleAttrs, controlMark), face...),
			b.El("ul", PartSidebarGroupList, listAttrs, kids...))
	}
	groupAttrs := Flag(Mark(kv("data-hui-disclosure-persist", st.groupID()), "data-hui-disclosure"), "open", it.Open)
	return b.El("li", PartSidebarItem, itemAttrs,
		b.El("details", PartSidebarGroup, groupAttrs,
			b.El("summary", PartControl, controlMark, face...),
			b.El("ul", PartSidebarGroupList, listOwn, kids...)))
}

func sidebarInitial(label string) string {
	rs := []rune(strings.TrimSpace(label))
	if len(rs) == 0 {
		return "•"
	}
	return strings.ToUpper(string(rs[0]))
}

func boolWord(v bool) string { return strconv.FormatBool(v) }

func registerSpec_sidebar_1() {
	registerBuiltin(Spec{
		Name: "Sidebar", Anatomy: []Part{PartRoot, PartTitle, PartBody, PartFooter, PartIcon, PartSidebarGroup, PartSidebarGroupList, PartSidebarToggle, PartSidebarDrawer, PartSidebarInline, PartSidebarItem, PartSidebarNav, PartSidebarPrepend, PartControl, PartText, PartSidebarGroupToggle},
		Hooks: []string{"data-hui-sidebar", "data-hui-sidebar-variant", "data-hui-sidebar-collapse", "data-hui-sidebar-storage", "data-hui-sidebar-toggle", "data-hui-sidebar-collapse-label", "data-hui-sidebar-expand-label", "data-hui-sidebar-group-toggle"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Sidebar(SidebarProps{NavLabel: "Primary", Items: []SidebarItem{{Label: "Home", Href: "/"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a persistent sidebar", "every leaf is a real link and every group a native details, so the whole navigation works with no script",
					Sidebar(SidebarProps{NavLabel: "Primary", Title: "Workspace", Prepend: render.Text("Workspace: acme"), Footer: render.Text("v1.2.3"),
						Items: []SidebarItem{{Label: "Home", Href: "/", Active: true, Icon: render.Text("◆")}, {Label: "Settings", Children: []SidebarItem{{Label: "Profile", Href: "/settings/profile"}, {Label: "Team", Href: "/settings/team"}}}}}, s)),
				specCase("collapsible with storage", "the collapse state is opt-in to storage through the key — without one the state is the server's, and the module never writes",
					Sidebar(SidebarProps{NavLabel: "Primary", Variant: "collapsible", Collapse: "auto", CollapseStorageKey: "nav.side", DrawerName: "nav-drawer", DrawerLabel: "Open navigation", Items: []SidebarItem{{Label: "One", Href: "/one"}}}, s)),
				specCase("a server-collapsed sidebar with button groups", "the collapsed state ships in the SSR bytes and the module never writes storage for it, and the button dialect is the shape host contracts pin",
					Sidebar(SidebarProps{NavLabel: "Primary", Variant: "collapsible", ServerCollapsed: new(true), CollapseLabel: "Collapse navigation", ExpandLabel: "Expand navigation", GroupMarkup: "button",
						Items: []SidebarItem{{Label: "One", Href: "/one"}, {Label: "Two", Children: []SidebarItem{{Label: "Two A", Href: "/two-a"}}}}}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "SidebarRegion", Anatomy: []Part{PartRoot, PartTitle, PartBody, PartFooter, PartIcon, PartSidebarNav, PartSidebarPrepend, PartSidebarGroup, PartSidebarGroupList, PartSidebarItem, PartControl, PartText, PartSidebarGroupToggle},
		Hooks: []string{"data-hui-sidebar-group-toggle"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return SidebarRegion(SidebarProps{NavLabel: "Primary", Items: []SidebarItem{{Label: "Home", Href: "/"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a region slotted into a host's chrome", "no shell hooks render, so the module never treats the host's chrome as a sidebar root",
					SidebarRegion(SidebarProps{NavLabel: "Sections", Title: "Docs", GroupIDPrefix: "host-panel", GroupMarkup: "button", Prepend: render.Text("Workspace: acme"), Footer: render.Text("v1.2.3"),
						Items: []SidebarItem{{Label: "One", Href: "/one", Icon: render.Text("◆")}, {Label: "Two", Children: []SidebarItem{{Label: "Two A", Href: "/two-a"}}}}}, s)),
				specCase("a region with details groups", "the default dialect is native details, so the region's groups open with no script at all",
					SidebarRegion(SidebarProps{NavLabel: "Sections", GroupIDPrefix: "host-panel", Items: []SidebarItem{{Label: "Two", Children: []SidebarItem{{Label: "Two A", Href: "/two-a"}}}}}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "SidebarDrawerTrigger", Anatomy: []Part{PartRoot},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return SidebarDrawerTrigger(SidebarProps{NavLabel: "Primary", DrawerName: "nav-drawer", DrawerLabel: "Open navigation", Items: []SidebarItem{{Label: "Home", Href: "/"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("the hamburger on its own", "the standalone trigger is the SAME button and widget contract as the shell's own — a host that relocates it into its header opens the same drawer, and the button is the component's root so the host's overrides land on it",
					SidebarDrawerTrigger(SidebarProps{NavLabel: "Primary", DrawerName: "nav-drawer", DrawerLabel: "Open navigation", Items: []SidebarItem{{Label: "Home", Href: "/"}}}, s)),
				specCase("an unlabelled copy", "with no DrawerLabel the button is named from Strings (Open navigation): it is the phone's only way into the navigation, and an unnamed hamburger is one a screen reader calls button",
					SidebarDrawerTrigger(SidebarProps{NavLabel: "Primary", DrawerName: "nav-drawer", Items: []SidebarItem{{Label: "Home", Href: "/"}}}, s)),
			}
		},
	})
}
