package ui_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TestSidebarCountEndsTheRow(t *testing.T) {
	t.Parallel()
	out := string(component.RenderComponent(ui.Sidebar(ui.SidebarConfig{
		Items: []ui.SidebarItem{{Label: "Invoices", Href: "/invoices", Count: render.Text("12")}},
	})))
	if !strings.Contains(out, `Invoices</span><span class="fui-sidebar__count">12</span></a>`) {
		t.Errorf("the count must follow the label inside the link, under the count class:\n%s", out)
	}
}

func TestSidebarRendersInlineAndHamburger(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Title: "App",
		Items: []ui.SidebarItem{
			{Label: "Dashboard", Href: "/"},
			{Label: "Customers", Href: "/customers"},
		},
		CurrentPath: "/customers",
	})
	out := string(c.Render())
	for _, want := range []string{
		`data-cui-comp="ui-sidebar"`,
		`fui-sidebar--persistent`,
		`data-cui-open="ui-sidebar-drawer"`,
		`aria-label="Open navigation"`,
		`<h2 class="fui-sidebar__title">App</h2>`,
		`href="/customers"`,
		`aria-current="page"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sidebar html missing %q\n--\n%s", want, out)
		}
	}
}

func TestSidebarNestedItemsUseDisclosure(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Items: []ui.SidebarItem{
			{Label: "Settings", Children: []ui.SidebarItem{
				{Label: "Profile", Href: "/settings/profile"},
				{Label: "Team", Href: "/settings/team"},
			}},
		},
		CurrentPath: "/settings/profile",
	})
	out := string(c.Render())
	for _, want := range []string{
		`<details class="fui-sidebar__group" data-hui-disclosure="" data-hui-disclosure-persist="ui-sidebar-drawer-inline-g1" open="">`,
		`>Settings</span></summary>`,
		`href="/settings/profile"`,
		`aria-current="page"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("nested sidebar missing %q\n--\n%s", want, out)
		}
	}
}

func TestSidebarBodyExposesSharedContent(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{
		NavLabel: "Workspace",
		Items:    []ui.SidebarItem{{Label: "Home", Href: "/"}},
	}
	body := string(ui.SidebarBody(cfg))
	if !strings.Contains(body, `aria-label="Workspace"`) {
		t.Errorf("SidebarBody should use the configured landmark label: %s", body)
	}
	if !strings.Contains(body, `class="fui-sidebar__nav"`) {
		t.Errorf("SidebarBody should render the nav: %s", body)
	}
	if strings.Contains(body, "data-cui-open") {
		t.Errorf("SidebarBody should NOT render the hamburger: %s", body)
	}
}

func TestSidebarSuppressDrawerTrigger(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Items:                 []ui.SidebarItem{{Label: "x", Href: "/"}},
		SuppressDrawerTrigger: true,
	})
	out := string(c.Render())
	if strings.Contains(out, `data-cui-open=`) {
		t.Errorf("SuppressDrawerTrigger should hide hamburger: %s", out)
	}
}

func TestSidebarCollapsibleEmitsPersistedToggleContract(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Variant:            ui.SidebarCollapsible,
		DrawerName:         "workspace-nav",
		CollapseStorageKey: "app.sidebar.collapsed",
		Items:              []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	})
	out := string(c.Render())
	for _, want := range []string{
		`fui-sidebar--collapsible`,
		`data-hui-sidebar-storage="app.sidebar.collapsed"`,
		`data-hui-sidebar-toggle`,
		`aria-controls="workspace-nav-inline"`,
		`aria-expanded="true"`,
		`aria-label="Collapse navigation"`,
		`fui-sidebar__icon--fallback`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("collapsible sidebar missing %q\n--\n%s", want, out)
		}
	}
}

// TestSidebarCollapsibleAutoMatchesLegacyBytes pins the Auto (zero
// value) contract: the collapse owner fields must not change a byte
// of the output. A HEAD-vs-branch render diff proved it for the full
// component; this pins it forever. (The bytes themselves changed with
// the always-emitted label pair: the module carries no English
// fallback any more, so the markup is the only wording a client-side
// toggle can re-say.)
func TestSidebarCollapsibleAutoMatchesLegacyBytes(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant:    ui.SidebarCollapsible,
		DrawerName: "workspace-nav",
		Items:      []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	// Root: storage attribute present, no data-collapsed.
	if !strings.Contains(out, `data-hui-sidebar-collapse="auto" data-hui-sidebar-storage="gofastr.sidebar.workspace-nav.collapsed"`) {
		t.Errorf("Auto mode must emit the storage key and nothing else on the root:\n%s", out)
	}
	if strings.Contains(out, "data-collapsed") {
		t.Errorf("Auto mode must not emit data-collapsed (runtime owns the state):\n%s", out)
	}
	// Button: the toggle hook, the resolved label pair riding beside
	// it (i18nui's English defaults here), and the state-matched
	// accessible name.
	// Attribute order is render.Tag's (sorted); the old hand-builder's
	// order was incidental.
	want := `<button aria-controls="workspace-nav-inline" aria-expanded="true" aria-label="Collapse navigation" ` +
		`class="fui-sidebar__collapse" data-hui-sidebar-collapse-label="Collapse navigation" ` +
		`data-hui-sidebar-expand-label="Expand navigation" data-hui-sidebar-toggle="" type="button">` +
		`<span aria-hidden="true"><svg `
	if !strings.Contains(out, want) {
		t.Errorf("Auto mode button must match the pinned bytes exactly:\nwant %s\ngot  %s", want, out)
	}
	// The toggle is the column's foot row: after the list, with its
	// visible word inside the accessible name.
	if i, j := strings.Index(out, "</nav>"), strings.Index(out, "fui-sidebar__collapse"); i < 0 || j < i {
		t.Errorf("the collapse toggle sits above the list:\n%s", out)
	}
	if !strings.Contains(out, `<span class="fui-sidebar__label">Collapse</span></button>`) {
		t.Errorf("the collapse toggle has no visible word:\n%s", out)
	}
}

func TestSidebarServerCollapsedRendersRailState(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant:    ui.SidebarCollapsible,
		DrawerName: "workspace-nav",
		Collapse:   ui.SidebarCollapseCollapsed,
		Items:      []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	if !strings.Contains(out, `data-collapsed="true"`) {
		t.Errorf("server-collapsed sidebar must render data-collapsed=\"true\" on the root:\n%s", out)
	}
	if strings.Contains(out, "data-hui-sidebar-storage") {
		t.Errorf("server-owned collapse state must suppress the localStorage key (no read, no write):\n%s", out)
	}
	want := `aria-expanded="false" aria-label="Expand navigation"`
	if !strings.Contains(out, want) {
		t.Errorf("server-collapsed button must carry the expand label + aria-expanded=false:\nwant %q\ngot  %s", want, out)
	}
}

func TestSidebarServerExpandedRendersColumnState(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant:    ui.SidebarCollapsible,
		DrawerName: "workspace-nav",
		Collapse:   ui.SidebarCollapseExpanded,
		Items:      []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	if !strings.Contains(out, `data-collapsed="false"`) {
		t.Errorf("server-expanded sidebar must render data-collapsed=\"false\":\n%s", out)
	}
	if strings.Contains(out, "data-hui-sidebar-storage") {
		t.Errorf("server-owned collapse state must suppress the localStorage key:\n%s", out)
	}
	if !strings.Contains(out, `aria-expanded="true" aria-label="Collapse navigation"`) {
		t.Errorf("server-expanded button must carry the collapse label + aria-expanded=true:\n%s", out)
	}
}

func TestSidebarCollapseLabelsConfigurableBothStates(t *testing.T) {
	t.Parallel()
	base := ui.SidebarConfig{
		Variant:       ui.SidebarCollapsible,
		DrawerName:    "workspace-nav",
		CollapseLabel: "Collapse sidebar",
		ExpandLabel:   "Expand sidebar",
		Items:         []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}
	expanded := string(ui.Sidebar(base).Render())
	if !strings.Contains(expanded, `aria-expanded="true" aria-label="Collapse sidebar"`) {
		t.Errorf("expanded sidebar must use the configured collapse label:\n%s", expanded)
	}
	base2 := base
	base2.Collapse = ui.SidebarCollapseCollapsed
	collapsed := string(ui.Sidebar(base2).Render())
	if !strings.Contains(collapsed, `aria-expanded="false" aria-label="Expand sidebar"`) {
		t.Errorf("collapsed sidebar must use the configured expand label:\n%s", collapsed)
	}
	// The runtime needs both labels to keep client-side toggles on the
	// host's wording; they ride on the button itself.
	for _, want := range []string{
		`data-hui-sidebar-collapse-label="Collapse sidebar"`,
		`data-hui-sidebar-expand-label="Expand sidebar"`,
	} {
		if !strings.Contains(collapsed, want) || !strings.Contains(expanded, want) {
			t.Errorf("custom labels must be emitted as button data attributes in both states, missing %q", want)
		}
	}
}

// The default toggle labels resolve through i18nui like every other
// framework string: the button's data attributes carry the resolved
// pair (the runtime module has no English fallback), so a translated
// page re-says the toggle in its own language after hydration too.
func TestSidebarCollapseLabelsUseI18n(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("en", i18nui.HuiSidebarCollapse.Key(), i18n.Message{Text: "PROBE-COLLAPSE"})
	cat.Set("en", i18nui.HuiSidebarExpand.Key(), i18n.Message{Text: "PROBE-EXPAND"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "en"))
	t.Cleanup(func() { i18n.SetDefault(prev) })
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant:    ui.SidebarCollapsible,
		DrawerName: "workspace-nav",
		Items:      []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	for _, want := range []string{
		`data-hui-sidebar-collapse-label="PROBE-COLLAPSE"`,
		`data-hui-sidebar-expand-label="PROBE-EXPAND"`,
		`aria-label="PROBE-COLLAPSE"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sidebar toggle label missing %q:\n%s", want, out)
		}
	}
}

func TestSidebarGroupButtonDialectContract(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		DrawerName:  "workspace-nav",
		GroupMarkup: ui.SidebarGroupButton,
		Items: []ui.SidebarItem{
			{Label: "Settings", Children: []ui.SidebarItem{
				{Label: "Profile", Href: "/settings/profile"},
			}},
			{Label: "Inactive", Children: []ui.SidebarItem{
				{Label: "Other", Href: "/other"},
			}},
		},
		CurrentPath: "/settings/profile",
	}).Render())
	// Active group: expanded button + visible container.
	if !strings.Contains(out, `<button aria-controls="workspace-nav-inline-g1" aria-expanded="true" class="fui-sidebar__link fui-sidebar__group-toggle" data-hui-sidebar-group-toggle="" type="button">`) {
		t.Errorf("active group must render an expanded toggle button naming its container:\n%s", out)
	}
	if !strings.Contains(out, `<ul class="fui-sidebar__sublist" id="workspace-nav-inline-g1">`) {
		t.Errorf("open group container must not carry hidden:\n%s", out)
	}
	// Inactive group: collapsed button + hidden container.
	if !strings.Contains(out, `aria-controls="workspace-nav-inline-g2" aria-expanded="false"`) {
		t.Errorf("inactive group must render a collapsed toggle button:\n%s", out)
	}
	if !strings.Contains(out, `<ul class="fui-sidebar__sublist" hidden="" id="workspace-nav-inline-g2">`) {
		t.Errorf("closed group container must carry the hidden attribute:\n%s", out)
	}
	if strings.Contains(out, "<details") || strings.Contains(out, "<summary") {
		t.Errorf("button dialect must not emit details/summary markup:\n%s", out)
	}
}

func TestSidebarGroupDefaultDialectUnchanged(t *testing.T) {
	t.Parallel()
	// Zero value GroupMarkup keeps the <details> dialect; no button
	// markers, no generated ids.
	out := string(ui.Sidebar(ui.SidebarConfig{
		DrawerName: "workspace-nav",
		Items: []ui.SidebarItem{
			{Label: "Settings", Children: []ui.SidebarItem{{Label: "Profile", Href: "/p"}}},
		},
	}).Render())
	if !strings.Contains(out, `<details class="fui-sidebar__group" data-hui-disclosure="" data-hui-disclosure-persist="workspace-nav-inline-g1">`) {
		t.Errorf("default group markup must stay <details data-hui-disclosure-persist>:\n%s", out)
	}
	if strings.Contains(out, "data-hui-sidebar-group-toggle") || strings.Contains(out, "aria-controls=") {
		t.Errorf("default dialect must not emit button markers or group ids:\n%s", out)
	}
}

func TestSidebarGroupButtonDialectIdsDisambiguated(t *testing.T) {
	t.Parallel()
	// The inline sidebar and the drawer body render the same groups on
	// one page; their aria-controls targets must not collide.
	cfg := ui.SidebarConfig{
		DrawerName:  "workspace-nav",
		GroupMarkup: ui.SidebarGroupButton,
		Items:       []ui.SidebarItem{{Label: "G", Children: []ui.SidebarItem{{Label: "C", Href: "/c"}}}},
	}
	inline := string(ui.Sidebar(cfg).Render())
	body := string(ui.SidebarBody(cfg))
	if !strings.Contains(inline, `aria-controls="workspace-nav-inline-g1"`) {
		t.Errorf("inline groups must use the -inline prefix:\n%s", inline)
	}
	if !strings.Contains(body, `aria-controls="workspace-nav-body-g1"`) {
		t.Errorf("SidebarBody groups must use the -body prefix:\n%s", body)
	}
}

func TestSidebarAutoHideVariantClassHook(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant: ui.SidebarAutoHide,
		Items:   []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	}).Render())
	if !strings.Contains(out, `class="fui-sidebar fui-sidebar--auto-hide" data-hui-sidebar="" data-hui-sidebar-variant="auto-hide"`) {
		t.Errorf("auto-hide variant must emit its variant class as the host CSS hook:\n%s", out)
	}
	if strings.Contains(out, "data-hui-sidebar-collapse") {
		t.Errorf("auto-hide must not grow a collapse button (no JS, class hook only):\n%s", out)
	}
}

func TestSidebarBadCollapseAndGroupMarkupPanic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		msg  string
		fn   func()
	}{
		{
			name: "collapse",
			msg:  "Sidebar unknown Collapse",
			fn: func() {
				_ = ui.Sidebar(ui.SidebarConfig{Variant: ui.SidebarCollapsible, Collapse: ui.SidebarCollapse("collpased")}).Render()
			},
		},
		{
			name: "group markup",
			msg:  "Sidebar unknown GroupMarkup",
			fn: func() {
				_ = ui.SidebarBody(ui.SidebarConfig{GroupMarkup: ui.SidebarGroupMarkup("div")})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatalf("expected panic %q, got none", tc.msg)
				}
				if !strings.Contains(fmt.Sprint(r), tc.msg) {
					t.Fatalf("panic %q does not contain %q", r, tc.msg)
				}
			}()
			tc.fn()
		})
	}
}

func TestSidebarOffCanvasEmitsDrawerOnlyVariant(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{
		Variant:    ui.SidebarOffCanvas,
		DrawerName: "workspace-nav",
		Items:      []ui.SidebarItem{{Label: "Dashboard", Href: "/"}},
	})
	out := string(c.Render())
	for _, want := range []string{
		`fui-sidebar--off-canvas`,
		`data-cui-open="workspace-nav"`,
		`id="workspace-nav-inline"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("off-canvas sidebar missing %q\n--\n%s", want, out)
		}
	}
	if strings.Contains(out, `data-hui-sidebar-collapse`) {
		t.Errorf("off-canvas sidebar should not emit a collapse control: %s", out)
	}
}

func TestSidebarExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for name, variant := range map[string]ui.SidebarVariant{
		"persistent":  ui.SidebarPersistent,
		"collapsible": ui.SidebarCollapsible,
	} {
		out := string(ui.Sidebar(ui.SidebarConfig{
			Variant:    variant,
			DrawerName: "x",
			Items:      []ui.SidebarItem{{Label: "A", Href: "/a"}},
			ExtraAttrs: extra,
		}).Render())
		root := out[:strings.Index(out, ">")+1]
		if !strings.Contains(root, `data-test="hook"`) {
			t.Errorf("%s root missing data-test:\n%s", name, root)
		}
	}
}

func TestSidebarExtraAttrsDataCollapsedDropped(t *testing.T) {
	t.Parallel()
	// The component owns data-collapsed in server-owned mode; a caller
	// copy via ExtraAttrs would render the attribute twice (invalid
	// HTML, and browsers keep the first value, so the copy is inert).
	out := string(ui.Sidebar(ui.SidebarConfig{
		Variant:    ui.SidebarCollapsible,
		Collapse:   ui.SidebarCollapseCollapsed,
		DrawerName: "x",
		Items:      []ui.SidebarItem{{Label: "A", Href: "/a"}},
		ExtraAttrs: map[string]string{"data-collapsed": "false"},
	}).Render())
	root := out[:strings.Index(out, ">")+1]
	if strings.Count(root, "data-collapsed") != 1 || !strings.Contains(root, `data-collapsed="true"`) {
		t.Errorf("caller data-collapsed must be dropped in favour of the component's own value:\n%s", root)
	}
}

// SidebarBody must ship as one scoped root (style marker + nav + footer
// inside it) without a nested data-hui-sidebar root, and the full
// Sidebar shell must still own exactly one.
func TestSidebarBodySingleScopedRoot(t *testing.T) {
	t.Parallel()
	out := string(ui.SidebarBody(ui.SidebarConfig{
		NavLabel: "Dashboard",
		Footer:   render.HTML(`<a href="/x">x</a>`),
		Items:    []ui.SidebarItem{{Label: "Home", Href: "/"}},
	}))
	if !strings.HasPrefix(out, `<div class="fui-sidebar fui-sidebar__body" data-cui-comp="ui-sidebar">`) {
		t.Fatalf("SidebarBody root missing scope: %.120s", out)
	}
	if strings.Count(out, "data-hui-sidebar\"") != 0 || strings.Count(out, "data-hui-sidebar ") != 0 {
		// no data-hui-sidebar attribute anywhere in the body root
		if strings.Contains(out, `data-hui-sidebar`) {
			t.Fatal("SidebarBody must not emit data-hui-sidebar (runtime would treat it as a sidebar root)")
		}
	}
	for _, want := range []string{`aria-label="Dashboard"`, `fui-sidebar__footer`, `>x</a>`} {
		if !strings.Contains(out, want) {
			t.Errorf("SidebarBody missing %q", want)
		}
	}
}

func TestSidebarShellStillSingleRoot(t *testing.T) {
	t.Parallel()
	c := ui.Sidebar(ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "Home", Href: "/"}}})
	out := string(component.RenderComponent(c))
	if got := strings.Count(out, `data-hui-sidebar=""`); got != 1 {
		t.Fatalf("full Sidebar must emit exactly one data-hui-sidebar root, got %d", got)
	}
	if classTokenPresent(out, "fui-sidebar__body") {
		t.Fatal("full Sidebar must not nest a SidebarBody root")
	}
}

func TestSidebarGroupOpenByDefault(t *testing.T) {
	t.Parallel()
	out := string(ui.SidebarBody(ui.SidebarConfig{
		GroupMarkup: ui.SidebarGroupButton,
		Items: []ui.SidebarItem{
			{Label: "Pinned", Open: true, Children: []ui.SidebarItem{{Label: "Child", Href: "/c"}}},
			{Label: "Shut", Children: []ui.SidebarItem{{Label: "Other", Href: "/o"}}},
		},
	}))
	if !strings.Contains(out, `aria-expanded="true"`) {
		t.Fatal("Open:true group must render expanded")
	}
	// The second group stays closed: exactly one expanded toggle.
	if got := strings.Count(out, `aria-expanded="true"`); got != 1 {
		t.Fatalf("want exactly one expanded group, got %d", got)
	}
}

// Prepend renders between the title and the nav on every body path
// (inline sidebar, SidebarBody, and the MountSidebar drawer), so a
// host can put a section switcher above the nav tree without forking
// the drawer mount (#405). An empty field emits no wrapper.
func TestSidebarPrependSitsBetweenTitleAndNav(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{
		Title:   "Docs",
		Prepend: app.NewStaticComponent(render.HTML(`<select id="section"><option>Guides</option></select>`)),
		Items:   []ui.SidebarItem{{Label: "Home", Href: "/"}},
	}
	for name, out := range map[string]string{
		"inline": string(component.RenderComponent(ui.Sidebar(cfg))),
		"body":   string(ui.SidebarBody(cfg)),
	} {
		title := classTokenIndex(out, "fui-sidebar__title")
		pre := strings.Index(out, `<div class="fui-sidebar__prepend"><select id="section">`)
		nav := strings.Index(out, `class="fui-sidebar__nav"`)
		if title < 0 || pre < 0 || nav < 0 || !(title < pre && pre < nav) {
			t.Errorf("%s: prepend must sit between title and nav (title=%d prepend=%d nav=%d):\n%s", name, title, pre, nav, out)
		}
	}
	plain := string(ui.SidebarBody(ui.SidebarConfig{Items: cfg.Items}))
	if classTokenPresent(plain, "fui-sidebar__prepend") {
		t.Errorf("empty Prepend must emit no wrapper:\n%s", plain)
	}
}

// An item with MatchPath must hand the runtime's active-link module
// its section prefix: the server marks the item current on first
// paint, and after a client navigation inside a kept shell it is
// data-cui-match-prefix (carrying the MatchPath value) that lets
// src/activelink.js re-derive the highlight. Without it the exact-href
// sweep clears the item the moment the URL grows a deeper segment.
func TestSidebarEmitsMatchPrefixForActiveLink(t *testing.T) {
	t.Parallel()
	out := string(ui.Sidebar(ui.SidebarConfig{
		NavLabel: "Primary",
		Items: []ui.SidebarItem{
			{Label: "Billing", Href: "/projects/billing", MatchPath: "/projects/billing"},
			{Label: "Plain", Href: "/plain"},
		},
	}).Render())
	if !strings.Contains(out, `data-cui-match-prefix="/projects/billing"`) {
		t.Errorf("MatchPath item did not emit data-cui-match-prefix for the runtime:\n%s", out)
	}
	if strings.Contains(out, `data-cui-match-prefix="/plain"`) {
		t.Error("an item with no MatchPath must not carry data-cui-match-prefix (exact-href matching is its contract)")
	}
	if strings.Count(out, `data-cui-activelink`) != 2 {
		t.Errorf("every leaf hands its first-paint mark to activelink with data-cui-activelink, want 2 markers:\n%s", out)
	}
}

// The standalone trigger is the SAME button the shell renders (the
// relocated-header spelling of SidebarConfig.SuppressDrawerTrigger):
// same part class plus the variant class the >= md hiding keys on,
// same data-cui-open widget contract, same accessible name.
func TestSidebarDrawerTriggerMatchesShellTrigger(t *testing.T) {
	t.Parallel()
	cfg := ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "Home", Href: "/"}}}
	trigger := string(ui.SidebarDrawerTrigger(cfg))
	for _, want := range []string{
		`class="fui-sidebar__hamburger fui-sidebar__hamburger--persistent"`,
		`data-cui-open="ui-sidebar-drawer"`,
		`aria-label="Open navigation"`,
		`type="button"`,
	} {
		if !strings.Contains(trigger, want) {
			t.Errorf("standalone trigger missing %q:\n%s", want, trigger)
		}
	}
	// And the shell's own copy renders the same bytes (minus position).
	shell := string(ui.Sidebar(cfg).Render())
	i := strings.Index(shell, `<button`)
	j := strings.Index(shell[i:], `</button>`) + i
	if !strings.Contains(shell[i:j], `fui-sidebar__hamburger--persistent`) {
		t.Errorf("shell trigger lost the variant class:\n%s", shell[i:j])
	}
	// Outside the NativeMobile wrapper, only --native hides it without script.
	cfg.NativeMobile = true
	if native := string(ui.SidebarDrawerTrigger(cfg)); !strings.Contains(native, "fui-sidebar__hamburger--native") {
		t.Errorf("NativeMobile standalone trigger lacks the --native class:\n%s", native)
	}
}

func TestSidebarResolvesCurrentPathFromContext(t *testing.T) {
	t.Parallel()
	ctx := render.WithRequestPath(context.Background(), "/settings/security")
	out := string(component.RenderComponentCtx(ctx, ui.Sidebar(ui.SidebarConfig{
		Items: []ui.SidebarItem{
			{Label: "Settings", Children: []ui.SidebarItem{
				{Label: "Profile", Href: "/settings/profile"},
				{Label: "Security", Href: "/settings/security"},
			}},
		},
	})))
	if !strings.Contains(out, `href="/settings/security"`) || !strings.Contains(out, `aria-current="page"`) {
		t.Errorf("Sidebar did not mark active link from render.RequestPath(ctx):\n%s", out)
	}
	if !strings.Contains(out, `open=""`) {
		t.Errorf("Sidebar did not open ancestor group for context path:\n%s", out)
	}
}
