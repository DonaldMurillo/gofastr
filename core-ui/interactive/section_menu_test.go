package interactive

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func sampleMenu() SectionMenuConfig {
	return SectionMenuConfig{
		AriaLabel:    "Documentation sections",
		TriggerLabel: "Sections",
		DrawerName:   "docs-section-menu",
		Lead:         &SectionItem{Label: "Overview", Href: "/docs/"},
		Groups: []SectionGroup{
			{Eyebrow: "01", Label: "Modeling", Items: []SectionItem{
				{Label: "Entities", Href: "/docs/entities", Active: true},
				{Label: "Filter DSL", Href: "/docs/dsl"},
			}},
			{Eyebrow: "02", Label: "Serving", Collapsed: true, Items: []SectionItem{
				{Label: "HTTP", Href: "/docs/http"},
			}},
		},
	}
}

func TestSectionMenuRendersLandmarkRailAndTrigger(t *testing.T) {
	h := string(SectionMenu(sampleMenu()))
	for _, want := range []string{
		`data-cui-comp="cui-section-menu"`,
		`<nav`,
		`aria-label="Documentation sections"`,
		`class="cui-sheet-pill"`,
		`data-cui-open="docs-section-menu"`, // opens the mounted drawer widget
		`class="cui-section-menu__rail"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("SectionMenu missing %q\n%s", want, h)
		}
	}
}

func TestSectionMenuNoTriggerWithoutDrawerName(t *testing.T) {
	cfg := sampleMenu()
	cfg.DrawerName = ""
	h := string(SectionMenu(cfg))
	if strings.Contains(h, "cui-sheet-pill") {
		t.Errorf("no DrawerName should omit the mobile trigger:\n%s", h)
	}
}

func TestSectionMenuActiveItemMarked(t *testing.T) {
	h := string(SectionMenu(sampleMenu()))
	if !strings.Contains(h, `aria-current="page"`) {
		t.Errorf("active item should carry aria-current=page:\n%s", h)
	}
	if !strings.Contains(h, "is-active") {
		t.Errorf("active item should carry the is-active class:\n%s", h)
	}
}

func TestSectionMenuActiveGroupForcedOpen(t *testing.T) {
	cfg := sampleMenu()
	for i := range cfg.Groups {
		cfg.Groups[i].Collapsed = true
	}
	h := string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	at := strings.Index(h, `cui-section-menu__group-label">Modeling`)
	modeling := h[at-200 : at]
	if !strings.Contains(modeling, "open") {
		t.Errorf("group containing the active item must be open:\n%s", modeling)
	}
}

// Collapsed is a drawer setting: the drawer starts the group closed,
// while the desktop rail shows every group as a labelled region, not a
// disclosure a reader could shut.
func TestSectionMenuCollapsedGroupClosed(t *testing.T) {
	cfg := SectionMenuConfig{
		DrawerName: "x",
		Groups: []SectionGroup{
			{Label: "Closed", Collapsed: true, Items: []SectionItem{{Label: "x", Href: "/x"}}},
		},
	}
	groupTag := func(h string) string {
		start := strings.Index(h, `class="cui-section-menu__group"`)
		if start == -1 {
			t.Fatalf("no group rendered:\n%s", h)
		}
		return h[start : strings.Index(h[start:], ">")+start]
	}
	if tag := groupTag(string(sectionMenuDrawerSlot{cfg: cfg}.Render())); strings.Contains(tag, "open") {
		t.Errorf("drawer: a collapsed group without an active item should be closed: %q", tag)
	}
	rail := string(SectionMenu(cfg))
	if !strings.Contains(rail, `<div aria-label="Closed" class="cui-section-menu__group" role="group">`) {
		t.Errorf("rail: a group should render as a labelled region:\n%s", rail)
	}
	if strings.Contains(rail, "<summary") || strings.Contains(rail, "<details") {
		t.Errorf("rail: no group should be a disclosure (a pinned <summary> overlaps the links under it):\n%s", rail)
	}
}

func TestSectionMenuSheetGroupHeadingLinks(t *testing.T) {
	sheet := func(collapsed, active bool) string {
		return string(sectionMenuDrawerSlot{cfg: SectionMenuConfig{DrawerName: "x", Groups: []SectionGroup{{
			Label: `R&D "lab"`, Href: "/lab", Eyebrow: "01", Collapsed: collapsed,
			Items: []SectionItem{{Label: "Notes", Href: "/lab/notes", Active: active}},
		}}}}.Render())
	}
	const label = `R&amp;D &quot;lab&quot;`
	for _, tc := range []struct{ collapsed, active, open bool }{
		{false, false, true}, {true, false, false}, {true, true, true},
	} {
		details := `<details data-hui-disclosure="">`
		if tc.open {
			details = `<details data-hui-disclosure="" open="">`
		}
		want := `<div aria-label="` + label + `" class="cui-section-menu__group" role="group">` +
			`<div class="cui-section-menu__group-summary"><span class="cui-section-menu__eyebrow">01</span>` +
			`<a class="cui-section-menu__group-label" data-cui-activelink="" href="/lab">` + label + `</a>` +
			`<span class="cui-section-menu__count">1</span></div>` +
			details + `<summary aria-label="` + label + `" class="cui-section-menu__group-summary">` + sectionMenuChevronSVG + `</summary>`
		if h := sheet(tc.collapsed, tc.active); !strings.Contains(h, want) {
			t.Errorf("collapsed %v, active item %v:\n got %s\nwant %s", tc.collapsed, tc.active, h, want)
		}
	}
}

func TestSectionMenuEscapesItsClassAndID(t *testing.T) {
	cfg := sampleMenu()
	cfg.Class, cfg.ID = `mine" onclick="x`, `menu"><b>`
	h := string(SectionMenu(cfg))
	for _, want := range []string{` mine&quot; onclick=&quot;x"`, ` id="menu&quot;&gt;&lt;b&gt;"`} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %s in:\n%s", want, h)
		}
	}
}

func TestSectionMenuLinksNeedAnAddressAndALabel(t *testing.T) {
	for _, tc := range []struct {
		item SectionItem
		want string
	}{
		{SectionItem{Label: "Home"}, "html: Link requires Href"},
		{SectionItem{Href: "/"}, "html: Link requires Text"},
	} {
		func() {
			defer func() {
				if got := recover(); got != tc.want {
					t.Errorf("%+v panicked with %v, want %q", tc.item, got, tc.want)
				}
			}()
			SectionMenu(SectionMenuConfig{Groups: []SectionGroup{{Label: "G", Items: []SectionItem{tc.item}}}})
		}()
	}
}

func TestSectionMenuLeadAndEyebrow(t *testing.T) {
	h := string(SectionMenu(sampleMenu()))
	if !strings.Contains(h, "cui-section-menu__lead") || !strings.Contains(h, "Overview") {
		t.Errorf("lead item should render:\n%s", h)
	}
	if !strings.Contains(h, "cui-section-menu__eyebrow") || !strings.Contains(h, ">01<") {
		t.Errorf("group eyebrow should render:\n%s", h)
	}
}

// The mobile sheet is the framework's preset.BottomSheet, backdrop +
// dismiss behaviours come from the widget, not re-implemented here.
func TestSectionMenuDrawerIsADismissibleWidget(t *testing.T) {
	def := SectionMenuDrawer(sampleMenu()).Build()
	if def.Position != widget.Bottom || !def.DragDismiss {
		t.Errorf("drawer mounts at %v (drag dismiss %v); want the bottom sheet", def.Position, def.DragDismiss)
	}
	if def.Name != "docs-section-menu" {
		t.Errorf("drawer name = %q, want docs-section-menu", def.Name)
	}
	if !def.Backdrop {
		t.Error("drawer should render a backdrop")
	}
	if !def.CloseOnClickOutside {
		t.Error("drawer must close on outside click (the reported bug)")
	}
	if !def.Hidden {
		t.Error("drawer should start hidden")
	}
	// The sheet's dialog is named by its visible title.
	slot := string(sectionMenuDrawerSlot{cfg: sampleMenu()}.Render())
	if def.LabelledBy != "docs-section-menu-title" || !strings.Contains(slot, `id="docs-section-menu-title"`) {
		t.Errorf("dialog labelled by %q; want docs-section-menu-title, the id of the sheet's title", def.LabelledBy)
	}
}

func TestSectionMenuDrawerHasVisibleCloseButton(t *testing.T) {
	h := string(sectionMenuDrawerSlot{cfg: sampleMenu()}.Render())
	if !strings.Contains(h, "cui-sheet-head__close") {
		t.Errorf("drawer should render a close button:\n%s", h)
	}
	// Uses the framework's declarative widget-dismiss hook.
	if !strings.Contains(h, `data-cui-action="close"`) {
		t.Errorf("close button must use data-cui-action=close to dismiss the widget:\n%s", h)
	}
}

func TestSectionMenuDrawerRequiresName(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("SectionMenuDrawer without DrawerName should panic")
		}
	}()
	cfg := sampleMenu()
	cfg.DrawerName = ""
	SectionMenuDrawer(cfg)
}

// SectionMenuDrawerFunc rebuilds the items on every render and keeps the
// sheet name it was mounted under, which its routes and title id use.
func TestDrawerFuncRebuildsKeepsName(t *testing.T) {
	calls := 0
	build := func(context.Context) SectionMenuConfig {
		calls++
		cfg := sampleMenu()
		if calls > 1 {
			cfg.DrawerName = "renamed"
			cfg.Groups[0].Items = append(cfg.Groups[0].Items, SectionItem{Label: "Late", Href: "/docs/late"})
		}
		return cfg
	}
	def := SectionMenuDrawerFunc(build).Build()
	if def.Name != "docs-section-menu" {
		t.Fatalf("mounted as %q; want docs-section-menu", def.Name)
	}
	if len(def.Slots) != 1 {
		t.Fatalf("%d slots; want the body", len(def.Slots))
	}
	h := string(def.Slots[0].Component.(sectionMenuDrawerSlot).RenderCtx(context.Background()))
	if !strings.Contains(h, `href="/docs/late"`) {
		t.Errorf("render did not rebuild the items:\n%s", h)
	}
	if !strings.Contains(h, `id="docs-section-menu-title"`) || strings.Contains(h, "renamed") {
		t.Errorf("render dropped the mount-time sheet name:\n%s", h)
	}
}

func TestSectionMenuCSSScopedRailAndTrigger(t *testing.T) {
	css := sectionMenuCSS(style.Theme{})
	if !strings.Contains(css, `[data-cui-comp="cui-section-menu"]`) {
		t.Fatal("CSS must be scoped to the component marker")
	}
	for _, want := range []string{
		"@media (min-width: 900px)", // desktop rail
		"__rail",                    // rail layout
		"prefers-reduced-motion",    // motion guard
	} {
		if !strings.Contains(css, want) {
			t.Errorf("CSS missing %q", want)
		}
	}
}

// FillColumn marks the root so the desktop rail fills the host's pinned
// column; without it the root carries no fill marker and the rail keeps
// its own sticky offset and viewport cap.
func TestSectionMenuFillColumnMarksRoot(t *testing.T) {
	if h := string(SectionMenu(sampleMenu())); strings.Contains(h, "cui-section-menu--fill") {
		t.Errorf("a default menu must not carry the fill marker:\n%s", h)
	}
	cfg := sampleMenu()
	cfg.FillColumn = true
	if h := string(SectionMenu(cfg)); !strings.Contains(h, `class="cui-section-menu cui-section-menu--fill"`) {
		t.Errorf("FillColumn should mark the root:\n%s", h)
	}
}

func TestSectionMenuUnknownSwapAtPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("SwapAt \"xl\" rendered; want a panic naming the choices")
		}
	}()
	cfg := sampleMenu()
	cfg.SwapAt = "xl"
	SectionMenu(cfg)
}

// The pill names the page the reader is on and its group, so it reads
// as a location rather than a button labelled "Sections"; its accessible
// name still starts with the trigger label.
func TestSectionMenuTriggerNamesCurrentPage(t *testing.T) {
	h := string(SectionMenu(sampleMenu()))
	for _, want := range []string{
		`<span class="cui-sheet-pill__sr">Sections: </span>`,
		`<span class="cui-sheet-pill__label">Entities</span>`,
		`<span class="cui-sheet-pill__detail">Modeling</span>`,
		`aria-haspopup="dialog"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("trigger missing %q\n%s", want, h)
		}
	}
	cfg := sampleMenu()
	cfg.Groups[0].Items[0].Active = false
	h = string(SectionMenu(cfg))
	if !strings.Contains(h, `<span class="cui-sheet-pill__label">Sections</span><span class="cui-sheet-pill__detail"></span>`) {
		t.Errorf("with no current page the pill should show the trigger label alone:\n%s", h)
	}
}

func TestSectionMenuGroupShowsCount(t *testing.T) {
	h := string(SectionMenu(sampleMenu()))
	if !strings.Contains(h, `cui-section-menu__group-label">Modeling</span><span class="cui-section-menu__count">2</span>`) {
		t.Errorf("group header should carry its item count:\n%s", h)
	}
}

// Filter puts the box in the rail and the sheet, with a hidden empty
// line the behaviour reveals; a menu without it renders neither.
func TestSectionMenuFilterRendersBox(t *testing.T) {
	cfg := sampleMenu()
	if h := string(SectionMenu(cfg)); strings.Contains(h, "cui-section-menu__filter") || strings.Contains(h, "cui-section-menu__empty") {
		t.Errorf("a menu without Filter should render no filter:\n%s", h)
	}
	cfg.Filter = true
	cfg.FilterPlaceholder = "Filter 3 docs"
	for name, h := range map[string]string{
		"rail":  string(SectionMenu(cfg)),
		"sheet": string(sectionMenuDrawerSlot{cfg: cfg}.Render()),
	} {
		for _, want := range []string{
			`type="search"`,
			`placeholder="Filter 3 docs"`,
			`aria-label="Filter 3 docs"`,
			`<p class="cui-section-menu__empty" hidden="" role="status">No matches</p>`,
		} {
			if !strings.Contains(h, want) {
				t.Errorf("%s: missing %q\n%s", name, want, h)
			}
		}
	}
	if h := string(sectionMenuDrawerSlot{cfg: cfg}.Render()); !strings.Contains(h, "cui-section-menu--filter") {
		t.Errorf("sheet with a filter should mark its root so the headers pin under the taller top bar:\n%s", h)
	}
}

func TestSectionMenuInlineTriggerMarksPill(t *testing.T) {
	if h := string(SectionMenu(sampleMenu())); strings.Contains(h, "cui-sheet-pill--inline") {
		t.Errorf("the default pill floats; no inline marker expected:\n%s", h)
	}
	cfg := sampleMenu()
	cfg.InlineTrigger = true
	if h := string(SectionMenu(cfg)); !strings.Contains(h, "cui-sheet-pill--inline") {
		t.Errorf("InlineTrigger should mark the pill:\n%s", h)
	}
}

func TestSectionMenuResolvesActiveFromContextAndOpensSubgroup(t *testing.T) {
	cfg := SectionMenuConfig{
		AriaLabel: "Components",
		Ctx:       render.WithRequestPath(context.Background(), "/components/slider/"),
		Groups: []SectionGroup{
			{Label: "Components", Href: "/components/", Items: []SectionItem{
				{Subgroup: "Inputs", Label: "TextField", Href: "/components/textfield"},
				{Subgroup: "Choices", Label: "Slider", Href: "/components/slider"},
			}},
		},
	}
	h := string(SectionMenu(cfg))
	if !strings.Contains(h, `aria-current="page"`) || !strings.Contains(h, `data-cui-activelink=""`) {
		t.Errorf("expected SSR active link with data-cui-activelink:\n%s", h)
	}
	choicesAt := strings.Index(h, `<summary>Choices</summary>`)
	if choicesAt < 0 {
		t.Fatalf("missing Choices subgroup:\n%s", h)
	}
	beforeChoices := h[max(0, choicesAt-220):choicesAt]
	if !strings.Contains(beforeChoices, `open=""`) {
		t.Errorf("active subgroup should render open at SSR:\n%s", beforeChoices)
	}
	if !strings.Contains(beforeChoices, `data-hui-disclosure-persist="sm:Components:Components:Choices"`) {
		t.Errorf("rail subgroup should emit data-hui-disclosure-persist:\n%s", beforeChoices)
	}
	if !strings.Contains(h, `data-cui-scroll-persist="sm:Components"`) {
		t.Errorf("rail body should emit data-cui-scroll-persist:\n%s", h)
	}
	if cfg.Groups[0].Items[1].Active {
		t.Error("SectionMenu must not mutate caller's SectionItem slice")
	}
	cfg.NoPersist = true
	hNoPersist := string(SectionMenu(cfg))
	if strings.Contains(hNoPersist, "data-hui-disclosure-persist") || strings.Contains(hNoPersist, "data-cui-scroll-persist") {
		t.Errorf("NoPersist should omit persistence attributes:\n%s", hNoPersist)
	}
}

func TestSectionMenuActivePathEdgeCases(t *testing.T) {
	if got := sectionMenuBarePath("/docs/form?tab=1#top"); got != "/docs/form" {
		t.Errorf("sectionMenuBarePath query+frag = %q, want /docs/form", got)
	}
	if got := sectionMenuBarePath("/docs/form#frag"); got != "/docs/form" {
		t.Errorf("sectionMenuBarePath frag = %q, want /docs/form", got)
	}
	match := sectionMenuMatcher(SectionMenuConfig{}, "/docs/")
	if ok, _ := match("/docs"); !ok {
		t.Error("a query-less link should match its screen across the trailing slash")
	}
	if ok, _ := match("/docs?x=1"); ok {
		t.Error("a link with its own query should match only its exact URL")
	}
	if ok, _ := sectionMenuMatcher(SectionMenuConfig{}, "")("/docs"); ok {
		t.Error("an empty current path should match nothing")
	}
	if m := mapWith(nil, "a", "1"); m["a"] != "1" {
		t.Errorf("mapWith(nil) = %v", m)
	}
	flat := SectionMenuConfig{
		CurrentPath: "/overview",
		Groups:      []SectionGroup{{Items: []SectionItem{{Label: "Overview", Href: "/overview"}}}},
	}
	if h := string(SectionMenu(flat)); !strings.Contains(h, `aria-current="page"`) {
		t.Errorf("flat top-level item should match CurrentPath:\n%s", h)
	}
	resolved, _ := resolveSectionMenuActive(flat)
	if got, _, ok := activeItem(resolved); !ok || got.Label != "Overview" {
		t.Errorf("activeItem on flat menu = %q (%v), want Overview", got.Label, ok)
	}
	drawer := SectionMenuDrawerFunc(func(ctx context.Context) SectionMenuConfig {
		return SectionMenuConfig{DrawerName: "test-nav", Ctx: ctx, Groups: []SectionGroup{{Items: []SectionItem{{Label: "A", Href: "/a"}}}}}
	})
	if drawer == nil {
		t.Fatal("SectionMenuDrawerFunc returned nil")
	}
	slot := sectionMenuDrawerSlot{cfg: SectionMenuConfig{Groups: []SectionGroup{{Items: []SectionItem{{Label: "A", Href: "/a"}}}}}}
	if h := string(slot.RenderCtx(render.WithRequestPath(context.Background(), "/a"))); !strings.Contains(h, `aria-current="page"`) {
		t.Errorf("drawer RenderCtx should resolve active item from ctx:\n%s", h)
	}
}

// The server keys a link as the activelink module does: the fragment is
// no part of it, Unicode is one path written raw or escaped, and an
// escaped / or ? stays apart from the separator.
func TestSectionMenuKeysLinksLikeTheBrowser(t *testing.T) {
	menu := func(ctx context.Context, current string) SectionMenuConfig {
		return SectionMenuConfig{Ctx: ctx, CurrentPath: current, Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "/orders?status=open#details"},
			{Label: "Escaped", Href: "/orders%3Fstatus=open"},
			{Label: "Slash", Href: "/docs/a/b"},
			{Label: "Encoded slash", Href: "/docs/a%2Fb"},
			{Label: "Café", Href: "/café"},
			{Label: "Pipe", Href: "/a|b%2Fc"},
			{Label: "Caret", Href: "/a^b"},
		}}}}
	}
	// What app.WithRequest attaches for a request to target.
	req := func(target string) context.Context {
		u := httptest.NewRequest("GET", target, nil).URL
		ctx := render.WithRequestPath(context.Background(), u.Path)
		ctx = render.WithRequestEscapedPath(ctx, u.EscapedPath())
		return render.WithRequestQuery(ctx, u.RawQuery)
	}
	for _, tc := range []struct {
		name string
		cfg  SectionMenuConfig
		want string
	}{
		{"fragment on the href", menu(nil, "/orders?status=open"), "Open"},
		{"fragment on both", menu(nil, "/orders?status=open#details"), "Open"},
		{"escaped ? from the request", menu(req("/orders%3Fstatus=open"), ""), "Escaped"},
		{"escaped / from the request", menu(req("/docs/a%2Fb"), ""), "Encoded slash"},
		{"plain / from the request", menu(req("/docs/a/b"), ""), "Slash"},
		{"escaped Unicode from the request", menu(req("/caf%C3%A9"), ""), "Café"},
		{"raw Unicode current path", menu(nil, "/café"), "Café"},
		// Chromium requests /a%7Cb%2Fc and /a%5Eb for these hrefs.
		{"escaped | from the request", menu(req("/a%7Cb%2Fc"), ""), "Pipe"},
		{"escaped ^ from the request", menu(req("/a%5Eb"), ""), "Caret"},
		{"raw | current path", menu(nil, "/a|b%2Fc"), "Pipe"},
		{"raw ^ current path", menu(nil, "/a^b"), "Caret"},
	} {
		resolved, _ := resolveSectionMenuActive(tc.cfg)
		if got, _, _ := activeItem(resolved); got.Label != tc.want {
			t.Errorf("%s: current link = %q, want %q", tc.name, got.Label, tc.want)
		}
		if n := strings.Count(string(SectionMenu(tc.cfg)), `aria-current="page"`); n != 1 {
			t.Errorf("%s: %d current marks, want 1", tc.name, n)
		}
	}
	for in, want := range map[string]string{
		"/café/": "/caf%C3%A9", "/caf%C3%A9": "/caf%C3%A9", "/a b": "/a%20b", "/a%2Fb": "/a%2Fb", `/q"<>`: "/q%22%3C%3E",
		"/a|b": "/a%7Cb", "/a^b": "/a%5Eb", "/a%7Cb": "/a%7Cb",
	} {
		if got := sectionMenuBarePath(in); got != want {
			t.Errorf("sectionMenuBarePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// A link resolves against the page it sits on, as the browser follows it:
// a query-only href names this page with that query, a dot segment
// collapses, and a raw query character is escaped as URL.search escapes
// it. The server kept each href as written and marked none of them.
func TestSectionMenuResolvesHrefsLikeTheBrowser(t *testing.T) {
	cfg := func(current string) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: current, Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "?status=open"},
			{Label: "Café", Href: "/search?q=café"},
			{Label: "Tea", Href: "/search?q=tea"},
			{Label: "Here", Href: "/docs/../here"},
		}}}}
	}
	for current, want := range map[string]string{
		"/orders?status=open": "Open",
		"/search?q=caf%C3%A9": "Café",
		"/here":               "Here",
	} {
		resolved, _ := resolveSectionMenuActive(cfg(current))
		if got, _, _ := activeItem(resolved); got.Label != want {
			t.Errorf("on %s: current link = %q, want %q", current, got.Label, want)
		}
	}
	for href, want := range map[string]string{
		"?status=open": "/orders/list?status=open", "x/./y": "/orders/x/y", "../z": "/z", "/a/%2e%2E/b": "/b",
		"/a/b/..": "/a", "/a\\b": "/a/b", `?q=a b"<>'{}|^`: "/orders/list?q=a%20b%22%3C%3E%27{}|^", "/x?": "/x",
		"/q?a=%26&b=é": "/q?a=%26&b=%C3%A9", "https://other.test/y": "https://other.test/y",
	} {
		if got := sectionMenuURLKey("", "/orders/list?status=open", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
}

// A link that spells out the page's own origin is a link to that page's
// path, as the browser's URL.origin compares them: scheme and host in any
// case, the default port or none, or a protocol-relative host. Another
// scheme, port or host stays another origin's. The server keyed every
// scheme-bearing href as external.
func TestSectionMenuKeysSameOriginHrefsByPath(t *testing.T) {
	origin := sectionMenuRequestOrigin(render.WithRequestOrigin(context.Background(), "https://Example.com:443"))
	if origin != "https://example.com" {
		t.Fatalf("request origin = %q, want https://example.com", origin)
	}
	for href, want := range map[string]string{
		"https://example.com/orders?status=open": "/orders?status=open",
		"HTTPS://EXAMPLE.COM:443/a/../orders":    "/orders",
		"//example.com/orders?status=open":       "/orders?status=open",
		"https://example.com":                    "/",
		"https://example.com?x=1":                "/?x=1",
		"https://user@example.com/orders":        "/orders",
		"http://example.com/orders":              "http://example.com/orders",
		"https://example.com:8443/orders":        "https://example.com:8443/orders",
		"https://other.test/orders":              "https://other.test/orders",
		"//other.test/orders":                    "//other.test/orders",
		"mailto:a@example.com":                   "mailto:a@example.com",
	} {
		if got := sectionMenuURLKey(origin, "/orders", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
	if got := sectionMenuURLKey("", "/orders", "https://example.com/orders"); got != "https://example.com/orders" {
		t.Errorf("with no request origin: key = %q, want the href as written", got)
	}
	if got := sectionMenuOrigin("HTTP", "Example.com:80"); got != "http://example.com" {
		t.Errorf("sectionMenuOrigin(http, :80) = %q, want http://example.com", got)
	}
}

// A port is a number to the browser's URL parser: leading zeros drop,
// and a zero-padded default port is the default port. A port that is not
// all digits, or is past 65535, makes no URL, so it is no origin. The
// server compared the port as text, so :080 and :08080 were other sites.
func TestSectionMenuOriginReadsPortAsNumber(t *testing.T) {
	for _, tc := range []struct{ scheme, host, want string }{
		{"http", "example.com:080", "http://example.com"},
		{"https", "example.com:0443", "https://example.com"},
		{"http", "127.0.0.1:08080", "http://127.0.0.1:8080"},
		{"http", "example.com:", "http://example.com"},
		{"http", "example.com:443", "http://example.com:443"},
		{"http", "[::1]:0080", "http://[::1]"},
		{"http", "[::1]", "http://[::1]"},
		{"http", "example.com:65536", ""},
		{"http", "example.com:+80", ""},
		{"http", "example.com:8o", ""},
		{"http", ":80", ""},
	} {
		if got := sectionMenuOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("sectionMenuOrigin(%s, %s) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
	origin := sectionMenuRequestOrigin(render.WithRequestOrigin(context.Background(), "http://127.0.0.1:8080"))
	for href, want := range map[string]string{
		"http://127.0.0.1:08080/orders?status=open": "/orders?status=open",
		"http://127.0.0.1:99999/orders":             "http://127.0.0.1:99999/orders",
	} {
		if got := sectionMenuURLKey(origin, "/orders", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
}

// On /orders?status=open a tab strip whose "Open" tab spells out the
// site's own origin marks "Open", as hydration does. Before the fix the
// server read the absolute href as another site's and marked "All". A
// protocol-relative "Open" renders with no href (urlsafe refuses it), so
// it is never current and "All" names the screen.
func TestSectionMenuMarksSameOriginAbsoluteTab(t *testing.T) {
	ctx := render.WithRequestOrigin(context.Background(), "http://127.0.0.1:8080")
	ctx = render.WithRequestQuery(render.WithRequestPath(ctx, "/orders"), "status=open")
	for open, want := range map[string]string{
		"http://127.0.0.1:8080/orders?status=open": "Open",
		"//127.0.0.1:8080/orders?status=open":      "All",
	} {
		cfg := SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: open},
		}}}}
		resolved, _ := resolveSectionMenuActive(cfg)
		if got, _, _ := activeItem(resolved); got.Label != want {
			t.Errorf("%s: current link = %q, want %s", open, got.Label, want)
		}
	}
}

// A ? inside a link's fragment is no query: /orders#details?spec names
// the /orders screen and is current on /orders?page=2, as the activelink
// module marks it.
func TestSectionMenuFragmentQuestionIsNoQuery(t *testing.T) {
	cfg := SectionMenuConfig{CurrentPath: "/orders?page=2", Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
		{Label: "Details", Href: "/orders#details?spec"},
		{Label: "Ask", Href: "/ask"},
	}}}}
	resolved, _ := resolveSectionMenuActive(cfg)
	if got, _, _ := activeItem(resolved); got.Label != "Details" {
		t.Errorf("current link on /orders?page=2 = %q, want Details", got.Label)
	}
}

// A menu that links one screen with and without a query is a tab strip
// over its query states: the server marks only the exact URL, the
// activelink module's rule, so hydration never finds two current pages.
func TestSectionMenuMarksOnlyTheExactQueryTab(t *testing.T) {
	tabs := func(current string) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: current, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "/orders?status=open"},
			{Label: "Customers", Href: "/customers"},
		}}}}
	}
	for _, tc := range []struct{ path, want string }{
		{"/orders?status=open", "Open"},
		{"/orders", "All"},
		{"/orders/", "All"},
		{"/orders?page=2", ""}, // a query state no tab names: no tab is current
		{"/customers?page=2", "Customers"},
	} {
		h := string(SectionMenu(tabs(tc.path)))
		if n := strings.Count(h, `aria-current="page"`); n > 1 {
			t.Errorf("%s: %d links marked current, want at most one:\n%s", tc.path, n, h)
		}
		resolved, _ := resolveSectionMenuActive(tabs(tc.path))
		got, _, _ := activeItem(resolved)
		if got.Label != tc.want {
			t.Errorf("%s: current link = %q, want %q", tc.path, got.Label, tc.want)
		}
	}
	// With no query sibling the screen link stays current on its query
	// states (sort, page), as before.
	plain := SectionMenuConfig{CurrentPath: "/ask?page=2", Groups: []SectionGroup{{Items: []SectionItem{{Label: "Ask", Href: "/ask"}}}}}
	if resolved, _ := resolveSectionMenuActive(plain); !resolved.Groups[0].Items[0].Active {
		t.Error("a query-less link should stay current on its screen's query states")
	}
	// A group label linking the screen follows the same rule.
	grouped := SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
		{Label: "All orders", Href: "/orders", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
		{Label: "Filters", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
	}}
	if h := string(SectionMenu(grouped)); strings.Count(h, `aria-current="page"`) != 1 {
		t.Errorf("group label and query tab both marked current:\n%s", h)
	}
}

// With no CurrentPath the menu resolves its current link from the
// request in Ctx, query included: on /orders?status=open the "Open" tab
// is current, not "All", and on /orders?page=2 no tab is.
func TestSectionMenuReadsTheRequestQuery(t *testing.T) {
	for _, tc := range []struct{ path, query, want string }{
		{"/orders", "status=open", "Open"},
		{"/orders", "page=2", ""},
		{"/orders", "", "All"},
	} {
		ctx := render.WithRequestQuery(render.WithRequestPath(context.Background(), tc.path), tc.query)
		cfg := SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "/orders?status=open"},
		}}}}
		resolved, _ := resolveSectionMenuActive(cfg)
		if got, _, _ := activeItem(resolved); got.Label != tc.want {
			t.Errorf("%s?%s: current link = %q, want %q", tc.path, tc.query, got.Label, tc.want)
		}
		if h := string(SectionMenu(cfg)); strings.Count(h, `aria-current="page"`) > 1 {
			t.Errorf("%s?%s: more than one link marked current:\n%s", tc.path, tc.query, h)
		}
	}
}

// A menu marks one current link: an item wins over a group heading
// linking the same URL in any group, and of two matching headings the
// first wins.
func TestSectionMenuHeadingYieldsToAnyItem(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  SectionMenuConfig
		want string
	}{
		{"heading and item, one group", SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}, `>Open</a>`},
		{"heading before an item in a later group", SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
			{Label: "Filters", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}, `>Open</a>`},
		{"two headings", SectionMenuConfig{CurrentPath: "/orders", Groups: []SectionGroup{
			{Label: "First", Href: "/orders", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
			{Label: "Second", Href: "/orders/", Items: []SectionItem{{Label: "Docs", Href: "/docs"}}},
		}}, `>First</a>`},
	} {
		h := string(SectionMenu(tc.cfg))
		if n := strings.Count(h, `aria-current="page"`); n != 1 {
			t.Errorf("%s: %d links marked current, want 1:\n%s", tc.name, n, h)
			continue
		}
		at := strings.Index(h, `aria-current="page"`)
		if end := strings.Index(h[at:], "</a>"); end < 0 || !strings.Contains(h[at:at+end+4], tc.want) {
			t.Errorf("%s: the current link is not %s:\n%s", tc.name, tc.want, h)
		}
	}
}

// A key is the URL the browser follows: /orders// keeps one trailing
// slash, a space before the fragment stays in the query, another
// origin's link drops its fragment, and v1_0:guide is a relative path
// (an underscore cannot appear in a scheme). Before the fix an external
// link with a fragment was keyed as a local path (its query escaped),
// and v1_0: read as a scheme.
func TestSectionMenuURLKeyEdgeHrefs(t *testing.T) {
	for href, want := range map[string]string{
		"/orders//":                  "/orders/",
		"?status=open #x":            "/orders/list?status=open%20",
		"https://other.test/y?a b#f": "https://other.test/y?a b",
		"v1_0:guide":                 "/orders/v1_0:guide",
	} {
		if got := sectionMenuURLKey("", "/orders/list?status=open", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
	for p, want := range map[string]bool{
		"https:": true, "web+app:x": true, "a.b-c:x": true, "v1_0:guide": false, "1a:x": false, ":x": false, "/a:b": false,
	} {
		if got := sectionMenuHasScheme(p); got != want {
			t.Errorf("sectionMenuHasScheme(%q) = %v, want %v", p, got, want)
		}
	}
}

// A link urlsafe refuses renders with no href, so it is no current
// page: /a\b ahead of /a/b leaves /a/b the one current link. Before the
// fix the server marked the href-less /a\b and hydration marked /a/b.
func TestSectionMenuSkipsHrefLessLinks(t *testing.T) {
	cfg := SectionMenuConfig{CurrentPath: "/a/b", Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
		{Label: "Backslash", Href: `/a\b`}, {Label: "Slash", Href: "/a/b"},
	}}}}
	resolved, _ := resolveSectionMenuActive(cfg)
	if got, _, _ := activeItem(resolved); got.Label != "Slash" {
		t.Errorf("current link on /a/b = %q, want Slash", got.Label)
	}
}

// sectionMenuOrigin rejects empty hosts, malformed multi-colon authorities,
// non-IPv6 bracketed hosts and zone IDs, and canonicalizes equivalent bracketed
// IPv6 literals so SSR agrees with the browser's URL.origin.
func TestSectionMenuOriginHostValidationAndIPv6(t *testing.T) {
	for _, tc := range []struct {
		scheme, host, want string
	}{
		{"http", ":8080", ""},
		{"http", "example.com:8080:080", ""},
		{"http", "example.com:8080:", ""},
		{"http", "[::1", ""},
		{"http", "::1]", ""},
		{"http", "[127.0.0.1]:8080", ""},
		{"http", "[fe80::1%eth0]:8080", ""},
		{"http", "[0:0:0:0:0:0:0:1]:08080", "http://[::1]:8080"},
		{"http", "[0:0:0:0:0:0:0:1]:0080", "http://[::1]"},
		{"https", "[2001:0db8:0000:0000:0001::1]:0443", "https://[2001:db8::1:0:0:1]"},
		{"http", "127.1:8080", "http://127.0.0.1:8080"},
		{"http", "127%2E0%2E0%2E1:8080", "http://127.0.0.1:8080"},
		{"http", "0x7f.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http", "0177.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http", "2130706433:8080", "http://127.0.0.1:8080"},
		{"http", "127.0.0.1.:8080", "http://127.0.0.1:8080"},
		{"http", "127.0.0.256:8080", ""},
		{"http", "127.0.0.08:8080", ""},
		{"http", "a.1:8080", ""},
	} {
		if got := sectionMenuOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("sectionMenuOrigin(%q, %q) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
	if a, b := sectionMenuOrigin("http", "[::ffff:127.0.0.1]:8080"), sectionMenuOrigin("http", "[::ffff:7f00:1]:8080"); a == "" || a != b {
		t.Errorf("IPv4-mapped IPv6 origins differ: %q vs %q", a, b)
	}

	// Same-scheme relative URLs, special-scheme multi-slash authorities, and IDNA
	// hosts resolve locally to match Chromium's WHATWG URL parser.
	for _, tc := range []struct {
		origin, href, want string
		ext                bool
	}{
		{"http://127.0.0.1:8080", "http:/orders?status=open", "/orders?status=open", false},
		{"http://127.0.0.1:8080", "http:?status=open", "/orders?status=open", false},
		{"http://127.0.0.1:8080", "https:/orders?status=open", "https:/orders?status=open", true},
		{"http://example.com", "http:///example.com/orders", "/orders", false},
		{"http://example.com", "///example.com/orders", "/orders", false},
		{"http://xn--bcher-kva.example", "http://bücher.example/orders", "/orders", false},
		{"http://127.0.0.1", "http://127。1/orders", "/orders", false},
		{"http://example.com", "http:/url://ref", "/url://ref", false},
	} {
		if got, ext := sectionMenuResolve(tc.origin, "/orders", tc.href); got != tc.want || ext != tc.ext {
			t.Errorf("sectionMenuResolve(%q, %q) = (%q, %v), want (%q, %v)", tc.origin, tc.href, got, ext, tc.want, tc.ext)
		}
	}

	// Equivalent IPv6 spellings match during SSR, while a double-port authority does not.
	ipv6Ctx := render.WithRequestOrigin(render.WithRequestQuery(render.WithRequestPath(context.Background(), "/orders"), "status=open"), "http://[::1]:8080")
	ipv6Cfg := SectionMenuConfig{Ctx: ipv6Ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
		{Label: "All", Href: "/orders"},
		{Label: "Open", Href: "http://[0:0:0:0:0:0:0:1]:08080/orders?status=open"},
	}}}}
	if resolved, _ := resolveSectionMenuActive(ipv6Cfg); func() string { g, _, _ := activeItem(resolved); return g.Label }() != "Open" {
		t.Error("expected canonical IPv6 absolute tab to mark Open current")
	}

	badCtx := render.WithRequestOrigin(render.WithRequestQuery(render.WithRequestPath(context.Background(), "/orders"), "status=open"), "http://example.com:8080")
	badCfg := SectionMenuConfig{Ctx: badCtx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
		{Label: "All", Href: "/orders"},
		{Label: "Open", Href: "http://example.com:8080:080/orders?status=open"},
	}}}}
	if resolved, _ := resolveSectionMenuActive(badCfg); func() string { g, _, _ := activeItem(resolved); return g.Label }() != "All" {
		t.Error("expected malformed double-port authority to not mark Open current")
	}
}
