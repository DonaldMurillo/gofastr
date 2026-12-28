package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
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
	refuse(t, "bare token", func() { PaneHost(PaneHostProps{Primary: render.Text("p"), DeepLinkParam: "pane\xff"}, nil) })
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

func renderCombobox(p ComboboxProps) string       { return string(Combobox(p, nil)) }
func renderMultiSelect(p MultiSelectProps) string { return string(MultiSelect(p, nil)) }

func dpProps() DatePickerProps {
	return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
		Island: Island{Endpoint: "/island/due", Signal: "due"}}
}

func tagWith(out, attr string) string {
	i := strings.Index(out, attr)
	if i < 0 {
		return ""
	}
	start := strings.LastIndex(out[:i], "<")
	end := strings.Index(out[i:], ">")
	return out[start : i+end+1]
}

func enterRepeater() render.HTML {
	return Repeater(RepeaterProps{Name: "links", Label: "Links", RemoveName: "remove", AddName: "add", Items: []RepeaterItem{
		{Fields: []render.HTML{render.HTML(`<input id="l0" name="url" value="a">`)}},
		{Fields: []render.HTML{render.HTML(`<input id="l1" name="url" value="b">`)}},
	}}, nil)
}

func sweepPickersDay(p DatePickerProps) string {
	p.ID, p.Label, p.Island = "d", "Due", Island{Endpoint: "/cal", Signal: "cal"}
	if p.Range == nil {
		p.Name = "due"
	}
	if p.Month == "" {
		p.Month = "2026-11"
	}
	return string(DatePicker(p, nil))
}

// --- Combobox ---

func TestComboboxSharedOptionsKeepOwnIDs(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	a := renderCombobox(ComboboxProps{ID: "a", Name: "a", Label: "A", Options: opts})
	b := renderCombobox(ComboboxProps{ID: "b", Name: "b", Label: "B", Options: opts})
	hasAll(t, a, `id="a-listbox-opt-0"`)
	hasAll(t, b, `id="b-listbox-opt-0"`)
	if opts[0].ID != "" {
		t.Errorf("the render wrote %q into the caller's options", opts[0].ID)
	}
}

func TestComboboxRendersTheARIAContract(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: []ComboboxOption{
		{Label: "Docs", Meta: "/docs"},
		{Label: "Examples", Href: "/examples"},
		{Value: "ex", Label: "Example row"},
	}})
	hasAll(t, h,
		`<input aria-autocomplete="list" aria-controls="q-listbox" aria-expanded="false" autocomplete="off" data-hui-combobox-input="" id="q" name="q" role="combobox"`,
		`<ul aria-label="Search results" data-cui-internal="" data-hui-combobox-count="{{n}} results" data-hui-combobox-listbox="" data-hui-combobox-static="" hidden="" id="q-listbox" role="listbox">`,
		`<li data-value="Docs" id="q-listbox-opt-0" role="option"><span>Docs</span><span>/docs</span></li>`,
		`<a data-cui-push-state="/examples" data-value="Examples" href="/examples" id="q-listbox-opt-1" role="option" tabindex="-1">`,
		`<li data-value="ex" id="q-listbox-opt-2" role="option">`,
		`<span data-cui-internal="" data-hui-combobox-no-results="No matches" data-hui-combobox-status="" role="status">`,
		`<label data-cui-internal="" for="q">Search</label>`,
	)
	if strings.Contains(h, `tabindex=`) && !strings.Contains(h, `tabindex="-1"`) {
		t.Errorf("the listbox or its rows joined the tab order:\n%s", h)
	}
}

func TestComboboxIslandRendersRPCAndNoScriptForm(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "sq", Name: "q", Label: "Search",
		Island: &Island{Endpoint: "/island/search", Signal: "search"}, NoScriptAction: "/search"})
	hasAll(t, h,
		`<form action="/search" method="GET" role="none">`,
		`data-cui-rpc="/island/search" data-cui-rpc-debounce-ms="250" data-cui-rpc-method="POST" data-cui-rpc-signal="search" data-cui-rpc-trigger="input" data-hui-combobox-loader="" data-hui-combobox-loading="Loading…"`,
		`data-cui-signal="search" data-cui-signal-mode="html" data-hui-combobox-count="{{n}} results" data-hui-combobox-listbox=""`,
	)
	fast := renderCombobox(ComboboxProps{ID: "sq", Name: "q", Label: "S",
		Island: &Island{Endpoint: "/i", Signal: "s"}, NoScriptAction: "/s", DebounceMS: 50})
	hasAll(t, fast, `data-cui-rpc-debounce-ms="50"`)
}

func TestComboboxUnsafeOptionHrefDropsNavAffordance(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "S", Options: []ComboboxOption{
		{Label: "Evil", Href: "javascript:alert(1)"},
	}})
	hasNone(t, h, "data-cui-push-state")
	hasAll(t, h, `data-value="Evil"`)
}

func TestComboboxRefusesBrokenConfiguration(t *testing.T) {
	isl := &Island{Endpoint: "/i", Signal: "s"}
	opts := []ComboboxOption{{Label: "a"}}
	for _, tc := range []struct {
		name string
		p    ComboboxProps
	}{
		{"no id", ComboboxProps{Name: "q", Label: "S", Options: opts}},
		{"no name", ComboboxProps{ID: "q", Label: "S", Options: opts}},
		{"whitespace-only label", ComboboxProps{ID: "q", Name: "q", Label: "   ", Options: opts}},
		{"no island and no options", ComboboxProps{ID: "q", Name: "q", Label: "S"}},
		{"island without no-script action", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: isl}},
		{"island with # action", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: isl, NoScriptAction: "#"}},
		{"cross-origin action", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: isl, NoScriptAction: "//evil.example/x"}},
		{"partial island", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: &Island{Endpoint: "/i"}, NoScriptAction: "/s"}},
		{"negative debounce", ComboboxProps{ID: "q", Name: "q", Label: "S", DebounceMS: -1, Options: opts}},
		{"duplicate option ids", ComboboxProps{ID: "q", Name: "q", Label: "S", Options: []ComboboxOption{{ID: "dup", Label: "a"}, {ID: "dup", Label: "b"}}}},
	} {
		mustRefuse(t, tc.name, func() { Combobox(tc.p, nil) })
	}
}

func TestComboboxScrubbedCarriedStrings(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Sea\r\nrch", Placeholder: "Find\r\ndocs",
		Options: []ComboboxOption{{Label: "Do\r\ncs"}}})
	hasAll(t, h, `<label data-cui-internal="" for="q">Search</label>`, `placeholder="Finddocs"`, `<span>Docs</span>`)
}

func TestComboboxPickRendersHiddenValue(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "f-customer", Name: "q", Label: "Customer",
		Island:  &Island{Endpoint: "/api/invoices/_options/customer_id", Signal: "pick-customer"},
		Pick:    &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada"},
		Options: []ComboboxOption{{Value: "c1", Label: "Ada"}, {Value: "c2", Label: "Grace"}},
	})
	hasAll(t, h,
		`<input data-cui-internal="" data-hui-combobox-value="" name="customer_id" type="hidden" value="c1">`,
		`form="f-customer-search"`, `value="Ada"`, `data-hui-combobox-pick=""`,
		`data-cui-rpc="/api/invoices/_options/customer_id"`,
		`<li data-label="Grace" data-value="c2" id="f-customer-listbox-opt-1" role="option">`,
	)
	hasNone(t, h, "<form", "data-hui-combobox-static")
	withForm := renderCombobox(ComboboxProps{ID: "f-ext", Name: "q", Label: "Customer",
		Island: &Island{Endpoint: "/o", Signal: "s"},
		Pick:   &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada", Form: "outer"},
	})
	hasAll(t, withForm, `form="outer"`)
	mustRefuse(t, "pick combobox with NoScriptAction", func() {
		Combobox(ComboboxProps{ID: "f", Name: "q", Label: "C",
			Island: &Island{Endpoint: "/o", Signal: "s"}, NoScriptAction: "/x", Pick: &ComboboxPick{Name: "c"}}, nil)
	})
}

func TestComboboxRows(t *testing.T) {
	h := ComboboxRows("f-listbox", []ComboboxOption{{Value: "c1", Label: "Ada"}, {Label: "More", Disabled: true}}, nil)
	hasAll(t, h, `<li data-label="Ada" data-value="c1" id="f-listbox-opt-0" role="option">`, `aria-disabled="true"`)
}

func TestComboboxEmptyTextRendersSiblingAndStatusHook(t *testing.T) {
	def := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Card"}}})
	hasAll(t, def,
		`<p aria-hidden="true" data-cui-internal="" data-hui-combobox-empty="" hidden="">No matches</p>`,
		`data-hui-combobox-no-results="No matches"`,
	)
	custom := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search",
		EmptyText: "Nothing matched\r\nthat query", Options: []ComboboxOption{{Label: "Card"}}})
	hasAll(t, custom,
		`<p aria-hidden="true" data-cui-internal="" data-hui-combobox-empty="" hidden="">Nothing matchedthat query</p>`,
		`data-hui-combobox-no-results="Nothing matchedthat query"`,
	)
}

func TestComboboxIslandSeedsInitialOptions(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "hub", Name: "q", Label: "Jump",
		Island: &Island{Endpoint: "/api/search", Signal: "hub-res"}, NoScriptAction: "/search",
		Options: []ComboboxOption{{Label: "Dashboard", Href: "/dashboard"}}, Inline: true})
	hasAll(t, h, `data-cui-rpc="/api/search"`, `data-cui-signal="hub-res"`, `data-cui-signal-mode="html"`, `data-value="Dashboard"`, `href="/dashboard"`)
	hasNone(t, h, "data-hui-combobox-static")
}

func TestComboboxEmptyHTMLFallback(t *testing.T) {
	empty := render.HTML(`<li role="option" aria-disabled="true">Start typing</li>`)
	base := ComboboxProps{ID: "empty", Name: "q", Label: "Search",
		Island: &Island{Endpoint: "/api/search", Signal: "res"}, NoScriptAction: "/search", EmptyHTML: empty}
	hasAll(t, renderCombobox(base), string(empty))
	base.ID, base.Options = "filled", []ComboboxOption{{Label: "Home", Href: "/"}}
	hasNone(t, renderCombobox(base), "Start typing")
}

func TestComboboxControlAttrs(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	full := renderCombobox(ComboboxProps{ID: "fld", Name: "q", Label: "Search", Options: opts,
		Control: &FieldControl{ID: "fld", DescribedBy: "fld-hint", Invalid: true, Required: true}})
	hasAll(t, full, `aria-describedby="fld-hint"`, `aria-invalid="true"`, `aria-required="true"`)
	plain := renderCombobox(ComboboxProps{ID: "fld2", Name: "q", Label: "Search", Options: opts,
		Control: &FieldControl{ID: "fld2"}})
	hasNone(t, plain, `aria-describedby=`, `aria-invalid=`, `aria-required=`)
}

func TestComboboxStaticNoScriptActionIsChecked(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	for _, bad := range []string{"javascript:alert(1)", "https://evil.example/s", "//evil.example/s", `/\evil.example/s`, "#"} {
		mustRefuse(t, "static combobox NoScriptAction "+bad, func() {
			Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", NoScriptAction: bad, Options: opts}, nil)
		})
	}
	hasAll(t, Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", NoScriptAction: "/search", Options: opts}, nil), `action="/search"`)
}

func TestComboboxMetaIsItsOwnPart(t *testing.T) {
	cls := Classes{PartComboboxOption: "opt", PartComboboxMeta: "meta"}
	opts := []ComboboxOption{{Label: "Docs", Meta: "/docs"}}
	for name, h := range map[string]string{
		"Combobox":     string(Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: opts}, cls)),
		"ComboboxRows": string(ComboboxRows("q-listbox", opts, cls)),
	} {
		if n := strings.Count(h, `class="opt"`); n != 1 {
			t.Errorf("%s: option class count = %d, want 1:\n%s", name, n, h)
		}
		hasAll(t, h, `<span class="meta"`, `/docs</span>`)
	}
}

func TestComboboxRowsRefusesDuplicateIDs(t *testing.T) {
	for _, options := range [][]ComboboxOption{
		{{ID: "repeated", Label: "Cedar"}, {ID: "repeated", Label: "Birch"}},
		{{ID: "results-opt-1", Label: "Cedar"}, {Label: "Birch"}},
		{{Label: "Cedar"}, {ID: "results-opt-0", Label: "Birch"}},
	} {
		t.Run(options[0].ID, func(t *testing.T) {
			mustRefuse(t, "duplicate option IDs", func() { ComboboxRows("results", options, nil) })
		})
	}
}

// --- Collections (TagInput & Repeater) ---

func TestTagInputValuesAreChipsAndInputs(t *testing.T) {
	got := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go", "css"}}, nil)
	hasAll(t, got,
		`aria-label="Remove go"`,
		`name="tags" type="hidden" value="go"`,
		`data-hui-tag-input-added="{{name}} added"`,
		`data-hui-tag-input-removed="{{name}} removed"`,
		`aria-label="Add Tags"`,
	)
	capped := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"production"}, MaxLength: 4}, nil)
	hasAll(t, capped, `value="prod"`)
}

func TestTagInputRefusesBrokenFields(t *testing.T) {
	mustPanic(t, "Name", func() { TagInput(TagInputProps{Label: "Tags"}, nil) })
	mustPanic(t, "Label", func() { TagInput(TagInputProps{Name: "tags"}, nil) })
	mustPanic(t, "negative", func() { TagInput(TagInputProps{Name: "tags", Label: "Tags", MaxLength: -1}, nil) })
}

func TestRepeaterSubmitControlsAreNamed(t *testing.T) {
	got := Repeater(RepeaterProps{Name: "links", Label: "Links",
		Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}, AddName: "links_add", RemoveName: "links_remove"}, nil)
	hasAll(t, got,
		`name="links_add" type="submit"`,
		`name="links_remove" type="submit" value="0"`,
		`aria-label="Remove item 1"`,
		`data-hui-repeater-index="0"`,
	)
}

func TestRepeaterIslandEmitsTheRPCContract(t *testing.T) {
	got := Repeater(RepeaterProps{Name: "guests", Label: "Guests",
		Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}, Action: "/island/guests",
		Island: Island{Endpoint: "/island/guests", Signal: "guests"}}, nil)
	hasAll(t, got, `data-cui-rpc="/island/guests?op=add"`, `data-cui-rpc="/island/guests?index=0&amp;op=remove"`, `data-cui-rpc-signal="guests"`)
	plain := Repeater(RepeaterProps{Name: "links", Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}}, nil)
	hasNone(t, plain, "data-cui-rpc")
}

func TestRepeaterRefusesBrokenConfigurations(t *testing.T) {
	for _, tc := range []struct {
		sub string
		p   RepeaterProps
	}{
		{"Name", RepeaterProps{}},
		{"above MaxItems", RepeaterProps{Name: "r", MinItems: 3, MaxItems: 2}},
		{"above MaxItems", RepeaterProps{Name: "r", MaxItems: 1, Items: []RepeaterItem{{}, {}}}},
		{"no Action", RepeaterProps{Name: "r", Island: Island{Endpoint: "/i", Signal: "s"}}},
		{"requires Island", RepeaterProps{Name: "r", Action: "/island/r"}},
		{"needs a Signal", RepeaterProps{Name: "r", Action: "/island/r", Island: Island{Endpoint: "/island/r"}}},
		{"negative", RepeaterProps{Name: "r", MinItems: -1}},
	} {
		mustPanic(t, tc.sub, func() { Repeater(tc.p, nil) })
	}
}

func TestRepeaterFloorsAndCeilingsDisable(t *testing.T) {
	atFloor := Repeater(RepeaterProps{Name: "owners", Items: []RepeaterItem{{}}, MinItems: 1, AddName: "owners_add", RemoveName: "owners_remove"}, nil)
	hasAll(t, atFloor, `disabled="" name="owners_remove"`)
	atCeiling := Repeater(RepeaterProps{Name: "owners", Items: []RepeaterItem{{}}, MaxItems: 1}, nil)
	hasAll(t, atCeiling, `data-hui-repeater-action="add" disabled=""`)
}

func TestTagInputScrubsControlBytesInValues(t *testing.T) {
	got := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go\r\nrm"}}, nil)
	hasAll(t, got, ">gorm<button", `value="gorm"`)
	hasNone(t, got, "\r")
}

func TestTagInputValueRidesInsideItsChip(t *testing.T) {
	got := string(TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go", "css"}}, nil))
	hidden, chipEnd := strings.Index(got, `type="hidden"`), strings.Index(got, "</li>")
	if hidden < 0 || chipEnd < 0 || hidden > chipEnd {
		t.Errorf("first hidden input is not inside first chip:\n%s", got)
	}
}

func TestTagInputDisabledDisablesRemoveButtons(t *testing.T) {
	got := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}, Disabled: true}, nil)
	hasAll(t, got, `aria-label="Remove go" disabled="" type="button"`)
}

func TestRepeaterActionIsWhereOperationsGo(t *testing.T) {
	h := string(Repeater(RepeaterProps{Name: "guests", Label: "Guests",
		Items:  []RepeaterItem{{Fields: []render.HTML{render.HTML(`<input name="g">`)}}},
		Action: "/island/guests/ops", Island: Island{Endpoint: "/island/guests", Signal: "guests"}}, nil))
	rpcs := regexp.MustCompile(`data-cui-rpc="([^"]*)"`).FindAllStringSubmatch(h, -1)
	if len(rpcs) != 2 {
		t.Fatalf("want 2 RPC attrs, got %v", rpcs)
	}
	for _, m := range rpcs {
		if !strings.HasPrefix(m[1], "/island/guests/ops?") {
			t.Fatalf("operation posts to %q, not Action", m[1])
		}
	}
	hasAll(t, h, `data-cui-rpc-signal="guests"`)
}

func TestRepeaterDefaultButtonCarriesNoOperation(t *testing.T) {
	first := regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindString(string(enterRepeater()))
	hasNone(t, first, `name=`, `data-hui-repeater-action`)
	hasAll(t, first, ` hidden=""`, `tabindex="-1"`)
}

// --- DatePicker ---

func TestDatePickerRefusals(t *testing.T) {
	for _, tc := range []struct {
		want string
		edit func(*DatePickerProps)
	}{
		{"requires ID", func(p *DatePickerProps) { p.ID = "" }},
		{"requires Name", func(p *DatePickerProps) { p.Name = "" }},
		{"requires Island", func(p *DatePickerProps) { p.Island = Island{} }},
		{"Range requires StartName", func(p *DatePickerProps) { p.Name, p.Range = "", &DateRange{EndName: "b"} }},
		{"Range refuses Name", func(p *DatePickerProps) { p.Range = &DateRange{StartName: "a", EndName: "b"} }},
		{"Range refuses Control", func(p *DatePickerProps) {
			p.Name, p.Range, p.Control = "", &DateRange{StartName: "a", EndName: "b"}, &FieldControl{ID: "due"}
		}},
		{"is not the input's ID", func(p *DatePickerProps) { p.Control = &FieldControl{ID: "other"} }},
		{"Min \"2026-13-01\" is not a date", func(p *DatePickerProps) { p.Min = "2026-13-01" }},
		{"Today \"11/02/2026\" is not a date", func(p *DatePickerProps) { p.Today = "11/02/2026" }},
		{"is before Min", func(p *DatePickerProps) { p.Min, p.Max = "2026-11-10", "2026-11-01" }},
		{"carries its own query", func(p *DatePickerProps) { p.Path = "/book?room=1" }},
		{"must be same-origin", func(p *DatePickerProps) { p.Path = "//evil.example/book" }},
		{"is not a weekday", func(p *DatePickerProps) { d := time.Weekday(7); p.WeekStart = &d }},
	} {
		t.Run(tc.want, func(t *testing.T) {
			p := dpProps()
			tc.edit(&p)
			mustPanic(t, tc.want, func() { DatePicker(p, nil) })
		})
	}
}

func TestDatePickerUserInputFallsBack(t *testing.T) {
	p := dpProps()
	p.Month, p.Value, p.Today = "2026-1x", "not-a-date", "2026-03-04"
	out := DatePicker(p, nil)
	hasAll(t, out, `data-hui-datepicker-grid="2026-03"`, `value="not-a-date"`)
	hasNone(t, out, `aria-selected="true"`)
	p.Value = "2026-05-09"
	hasAll(t, DatePicker(p, nil), `data-hui-datepicker-grid="2026-05"`)
}

func TestDatePickerBounds(t *testing.T) {
	p := dpProps()
	p.Month, p.Min, p.Max = "2026-11", "2026-11-03", "2026-11-28"
	p.Days = map[string]DateDay{"2026-11-10": {Disabled: true}}
	out := string(DatePickerMonth(p, nil))
	for d, refused := range map[string]bool{
		"2026-11-02": true, "2026-11-10": true, "2026-11-29": true,
		"2026-11-03": false, "2026-11-28": false, "2026-11-15": false,
	} {
		tag := tagWith(out, `data-hui-date="`+d+`"`)
		if tag == "" {
			t.Fatalf("no day %s", d)
		}
		if got := strings.Contains(tag, `aria-disabled="true"`); got != refused {
			t.Errorf("%s refused = %v, want %v: %s", d, got, refused, tag)
		}
	}
	for _, nav := range []string{"prev-month", "next-month", "prev-year", "next-year"} {
		tag := tagWith(out, `data-hui-datepicker-nav="`+nav+`"`)
		hasAll(t, tag, `aria-disabled="true"`)
		hasNone(t, tag, "href=", "data-cui-rpc")
	}
	hasAll(t, tagWith(out, `data-hui-date="2026-11-03"`), `tabindex="0"`)
}

func TestDatePickerHoldsTheMonthInBounds(t *testing.T) {
	p := dpProps()
	p.Today, p.Min, p.Max = "2026-01-15", "2026-03-01", "2027-02-10"
	out := string(DatePickerMonth(p, nil))
	hasAll(t, out, `data-hui-datepicker-grid="2026-03"`)
	hasAll(t, tagWith(out, `data-hui-datepicker-nav="next-year"`), `href="?month=2027-02"`)
	hasAll(t, tagWith(out, `data-hui-datepicker-nav="prev-month"`), `aria-disabled="true"`)
	for month, want := range map[string]string{"2025-06": "2026-03", "2030-01": "2027-02", "0000-01": "2026-03"} {
		p.Month = month
		hasAll(t, DatePickerMonth(p, nil), `data-hui-datepicker-grid="`+want+`"`)
	}
}

func TestDatePickerRangeGridIsMultiselectable(t *testing.T) {
	p := dpProps()
	p.Month = "2026-11"
	hasNone(t, DatePickerMonth(p, nil), "aria-multiselectable")
	p.Name, p.Range = "", &DateRange{StartName: "a", EndName: "b", Start: "2026-11-02", End: "2026-11-04"}
	out := string(DatePickerMonth(p, nil))
	hasAll(t, tagWith(out, `role="grid"`), `aria-multiselectable="true"`)
	hasAll(t, tagWith(out, `data-hui-date="2026-11-03"`), `aria-pressed="true"`)
}

func TestDatePickerFollowsTheLocale(t *testing.T) {
	p := dpProps()
	p.Month = "2026-11"
	p.Strings = DefaultStrings().ForRequest(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}))
	hasAll(t, DatePickerMonth(p, nil), `<th abbr="lundi" scope="col">lun.</th>`, `>novembre 2026<`)
	p.Strings = DefaultStrings().ForRequest(i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"}))
	hasAll(t, DatePickerMonth(p, nil), `<span>١٢</span>`)
}

// --- MultiSelect ---

func TestMultiSelectRendersTheCheckboxGroup(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "langs", Label: "Pick languages", ID: "demo", Options: []MultiSelectOption{
		{Value: "go", Label: "Go", Selected: true},
		{Value: "cpp", Label: "C++"},
		{Value: "csharp", Label: "C Sharp", Disabled: true},
	}})
	hasAll(t, h,
		`data-hui-multiselect=""`, `data-hui-multiselect-chips=""`, `aria-live="polite"`,
		`data-hui-multiselect-placeholder="Choose…"`, `data-hui-multiselect-remove-label="Remove {{label}}"`,
		`data-hui-disclosure=""`, `<summary>Pick languages</summary>`, `role="group"`,
		`aria-label="Pick languages"`, `type="checkbox"`, `name="langs"`, `value="go"`,
		`id="demo-opt-0"`, `for="demo-opt-0"`, `checked`, `disabled`, `>C++<`,
	)
	if n := strings.Count(h, `name="langs"`); n != 3 {
		t.Errorf("name=langs count = %d, want 3", n)
	}
	if n := strings.Count(h, `type="checkbox"`); n != 3 {
		t.Errorf("checkbox count = %d, want 3", n)
	}
	hasNone(t, h, "data-hui-multiselect-chip=")
}

func TestMultiSelectSaysItsWordsThroughStrings(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "Choisir",
		Options: []MultiSelectOption{{Value: "a", Label: "A"}},
		Strings: &Strings{MultiSelectPlaceholder: "Aucun choisi", RemoveLabelled: "Retirer {{label}}"}})
	hasAll(t, h, `data-hui-multiselect-placeholder="Aucun choisi"`, `data-hui-multiselect-remove-label="Retirer {{label}}"`)
}

func TestMultiSelectPlaceholderPropWins(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Placeholder: "No languages selected",
		Options: []MultiSelectOption{{Value: "a", Label: "A"}}})
	hasAll(t, h, `data-hui-multiselect-placeholder="No languages selected"`)
}

func TestMultiSelectOpenAttr(t *testing.T) {
	opts := []MultiSelectOption{{Value: "a", Label: "A"}}
	hasAll(t, renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Open: true, Options: opts}), `open=""`)
	hasNone(t, renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Options: opts}), `open=""`)
}

func TestMultiSelectIDScopeAndFallback(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "langs", Label: "L", Options: []MultiSelectOption{
		{Value: "C++", Label: "C plus plus"}, {Value: "C#", Label: "C sharp"},
	}})
	hasAll(t, h, `id="langs-opt-0"`, `id="langs-opt-1"`)
}

func TestMultiSelectScrubsCarriedLabels(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Options: []MultiSelectOption{{Value: "a", Label: "Ev\r\nil<script>"}}})
	if strings.ContainsAny(h, "\r\n") {
		t.Errorf("control bytes reached the DOM:\n%q", h)
	}
	hasNone(t, h, "<script>")
}

func TestMultiSelectHostileValueAndPlaceholderAreScrubbed(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Placeholder: "Pi\x00ck \"none\"",
		Options: []MultiSelectOption{{Value: "ev\r\nil\"<script>", Label: "A"}}})
	if strings.ContainsAny(h, "\r\n\x00") {
		t.Errorf("control bytes reached the DOM:\n%q", h)
	}
	hasNone(t, h, "<script>")
	hasAll(t, h, `value="evil&quot;&lt;script&gt;"`, `data-hui-multiselect-placeholder="Pick &quot;none&quot;"`)
}

func TestMultiSelectRefusesBrokenConfiguration(t *testing.T) {
	opts := []MultiSelectOption{{Value: "a", Label: "A"}}
	for _, tc := range []struct {
		name string
		p    MultiSelectProps
	}{
		{"no name", MultiSelectProps{Label: "L", Options: opts}},
		{"blank label", MultiSelectProps{Name: "x", Options: opts}},
		{"no options", MultiSelectProps{Name: "x", Label: "L"}},
		{"empty value", MultiSelectProps{Name: "x", Label: "L", Options: []MultiSelectOption{{Value: "", Label: "A"}}}},
		{"blank option label", MultiSelectProps{Name: "x", Label: "L", Options: []MultiSelectOption{{Value: "a", Label: " "}}}},
	} {
		mustRefuse(t, tc.name, func() { MultiSelect(tc.p, nil) })
	}
}

// --- Picker sweep contracts ---

func TestSweepPickersRangeSliderZeroLowIsHonoured(t *testing.T) {
	got := RangeSlider(RangeSliderProps{Name: "t", Label: "Temp", Min: -10, Max: 10, ValueLow: new(0), ValueHigh: new(5)}, nil)
	hasAll(t, got, `name="t-min" step="1" type="range" value="0"`)
}

func TestSweepPickersComboboxPickRefusals(t *testing.T) {
	isl := &Island{Endpoint: "/i", Signal: "s"}
	mustPanic(t, "Pick requires Island", func() {
		Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Pick: &ComboboxPick{Name: "c_id"}, Options: []ComboboxOption{{Label: "a"}}}, nil)
	})
	mustPanic(t, "Pick requires Name", func() {
		Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Island: isl, Pick: &ComboboxPick{}}, nil)
	})
	mustPanic(t, "Control.ID", func() {
		Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Options: []ComboboxOption{{Label: "a"}}, Control: &FieldControl{ID: "other"}}, nil)
	})
}

func TestSweepPickersComboboxDisabledOptionIsNoLink(t *testing.T) {
	got := Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Options: []ComboboxOption{{Label: "Docs", Href: "/docs", Disabled: true}}}, nil)
	hasNone(t, got, `href=`, `data-cui-push-state`)
	hasAll(t, got, `aria-disabled="true"`)
}

func TestSweepPickersMultiSelectRequiresDisclosureBehavior(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(MultiSelectBehaviorName)
	if !ok || !slices.Contains(e.Requires, DisclosureBehaviorName) {
		t.Fatalf("%s does not require %s", MultiSelectBehaviorName, DisclosureBehaviorName)
	}
}

func TestSweepPickersMultiSelectUnfilledDisclosureIsOwned(t *testing.T) {
	got := MultiSelect(MultiSelectProps{Name: "l", Label: "L", Options: []MultiSelectOption{{Value: "a", Label: "A"}}}, nil)
	hasAll(t, got, `<details data-hui-disclosure="" data-cui-internal="">`)
}

func TestSweepPickersDatePickerMonthNavIsAnIsland(t *testing.T) {
	isl := Island{Endpoint: "/cal", Signal: "cal"}
	got := string(DatePicker(DatePickerProps{ID: "d", Label: "Due", Name: "due", Value: "2026-11-05", Month: "2026-11", Min: "2026-11-01", Island: isl}, nil))
	navs := regexp.MustCompile(`<a [^>]*data-hui-datepicker-nav="[^"]*"[^>]*>`).FindAllString(got, -1)
	if len(navs) != 4 {
		t.Fatalf("want 4 nav anchors, got %d", len(navs))
	}
	for _, a := range navs {
		hasNone(t, a, "aria-label", "data-cui-push-state")
		if strings.Contains(a, "href=") {
			hasAll(t, a, `data-cui-rpc-error-toast="`)
		}
	}
	hasAll(t, got, `<a aria-disabled="true" data-hui-datepicker-nav="prev-month">`, `aria-pressed="true" data-hui-date="2026-11-05" tabindex="0"`)
	later := DatePicker(DatePickerProps{ID: "d", Label: "Due", Name: "due", Month: "2027-03", Min: "2026-11-01", Island: isl}, nil)
	hasAll(t, later, `data-hui-datepicker-month-span="2026-11-01/2026-11-01/2026-11-30" data-hui-datepicker-nav="prev-year" href="?month=2026-11"`)
}

func TestSweepPickersDatePickerTabStopOrder(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		p          DatePickerProps
	}{
		{"today in the month", "2026-11-10", DatePickerProps{Today: "2026-11-10"}},
		{"the first pickable day", "2026-11-02", DatePickerProps{Today: "2026-10-05", Days: map[string]DateDay{"2026-11-01": {Disabled: true}}}},
		{"the selected day before today", "2026-11-20", DatePickerProps{Value: "2026-11-20", Today: "2026-11-10"}},
	} {
		got := sweepPickersDay(tc.p)
		hasAll(t, got, `data-hui-date="`+tc.want+`" tabindex="0"`)
		if n := strings.Count(got, `tabindex="0"`); n != 1 {
			t.Errorf("%s: %d tab stops, want 1", tc.name, n)
		}
	}
}

func TestSweepPickersDatePickerHalfRangeSelectsStartOnly(t *testing.T) {
	got := sweepPickersDay(DatePickerProps{Range: &DateRange{StartName: "a", EndName: "b", Start: "2026-11-10", End: "2026-11-05"}})
	if n := strings.Count(got, `aria-selected="true"`); n != 1 {
		t.Errorf("aria-selected count = %d, want 1", n)
	}
	hasAll(t, got, `<td aria-selected="true" data-hui-datepicker-range="start">`)
}

func TestSweepPickersDatePickerYearZeroMonthFallsBack(t *testing.T) {
	for _, month := range []string{"0000-01", "0000-01-01"} {
		hasAll(t, sweepPickersDay(DatePickerProps{Month: month, Value: "2026-05-09"}), `data-hui-datepicker-grid="2026-05"`)
	}
}

func TestSweepPickersDatePickerNoteDescribesItsDay(t *testing.T) {
	hasAll(t, sweepPickersDay(DatePickerProps{Days: map[string]DateDay{"2026-11-21": {Note: "2 left"}}}),
		`aria-describedby="d-note-2026-11-21"`, `id="d-note-2026-11-21"`)
}

func TestSweepPickersDatePickerReplaysColdClicks(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(DatePickerBehaviorName)
	if !ok {
		t.Fatal("headless-datepicker is not registered")
	}
	for _, sel := range []string{"[data-hui-date]", "[data-hui-datepicker-nav]"} {
		if !slices.ContainsFunc(e.Interactions, func(i uiregistry.Interaction) bool { return i.Event == "click" && i.Selector == sel }) {
			t.Errorf("click on %s not replayed", sel)
		}
	}
}

func TestSweepPickersRepeaterActionIsSameOrigin(t *testing.T) {
	mustPanic(t, "same-origin", func() {
		Repeater(RepeaterProps{Name: "r", Action: "//evil.example/x", Island: Island{Endpoint: "/i", Signal: "s"}}, nil)
	})
}

func TestSweepPickersNumbersLoadsOnNumberSignals(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(NumbersBehaviorName)
	if !ok || !slices.Equal(e.Markers, []string{`[data-cui-signal-mode="number"]`}) {
		t.Fatalf("headless-numbers markers = %+v", e)
	}
}

func TestSweepPickersRepeaterDefaultControlNames(t *testing.T) {
	got := Repeater(RepeaterProps{Name: "links", Items: []RepeaterItem{{}}}, nil)
	hasAll(t, got, `name="links_add"`, `name="links_remove"`, `name="links_add" type="submit" value="1"`)
}

const sortableDragLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-sortabledrag'])`

// sortableLayout gives the unstyled lists what the kit sheet gives
// them: an empty list keeps a row's height, so a pointer can land on
// it, and the grip alone takes touch-action none.
const sortableLayout = `<style>[data-hui-sortable]{min-height:44px;margin:0 0 16px;padding:0}[data-hui-sortable-grip]{display:inline-block;padding:8px;touch-action:none}[data-hui-sortable-item]{padding:4px 0}</style>`

// gripOf is the JS point at the centre of srcKey's grip.
func gripOf(srcKey string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q] [data-hui-sortable-grip]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`, srcKey)
}

// lowerHalfOf is the JS point in the lower half of destKey's row.
func lowerHalfOf(destKey string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.bottom-3};})()`, destKey)
}

// upperHalfOf is the JS point in the upper half of destKey's row.
func upperHalfOf(destKey string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+3};})()`, destKey)
}

// middleOfColumn is the JS point at the centre of the container's list.
func middleOfColumn(container string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sortable-container=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`, container)
}

type point struct{ X, Y float64 }

// pointerPress presses a real pointer ("mouse" or "touch") at from and
// moves it to to in steps, leaving it held.
func pointerPress(kind, from, to string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](sortableDragLoaded, chromedp.WithPollingTimeout(5*time.Second))); err != nil {
			return fmt.Errorf("headless-sortabledrag never loaded: %w", err)
		}
		var a, b point
		if err := chromedp.Do(ctx, chromedptest.EvalInto(from, &a)); err != nil {
			return err
		}
		if err := chromedp.Do(ctx, chromedptest.EvalInto(to, &b)); err != nil {
			return err
		}
		if err := pointerAt(ctx, kind, "down", a); err != nil {
			return err
		}
		const steps = 6
		for i := 1; i <= steps; i++ {
			p := point{a.X + (b.X-a.X)*float64(i)/steps, a.Y + (b.Y-a.Y)*float64(i)/steps}
			if err := pointerAt(ctx, kind, "move", p); err != nil {
				return err
			}
		}
		return nil
	})
}

// pointerRelease lifts the held pointer at the JS point at.
func pointerRelease(kind, at string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		var p point
		if err := chromedp.Do(ctx, chromedptest.EvalInto(at, &p)); err != nil {
			return err
		}
		return pointerAt(ctx, kind, "up", p)
	})
}

func pointerAt(ctx context.Context, kind, phase string, p point) error {
	if kind == "touch" {
		typ := map[string]input.DispatchTouchEventType{"down": input.DispatchTouchEventTypeTouchStart, "move": input.DispatchTouchEventTypeTouchMove, "up": input.DispatchTouchEventTypeTouchEnd}[phase]
		pts := []*input.TouchPoint{{X: p.X, Y: p.Y}}
		if phase == "up" {
			pts = []*input.TouchPoint{}
		}
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: typ, TouchPoints: pts}))
	}
	typ := map[string]input.DispatchMouseEventType{"down": input.DispatchMouseEventTypeMousePressed, "move": input.DispatchMouseEventTypeMouseMoved, "up": input.DispatchMouseEventTypeMouseReleased}[phase]
	ev := input.DispatchMouseEventParams{Type: typ, X: p.X, Y: p.Y, Button: input.MouseButtonLeft, Buttons: 1}
	if phase == "up" {
		ev.Buttons = 0
	}
	if phase != "move" {
		ev.ClickCount = 1
	}
	return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, ev))
}

// pointerDrag drags srcKey's grip to the JS point to and releases it there.
func pointerDrag(kind, srcKey, to string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(pointerPress(kind, gripOf(srcKey), to), pointerRelease(kind, to))
}

// waitForCommit gives a drop up to a second to reach the server.
func waitForCommit(ctx context.Context, commits commitLog) {
	for range 10 {
		if len(commits.get()) > 0 {
			break
		}
		chromedp.Do(ctx, chromedp.Sleep(100*time.Millisecond))
	}
}

// A mouse and a touch drag each leave the row in place while the
// pointer moves, mark the landing place on the row under it, and on
// release move the row once and commit the new order.
func TestE2E_SortablePointerDragMovesOnRelease(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mouse", "touch"} {
		t.Run(kind, func(t *testing.T) {
			sortablePointerDragMovesOnRelease(t, kind)
		})
	}
}

func sortablePointerDragMovesOnRelease(t *testing.T, kind string) {
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha", Preview: render.Tag("strong", map[string]string{"id": "title"}, render.Text("Alpha <draft>"))},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
	), false)
	ctx := behaviorPage(t, b)
	var mid, marks, dragging string
	var preview bool
	chromedptest.MustDo(t, ctx,
		pointerPress(kind, gripOf("a"), lowerHalfOf("b")),
		chromedptest.EvalInto(`(() => {
			const ghost = document.querySelector('.is-drag-preview');
			return !!ghost && ghost.inert && ghost.getAttribute('aria-hidden') === 'true' &&
				ghost.querySelector('strong')?.textContent === 'Alpha <draft>' &&
				!ghost.matches('[data-hui-sortable-item]') && !ghost.querySelector('[id], [data-hui-sort-key]');
		})()`, &preview),
		chromedptest.EvalInto(sortOrder, &mid),
		chromedptest.EvalInto(`Array.from(document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target')).map(function(e){return (e.getAttribute('data-hui-sort-key')||'list')+':'+e.className;}).join(' ')`, &marks),
		chromedptest.EvalInto(`document.querySelector('[data-hui-sort-key="a"]').className`, &dragging),
	)
	if mid != "a,b,c" {
		t.Fatalf("the row moved while the pointer did: %q, want a,b,c until release", mid)
	}
	if !preview {
		t.Fatal("drag should show an inert preview without duplicating a sortable row")
	}
	if marks != "b:is-drop-after" {
		t.Fatalf("the landing mark reads %q, want b:is-drop-after", marks)
	}
	if dragging != "is-dragging" {
		t.Fatalf("the dragged row's class reads %q, want is-dragging", dragging)
	}
	var after, left string
	chromedptest.MustDo(t, ctx,
		pointerRelease(kind, lowerHalfOf("b")),
		chromedptest.EvalInto(sortOrder, &after),
		chromedptest.EvalInto(`document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target,.is-dragging,.is-drag-preview').length + ''`, &left),
	)
	if after != "b,a,c" {
		t.Fatalf("the release left the order %q, want b,a,c", after)
	}
	if left != "0" {
		t.Fatalf("%s drag classes survived the release", left)
	}
	if !waitLive(ctx, "Order saved.") {
		t.Fatal("the drop never announced the save")
	}
	if len(commits.get()) != 1 || (commits.get())[0] != "b,a,c" {
		t.Fatalf("the drop committed %q, want exactly [b,a,c]", commits.get())
	}
}

func TestE2E_SortablePreviewResizesAtEdge(t *testing.T) {
	t.Parallel()
	server, _ := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha", Preview: render.Tag("strong", nil, render.Text("A"))},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, server)
	const edge = `({x: innerWidth - 10, y: innerHeight / 2})`
	chromedptest.MustDo(t, ctx,
		pointerPress("mouse", gripOf("a"), edge),
		waitFor(`document.querySelector('.is-drag-preview').getBoundingClientRect().right >= innerWidth - 9`),
	)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.is-drag-preview strong').textContent = 'Expanded ticket details'`),
		waitFor(`Math.abs(document.querySelector('.is-drag-preview').getBoundingClientRect().right - innerWidth + 8) < 1`),
		pointerRelease("mouse", edge),
	)
}

func TestE2E_SortableReducedMotion(t *testing.T) {
	t.Parallel()
	server, _ := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha", Content: render.Text("Expanded details")},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, server)
	var preview, order string
	var animated bool
	chromedptest.MustDo(t, ctx,
		emulateReducedMotion(),
		pointerPress("mouse", gripOf("a"), lowerHalfOf("b")),
		chromedptest.EvalInto(`document.querySelector('.is-drag-preview').textContent`, &preview),
		pointerRelease("mouse", lowerHalfOf("b")),
		chromedptest.EvalInto(`document.getAnimations().some(motion => motion.id === 'headless-sortabledrag')`, &animated),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if preview != "Alpha" || animated || order != "b,a" {
		t.Fatalf("reduced motion: preview = %q, animated = %t, order = %q", preview, animated, order)
	}
}

const sortableScrollBottom = `(() => {
	const box = document.getElementById('drag-scroll');
	return {x: 100, y: (box ? box.getBoundingClientRect().bottom : innerHeight) - 4};
})()`

const sortableScrollTop = `({x: 100, y: document.getElementById('drag-scroll').getBoundingClientRect().top + 4})`

func sortableScrollPage(t *testing.T, container bool) (context.Context, commitLog, []string) {
	t.Helper()
	const layout = `<style>
		body{margin:0}
		body:has(#drag-scroll){min-height:150vh}
		#drag-scroll{height:240px;overflow-y:auto;margin-top:64px}
		[data-hui-sortable]{margin:0}
		[data-hui-sortable-item]{height:40px;padding:0}
	</style>`
	var items []SortableItem
	var keys []string
	for n := range 28 {
		key := fmt.Sprintf("r%d", n)
		items = append(items, SortableItem{Key: key, Label: fmt.Sprintf("Row %d", n+1)})
		keys = append(keys, key)
	}
	body := sortablePage(items...)
	if container {
		body = `<div id="drag-scroll">` + body + `</div>`
	}
	b, commits := sortableServer(t, sortableLayout+layout+body, false)
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(800, 500))
	return ctx, commits, keys
}

type sortableEdgeDragCase struct {
	name, edge        string
	container, upward bool
}

func TestE2E_SortablePointerDragScrollsAtEdge(t *testing.T) {
	t.Parallel()
	for _, c := range []sortableEdgeDragCase{
		{"viewport bottom", sortableScrollBottom, false, false},
		{"container bottom", sortableScrollBottom, true, false},
		{"container top", sortableScrollTop, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkSortableEdgeDrop(t, c)
		})
	}
}

func checkSortableEdgeDrop(t *testing.T, c sortableEdgeDragCase) {
	t.Helper()
	ctx, commits, keys := sortableScrollPage(t, c.container)
	first, last := keys[0], keys[len(keys)-1]
	from, to, marker := first, last, "is-drop-after"
	want := append(keys[1:], first)
	if c.upward {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{
			const box = document.getElementById('drag-scroll');
			box.scrollTop = box.scrollHeight;
		}`))
		from, to, marker = last, first, "is-drop-before"
		want = append([]string{last}, keys[:len(keys)-1]...)
	}
	chromedptest.MustDo(t, ctx, pointerPress("mouse", gripOf(from), c.edge))
	condition := fmt.Sprintf(`!!document.querySelector('[data-hui-sort-key=%q].%s')`, to, marker)
	chromedptest.MustDof(t, ctx, "the landing marker must follow the scroll under a held pointer",
		chromedp.Poll[chromedp.Void](condition, chromedp.WithPollingTimeout(4*time.Second)))
	if c.container && evalString(t, ctx, `String(window.scrollY)`) != "0" {
		t.Fatal("edge scrolling moved the viewport instead of just the container")
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("scrolling committed %q with the pointer still held", got)
	}
	chromedptest.MustDo(t, ctx, pointerRelease("mouse", c.edge))
	if !waitLive(ctx, "Order saved.") {
		t.Fatal("the drop never announced the save")
	}
	order := strings.Join(want, ",")
	if shown, saved := evalString(t, ctx, sortOrder), commits.get(); shown != order || len(saved) != 1 || saved[0] != order {
		t.Fatalf("after drop, shown order is %q and saved orders are %q, want %q shown and saved once", shown, saved, order)
	}
}

func TestE2E_SortablePointerDragStopsEdgeScroll(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  chromedp.Action[chromedp.Void]
	}{
		{"release", pointerRelease("mouse", sortableScrollBottom)},
		{"escape", sortKey("Escape")},
		{"lost capture", chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sortable-grip]').releasePointerCapture(1)`)},
		{"re-render", chromedp.Evaluate[chromedp.Void](`{
			const list = document.querySelector('[data-hui-sortable]');
			list.replaceChildren(...Array.from(list.children, row => {
				const fresh = row.cloneNode(true);
				fresh.className = '';
				return fresh;
			}));
		}`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, commits, _ := sortableScrollPage(t, true)
			const box = `document.getElementById('drag-scroll')`
			const offset = `String(` + box + `.scrollTop)`
			chromedptest.MustDo(t, ctx, pointerPress("mouse", gripOf("r0"), sortableScrollBottom),
				chromedp.Poll[chromedp.Void](box+`.scrollTop > 40`, chromedp.WithPollingTimeout(4*time.Second)), c.end,
				chromedp.Poll[chromedp.Void](`!document.querySelector('.is-dragging')`, chromedp.WithPollingTimeout(time.Second)))
			before := evalString(t, ctx, offset)
			if limit := evalString(t, ctx, `String(`+box+`.scrollHeight - `+box+`.clientHeight)`); before == limit {
				t.Fatal("the scroller ran out of room before the end of the drag")
			}
			chromedptest.MustDo(t, ctx, chromedp.Sleep(150*time.Millisecond))
			if after := evalString(t, ctx, offset); after != before {
				t.Fatalf("the scroller moved from %s to %s after %s", before, after, c.name)
			}
			if got := commits.get(); c.name != "release" && len(got) != 0 {
				t.Fatalf("%s committed %q", c.name, got)
			}
		})
	}
}

// The upper half of a row lands the dragged row before it.
func TestE2E_SortablePointerDragUpperHalfLandsBefore(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
	), false)
	ctx := behaviorPage(t, b)
	if err := chromedp.Do(ctx, pointerDrag("mouse", "c", upperHalfOf("b"))); err != nil {
		t.Fatal(err)
	}
	if got := evalString(t, ctx, sortOrder); got != "a,c,b" {
		t.Fatalf("a drop on b's upper half left %q, want a,c,b", got)
	}
	waitForCommit(ctx, commits)
	if len(commits.get()) != 1 || (commits.get())[0] != "a,c,b" {
		t.Fatalf("the drop committed %q, want exactly [a,c,b]", commits.get())
	}
}

// A drag that ends without a landing place moves nothing and commits
// nothing: a release off every list, Escape while held, and a pointer
// whose capture is lost (the browser's pointercancel).
func TestE2E_SortablePointerDragCancels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  chromedp.Action[chromedp.Void]
	}{
		{"released off the list", pointerRelease("mouse", `({x: 5, y: window.innerHeight - 5})`)},
		{"escape", chromedp.Steps(
			chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))`),
			pointerRelease("mouse", lowerHalfOf("b")),
		)},
		{"capture lost", chromedp.Steps(
			chromedp.Evaluate[chromedp.Void](`(function(){var g=document.querySelector('[data-hui-sort-key="a"] [data-hui-sortable-grip]');g.dispatchEvent(new PointerEvent('lostpointercapture',{bubbles:true}));})()`),
			pointerRelease("mouse", lowerHalfOf("b")),
		)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, commits := sortableServer(t, sortableLayout+sortablePage(
				SortableItem{Key: "a", Label: "Alpha"},
				SortableItem{Key: "b", Label: "Beta"},
			), false)
			ctx := behaviorPage(t, b)
			var order, left string
			if err := chromedp.Do(ctx,
				pointerPress("mouse", gripOf("a"), lowerHalfOf("b")),
				c.end,
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(sortOrder, &order),
				chromedptest.EvalInto(`document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target,.is-dragging,.is-drag-preview').length + ''`, &left),
			); err != nil {
				t.Fatal(err)
			}
			if order != "a,b" {
				t.Fatalf("a cancelled drag left the order %q, want a,b", order)
			}
			if left != "0" {
				t.Fatalf("%s drag classes survived the cancel", left)
			}
			if len(commits.get()) != 0 {
				t.Fatalf("a cancelled drag POSTed %q", commits.get())
			}
		})
	}
}

// A touch that starts on the row outside the grip is not a drag: the
// page keeps the gesture (it scrolls), and nothing moves or commits.
func TestE2E_SortableTouchOutsideTheGripIsNoDrag(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, b)
	// The finger runs straight down: a sideways swipe is the browser's
	// history gesture, which would leave the page.
	label := `(function(){var r=document.querySelector('[data-hui-sort-key="a"] span:not([data-hui-sortable-grip])').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`
	below := `(function(){var l=document.querySelector('[data-hui-sort-key="a"] span:not([data-hui-sortable-grip])').getBoundingClientRect(),r=document.querySelector('[data-hui-sort-key="b"]').getBoundingClientRect();return {x:l.left+l.width/2,y:r.bottom-3};})()`
	var order, dragging string
	if err := chromedp.Do(ctx,
		pointerPress("touch", label, below),
		chromedptest.EvalInto(`document.querySelectorAll('.is-dragging').length + ''`, &dragging),
		pointerRelease("touch", below),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(sortOrder, &order),
	); err != nil {
		t.Fatal(err)
	}
	if dragging != "0" {
		t.Fatal("a touch on the row's label started a drag")
	}
	if order != "a,b" || len(commits.get()) != 0 {
		t.Fatalf("a touch outside the grip moved the list to %q and POSTed %q", order, commits.get())
	}
}

// A row held over itself marks no landing place, and released there
// moves and commits nothing.
func TestE2E_SortablePointerDropOnItselfIsNoMove(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, b)
	var marks string
	if err := chromedp.Do(ctx,
		pointerPress("mouse", gripOf("a"), lowerHalfOf("a")),
		chromedptest.EvalInto(`document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target').length + ''`, &marks),
		pointerRelease("mouse", lowerHalfOf("a")),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if marks != "0" {
		t.Fatalf("a row held over itself drew %s landing marks", marks)
	}
	if got := evalString(t, ctx, sortOrder); got != "a,b" || len(commits.get()) != 0 {
		t.Fatalf("a drop on the row itself left %q and POSTed %q", got, commits.get())
	}
}

// sortableGapLayout spaces the rows 10px apart, so a pointer can rest
// in the gap between two rows rather than on either.
const sortableGapLayout = sortableLayout + `<style>[data-hui-sortable-item]{margin:0 0 10px}</style>`

// gapBelow is the JS point in the 10px gap under key's row.
func gapBelow(key string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.bottom+5};})()`, key)
}

// gapDropCase is a release point in a gap, the order it should leave,
// and whether the drop commits.
type gapDropCase struct {
	name, to, want string
	commit         bool
}

// The gap between rows lands by position: the gap right under the
// dragged row is its own place (no move), and the gap under another row
// lands before the next one.
func TestE2E_SortablePointerDragInAGapLandsByPosition(t *testing.T) {
	t.Parallel()
	for _, c := range []gapDropCase{
		{"the gap under the dragged row", gapBelow("a"), "a,b,c,d", false},
		{"the gap between b and c", gapBelow("b"), "b,a,c,d", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sortableDropInAGap(t, c)
		})
	}
}

func sortableDropInAGap(t *testing.T, c gapDropCase) {
	b, commits := sortableServer(t, sortableGapLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
		SortableItem{Key: "d", Label: "Delta"},
	), false)
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, pointerDrag("mouse", "a", c.to), chromedp.Sleep(300*time.Millisecond))
	if got := evalString(t, ctx, sortOrder); got != c.want {
		t.Fatalf("a release in %s left %q, want %q", c.name, got, c.want)
	}
	if c.commit {
		waitForCommit(ctx, commits)
	}
	if c.commit && (len(commits.get()) != 1 || (commits.get())[0] != c.want) {
		t.Fatalf("the drop committed %q, want exactly [%s]", commits.get(), c.want)
	}
	if !c.commit && len(commits.get()) != 0 {
		t.Fatalf("a release in %s POSTed %q", c.name, commits.get())
	}
}

// A board the page re-renders mid-drag (a poll, an island swap, a
// conflict refresh) ends the drag: the release moves nothing, commits
// nothing and leaves no second copy of the dragged row, in a single
// list or across a linked board.
func TestE2E_SortablePointerDragEndsWhenTheListIsReRendered(t *testing.T) {
	t.Parallel()
	board := string(SortableList(SortableListProps{
		Label: "To do", Group: "board", Container: "todo", RPCPath: "/commit",
		Items: []SortableItem{{Key: "a", Label: "Alpha"}, {Key: "b", Label: "Beta"}},
	}, nil)) + string(SortableList(SortableListProps{
		Label: "Doing", Group: "board", Container: "doing", RPCPath: "/commit",
		Items: []SortableItem{{Key: "c", Label: "Gamma"}},
	}, nil))
	for _, c := range []struct{ name, body, to, want string }{
		{"one list", sortablePage(SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"},
			SortableItem{Key: "c", Label: "Gamma"}), lowerHalfOf("b"), "a,b,c"},
		{"a linked board", board, lowerHalfOf("c"), "a,b,c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, commits := sortableServer(t, sortableLayout+`<div id="board">`+c.body+`</div>`, false)
			ctx := behaviorPage(t, b)
			var keys string
			chromedptest.MustDo(t, ctx,
				pointerPress("mouse", gripOf("a"), c.to),
				// The server's fresh rows: the same markup without the drag's classes.
				chromedp.Evaluate[chromedp.Void](`(function(){var l=document.getElementById('board');l.innerHTML=l.innerHTML;
					var c=['is-dragging','is-drop-before','is-drop-after','is-drop-target'];l.querySelectorAll('.'+c.join(',.')).forEach(function(e){e.classList.remove.apply(e.classList,c);});})()`),
				pointerRelease("mouse", c.to),
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(`Array.from(document.querySelectorAll('[data-hui-sort-key]')).map(function(r){return r.getAttribute('data-hui-sort-key')}).join(',')`, &keys),
			)
			if keys != c.want {
				t.Fatalf("a drag over a re-rendered list left the rows %q, want %s", keys, c.want)
			}
			if len(commits.get()) != 0 {
				t.Fatalf("a drag over a re-rendered list POSTed %q", commits.get())
			}
			// The drag is over: a fresh one on the new rows works.
			var left string
			chromedptest.MustDo(t, ctx,
				chromedptest.EvalInto(`document.querySelectorAll('.is-dragging,.is-drop-before,.is-drop-after,.is-drop-target').length + ''`, &left),
				pointerDrag("mouse", "b", lowerHalfOf("c")),
				chromedp.Sleep(300*time.Millisecond),
			)
			if left != "0" {
				t.Fatalf("%s drag classes survived the re-render", left)
			}
			waitForCommit(ctx, commits)
			if len(commits.get()) != 1 {
				t.Fatalf("a drag after the re-render committed %q; the first drag never ended", commits.get())
			}
		})
	}
}

// Space on a focused row while a pointer drag is held starts no
// keyboard grab: one would outlive the drop, and its Escape would put
// the list back to the order from before the committed move.
func TestE2E_SortableKeyboardGrabWaitsOutAPointerDrag(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
	), false)
	ctx := behaviorPage(t, b)
	key := func(k string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`(function(){var r=document.querySelector('[data-hui-sort-key="a"]');r.focus();
			r.dispatchEvent(new KeyboardEvent('keydown',{key:'` + k + `',bubbles:true,cancelable:true}));})()`)
	}
	if err := chromedp.Do(ctx,
		pointerPress("mouse", gripOf("b"), lowerHalfOf("c")),
		key(" "),
		pointerRelease("mouse", lowerHalfOf("c")),
		chromedp.Sleep(300*time.Millisecond),
		key("Escape"),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	waitForCommit(ctx, commits)
	got := commits.get()
	if order := evalString(t, ctx, sortOrder); len(got) != 1 || got[0] != "a,c,b" || order != "a,c,b" {
		t.Fatalf("after the drop and an Escape the list reads %q and the server holds %q, want both a,c,b", order, got)
	}
}

// A list nested in another list's row takes a drop on its own padding:
// the row closest() finds there is the outer one, which is not a row of
// the list under the pointer.
func TestE2E_SortableDropOnANestedListStaysInIt(t *testing.T) {
	t.Parallel()
	inner := string(SortableList(SortableListProps{
		Label: "Inner", RPCPath: "/commit",
		Items: []SortableItem{{Key: "i1", Label: "One"}, {Key: "i2", Label: "Two"}},
	}, nil))
	inner = `<div class="inner">` + inner + `</div>`
	outer := string(SortableList(SortableListProps{
		Label: "Outer", RPCPath: "/outer",
		Items: []SortableItem{{Key: "x", Label: "Holder"}, {Key: "y", Label: "Other"}},
	}, nil))
	outer = strings.Replace(outer, ">Holder<", ">Holder"+inner+"<", 1)
	style := `<style>.inner [data-hui-sortable]{padding-block-end:40px}</style>`
	b, commits := sortableServer(t, sortableLayout+style+outer, false)
	ctx := behaviorPage(t, b)
	padding := `(function(){var r=document.querySelector('.inner [data-hui-sortable]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.bottom-10};})()`
	if err := chromedp.Do(ctx, pointerDrag("mouse", "i1", padding), chromedp.Sleep(300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	inOrder := evalString(t, ctx, `Array.from(document.querySelectorAll('.inner [data-hui-sort-key]')).map(function(r){return r.getAttribute('data-hui-sort-key')}).join(',')`)
	outOrder := evalString(t, ctx, `Array.from(document.querySelectorAll('[data-hui-sortable]')[0].children).filter(function(r){return r.hasAttribute('data-hui-sort-key')}).map(function(r){return r.getAttribute('data-hui-sort-key')}).join(',')`)
	if inOrder != "i2,i1" || outOrder != "x,y" {
		t.Fatalf("a drop on the nested list's padding left inner %q and outer %q, want i2,i1 and x,y", inOrder, outOrder)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "i2,i1" {
		t.Fatalf("the nested drop committed %q, want exactly [i2,i1]", got)
	}
}

func TestSortableSkipsListsInsideMovingRow(t *testing.T) {
	t.Parallel()
	child := SortableList(SortableListProps{
		ID: "child", Group: "board", Label: "Child", RPCPath: "/commit",
		Items: []SortableItem{{Key: "inside", Label: "Inside"}},
	}, nil)
	parent := SortableList(SortableListProps{
		ID: "parent", Group: "board", Label: "Parent", RPCPath: "/commit",
		Items: []SortableItem{{Key: "moving", Label: "Moving", Content: child}},
	}, nil)
	peer := SortableList(SortableListProps{ID: "peer", Group: "board", Label: "Peer", RPCPath: "/commit"}, nil)
	for _, input := range []string{"pointer", "keyboard"} {
		t.Run(input, func(t *testing.T) {
			sortableSkipsListsInsideMovingRow(t, parent, peer, input)
		})
	}
}

func sortableSkipsListsInsideMovingRow(t *testing.T, parent, peer render.HTML, input string) {
	server, commits := sortableServer(t, sortableLayout+string(parent)+string(peer), false)
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("sortable module never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.sortError = ''; addEventListener('error', event => { window.sortError = event.error.name; });`))
	want := "parent"
	if input == "pointer" {
		var marked bool
		chromedptest.MustDo(t, ctx,
			pointerPress("mouse", gripOf("moving"), lowerHalfOf("inside")),
			chromedptest.EvalInto(`!!document.querySelector('#child .is-drop-before, #child .is-drop-after, #child.is-drop-target')`, &marked),
			pointerRelease("mouse", lowerHalfOf("inside")),
		)
		if marked {
			t.Error("pointer marked a descendant list as a valid drop")
		}
	} else {
		want = "peer"
		chromedptest.MustDo(t, ctx, kbCrossMove("moving"))
	}
	if got := evalString(t, ctx, `window.sortError`); got != "" {
		t.Errorf("move raised %s", got)
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-sort-key="moving"]').parentElement.id`); got != want {
		t.Fatalf("row ended in %q, want %q", got, want)
	}
	if want == "peer" {
		if !waitLive(ctx, "Order saved.") || strings.Join(commits.get(), ",") != "moving" {
			t.Fatalf("keyboard move did not save to the eligible list, commits %v", commits.get())
		}
	}
}

// interactiveCard is a row body holding a link and a button, the shape
// that a listbox row cannot hold.
func interactiveCard(key, label string) SortableItem {
	return SortableItem{Key: key, Label: label, Content: render.HTML(fmt.Sprintf(
		`<div><a href="#%[1]s" id="link-%[1]s">%[2]s</a> <button type="button" id="btn-%[1]s">Assign</button></div>`, key, label))}
}

func interactivePage(items ...SortableItem) string {
	return string(SortableList(SortableListProps{
		Label: "Priorities", RPCPath: "/commit", Items: items, InteractiveItems: true,
	}, nil))
}

const activeID = `document.activeElement && (document.activeElement.id || document.activeElement.getAttribute('aria-label') || document.activeElement.tagName)`

// The grip button takes Space, the arrows and Space again with real key
// presses: the row moves, each step announces, the drop commits, and
// focus stays on the moved row's grip.
func TestE2E_SortableInteractiveGripReordersByKeyboard(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"), interactiveCard("c", "Gamma"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var grabbed, order, focused string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.Sleep(120*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('hui-sortable-live').textContent`, &grabbed),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(" "),
		chromedptest.EvalInto(sortOrder, &order),
		chromedptest.EvalInto(activeID, &focused),
	)
	if want := "Grabbed Drag Alpha. Arrow keys to move, Space to drop."; grabbed != want {
		t.Fatalf("the grab announced %q, want %q", grabbed, want)
	}
	if order != "b,c,a" {
		t.Fatalf("after the keyboard reorder the order is %q, want b,c,a", order)
	}
	if focused != "Drag Alpha" {
		t.Fatalf("focus left the moved row's grip: active is %q", focused)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "b,c,a" {
		t.Fatalf("the drop committed %q, want exactly [b,c,a]", got)
	}
	if !waitLive(ctx, "Order saved.") {
		t.Fatal("the drop never announced the save")
	}
}

// Tab walks grip, link, button, next grip: the row is no tab stop and
// its children keep theirs. Space and the arrows on a child button are
// the button's own: the button is pressed, nothing is grabbed, nothing
// moves and nothing commits.
func TestE2E_SortableInteractiveChildrenKeepTheirKeys(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var stops []string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__pressed = 0; document.getElementById('btn-a').addEventListener('click', function () { window.__pressed++; })`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
	)
	for range 4 {
		var id string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(activeID, &id), chromedp.KeyEvent(kb.Tab))
		stops = append(stops, id)
	}
	if got := fmt.Sprint(stops); got != "[Drag Alpha link-a btn-a Drag Beta]" {
		t.Fatalf("the tab order is %s, want [Drag Alpha link-a btn-a Drag Beta]", got)
	}
	var pressed, grabbed int
	var order string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('btn-a').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(" "),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__pressed`, &pressed),
		chromedptest.EvalInto(`document.querySelectorAll('.is-grabbed').length`, &grabbed),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if pressed != 2 {
		t.Fatalf("Space on the card's button pressed it %d times, want 2", pressed)
	}
	if grabbed != 0 || order != "a,b" {
		t.Fatalf("keys on the card's button moved the row: grabbed %d, order %q", grabbed, order)
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("keys on the card's button committed %q", got)
	}
}

// Escape on a grabbed grip puts the row back and keeps focus on the grip.
func TestE2E_SortableInteractiveEscapeKeepsTheGripFocused(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var order, focused string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.Escape),
		chromedptest.EvalInto(sortOrder, &order),
		chromedptest.EvalInto(activeID, &focused),
	)
	if order != "a,b" || focused != "Drag Alpha" {
		t.Fatalf("Escape left order %q with focus on %q, want a,b on Drag Alpha", order, focused)
	}
	if !waitLive(ctx, "Cancelled.") {
		t.Fatal("Escape never announced the cancel")
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("a cancelled grab committed %q", got)
	}
}

// A pointer drag starts on the grip button and commits like a keyboard
// drop; a press on the card's own button starts no drag.
func TestE2E_SortableInteractivePointerDragFromGrip(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"), interactiveCard("c", "Gamma"),
	), false)
	ctx := behaviorPage(t, b)
	const btnOfA = `(function(){var r=document.getElementById('btn-a').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`
	var still string
	chromedptest.MustDo(t, ctx,
		pointerPress("mouse", btnOfA, lowerHalfOf("b")),
		pointerRelease("mouse", lowerHalfOf("b")),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(sortOrder, &still),
	)
	if still != "a,b,c" || len(commits.get()) != 0 {
		t.Fatalf("a press on the card's button dragged the row: order %q, commits %q", still, commits.get())
	}
	var after string
	chromedptest.MustDo(t, ctx,
		pointerDrag("mouse", "a", lowerHalfOf("b")),
		chromedptest.EvalInto(sortOrder, &after),
	)
	if after != "b,a,c" {
		t.Fatalf("the grip drag left the order %q, want b,a,c", after)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "b,a,c" {
		t.Fatalf("the grip drag committed %q, want exactly [b,a,c]", got)
	}
}

// A versioned 409 still runs the conflict path in an interactive list:
// the conflict endpoint's rows, rendered as interactive rows, replace
// the destination's, and their grip buttons move rows again.
func TestE2E_SortableInteractive409RefreshesTheRows(t *testing.T) {
	t.Parallel()
	column := func(label, container, key string) string {
		return string(SortableList(SortableListProps{
			Label: label, Group: "g1", Container: container, InteractiveItems: true,
			RPCPath: "/rpc", Version: "v1", ConflictRPC: "/conflict",
			Items: []SortableItem{interactiveCard(key, label+" card")},
		}, nil))
	}
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.WriteHeader(http.StatusConflict)
		})
		mux.HandleFunc("/conflict", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, string(SortableItems(SortableListProps{
				Label: "Column B", InteractiveItems: true,
				Items: []SortableItem{interactiveCard("k2", "Column B card")},
			}, nil)))
		})
	}
	b := startBehaviorServer(t, column("Column A", "a", "k1")+column("Column B", "b", "k2"), extra)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="k1"] > button[data-hui-sortable-grip]').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.KeyEvent(kb.ArrowRight),
		chromedp.KeyEvent(" "),
	)
	if !waitLive(ctx, "List refreshed") {
		var live string
		readLive(ctx, &live)
		t.Fatalf("the 409 never fired the conflict path (live region says %q)", live)
	}
	if !pollTrue(ctx, `(function(){
		var b = document.querySelectorAll('[data-hui-sortable-container="b"] > [data-hui-sortable-item]');
		var a = document.querySelectorAll('[data-hui-sortable-container="a"] > [data-hui-sortable-item]');
		return b.length === 1 && b[0].getAttribute('data-hui-sort-key') === 'k2' &&
			!!b[0].querySelector(':scope > button[data-hui-sortable-grip]') && !b[0].hasAttribute('tabindex') &&
			a.length === 1 && a[0].getAttribute('data-hui-sort-key') === 'k1';
	})()`) {
		t.Fatal("the conflict refresh should leave column B holding the server's interactive k2 row and k1 back in column A")
	}
}

const gripPressed = `document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').getAttribute('aria-pressed')`

// The grip is a button, so Enter grabs and drops like Space, and the
// grip says with aria-pressed whether it holds its row: true from the
// grab, false again after the drop and after Escape.
func TestE2E_SortableInteractiveGripTakesEnterAndSaysPressed(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"), interactiveCard("c", "Gamma"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var rest, held, dropped, cancelled, order string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(gripPressed, &rest),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
		chromedptest.PressEnter(),
		chromedptest.EvalInto(gripPressed, &held),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedptest.PressEnter(),
		chromedptest.EvalInto(gripPressed, &dropped),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if rest != "false" || held != "true" || dropped != "false" {
		t.Fatalf("aria-pressed went %q, %q, %q over rest, grab, drop; want false, true, false", rest, held, dropped)
	}
	if order != "b,a,c" {
		t.Fatalf("Enter, ArrowDown, Enter left the order %q, want b,a,c", order)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "b,a,c" {
		t.Fatalf("the Enter drop committed %q, want exactly [b,a,c]", got)
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.PressEnter(),
		chromedp.KeyEvent(kb.Escape),
		chromedptest.EvalInto(gripPressed, &cancelled),
	)
	if cancelled != "false" {
		t.Fatalf("after Escape the grip says aria-pressed %q, want false", cancelled)
	}
}

// Enter is the grip button's key, not the listbox row's: on a default
// list's option it grabs nothing, and the row carries no aria-pressed.
func TestE2E_SortableListboxRowIgnoresEnter(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortablePage(
		SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var grabbed bool
	var order string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"]').focus()`),
		chromedptest.PressEnter(),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedptest.EvalInto(`!!document.querySelector('.is-grabbed, [aria-pressed]')`, &grabbed),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if grabbed || order != "a,b" {
		t.Fatalf("Enter on a listbox row grabbed=%v and left order %q, want nothing grabbed and a,b", grabbed, order)
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("Enter on a listbox row committed %q", got)
	}
}
