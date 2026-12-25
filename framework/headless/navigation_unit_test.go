package headless

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func renderMenu(p MenuProps) string             { return string(Menu(p, nil)) }
func renderDisclosure(p DisclosureProps) string { return string(Disclosure(p, nil)) }
func renderTabs(p TabsProps) string             { return string(Tabs(p, nil)) }
func renderSidebar(p SidebarProps) string       { return string(Sidebar(p, nil)) }
func renderRail(p RailProps) string             { return string(Rail(p, nil)) }
func renderTOC(p TableOfContentsProps) string   { return string(TableOfContents(p, nil)) }
func renderPaneHost(p PaneHostProps) string     { return string(PaneHost(p, nil)) }
func renderCrumbs(p BreadcrumbsProps) string    { return string(Breadcrumbs(p, nil)) }
func renderProgress(p ProgressProps) string     { return string(Progress(p, nil)) }
func renderTreeView(p TreeProps) string         { return string(Tree(p, nil)) }

// --- Menu & Disclosure ---

func TestMenuRendersTheDisclosureContract(t *testing.T) {
	h := renderMenu(MenuProps{ID: "acct", Label: "Account", Items: []MenuItem{
		{Label: "Profile", Href: "/me"},
		{Label: "Delete", RPC: "/api/del", RPCMethod: "DELETE", Confirm: "Really?", Danger: true},
	}})
	hasAll(t, h,
		`<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="acct">`,
		`<summary aria-controls="acct-panel" aria-haspopup="menu" data-cui-internal="">`,
		`<div data-cui-internal="" data-hui-menu-panel="" id="acct-panel" role="menu">`,
		`<a href="/me" role="menuitem" tabindex="-1">`,
		`<button data-cui-confirm="Really?" data-cui-rpc="/api/del" data-cui-rpc-method="DELETE" role="menuitem" tabindex="-1" type="button">`,
		`aria-hidden="true">▾<`,
	)
	hasNone(t, h, `tabindex="0"`)
}

func TestMenuSubmenuAndRadioRows(t *testing.T) {
	h := renderMenu(MenuProps{ID: "theme", Label: "Theme", Items: []MenuItem{
		{Label: "Palette", ID: "palette-row", Children: []MenuItem{
			{Label: "Light", Radio: "theme"},
			{Label: "Dark", Radio: "theme", Checked: true},
		}},
	}})
	hasAll(t, h,
		`<details data-hui-disclosure="" data-hui-menu="theme-panel-sub-0">`,
		`<summary aria-controls="theme-panel-sub-0-panel" aria-haspopup="menu" id="palette-row" role="menuitem" tabindex="-1">`,
		`aria-checked="false" data-hui-menu-radio="theme" role="menuitemradio"`,
		`aria-checked="true" data-hui-menu-radio="theme" role="menuitemradio"`,
	)
}

func TestMenuActionRowsRenderForms(t *testing.T) {
	h := renderMenu(MenuProps{Label: "Admin", Items: []MenuItem{
		{Label: "Stop", Action: &MenuAction{Path: "/stop", Fields: map[string]string{"csrf": "t"}}},
	}})
	hasAll(t, h, `<form action="/stop" method="POST" role="none">`, `<input name="csrf" type="hidden" value="t">`, `role="menuitem" tabindex="-1" type="submit"`)
	evil := renderMenu(MenuProps{Label: "x", Items: []MenuItem{{Label: "Go", Action: &MenuAction{Path: "javascript:alert(1)", Unsafe: true}}}})
	hasNone(t, evil, `action="javascript:`)
	hasAll(t, evil, `action="#"`)
}

func TestMenuTriggerElementPairsByHook(t *testing.T) {
	h := renderMenu(MenuProps{ID: "um", TriggerElement: render.HTML(`<button type="button">U</button>`), Items: []MenuItem{{Label: "Row"}}})
	hasAll(t, h, `<div><div data-hui-menu-trigger="um" role="presentation"><button type="button">U</button></div>`,
		`<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="um">`)
	hasNone(t, h, "<summary")
}

func menuIDOf(h string) string {
	i := strings.Index(h, `data-hui-menu-trigger="`)
	if i < 0 {
		return ""
	}
	rest := h[i+len(`data-hui-menu-trigger="`):]
	return rest[:strings.Index(rest, `"`)]
}

func TestMenuAutoIDSeparatesDistinctMenus(t *testing.T) {
	items := []MenuItem{{Label: "x"}}
	idA := menuIDOf(renderMenu(MenuProps{TriggerElement: render.HTML(`<button type="button" class="a">A</button>`), Items: items}))
	idB := menuIDOf(renderMenu(MenuProps{TriggerElement: render.HTML(`<button type="button" class="b">B</button>`), Items: items}))
	if idA == "" || idB == "" || idA == idB {
		t.Fatalf("distinct triggers share menu id: %q vs %q", idA, idB)
	}
}

func TestMenuRefusesBrokenConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    MenuProps
	}{
		{"no items", MenuProps{Label: "x"}},
		{"whitespace trigger label", MenuProps{Label: "  ", Items: []MenuItem{{Label: "x"}}}},
		{"whitespace row label", MenuProps{Label: "x", Items: []MenuItem{{Label: "  "}}}},
		{"row without label", MenuProps{Label: "x", Items: []MenuItem{{}}}},
		{"radio with children", MenuProps{Label: "x", Items: []MenuItem{{Label: "p", Radio: "g", Children: []MenuItem{{Label: "in"}}}}}},
		{"check with children", MenuProps{Label: "x", Items: []MenuItem{{Label: "p", Check: true, Children: []MenuItem{{Label: "in"}}}}}},
		{"check and radio", MenuProps{Label: "x", Items: []MenuItem{{Label: "p", Check: true, Radio: "g"}}}},
		{"href with children", MenuProps{Label: "x", Items: []MenuItem{{Label: "p", Href: "/x", Children: []MenuItem{{Label: "in"}}}}}},
		{"action with radio", MenuProps{Label: "x", Items: []MenuItem{{Label: "p", Radio: "g", Action: &MenuAction{Path: "/x", Unsafe: true}}}}},
		{"action without fields", MenuProps{Label: "x", Items: []MenuItem{{Label: "p", Action: &MenuAction{Path: "/x"}}}}},
		{"duplicate row ids", MenuProps{Label: "x", Items: []MenuItem{{Label: "a", ID: "dup"}, {Label: "b", ID: "dup"}}}},
	} {
		mustRefuse(t, tc.name, func() { Menu(tc.p, nil) })
	}
}

func TestMenuScrubbedCarriedLabels(t *testing.T) {
	hasAll(t, renderMenu(MenuProps{Label: "x", Items: []MenuItem{{Label: "Pro\r\nfile", Href: "/p"}}}), ">Profile<")
}

func TestDisclosureRendersNativeDetails(t *testing.T) {
	h := renderDisclosure(DisclosureProps{Summary: render.Text("Advanced"), Content: render.Text("The panel.")})
	hasAll(t, h, `<details data-hui-disclosure="">`, `<summary>Advanced</summary>`, `<div>The panel.</div>`)
	hasNone(t, h, "aria-expanded")
}

func TestDisclosureOptInMarkers(t *testing.T) {
	h := renderDisclosure(DisclosureProps{Summary: render.Text("S"), Content: render.Text("C"), Open: true, Trap: true, PersistKey: "nav.section"})
	hasAll(t, h, `data-hui-disclosure-trap=""`, `data-hui-disclosure-persist="nav.section"`, ` open=""`)
}

func TestDisclosureRefusesBrokenConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    DisclosureProps
	}{
		{"no summary", DisclosureProps{Content: render.Text("c")}},
		{"blank summary", DisclosureProps{Summary: render.Text("   ")}},
		{"blank persist key", DisclosureProps{Summary: render.Text("s"), PersistKey: " "}},
		{"control bytes in persist key", DisclosureProps{Summary: render.Text("s"), PersistKey: "a\r\nb"}},
	} {
		mustRefuse(t, tc.name, func() { Disclosure(tc.p, nil) })
	}
}

func TestDisclosureNameMakesAnExclusiveGroup(t *testing.T) {
	hasAll(t, renderDisclosure(DisclosureProps{Name: "faq", Summary: render.Text("Q1"), Content: render.Text("A1")}), `<details data-hui-disclosure="" name="faq">`)
	mustRefuse(t, "control byte in Name", func() { Disclosure(DisclosureProps{Name: "a\r\nb", Summary: render.Text("s")}, nil) })
	hasNone(t, Disclosure(DisclosureProps{Summary: render.Text("s"), ExtraAttrs: html.Attrs{"name": "evil"}}, nil), `name="evil"`)
}

func TestMenuCheckRowIsACheckbox(t *testing.T) {
	out := renderMenu(MenuProps{ID: "cols", Label: "Columns", Items: []MenuItem{
		{Label: "Amount", Href: "/x?cols=amount", Check: true, Checked: true},
		{Label: "Status", Href: "/x?cols=status", Check: true},
	}})
	hasAll(t, out,
		`<a aria-checked="true" href="/x?cols=amount" role="menuitemcheckbox" tabindex="-1">`,
		`<a aria-checked="false" href="/x?cols=status" role="menuitemcheckbox" tabindex="-1">`,
	)
	hasNone(t, out, "data-hui-menu-radio")
}

func TestMenuRPCAttrsRow(t *testing.T) {
	h := renderMenu(MenuProps{Label: "Row", Items: []MenuItem{{
		Label: "Delete", Danger: true,
		RPCAttrs: map[string]string{
			"data-cui-rpc": "/api/notes/n1", "data-cui-rpc-method": "DELETE",
			"data-cui-confirm": "Delete this note?", "data-cui-rpc-navigate": "/notes",
			"data-cui-rpc-error-toast": "Could not delete",
		},
	}}})
	hasAll(t, h, `<button data-cui-confirm="Delete this note?" data-cui-rpc="/api/notes/n1" data-cui-rpc-error-toast="Could not delete" data-cui-rpc-method="DELETE" data-cui-rpc-navigate="/notes" role="menuitem" tabindex="-1" type="button">`)
}

func TestMenuCopyRow(t *testing.T) {
	h := renderMenu(MenuProps{Label: "Row", Items: []MenuItem{{Label: "Copy link", Copy: &MenuCopy{Target: "#row-url", Toast: "Link copied"}}}})
	hasAll(t, h, `data-hui-copy=""`, `data-hui-copy-target="row-url"`,
		`data-hui-copy-toast="{&quot;title&quot;:&quot;Link copied&quot;,&quot;ttl&quot;:3000,&quot;variant&quot;:&quot;success&quot;}"`,
		`role="menuitem" tabindex="-1" type="button"`)
	hasNone(t, renderMenu(MenuProps{Label: "Row", Items: []MenuItem{{Label: "Copy", Copy: &MenuCopy{Target: "u"}}}}), "data-hui-copy-toast")
}

func TestMenuRowShapesRefused(t *testing.T) {
	rpc := map[string]string{"data-cui-rpc": "/x"}
	for _, tc := range []struct {
		name string
		it   MenuItem
	}{
		{"rpc attrs with href", MenuItem{Label: "p", Href: "/x", RPCAttrs: rpc}},
		{"rpc attrs with rpc", MenuItem{Label: "p", RPC: "/x", RPCAttrs: rpc}},
		{"rpc attrs with copy", MenuItem{Label: "p", RPCAttrs: rpc, Copy: &MenuCopy{Target: "u"}}},
		{"rpc attrs without path", MenuItem{Label: "p", RPCAttrs: map[string]string{"data-cui-confirm": "?"}}},
		{"rpc attrs off-origin path", MenuItem{Label: "p", RPCAttrs: map[string]string{"data-cui-rpc": "//evil.example/x"}}},
		{"rpc attrs foreign key", MenuItem{Label: "p", RPCAttrs: map[string]string{"data-cui-rpc": "/x", "onclick": "x()"}}},
		{"copy with href", MenuItem{Label: "p", Href: "/x", Copy: &MenuCopy{Target: "u"}}},
		{"copy with action", MenuItem{Label: "p", Copy: &MenuCopy{Target: "u"}, Action: &MenuAction{Path: "/x", Unsafe: true}}},
		{"copy selector target", MenuItem{Label: "p", Copy: &MenuCopy{Target: ".url"}}},
		{"copy empty target", MenuItem{Label: "p", Copy: &MenuCopy{}}},
		{"copy with children", MenuItem{Label: "p", Copy: &MenuCopy{Target: "u"}, Children: []MenuItem{{Label: "in"}}}},
	} {
		mustRefuse(t, tc.name, func() { Menu(MenuProps{Label: "x", Items: []MenuItem{tc.it}}, nil) })
	}
}

func TestMenuRefusesDuplicateIDInsideIDlessSubmenu(t *testing.T) {
	mustRefuse(t, "row id x twice", func() {
		Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "A", ID: "x"}, {Label: "Sub", Children: []MenuItem{{Label: "B", ID: "x"}}}}}, nil)
	})
	mustRefuse(t, "id two levels down", func() {
		Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Sub", Children: []MenuItem{
			{Label: "B", ID: "y"}, {Label: "Deeper", Children: []MenuItem{{Label: "C", ID: "y"}}},
		}}}}, nil)
	})
}

func TestMenuDisabledActionRowCannotSubmit(t *testing.T) {
	act := &MenuAction{Path: "/del", Fields: map[string]string{"csrf": "t"}}
	h := renderMenu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Delete", Disabled: true, Action: act}}})
	hasAll(t, regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindString(h), ` disabled=""`)
	hasNone(t, renderMenu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Delete", Action: act}}}), ` disabled=""`)
}

func TestMenuDisabledHrefRowDoesNotNavigate(t *testing.T) {
	h := renderMenu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Billing", Href: "/billing", Disabled: true}, {Label: "Profile", Href: "/profile"}}})
	hasNone(t, h, `href="/billing"`)
	hasAll(t, h, `aria-disabled="true"`, `href="/profile"`)
}

// --- Tabs ---

func TestTabsRendersRovingTabindexAndPanels(t *testing.T) {
	h := renderTabs(TabsProps{Name: "cfg", Tabs: []Tab{
		{Label: "General", Panel: render.Text("The general panel.")},
		{Label: "Secrets", Panel: render.Text("The secrets panel.")},
	}})
	hasAll(t, h,
		`<nav data-cui-internal="" role="tablist">`,
		`<a aria-selected="true" data-cui-signal-set="cfg:0" data-cui-tab-index="0" href="#cfg-panel-0" id="cfg-tab-0" role="tab" tabindex="0">General</a>`,
		`<a aria-selected="false" data-cui-signal-set="cfg:1" data-cui-tab-index="1" href="#cfg-panel-1" id="cfg-tab-1" role="tab" tabindex="-1">Secrets</a>`,
		`<div aria-labelledby="cfg-tab-0" data-cui-tab-index="0" id="cfg-panel-0" role="tabpanel" tabindex="0">The general panel.</div>`,
		`<div aria-labelledby="cfg-tab-1" data-cui-tab-index="1" hidden="until-found" id="cfg-panel-1" role="tabpanel" tabindex="-1">The secrets panel.</div>`,
		`data-active="0" data-cui-signal="cfg" data-cui-signal-attr="data-active" data-cui-signal-mode="attr" data-hui-tabs=""`,
	)
	if n := strings.Count(h, `tabindex="0"`); n != 2 {
		t.Errorf("tabindex=0 count = %d, want 2", n)
	}
	hasNone(t, h, "aria-controls")
}

func TestTabsVacateStashAndState(t *testing.T) {
	h := renderTabs(TabsProps{Name: "vac", Active: 1, VacateHidden: true, StateAttrs: true, Tabs: []Tab{
		{Label: "One", Panel: render.Text("First")},
		{Label: "Two", Panel: render.Text("Second")},
	}})
	hasAll(t, h, `data-hui-tabs-state="" data-hui-tabs-vacate=""`, `data-state="inactive"`, `data-state="active"`,
		`<div aria-labelledby="vac-tab-0" data-cui-internal="" data-cui-tab-index="0" hidden="until-found" id="vac-panel-0" role="tabpanel" tabindex="-1"></div>`,
		`<div aria-labelledby="vac-tab-1" data-cui-tab-index="1" id="vac-panel-1" role="tabpanel" tabindex="0">Second</div>`,
		`<script data-cui-internal="" data-hui-tabs-stash="true" type="application/json">`)
	marker := `data-hui-tabs-stash="true" type="application/json">`
	rest := h[strings.Index(h, marker)+len(marker):]
	var m map[string]string
	if err := json.Unmarshal([]byte(rest[:strings.Index(rest, "</script>")]), &m); err != nil || m["0"] != "First" {
		t.Fatalf("stash = %v err=%v", m, err)
	}
}

func TestTabsUnsafeHrefDegradesToFragment(t *testing.T) {
	for _, bad := range []string{"javascript:alert(1)", "#", "#a\r\n", "#a\x00", "#a%0d%0a", `#a\b`, "https://evil.example/tab", "//evil.example/tab", "mailto:test@example.com"} {
		h := renderTabs(TabsProps{Name: "ev", Tabs: []Tab{{Label: "A", Panel: render.Text("a"), Href: bad}}})
		hasNone(t, h, `href=""`)
		hasAll(t, h, `href="#ev-panel-0"`)
	}
	for _, good := range []string{"#details", "?tab=1", "./details?tab=2", "details?tab=2", "/services/api#limits"} {
		hasAll(t, renderTabs(TabsProps{Name: "ev", Tabs: []Tab{{Label: "A", Panel: render.Text("a"), Href: good}}}), `href="`+good+`"`)
	}
}

func TestTabsRefusesBrokenConfiguration(t *testing.T) {
	many := make([]Tab, 25)
	for i := range many {
		many[i] = Tab{Label: string(rune('A' + i)), Panel: render.Text("p")}
	}
	one := []Tab{{Label: "A", Panel: render.Text("a")}}
	for _, tc := range []struct {
		name string
		p    TabsProps
	}{
		{"no name", TabsProps{Tabs: one}},
		{"no tabs", TabsProps{Name: "x"}},
		{"labelless tab", TabsProps{Name: "x", Tabs: []Tab{{Panel: render.Text("a")}}}},
		{"reserved signal name", TabsProps{Name: "__proto__", Tabs: one}},
		{"too many tabs", TabsProps{Name: "x", Tabs: many}},
	} {
		mustRefuse(t, tc.name, func() { Tabs(tc.p, nil) })
	}
	hasAll(t, renderTabs(TabsProps{Name: "x", Active: 9, Tabs: one}), `aria-selected="true"`)
}

func TestTabsScrubbedCarriedLabels(t *testing.T) {
	hasAll(t, renderTabs(TabsProps{Name: "x", Tabs: []Tab{{Label: "Set\r\ntings", Panel: render.Text("p")}}}), ">Settings<")
}

func TestTabsDisabledPanelIsPlainlyHidden(t *testing.T) {
	h := renderTabs(TabsProps{Name: "lk", Tabs: []Tab{
		{Label: "Open", Panel: render.Text("open")},
		{Label: "Locked", Panel: render.Text("locked"), Disabled: true},
	}})
	hasAll(t, h, `<div aria-labelledby="lk-tab-1" data-cui-tab-index="1" hidden="" id="lk-panel-1" role="tabpanel" tabindex="-1">locked</div>`)
	hasNone(t, h, `until-found`)
}

// --- Sidebar ---

func TestSidebarRendersShellNavGroupsAndLinks(t *testing.T) {
	h := renderSidebar(SidebarProps{NavLabel: "Primary", Title: "Workspace", Items: []SidebarItem{
		{Label: "Home", Href: "/", Active: true},
		{Label: "Settings", Children: []SidebarItem{{Label: "Profile", Href: "/settings/profile"}}},
	}})
	hasAll(t, h,
		`<div data-hui-sidebar="" data-hui-sidebar-variant="persistent">`,
		`<nav aria-label="Primary"><ul>`,
		`<a aria-current="page" data-cui-activelink="" href="/"><span>Home</span></a>`,
		`<details data-hui-disclosure="" data-hui-disclosure-persist="sidebar-inline-g1">`,
		`<summary><span>Settings</span></summary>`,
		`<a data-cui-activelink="" href="/settings/profile">`,
	)
	hasNone(t, h, `data-hui-sidebar-group=""`)
}

func TestSidebarButtonDialectGroups(t *testing.T) {
	h := renderSidebar(SidebarProps{NavLabel: "N", GroupMarkup: "button", Items: []SidebarItem{
		{Label: "One", Href: "/1"},
		{Label: "Two", Open: true, Children: []SidebarItem{{Label: "Two A", Href: "/2a"}}},
		{Label: "Three", Children: []SidebarItem{{Label: "Three A", Href: "/3a"}}},
	}})
	hasAll(t, h,
		`<button aria-controls="sidebar-inline-g1" aria-expanded="true" data-hui-sidebar-group-toggle="" type="button">`,
		`<ul id="sidebar-inline-g1">`,
		`<button aria-controls="sidebar-inline-g2" aria-expanded="false" data-hui-sidebar-group-toggle="" type="button">`,
		`<ul hidden="" id="sidebar-inline-g2">`,
	)
	hasNone(t, h, "<details", "<summary")
	hasAll(t, renderSidebar(SidebarProps{NavLabel: "N", GroupMarkup: "button", GroupIDPrefix: "host-body",
		Items: []SidebarItem{{Label: "Two", Children: []SidebarItem{{Label: "A", Href: "/a"}}}}}), `aria-controls="host-body-g1"`)
}

func TestSidebarCollapseContract(t *testing.T) {
	items := []SidebarItem{{Label: "One", Href: "/1"}}
	h := renderSidebar(SidebarProps{NavLabel: "N", Variant: "collapsible", Collapse: "auto", CollapseStorageKey: "nav.side", Items: items})
	hasAll(t, h, `data-hui-sidebar-collapse="auto"`, `data-hui-sidebar-storage="nav.side"`, `data-hui-sidebar-toggle=""`, `aria-controls="sidebar-inline"`, `aria-expanded="true"`)
	hasNone(t, h, "data-collapsed")
	server := renderSidebar(SidebarProps{NavLabel: "N", Variant: "collapsible", ServerCollapsed: new(true),
		CollapseLabel: "Collapse navigation", ExpandLabel: "Expand navigation", Items: items})
	hasAll(t, server, `data-collapsed="true"`, `aria-expanded="false"`, `aria-label="Expand navigation"`,
		`data-hui-sidebar-collapse-label="Collapse navigation"`, `data-hui-sidebar-expand-label="Expand navigation"`)
	hasNone(t, server, "data-hui-sidebar-storage")
	hasAll(t, renderSidebar(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", DrawerLabel: "Open navigation", Items: items}),
		`aria-label="Open navigation" data-cui-internal="" data-cui-open="nav-drawer"`)
	hasNone(t, renderSidebar(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", HideDrawerTrigger: true, Items: items}), "data-cui-open")
}

func TestSidebarRegionRendersNoShellHooks(t *testing.T) {
	h := SidebarRegion(SidebarProps{NavLabel: "Sections", Title: "Docs", GroupIDPrefix: "panel", Items: []SidebarItem{
		{Label: "One", Href: "/1"}, {Label: "Two", Children: []SidebarItem{{Label: "A", Href: "/a"}}},
	}}, nil)
	hasAll(t, h, `<h2 data-cui-internal="">Docs</h2>`, `<nav aria-label="Sections" data-cui-internal="">`, `data-hui-disclosure-persist="panel-g1"`)
	hasNone(t, h, "data-hui-sidebar", "data-hui-sidebar-toggle", "data-cui-open")
}

func TestSidebarCountFollowsLabel(t *testing.T) {
	h := Sidebar(SidebarProps{NavLabel: "Primary", Items: []SidebarItem{
		{Label: "Invoices", Href: "/invoices", Count: "12"},
		{Label: "Plans", Href: "/plans"},
		{Label: "Group", Count: "99", Children: []SidebarItem{{Label: "Leaf", Href: "/leaf"}}},
	}}, Classes{PartSidebarCount: "count"})
	hasAll(t, h,
		`<a data-cui-activelink="" href="/invoices"><span data-cui-internal="">Invoices</span><span class="count">12</span></a>`,
		`<a data-cui-activelink="" data-cui-internal="" href="/plans"><span>Plans</span></a>`,
		`<summary><span data-cui-internal="">Group</span><span class="count">99</span></summary>`,
	)
}

func TestSidebarRefusesBrokenConfiguration(t *testing.T) {
	one := []SidebarItem{{Label: "A", Href: "/a"}}
	for _, tc := range []struct {
		name string
		p    SidebarProps
	}{
		{"no nav label", SidebarProps{Items: one}},
		{"whitespace nav label", SidebarProps{NavLabel: "  ", Items: one}},
		{"no items", SidebarProps{NavLabel: "N"}},
		{"labelless item", SidebarProps{NavLabel: "N", Items: []SidebarItem{{Href: "/a"}}}},
		{"whitespace item label", SidebarProps{NavLabel: "N", Items: []SidebarItem{{Label: " ", Href: "/a"}}}},
		{"group with href", SidebarProps{NavLabel: "N", Items: []SidebarItem{{Label: "G", Href: "/g", Children: []SidebarItem{{Label: "C", Href: "/c"}}}}}},
		{"bad variant", SidebarProps{NavLabel: "N", Variant: "diagonal", Items: one}},
		{"bad collapse", SidebarProps{NavLabel: "N", Collapse: "sometimes", Items: one}},
		{"bad group markup", SidebarProps{NavLabel: "N", GroupMarkup: "canvas", Items: one}},
		{"server state while auto", SidebarProps{NavLabel: "N", Variant: "collapsible", Collapse: "auto", ServerCollapsed: new(true), Items: one}},
		{"control bytes in storage key", SidebarProps{NavLabel: "N", Collapse: "auto", CollapseStorageKey: "a\r\nb", Items: one}},
		{"control bytes in group id prefix", SidebarProps{NavLabel: "N", GroupIDPrefix: "a\x00b", Items: one}},
	} {
		mustRefuse(t, tc.name, func() { Sidebar(tc.p, nil) })
	}
	for _, tc := range []struct {
		name string
		p    SidebarProps
	}{
		{"no nav label", SidebarProps{Items: one}},
		{"no items", SidebarProps{NavLabel: "N"}},
		{"bad group markup", SidebarProps{NavLabel: "N", GroupMarkup: "canvas", Items: one}},
	} {
		mustRefuse(t, "region "+tc.name, func() { SidebarRegion(tc.p, nil) })
	}
}

func TestSidebarUnsafeHrefDegrades(t *testing.T) {
	h := renderSidebar(SidebarProps{NavLabel: "N", Items: []SidebarItem{{Label: "Evil", Href: "javascript:alert(1)"}}})
	hasNone(t, h, `href="javascript:`)
	hasAll(t, h, `href="#"`)
}

func TestSidebarDrawerTriggerFallsBackToStrings(t *testing.T) {
	items := []SidebarItem{{Label: "One", Href: "/1"}}
	es := &Strings{SidebarOpenDrawer: "Abrir navegación"}
	for _, got := range []string{
		renderSidebar(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", Items: items}),
		renderSidebar(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", DrawerLabel: "  ", Items: items}),
		string(SidebarDrawerTrigger(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", Items: items}, nil)),
		string(SidebarDrawerTrigger(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", DrawerLabel: "\t", Items: items}, nil)),
	} {
		hasAll(t, got, `aria-label="Open navigation"`)
	}
	hasAll(t, Sidebar(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", Items: items, Strings: es}, nil), `aria-label="Abrir navegación"`)
	hasAll(t, SidebarDrawerTrigger(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", Items: items, Strings: es}, nil), `aria-label="Abrir navegación"`)
	hasAll(t, SidebarDrawerTrigger(SidebarProps{NavLabel: "N", DrawerName: "nav-drawer", DrawerLabel: "Menu", Items: items, Strings: es}, nil), `aria-label="Menu"`)
}

// --- Rail, TableOfContents, PaneHost ---

func TestRailRendersFragmentLinksAndLandmark(t *testing.T) {
	h := renderRail(RailProps{Label: "By intent", Items: []RailItem{
		{Anchor: "modeling", Text: "Modeling", Eyebrow: "01", Count: "9"},
		{Anchor: "serving", Text: "Serving"},
	}})
	hasAll(t, h, `<aside aria-label="By intent">`, `<a href="#modeling">`, `>01<`, `>9<`, `<a href="#serving">`)
	hasNone(t, h, "<h")
}

func TestRailArmsTheObserverOnlyWhenAsked(t *testing.T) {
	one := []RailItem{{Anchor: "a", Text: "A"}}
	hasAll(t, renderRail(RailProps{Label: "L", ObserveSelector: "#region", TargetSelector: "section[id]", Items: one}),
		`data-hui-rail-observe="#region"`, `data-hui-rail-target="section[id]"`)
	hasNone(t, renderRail(RailProps{Label: "L", Items: one}), "data-hui-rail-observe", "data-hui-rail-target")
	hasNone(t, renderRail(RailProps{Label: "L", TargetSelector: "section[id]", Items: one}), "data-hui-rail-target")
}

func TestRailScrubsCarriedText(t *testing.T) {
	h := renderRail(RailProps{Label: "L", Items: []RailItem{{Anchor: "a", Text: "Mod\r\neling", Eyebrow: "0\r1", Count: "9\n"}}})
	hasAll(t, h, ">Modeling<", ">01<", ">9<")
	if strings.ContainsAny(h, "\r\n") {
		t.Error("control bytes reached rail markup")
	}
}

func TestRailRefusesBrokenConfiguration(t *testing.T) {
	one := []RailItem{{Anchor: "a", Text: "A"}}
	for _, tc := range []struct {
		name string
		p    RailProps
	}{
		{"no label", RailProps{Items: one}},
		{"whitespace label", RailProps{Label: "  ", Items: one}},
		{"no items", RailProps{Label: "L"}},
		{"no anchor", RailProps{Label: "L", Items: []RailItem{{Text: "A"}}}},
		{"selector anchor", RailProps{Label: "L", Items: []RailItem{{Anchor: "#a", Text: "A"}}}},
		{"no text", RailProps{Label: "L", Items: []RailItem{{Anchor: "a"}}}},
		{"duplicate anchors", RailProps{Label: "L", Items: []RailItem{{Anchor: "a", Text: "A"}, {Anchor: "a", Text: "B"}}}},
		{"control bytes in selector", RailProps{Label: "L", ObserveSelector: "#a\r\n", Items: one}},
		{"markup in selector", RailProps{Label: "L", ObserveSelector: "<script>", Items: one}},
	} {
		mustRefuse(t, tc.name, func() { Rail(tc.p, nil) })
	}
}

func TestTableOfContentsRendersTheServerList(t *testing.T) {
	h := renderTOC(TableOfContentsProps{TargetSelector: "main", Items: []TOCItem{{ID: "modeling", Label: "Modeling"}, {ID: "tuning", Label: "Tuning", Level: 3}}})
	hasAll(t, h, `<nav aria-label="On this page" data-hui-toc="" data-hui-toc-target="main">`, `<a href="#modeling">Modeling</a>`, `<a href="#tuning">Tuning</a>`)
	if n := strings.Count(h, `<a href="#`); n != 2 {
		t.Errorf("link count = %d, want 2", n)
	}
}

func TestTableOfContentsIndentsByHeadingLevelVariant(t *testing.T) {
	cls := Classes{PartRoot: "fui-toc", PartTOCItem: "fui-toc__item", PartTOCLink: "fui-toc__link", Part(string(PartTOCItem) + "--h3"): "fui-toc__item--h3"}
	h := TableOfContents(TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "A"}, {ID: "b", Label: "B", Level: 3}, {ID: "c", Label: "C"}}}, cls)
	hasAll(t, h, `class="fui-toc__item fui-toc__item--h3"`)
	if count(h, `class="fui-toc__item"`) != 2 {
		t.Errorf("h2 item class count wrong:\n%s", h)
	}
}

func TestTableOfContentsSaysItsLabelThroughStrings(t *testing.T) {
	one := []TOCItem{{ID: "a", Label: "A"}}
	hasAll(t, TableOfContents(TableOfContentsProps{Items: one, Strings: &Strings{TableOfContentsLabel: "Sur cette page"}}, nil), `aria-label="Sur cette page"`)
	hasAll(t, TableOfContents(TableOfContentsProps{Items: one, Strings: &Strings{}}, nil), `aria-label="On this page"`)
}

func TestTableOfContentsScrubsCarriedLabels(t *testing.T) {
	hasAll(t, renderTOC(TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "Get\r\nting started"}}}), ">Getting started<")
}

func TestTableOfContentsRefusesBrokenConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    TableOfContentsProps
	}{
		{"no items", TableOfContentsProps{TargetSelector: "main"}},
		{"no id", TableOfContentsProps{Items: []TOCItem{{Label: "A"}}}},
		{"no label", TableOfContentsProps{Items: []TOCItem{{ID: "a"}}}},
		{"whitespace label", TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "   "}}}},
		{"duplicate ids", TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}}},
		{"level above 6", TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "A", Level: 7}}}},
		{"negative level", TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "A", Level: -1}}}},
		{"control bytes in target", TableOfContentsProps{TargetSelector: "ma\rin", Items: []TOCItem{{ID: "a", Label: "A"}}}},
	} {
		mustRefuse(t, tc.name, func() { TableOfContents(tc.p, nil) })
	}
}

func TestTableOfContentsEscapesLiteralPercentInFragment(t *testing.T) {
	hasAll(t, renderTOC(TableOfContentsProps{Items: []TOCItem{{ID: "chapter%20one", Label: "Chapter one"}}}), `href="#chapter%2520one"`)
}

func TestPaneHostRendersPrimaryAndSidePanes(t *testing.T) {
	h := renderPaneHost(PaneHostProps{Primary: render.Text("The list"), Secondary: render.Text("Detail"), SecondaryLabel: "Details", Tertiary: render.Text("Inspector")})
	hasAll(t, h,
		`<div data-hui-pane="primary">The list</div>`,
		`<div aria-label="Details" data-hui-pane="secondary" hidden="" role="region">Detail</div>`,
		`<div aria-label="Tertiary" data-hui-pane="tertiary" hidden="" role="region">Inspector</div>`,
		`data-hui-panehost=""`,
	)
}

func TestPaneHostOpenStateShipsServerRendered(t *testing.T) {
	h := renderPaneHost(PaneHostProps{Primary: render.Text("p"), Secondary: render.Text("s"), SecondaryOpen: true, DeepLinkParam: "pane"})
	hasAll(t, h, `data-hui-pane-open="secondary"`, `data-hui-pane-deeplink="pane"`)
	hasNone(t, h, `data-hui-pane="secondary" hidden`)
}

func TestPaneHostRefusesBrokenConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    PaneHostProps
	}{
		{"no primary", PaneHostProps{}},
		{"whitespace secondary label", PaneHostProps{Primary: render.Text("p"), Secondary: render.Text("s"), SecondaryLabel: " "}},
		{"empty deeplink token", PaneHostProps{Primary: render.Text("p"), DeepLinkParam: " "}},
	} {
		mustRefuse(t, tc.name, func() { PaneHost(tc.p, nil) })
	}
	hasNone(t, renderPaneHost(PaneHostProps{Primary: render.Text("p"), SecondaryOpen: true}), "data-hui-pane-open")
}

// --- Breadcrumbs & Progress ---

func TestBreadcrumbsRendersTheTrail(t *testing.T) {
	h := renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Docs", Href: "/docs/"}, {Text: "Entities"}}})
	hasAll(t, h, "<nav ", `aria-label="Breadcrumb"`, "<ol", `aria-current="page"`, `href="/"`, `href="/docs/"`)
	hasNone(t, h, `href="">`)
	if strings.Count(h, "<a ") != 2 || strings.Count(h, `aria-current`) != 1 || strings.Count(h, `aria-hidden="true"`) != 2 || strings.Count(h, "<li") != 3 {
		t.Errorf("unexpected breadcrumb counts:\n%s", h)
	}
}

func TestBreadcrumbsSaysItsLabelThroughStrings(t *testing.T) {
	hasAll(t, renderCrumbs(BreadcrumbsProps{Label: "Fil d’ariane", Items: []Breadcrumb{{Text: "Ici"}}}), `aria-label="Fil d’ariane"`)
	hasAll(t, renderCrumbs(BreadcrumbsProps{Strings: &Strings{BreadcrumbsLabel: "Piste de navigation"}, Items: []Breadcrumb{{Text: "Ici"}}}), `aria-label="Piste de navigation"`)
}

func TestBreadcrumbsCurrentEvenWithHref(t *testing.T) {
	h := renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Settings", Href: "/settings"}, {Text: "Profile", Href: "/settings/profile", Current: true}}})
	hasAll(t, h, `aria-current="page"`)
	if strings.Count(h, "<a ") != 1 {
		t.Errorf("link count != 1:\n%s", h)
	}
}

func TestBreadcrumbsDropsDangerousHrefs(t *testing.T) {
	for _, href := range []string{"javascript:alert(1)", "vbscript:msgbox(1)", "data:text/html,<script>alert(1)</script>", "//evil.example.com/x", "java\tscript:alert(1)"} {
		h := renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Evil", Href: href}, {Text: "End"}}})
		hasNone(t, h, "javascript:", "vbscript:", "data:text/html", "evil.example.com")
		if strings.Count(h, "<a ") != 1 || strings.Count(h, `aria-current="page"`) != 1 {
			t.Errorf("href %q count mismatch:\n%s", href, h)
		}
	}
}

func TestBreadcrumbsScrubsCarriedText(t *testing.T) {
	h := renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "E\r\nvil<script>"}}})
	if strings.ContainsAny(h, "\r\n\x00") {
		t.Errorf("control bytes in %q", h)
	}
	hasNone(t, h, "<script>")
}

func TestBreadcrumbsSurvivesAHugeLabel(t *testing.T) {
	hasAll(t, renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: strings.Repeat("é", 10*1024), Href: "/"}}}), strings.Repeat("é", 100))
}

func TestBreadcrumbsRefusesBrokenConfiguration(t *testing.T) {
	mustRefuse(t, "no items", func() { Breadcrumbs(BreadcrumbsProps{}, nil) })
	mustRefuse(t, "blank step text", func() { Breadcrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "  ", Href: "/"}}}, nil) })
}

func TestBreadcrumbsOneCurrentStep(t *testing.T) {
	h := renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Settings"}, {Text: "Profile"}}})
	if strings.Count(h, `aria-current="page"`) != 1 {
		t.Fatalf("expected 1 aria-current=page:\n%s", h)
	}
	hasAll(t, h, `<span aria-current="page">Profile</span>`)
}

func TestBreadcrumbsSeparatorsInCSSRenderNone(t *testing.T) {
	items := []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Docs", Href: "/docs/"}, {Text: "Entities"}}
	h := renderCrumbs(BreadcrumbsProps{Items: items, SeparatorsInCSS: true})
	hasNone(t, h, `aria-hidden="true"`, ">/<")
	if strings.Count(h, "<li") != 3 || strings.Count(renderCrumbs(BreadcrumbsProps{Items: items}), `aria-hidden="true"`) != 2 {
		t.Errorf("separator counts wrong")
	}
}

func TestProgressDeterminateRendersValueAndMax(t *testing.T) {
	hasAll(t, renderProgress(ProgressProps{Value: 30, Max: 100, Label: "Upload"}), "<progress", `max="100"`, `value="30"`, `aria-label="Upload"`)
}
func TestProgressIndeterminateOmitsValue(t *testing.T) {
	h := renderProgress(ProgressProps{Value: -1, Label: "Working"})
	hasNone(t, h, "value=")
	hasAll(t, h, `max="100"`)
}
func TestProgressClampsCarriedValues(t *testing.T) {
	hasAll(t, renderProgress(ProgressProps{Value: 5000, Max: 100, Label: "x"}), `value="100"`)
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		hasNone(t, renderProgress(ProgressProps{Value: v, Label: "x"}), "NaN", "+Inf", "-Inf", "value=")
	}
	for _, m := range []float64{math.NaN(), math.Inf(1), -5, 0} {
		hasAll(t, renderProgress(ProgressProps{Value: 1, Max: m, Label: "x"}), `max="100"`)
	}
}
func TestProgressVisibleLabelIsWiredToTheBar(t *testing.T) {
	h := renderProgress(ProgressProps{Value: 1, Max: 10, Label: "Storage", LabelVisible: true})
	hasAll(t, h, `aria-labelledby=`, ">Storage<")
	hasNone(t, h, `aria-label="Storage"`)
}
func TestProgressScrubsCarriedText(t *testing.T) {
	h := renderProgress(ProgressProps{Value: 1, Label: "Up\r\nload<script>", Description: "1\r\nof 2"})
	if strings.ContainsAny(h, "\r\n") {
		t.Errorf("control bytes in %q", h)
	}
	hasNone(t, h, "<script>")
}
func TestProgressSurvivesAHugeLabel(t *testing.T) {
	hasAll(t, renderProgress(ProgressProps{Value: 1, Label: strings.Repeat("a", 10*1024)}), strings.Repeat("a", 100))
}
func TestProgressRefusesANamelessBar(t *testing.T) {
	mustRefuse(t, "blank Label", func() { Progress(ProgressProps{Value: 1, Label: "  "}, nil) })
}
func TestProgressRendersNoClassAtNilClasses(t *testing.T) {
	hasNone(t, renderProgress(ProgressProps{Value: 1, Label: "x"}), "class=")
}

// --- Pagination ---

func TestPaginationBuildsItsHrefsThroughNetURL(t *testing.T) {
	got := Pagination(PaginationProps{Page: 3, Pages: 9, Path: "/apps",
		Query: url.Values{"q": {"caf\xc3\xa9"}, "page": {"7"}, "sort": {"name"}}, PageParam: "page", AriaLabel: "Pages"}, nil)
	hasNone(t, got, "page=7")
	hasAll(t, got, `href="/apps?page=1&amp;q=caf%C3%A9&amp;sort=name"`, `href="/apps?page=2&amp;q=caf%C3%A9&amp;sort=name"`, `href="/apps?page=4&amp;q=caf%C3%A9&amp;sort=name"`)
	if count(got, "q=caf%C3%A9") < 4 {
		t.Errorf("carry reached <4 anchors")
	}
	hasAll(t, Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/apps", PageParam: "p", AriaLabel: "Pages"}, nil), `href="/apps?p=2"`)
	hasAll(t, Pagination(PaginationProps{Page: 1, Pages: 2, Query: url.Values{"q": {"x"}}, AriaLabel: "Pages"}, nil), `href="?p=2&amp;q=x"`)
}

func TestPaginationRefusesAPathWithItsOwnQueryOrFragment(t *testing.T) {
	refuse(t, "query or fragment", func() { Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/apps?keep=1", AriaLabel: "Pages"}, nil) })
	refuse(t, "query or fragment", func() { Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/apps#top", AriaLabel: "Pages"}, nil) })
}

func TestPaginationRefusesPagesOutsideTheRun(t *testing.T) {
	refuse(t, "outside 1..2", func() { Pagination(PaginationProps{Page: 3, Pages: 2, Path: "/x", AriaLabel: "Pages"}, nil) })
	refuse(t, "outside 1..2", func() { Pagination(PaginationProps{Page: 0, Pages: 2, Path: "/x", AriaLabel: "Pages"}, nil) })
	refuse(t, "Pages >= 1", func() { Pagination(PaginationProps{Page: 1, Path: "/x", AriaLabel: "Pages"}, nil) })
}

func TestPaginationWindowsItsPages(t *testing.T) {
	mid := Pagination(PaginationProps{Page: 5, Pages: 12, Path: "/a", AriaLabel: "Pages"}, nil)
	hasAll(t, mid, `>1</a>`, `>4</a>`, `>5</a>`, `>6</a>`, `>12</a>`)
	hasNone(t, mid, `aria-hidden="true">…</a>`, `>7</a>`)
	if count(mid, "…") != 2 {
		t.Errorf("mid gaps != 2")
	}
	wide := Pagination(PaginationProps{Page: 2, Pages: 20, Window: 2, Path: "/a", AriaLabel: "Pages"}, nil)
	hasAll(t, wide, `>1</a>`, `>2</a>`, `>3</a>`, `>4</a>`, `>20</a>`)
	if count(wide, "…") != 1 {
		t.Errorf("wide gaps != 1")
	}
	hasNone(t, Pagination(PaginationProps{Page: 4, Pages: 5, Window: 3, Path: "/a", AriaLabel: "Pages"}, nil), "…")
	hasNone(t, Pagination(PaginationProps{Page: 1, Pages: 4, Path: "/a", AriaLabel: "Pages"}, nil), "…")
}

func TestPaginationOmitsPrevNextWhenAsked(t *testing.T) {
	got := Pagination(PaginationProps{Page: 2, Pages: 3, OmitPrevNext: true, Path: "/a", AriaLabel: "Pages", PrevLabel: "Backwards", NextLabel: "Onwards"}, nil)
	hasAll(t, got, `aria-current="page"`)
	hasNone(t, got, "Backwards", "Onwards")
}

func TestPaginationPageHookRendersOnlyWithAnIsland(t *testing.T) {
	hasNone(t, Pagination(PaginationProps{Page: 2, Pages: 3, Path: "/a", AriaLabel: "Pages"}, nil), "data-hui-page")
	island := Pagination(PaginationProps{Page: 2, Pages: 3, Path: "/a", AriaLabel: "Pages", Island: fixtureIsland}, nil)
	hasAll(t, island, `data-hui-page="1"`, `data-hui-page="2"`, `data-hui-page="3"`, `data-hui-page="1" href="/a?p=1"`, `data-hui-page="3" href="/a?p=3"`)
}

func TestPaginationCarryCannotCorruptTheIslandSinks(t *testing.T) {
	for _, tc := range []struct{ name, search string }{{"amp", "a&b"}, {"percent", "50% off"}, {"utf8", "café"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := Pagination(PaginationProps{Page: 1, Pages: 3, Query: url.Values{"q": {tc.search}}, AriaLabel: "Pages", Island: fixtureIsland}, nil)
			hasNone(t, got, "%!")
			hasAll(t, got, `href="?p=2&amp;q=`, `data-cui-rpc="/island/apps?p=2&amp;q=`, `data-cui-push-state="?p=2&amp;q=`)
		})
	}
}

func TestPaginationHugeWindowKeepsCurrentPage(t *testing.T) {
	hasAll(t, Pagination(PaginationProps{AriaLabel: "Pages", Page: 5, Pages: 10, Window: math.MaxInt}, nil), `aria-current="page"`)
	if got := pageNumbers(10, 5, math.MaxInt); !slices.Equal(got, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
		t.Fatalf("pageNumbers = %v", got)
	}
}

func TestPageNumbersNearLargestPage(t *testing.T) {
	want := []int{1, 0, math.MaxInt - 4, math.MaxInt - 3, math.MaxInt - 2, math.MaxInt - 1, math.MaxInt}
	if got := pageNumbers(math.MaxInt, math.MaxInt-1, 3); !slices.Equal(got, want) {
		t.Errorf("pageNumbers = %v, want %v", got, want)
	}
}

// --- Tree ---

func TestTreeRendersTheRovingTabindexAndSetMath(t *testing.T) {
	h := renderTreeView(TreeProps{ID: "files", Label: "File system", Nodes: []TreeNode{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}, {ID: "c", Label: "C", Selected: true}}})
	hasAll(t, h, `data-hui-tree=""`, `aria-label="File system"`, `role="treeitem"`, `aria-level="1"`, `aria-posinset="2"`, `aria-setsize="3"`, `aria-selected="true"`)
	if strings.Count(h, `tabindex="0"`) != 1 || strings.Count(h, `tabindex="-1"`) != 2 {
		t.Errorf("tabindex counts wrong:\n%s", h)
	}
}

func TestTreeRendersNestedBranches(t *testing.T) {
	h := renderTreeView(TreeProps{ID: "fs", Label: "FS", Nodes: []TreeNode{
		{ID: "src", Label: "src", Expanded: true, Children: []TreeNode{{ID: "src-main", Label: "main.go"}, {ID: "src-util", Label: "util.go"}}},
		{ID: "docs", Label: "docs", Children: []TreeNode{{ID: "docs-readme", Label: "README.md"}}},
	}})
	hasAll(t, h, `aria-expanded="true"`, `aria-expanded="false"`, `role="group"`, `aria-level="2"`, `>main.go<`, `>util.go<`, `data-hui-tree-toggle=""`)
	if strings.Count(h, ` hidden=""`) != 1 {
		t.Errorf("hidden count != 1:\n%s", h)
	}
}

func TestTreeLazyBranchKeepsThePatternContract(t *testing.T) {
	h := renderTreeView(TreeProps{ID: "lz", Label: "Lazy", LazySignalPrefix: "tree-lz", Nodes: []TreeNode{{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor"}}})
	hasAll(t, h, `aria-expanded="false"`, `data-cui-rpc="/tree/vendor"`, `data-cui-rpc-method="POST"`, `data-cui-rpc-signal="tree-lz-vendor"`,
		`data-hui-tree-toggle=""`, `data-cui-signal="tree-lz-vendor"`, `data-cui-signal-mode="html"`)
	h2 := renderTreeView(TreeProps{ID: "lz2", Label: "Lazy", LazySignalPrefix: "x", Nodes: []TreeNode{{ID: "n", Label: "n", LazyPath: "/x", Children: []TreeNode{{ID: "c", Label: "c"}}}}})
	hasNone(t, h2, "data-cui-rpc", "data-cui-signal=")
	hasAll(t, h2, `>c<`)
}

func TestTreeLazyExpandedStartsCollapsed(t *testing.T) {
	h := renderTreeView(TreeProps{ID: "lx", Label: "Lazy", LazySignalPrefix: "tree-lx", Nodes: []TreeNode{{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor", Expanded: true}}})
	hasAll(t, h, `aria-expanded="false"`, `hidden="" role="group"`)
	hasNone(t, h, `aria-expanded="true"`)
	h2 := renderTreeView(TreeProps{ID: "lx2", Label: "Lazy", LazySignalPrefix: "x", Nodes: []TreeNode{{ID: "n", Label: "n", LazyPath: "/x", Expanded: true, Children: []TreeNode{{ID: "c", Label: "c"}}}}})
	hasAll(t, h2, `aria-expanded="true"`)
	hasNone(t, h2, `hidden="" role="group"`)
}

func TestTreeDropsDangerousHrefs(t *testing.T) {
	for _, href := range []string{"javascript:alert(1)", "vbscript:msgbox(1)", "data:text/html,<script>alert(1)</script>", "//evil.example.com/x", "java\tscript:alert(1)"} {
		hasNone(t, renderTreeView(TreeProps{ID: "t", Label: "T", Nodes: []TreeNode{{ID: "n", Label: "Leaf", Href: href}}}),
			"<a ", "javascript:", "vbscript:", "data:text/html")
	}
}

func TestTreeRendersSafeHrefAnchors(t *testing.T) {
	for _, tc := range []struct{ href, want string }{
		{"/docs/page", `<a href="/docs/page"`}, {"https://example.com/docs", `<a href="https://example.com/docs"`},
		{"#section", `<a href="#section"`}, {"mailto:support@example.com", `<a href="mailto:support@example.com"`},
	} {
		hasAll(t, renderTreeView(TreeProps{ID: "t", Label: "T", Nodes: []TreeNode{{ID: "n", Label: "Leaf", Href: tc.href}}}), tc.want)
	}
}

func TestTreeScrubsCarriedLabels(t *testing.T) {
	h := renderTreeView(TreeProps{ID: "t", Label: "T", Nodes: []TreeNode{{ID: "n", Label: "Ev\r\nil<script>"}}})
	if strings.ContainsAny(h, "\r\n") {
		t.Errorf("control bytes in %q", h)
	}
	hasNone(t, h, "<script>")
}

func TestTreeRefusesBrokenConfiguration(t *testing.T) {
	one := []TreeNode{{ID: "a", Label: "A"}}
	for _, tc := range []struct {
		name string
		p    TreeProps
	}{
		{"no ID", TreeProps{Label: "L", Nodes: one}},
		{"blank label", TreeProps{ID: "t", Label: " ", Nodes: one}},
		{"no nodes", TreeProps{ID: "t", Label: "L"}},
		{"lazy without prefix", TreeProps{ID: "t", Label: "L", Nodes: []TreeNode{{ID: "v", Label: "v", LazyPath: "/x"}}}},
		{"blank node id", TreeProps{ID: "t", Label: "L", Nodes: []TreeNode{{ID: " ", Label: "A"}}}},
		{"blank node label", TreeProps{ID: "t", Label: "L", Nodes: []TreeNode{{ID: "a", Label: " "}}}},
		{"duplicate node ids", TreeProps{ID: "t", Label: "L", Nodes: []TreeNode{{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}}},
	} {
		mustRefuse(t, tc.name, func() { Tree(tc.p, nil) })
	}
}

func TestTreePreloadsItsModule(t *testing.T) {
	hasAll(t, renderTreeView(TreeProps{ID: "t", Label: "L", Nodes: []TreeNode{{ID: "a", Label: "A"}}}), "data-hui-tree")
}

// --- Sweep Navigation ---

func TestSweepNavigationTagHrefPassesTheAnchorPolicy(t *testing.T) {
	refuse(t, "anchor policy", func() { Tag(TagProps{Label: "x", Href: "javascript:alert(1)"}, nil) })
	hasAll(t, Tag(TagProps{Label: "env=prod", Href: "/apps?env=prod"}, nil), `<a href="/apps?env=prod">`)
}
func TestSweepNavigationPaginationDisabledEndLeavesTheTabOrder(t *testing.T) {
	got := string(Pagination(PaginationProps{Page: 1, Pages: 3, Path: "/apps", AriaLabel: "Pages", Island: fixtureIsland}, nil))
	if prev := regexp.MustCompile(`<a [^>]*>Previous</a>`).FindString(got); prev != `<a aria-disabled="true" tabindex="-1">Previous</a>` {
		t.Fatalf("prev = %s", prev)
	}
}
func TestSweepNavigationMenuAutoIDFoldsTheRows(t *testing.T) {
	id := regexp.MustCompile(`data-hui-menu="(hui-menu-[0-9a-f]{8})"`)
	ia := id.FindStringSubmatch(renderMenu(MenuProps{Label: "Menu", Items: []MenuItem{{Label: "One"}}}))
	ib := id.FindStringSubmatch(renderMenu(MenuProps{Label: "Menu", Items: []MenuItem{{Label: "Two"}}}))
	in := id.FindStringSubmatch(renderMenu(MenuProps{Label: "Menu", Items: []MenuItem{{Label: "One", Children: []MenuItem{{Label: "In"}}}}}))
	if ia == nil || ib == nil || in == nil || ia[1] == ib[1] || ia[1] == in[1] {
		t.Fatalf("menu auto ids: %v %v %v", ia, ib, in)
	}
}
func TestSweepNavigationMenuDisabledButtonRowIsDisabled(t *testing.T) {
	h := renderMenu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Purge", RPC: "/api/purge", Disabled: true}}})
	hasAll(t, regexp.MustCompile(`<button[^>]*>`).FindString(h), ` disabled=""`, `aria-disabled="true"`)
}
func TestSweepNavigationMenuFormRowConfirmsOnItsSubmit(t *testing.T) {
	h := renderMenu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Stop", Confirm: "Really stop?", Action: &MenuAction{Path: "/stop", Fields: map[string]string{"csrf": "t"}}}}})
	hasAll(t, regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindString(h), `data-cui-confirm="Really stop?"`)
}
func TestSweepNavigationMenuUnsafeHrefDegrades(t *testing.T) {
	h := renderMenu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Evil", Href: "javascript:alert(1)"}}})
	hasNone(t, h, "javascript:")
	hasAll(t, h, `href="#"`)
}
func TestSweepNavigationMenuRPCIsSameOrigin(t *testing.T) {
	for _, rpc := range []string{"//evil.example/x", "/\\evil.example/x", "https://evil.example/x"} {
		refuse(t, "same-origin", func() { Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPC: rpc}}}, nil) })
	}
}
func TestSweepNavigationMenuSubmenuRowReadsItsLabel(t *testing.T) {
	h := renderMenu(MenuProps{ID: "m", Label: "M", Items: []MenuItem{{Label: "Palette", Children: []MenuItem{{Label: "Light"}}}}})
	row := regexp.MustCompile(`<summary aria-controls="m-panel-sub-0-panel"[^>]*>(.*?)</summary>`).FindStringSubmatch(h)
	if row == nil || regexp.MustCompile(`<[^>]*>`).ReplaceAllString(row[1], "") != "Palette" {
		t.Fatalf("submenu row = %v", row)
	}
}
func TestSweepNavigationBehaviorsDeclareMarkersAndRequirements(t *testing.T) {
	for _, tc := range []struct {
		name              string
		markers, requires []string
	}{
		{MenuBehaviorName, []string{"[data-hui-menu]", "[data-hui-menu-trigger]"}, []string{DisclosureBehaviorName, "widgets"}},
		{RailBehaviorName, []string{"[data-hui-rail]"}, nil},
		{TOCBehaviorName, []string{"[data-hui-toc]"}, []string{RailBehaviorName}},
		{SidebarBehaviorName, []string{"[data-hui-sidebar]", "[data-hui-sidebar-group-toggle]"}, []string{"widgets"}},
		{TabsBehaviorName, []string{"[data-hui-tabs]"}, nil},
		{PaneHostBehaviorName, []string{"[data-hui-panehost]"}, []string{"overlay"}},
		{ToolbarBehaviorName, []string{"[data-hui-toolbar-overflow]"}, []string{DisclosureBehaviorName}},
	} {
		e, ok := uiregistry.LookupBehavior(tc.name)
		if !ok || !slices.Equal(e.Markers, tc.markers) || !slices.Equal(e.Requires, tc.requires) {
			t.Errorf("%s: ok=%v markers=%v requires=%v", tc.name, ok, e.Markers, e.Requires)
		}
	}
}
func TestSweepNavigationStaticRailLoadsNoModule(t *testing.T) {
	one := []RailItem{{Anchor: "a", Text: "A"}}
	hasNone(t, renderRail(RailProps{Label: "L", TargetSelector: "section[id]", Items: one}), "data-hui-rail")
	hasAll(t, renderRail(RailProps{Label: "L", ObserveSelector: "main", Items: one}), `data-hui-rail=""`)
}
func TestSweepNavigationTOCLevelZeroIsTwo(t *testing.T) {
	cls := Classes{PartTOCItem: "item", Part(string(PartTOCItem) + "--h2"): "item--h2"}
	hasAll(t, TableOfContents(TableOfContentsProps{Items: []TOCItem{{ID: "a", Label: "A"}}}, cls), `class="item item--h2"`)
}
func TestSweepNavigationDisabledTabNeitherSelectsNorLinks(t *testing.T) {
	h := renderTabs(TabsProps{Name: "cfg", Tabs: []Tab{{Label: "General", Panel: render.Text("g")}, {Label: "Secrets", Panel: render.Text("s"), Href: "/cfg/secrets", Disabled: true}}})
	tab := regexp.MustCompile(`<a [^>]*id="cfg-tab-1"[^>]*>`).FindString(h)
	hasAll(t, tab, `aria-disabled="true"`)
	hasNone(t, tab, "href=", "data-cui-")
}
func TestSweepNavigationTabsStashCannotCloseItsScript(t *testing.T) {
	h := renderTabs(TabsProps{Name: "v", VacateHidden: true, Tabs: []Tab{{Label: "A", Panel: render.Text("a")}, {Label: "B", Panel: render.HTML(`</script><script>alert(1)</script>`)}}})
	marker := `type="application/json">`
	i := strings.Index(h, marker)
	if i < 0 {
		t.Fatalf("no stash:\n%s", h)
	}
	body := h[i+len(marker):]
	hasAll(t, body[:strings.Index(body, "</script>")], "alert(1)")
}
func TestSweepNavigationPaneHostNamesEveryOpenPane(t *testing.T) {
	hasAll(t, renderPaneHost(PaneHostProps{Primary: render.Text("p"), Secondary: render.Text("s"), SecondaryOpen: true, Tertiary: render.Text("t"), TertiaryOpen: true}),
		`data-hui-pane-open="secondary tertiary"`)
	hasAll(t, renderPaneHost(PaneHostProps{Primary: render.Text("p"), Tertiary: render.Text("t"), TertiaryOpen: true}),
		`data-hui-pane-open="tertiary"`)
}
func TestSweepNavigationPaneHostDeepLinkIsAToken(t *testing.T) {
	refuse(t, "bare token", func() { PaneHost(PaneHostProps{Primary: render.Text("p"), DeepLinkParam: "pane id"}, nil) })
}
func TestSweepNavigationSidebarStorageHookNeedsAKey(t *testing.T) {
	h := renderSidebar(SidebarProps{NavLabel: "N", Variant: "collapsible", Collapse: "auto", Items: []SidebarItem{{Label: "One", Href: "/1"}}})
	hasAll(t, h, `data-hui-sidebar-collapse="auto"`)
	hasNone(t, h, "data-hui-sidebar-storage")
}
func TestSweepNavigationSidebarCollapseLabelsFallBackToNavLabel(t *testing.T) {
	hasAll(t, renderSidebar(SidebarProps{NavLabel: "Primary", Variant: "collapsible", Items: []SidebarItem{{Label: "One", Href: "/1"}}}),
		`aria-label="Primary" data-hui-sidebar-collapse-label="Primary" data-hui-sidebar-expand-label="Primary"`)
}
func TestSweepNavigationTabsExplicitIDReservesItsFamily(t *testing.T) {
	ctx := render.WithIDScope(context.Background())
	tabs := []Tab{{Label: "A", Panel: render.Text("a")}}
	hasAll(t, renderTabs(TabsProps{Name: "a", ID: "cfg", Tabs: tabs, Ctx: ctx}), `id="cfg-tab-0"`)
	hasAll(t, renderTabs(TabsProps{Name: "cfg", Tabs: tabs, Ctx: ctx}), `id="cfg-2-tab-0"`)
}
func TestSweepNavigationBreadcrumbRefusedHrefIsText(t *testing.T) {
	hasAll(t, renderCrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Evil", Href: "javascript:alert(1)"}, {Text: "End"}}}), `<span>Evil</span>`)
}
func TestSweepNavigationSidebarToggleMarksItselfBesideCallerContent(t *testing.T) {
	h := renderSidebar(SidebarProps{NavLabel: "N", Variant: "collapsible", Items: []SidebarItem{{Label: "One", Href: "/1", Icon: render.Text("*")}}})
	hasAll(t, regexp.MustCompile(`<button[^>]*data-hui-sidebar-toggle[^>]*>`).FindString(h), `data-cui-internal=""`)
}
