package interactive

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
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

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one naming %q", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("panic %v; want %q", r, want)
		}
	}()
	f()
}

func frenchInteractive() context.Context {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", sectionsLabel.Key(), i18n.Message{Text: "Rubriques"})
	cat.Set("fr", filterLabel.Key(), i18n.Message{Text: "Filtrer"})
	cat.Set("fr", noMatches.Key(), i18n.Message{Text: "Aucun résultat"})
	cat.Set("fr", closeLabel.Key(), i18n.Message{Text: "Fermer"})
	cat.Set("fr", menuLabel.Key(), i18n.Message{Text: "Sommaire"})
	return i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
}

func activeLabel(cfg SectionMenuConfig) string {
	resolved, _ := resolveSectionMenuActive(cfg)
	got, _, _ := activeItem(resolved)
	return got.Label
}

func TestSectionMenuRendersLandmarkRailAndTrigger(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())),
		`data-cui-comp="cui-section-menu"`, `<nav`, `aria-label="Documentation sections"`,
		`class="cui-sheet-pill"`, `data-cui-open="docs-section-menu"`, `class="cui-section-menu__rail"`)
}

func TestSectionMenuNoTriggerWithoutDrawerName(t *testing.T) {
	cfg := sampleMenu()
	cfg.DrawerName = ""
	if h := string(SectionMenu(cfg)); strings.Contains(h, "cui-sheet-pill") {
		t.Errorf("no DrawerName should omit trigger:\n%s", h)
	}
}

func TestSectionMenuActiveItemMarked(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())), `aria-current="page"`, "is-active")
}

func TestSectionMenuActiveGroupForcedOpen(t *testing.T) {
	cfg := sampleMenu()
	for i := range cfg.Groups {
		cfg.Groups[i].Collapsed = true
	}
	h := string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	at := strings.Index(h, `cui-section-menu__group-label">Modeling`)
	if !strings.Contains(h[at-200:at], "open") {
		t.Errorf("active group must be open:\n%s", h[at-200:at])
	}
}

func TestSectionMenuCollapsedGroupClosed(t *testing.T) {
	cfg := SectionMenuConfig{DrawerName: "x", Groups: []SectionGroup{{Label: "Closed", Collapsed: true, Items: []SectionItem{{Label: "x", Href: "/x"}}}}}
	drawer := string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	start := strings.Index(drawer, `class="cui-section-menu__group"`)
	if start < 0 || strings.Contains(drawer[start:strings.Index(drawer[start:], ">")+start], "open") {
		t.Errorf("collapsed drawer group should be closed:\n%s", drawer)
	}
	rail := string(SectionMenu(cfg))
	if !strings.Contains(rail, `<div aria-label="Closed" class="cui-section-menu__group" role="group">`) || strings.Contains(rail, "<summary") || strings.Contains(rail, "<details") {
		t.Errorf("rail should render labelled non-disclosure group:\n%s", rail)
	}
}

func TestSectionMenuRailGroupsAreNotDisclosures(t *testing.T) {
	cfg := SectionMenuConfig{Groups: []SectionGroup{{Label: "Docs", Collapsed: true, Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	if rail := string(SectionMenu(cfg)); strings.Contains(rail, "<summary") || strings.Contains(rail, "<details") || !strings.Contains(rail, `role="group"`) {
		t.Fatalf("rail group is a disclosure: %s", rail)
	}
	if sheet := string(sectionMenuDrawerSlot{cfg: cfg}.Render()); !strings.Contains(sheet, "<summary") {
		t.Fatalf("sheet group is not a disclosure: %s", sheet)
	}
}

func TestSectionMenuLeadAndEyebrow(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())), "cui-section-menu__lead", "Overview", "cui-section-menu__eyebrow", ">01<")
}

func TestSectionMenuDrawerIsADismissibleWidget(t *testing.T) {
	def := SectionMenuDrawer(sampleMenu()).Build()
	if def.Position != widget.Bottom || !def.DragDismiss || def.Name != "docs-section-menu" || !def.Backdrop || !def.CloseOnClickOutside || !def.Hidden {
		t.Errorf("drawer widget config mismatch: %+v", def)
	}
	slot := string(sectionMenuDrawerSlot{cfg: sampleMenu()}.Render())
	if def.LabelledBy != "docs-section-menu-title" || !strings.Contains(slot, `id="docs-section-menu-title"`) {
		t.Errorf("dialog labelled by %q", def.LabelledBy)
	}
}

func TestSectionMenuDrawerHasVisibleCloseButton(t *testing.T) {
	assertContainsAll(t, string(sectionMenuDrawerSlot{cfg: sampleMenu()}.Render()), "cui-sheet-head__close", `data-cui-action="close"`)
}

func TestSectionMenuDrawerRequiresName(t *testing.T) {
	defer expectPanic(t, "SectionMenuDrawer without DrawerName")
	cfg := sampleMenu()
	cfg.DrawerName = ""
	SectionMenuDrawer(cfg)
}

func TestDrawerFuncRebuildsKeepsName(t *testing.T) {
	calls := 0
	def := SectionMenuDrawerFunc(func(context.Context) SectionMenuConfig {
		calls++
		cfg := sampleMenu()
		if calls > 1 {
			cfg.DrawerName = "renamed"
			cfg.Groups[0].Items = append(cfg.Groups[0].Items, SectionItem{Label: "Late", Href: "/docs/late"})
		}
		return cfg
	}).Build()
	if def.Name != "docs-section-menu" || len(def.Slots) != 1 {
		t.Fatalf("drawer mount mismatch: name=%q slots=%d", def.Name, len(def.Slots))
	}
	h := string(def.Slots[0].Component.(sectionMenuDrawerSlot).RenderCtx(context.Background()))
	if !strings.Contains(h, `href="/docs/late"`) || !strings.Contains(h, `id="docs-section-menu-title"`) || strings.Contains(h, "renamed") {
		t.Errorf("drawer rebuild mismatch:\n%s", h)
	}
}

func TestSectionMenuCSSScopedRailAndTrigger(t *testing.T) {
	assertContainsAll(t, sectionMenuCSS(style.Theme{}), `[data-cui-comp="cui-section-menu"]`, "@media (min-width: 900px)", "__rail", "prefers-reduced-motion")
}

func TestSectionMenuFillColumnMarksRoot(t *testing.T) {
	if strings.Contains(string(SectionMenu(sampleMenu())), "cui-section-menu--fill") {
		t.Error("default menu carried fill marker")
	}
	cfg := sampleMenu()
	cfg.FillColumn = true
	assertContainsAll(t, string(SectionMenu(cfg)), `class="cui-section-menu cui-section-menu--fill"`)
}

func TestSectionMenuUnknownSwapAtPanics(t *testing.T) {
	defer expectPanic(t, "SwapAt xl")
	cfg := sampleMenu()
	cfg.SwapAt = "xl"
	SectionMenu(cfg)
}

func TestSectionMenuTriggerNamesCurrentPage(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())),
		`<span class="cui-sheet-pill__sr">Sections: </span>`, `<span class="cui-sheet-pill__label">Entities</span>`,
		`<span class="cui-sheet-pill__detail">Modeling</span>`, `aria-haspopup="dialog"`)
	cfg := sampleMenu()
	cfg.Groups[0].Items[0].Active = false
	assertContainsAll(t, string(SectionMenu(cfg)), `<span class="cui-sheet-pill__label">Sections</span><span class="cui-sheet-pill__detail"></span>`)
}

func TestSectionMenuGroupShowsCount(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())), `cui-section-menu__group-label">Modeling</span><span class="cui-section-menu__count">2</span>`)
}

func TestSectionMenuFilterRendersBox(t *testing.T) {
	cfg := sampleMenu()
	if h := string(SectionMenu(cfg)); strings.Contains(h, "cui-section-menu__filter") || strings.Contains(h, "cui-section-menu__empty") {
		t.Errorf("unexpected filter:\n%s", h)
	}
	cfg.Filter = true
	cfg.FilterPlaceholder = "Filter 3 docs"
	for _, h := range []string{string(SectionMenu(cfg)), string(sectionMenuDrawerSlot{cfg: cfg}.Render())} {
		assertContainsAll(t, h, `type="search"`, `placeholder="Filter 3 docs"`, `aria-label="Filter 3 docs"`,
			`<p class="cui-section-menu__empty" hidden="" role="status">No matches</p>`)
	}
	assertContainsAll(t, string(sectionMenuDrawerSlot{cfg: cfg}.Render()), "cui-section-menu--filter")
}

func TestSectionMenuInlineTriggerMarksPill(t *testing.T) {
	if strings.Contains(string(SectionMenu(sampleMenu())), "cui-sheet-pill--inline") {
		t.Error("default pill carried inline marker")
	}
	cfg := sampleMenu()
	cfg.InlineTrigger = true
	assertContainsAll(t, string(SectionMenu(cfg)), "cui-sheet-pill--inline")
}

func TestSectionMenuResolvesActiveFromContextAndOpensSubgroup(t *testing.T) {
	cfg := SectionMenuConfig{
		AriaLabel: "Components", Ctx: render.WithRequestPath(context.Background(), "/components/slider/"),
		Groups: []SectionGroup{{Label: "Components", Href: "/components/", Items: []SectionItem{
			{Subgroup: "Inputs", Label: "TextField", Href: "/components/textfield"},
			{Subgroup: "Choices", Label: "Slider", Href: "/components/slider"},
		}}},
	}
	h := string(SectionMenu(cfg))
	assertContainsAll(t, h, `aria-current="page"`, `data-cui-activelink=""`, `data-cui-scroll-persist="sm:Components"`)
	choicesAt := strings.Index(h, `<summary>Choices</summary>`)
	if choicesAt < 0 {
		t.Fatalf("missing Choices subgroup:\n%s", h)
	}
	assertContainsAll(t, h[max(0, choicesAt-220):choicesAt], `open=""`, `data-hui-disclosure-persist="sm:Components:Components:Choices"`)
	if cfg.Groups[0].Items[1].Active {
		t.Error("SectionMenu mutated caller slice")
	}
	cfg.NoPersist = true
	if h2 := string(SectionMenu(cfg)); strings.Contains(h2, "data-hui-disclosure-persist") || strings.Contains(h2, "data-cui-scroll-persist") {
		t.Errorf("NoPersist emitted persistence attrs:\n%s", h2)
	}
}

func TestSectionMenuActivePathEdgeCases(t *testing.T) {
	if sectionMenuBarePath("/docs/form?tab=1#top") != "/docs/form" || sectionMenuBarePath("/docs/form#frag") != "/docs/form" {
		t.Error("sectionMenuBarePath failed")
	}
	match := sectionMenuMatcher(SectionMenuConfig{}, "/docs/")
	if ok, _ := match("/docs"); !ok {
		t.Error("query-less link should match across trailing slash")
	}
	if ok, _ := match("/docs?x=1"); ok {
		t.Error("link with query matched bare path")
	}
	if ok, _ := sectionMenuMatcher(SectionMenuConfig{}, "")("/docs"); ok {
		t.Error("empty current path matched")
	}
	if m := mapWith(nil, "a", "1"); m["a"] != "1" {
		t.Errorf("mapWith(nil) = %v", m)
	}
	flat := SectionMenuConfig{CurrentPath: "/overview", Groups: []SectionGroup{{Items: []SectionItem{{Label: "Overview", Href: "/overview"}}}}}
	assertContainsAll(t, string(SectionMenu(flat)), `aria-current="page"`)
	if activeLabel(flat) != "Overview" {
		t.Error("activeItem on flat menu failed")
	}
	if SectionMenuDrawerFunc(func(ctx context.Context) SectionMenuConfig {
		return SectionMenuConfig{DrawerName: "test-nav", Ctx: ctx, Groups: []SectionGroup{{Items: []SectionItem{{Label: "A", Href: "/a"}}}}}
	}) == nil {
		t.Fatal("SectionMenuDrawerFunc returned nil")
	}
	slot := sectionMenuDrawerSlot{cfg: SectionMenuConfig{Groups: []SectionGroup{{Items: []SectionItem{{Label: "A", Href: "/a"}}}}}}
	assertContainsAll(t, string(slot.RenderCtx(render.WithRequestPath(context.Background(), "/a"))), `aria-current="page"`)
}

func TestSectionMenuKeysLinksLikeTheBrowser(t *testing.T) {
	items := []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open#details"},
		{Label: "Escaped", Href: "/orders%3Fstatus=open"}, {Label: "Slash", Href: "/docs/a/b"},
		{Label: "Encoded slash", Href: "/docs/a%2Fb"}, {Label: "Café", Href: "/café"},
		{Label: "Pipe", Href: "/a|b%2Fc"}, {Label: "Caret", Href: "/a^b"},
	}
	menu := func(ctx context.Context, current string) SectionMenuConfig {
		return SectionMenuConfig{Ctx: ctx, CurrentPath: current, Groups: []SectionGroup{{Label: "G", Items: items}}}
	}
	req := func(target string) context.Context {
		u := httptest.NewRequest("GET", target, nil).URL
		ctx := render.WithRequestEscapedPath(render.WithRequestPath(context.Background(), u.Path), u.EscapedPath())
		return render.WithRequestQuery(ctx, u.RawQuery)
	}
	for _, tc := range []struct {
		name string
		cfg  SectionMenuConfig
		want string
	}{
		{"fragment on href", menu(nil, "/orders?status=open"), "Open"},
		{"fragment on both", menu(nil, "/orders?status=open#details"), "Open"},
		{"escaped ?", menu(req("/orders%3Fstatus=open"), ""), "Escaped"},
		{"escaped /", menu(req("/docs/a%2Fb"), ""), "Encoded slash"},
		{"plain /", menu(req("/docs/a/b"), ""), "Slash"},
		{"escaped Unicode", menu(req("/caf%C3%A9"), ""), "Café"},
		{"raw Unicode", menu(nil, "/café"), "Café"},
		{"escaped |", menu(req("/a%7Cb%2Fc"), ""), "Pipe"},
		{"escaped ^", menu(req("/a%5Eb"), ""), "Caret"},
		{"raw |", menu(nil, "/a|b%2Fc"), "Pipe"},
		{"raw ^", menu(nil, "/a^b"), "Caret"},
	} {
		if got := activeLabel(tc.cfg); got != tc.want || strings.Count(string(SectionMenu(tc.cfg)), `aria-current="page"`) != 1 {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	for in, want := range map[string]string{
		"/café/": "/caf%C3%A9", "/caf%C3%A9": "/caf%C3%A9", "/a b": "/a%20b", "/a%2Fb": "/a%2Fb",
		`/q"<>`: "/q%22%3C%3E", "/a|b": "/a%7Cb", "/a^b": "/a%5Eb", "/a%7Cb": "/a%7Cb",
	} {
		if got := sectionMenuBarePath(in); got != want {
			t.Errorf("sectionMenuBarePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSectionMenuResolvesHrefsLikeTheBrowser(t *testing.T) {
	items := []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "?status=open"},
		{Label: "Café", Href: "/search?q=café"}, {Label: "Tea", Href: "/search?q=tea"}, {Label: "Here", Href: "/docs/../here"},
	}
	for current, want := range map[string]string{"/orders?status=open": "Open", "/search?q=caf%C3%A9": "Café", "/here": "Here"} {
		if got := activeLabel(SectionMenuConfig{CurrentPath: current, Groups: []SectionGroup{{Label: "G", Items: items}}}); got != want {
			t.Errorf("on %s: got %q want %q", current, got, want)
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

func TestSectionMenuKeysSameOriginHrefsByPath(t *testing.T) {
	origin := sectionMenuRequestOrigin(render.WithRequestOrigin(context.Background(), "https://Example.com:443"))
	if origin != "https://example.com" {
		t.Fatalf("request origin = %q", origin)
	}
	for href, want := range map[string]string{
		"https://example.com/orders?status=open": "/orders?status=open", "HTTPS://EXAMPLE.COM:443/a/../orders": "/orders",
		"//example.com/orders?status=open": "/orders?status=open", "https://example.com": "/", "https://example.com?x=1": "/?x=1",
		"https://user@example.com/orders": "/orders", "http://example.com/orders": "http://example.com/orders",
		"https://example.com:8443/orders": "https://example.com:8443/orders", "https://other.test/orders": "https://other.test/orders",
		"//other.test/orders": "//other.test/orders", "mailto:a@example.com": "mailto:a@example.com",
	} {
		if got := sectionMenuURLKey(origin, "/orders", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
	if sectionMenuURLKey("", "/orders", "https://example.com/orders") != "https://example.com/orders" || sectionMenuOrigin("HTTP", "Example.com:80") != "http://example.com" {
		t.Error("origin fallback mismatch")
	}
}

func TestSectionMenuOriginReadsPortAsNumber(t *testing.T) {
	for _, tc := range []struct{ scheme, host, want string }{
		{"http", "example.com:080", "http://example.com"}, {"https", "example.com:0443", "https://example.com"},
		{"http", "127.0.0.1:08080", "http://127.0.0.1:8080"}, {"http", "example.com:", "http://example.com"},
		{"http", "example.com:443", "http://example.com:443"}, {"http", "[::1]:0080", "http://[::1]"},
		{"http", "[::1]", "http://[::1]"}, {"http", "example.com:65536", ""}, {"http", "example.com:+80", ""},
		{"http", "example.com:8o", ""}, {"http", ":80", ""},
	} {
		if got := sectionMenuOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("sectionMenuOrigin(%s, %s) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
	origin := sectionMenuRequestOrigin(render.WithRequestOrigin(context.Background(), "http://127.0.0.1:8080"))
	if sectionMenuURLKey(origin, "/orders", "http://127.0.0.1:08080/orders?status=open") != "/orders?status=open" ||
		sectionMenuURLKey(origin, "/orders", "http://127.0.0.1:99999/orders") != "http://127.0.0.1:99999/orders" {
		t.Error("port URLKey mismatch")
	}
}

func TestSectionMenuMarksSameOriginAbsoluteTab(t *testing.T) {
	ctx := render.WithRequestQuery(render.WithRequestPath(render.WithRequestOrigin(context.Background(), "http://127.0.0.1:8080"), "/orders"), "status=open")
	for open, want := range map[string]string{"http://127.0.0.1:8080/orders?status=open": "Open", "//127.0.0.1:8080/orders?status=open": "All"} {
		cfg := SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: open}}}}}
		if got := activeLabel(cfg); got != want {
			t.Errorf("%s: got %q want %s", open, got, want)
		}
	}
}

func TestSectionMenuFragmentQuestionIsNoQuery(t *testing.T) {
	cfg := SectionMenuConfig{CurrentPath: "/orders?page=2", Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
		{Label: "Details", Href: "/orders#details?spec"}, {Label: "Ask", Href: "/ask"},
	}}}}
	if got := activeLabel(cfg); got != "Details" {
		t.Errorf("got %q, want Details", got)
	}
}

func TestSectionMenuMarksOnlyTheExactQueryTab(t *testing.T) {
	tabs := func(current string) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: current, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}, {Label: "Customers", Href: "/customers"},
		}}}}
	}
	for _, tc := range []struct{ path, want string }{
		{"/orders?status=open", "Open"}, {"/orders", "All"}, {"/orders/", "All"}, {"/orders?page=2", ""}, {"/customers?page=2", "Customers"},
	} {
		if h := string(SectionMenu(tabs(tc.path))); strings.Count(h, `aria-current="page"`) > 1 {
			t.Errorf("%s: multiple current links", tc.path)
		}
		if got := activeLabel(tabs(tc.path)); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.path, got, tc.want)
		}
	}
	plain := SectionMenuConfig{CurrentPath: "/ask?page=2", Groups: []SectionGroup{{Items: []SectionItem{{Label: "Ask", Href: "/ask"}}}}}
	if resolved, _ := resolveSectionMenuActive(plain); !resolved.Groups[0].Items[0].Active {
		t.Error("query-less link lost current on query state")
	}
	grouped := SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
		{Label: "All orders", Href: "/orders", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
		{Label: "Filters", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
	}}
	if strings.Count(string(SectionMenu(grouped)), `aria-current="page"`) != 1 {
		t.Error("group label and query tab both marked current")
	}
}

func TestSectionMenuReadsTheRequestQuery(t *testing.T) {
	for _, tc := range []struct{ path, query, want string }{
		{"/orders", "status=open", "Open"}, {"/orders", "page=2", ""}, {"/orders", "", "All"},
	} {
		ctx := render.WithRequestQuery(render.WithRequestPath(context.Background(), tc.path), tc.query)
		cfg := SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"},
		}}}}
		if got := activeLabel(cfg); got != tc.want || strings.Count(string(SectionMenu(cfg)), `aria-current="page"`) > 1 {
			t.Errorf("%s?%s: got %q want %q", tc.path, tc.query, got, tc.want)
		}
	}
}

func TestSectionMenuHeadingYieldsToAnyItem(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  SectionMenuConfig
		want string
	}{
		{"heading and item, one group", SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}, `>Open</a>`},
		{"heading before later item", SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
			{Label: "Filters", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}, `>Open</a>`},
		{"two headings", SectionMenuConfig{CurrentPath: "/orders", Groups: []SectionGroup{
			{Label: "First", Href: "/orders", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
			{Label: "Second", Href: "/orders/", Items: []SectionItem{{Label: "Docs", Href: "/docs"}}},
		}}, `>First</a>`},
	} {
		h := string(SectionMenu(tc.cfg))
		at := strings.Index(h, `aria-current="page"`)
		end := strings.Index(h[max(0, at):], "</a>")
		if strings.Count(h, `aria-current="page"`) != 1 || at < 0 || end < 0 || !strings.Contains(h[at:at+end+4], tc.want) {
			t.Errorf("%s: current link not %s:\n%s", tc.name, tc.want, h)
		}
	}
}

func TestSectionMenuURLKeyEdgeHrefs(t *testing.T) {
	for href, want := range map[string]string{
		"/orders//": "/orders/", "?status=open #x": "/orders/list?status=open%20",
		"https://other.test/y?a b#f": "https://other.test/y?a b", "v1_0:guide": "/orders/v1_0:guide",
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

func TestSectionMenuSkipsHrefLessLinks(t *testing.T) {
	cfg := SectionMenuConfig{CurrentPath: "/a/b", Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
		{Label: "Backslash", Href: `/a\b`}, {Label: "Slash", Href: "/a/b"},
	}}}}
	if got := activeLabel(cfg); got != "Slash" {
		t.Errorf("got %q, want Slash", got)
	}
}

func TestSectionMenuOriginHostValidationAndIPv6(t *testing.T) {
	for _, tc := range []struct{ scheme, host, want string }{
		{"http", ":8080", ""}, {"http", "example.com:8080:080", ""}, {"http", "example.com:8080:", ""},
		{"http", "[::1", ""}, {"http", "::1]", ""}, {"http", "[127.0.0.1]:8080", ""}, {"http", "[fe80::1%eth0]:8080", ""},
		{"http", "[0:0:0:0:0:0:0:1]:08080", "http://[::1]:8080"}, {"http", "[0:0:0:0:0:0:0:1]:0080", "http://[::1]"},
		{"https", "[2001:0db8:0000:0000:0001::1]:0443", "https://[2001:db8::1:0:0:1]"},
		{"http", "127.1:8080", "http://127.0.0.1:8080"}, {"http", "127%2E0%2E0%2E1:8080", "http://127.0.0.1:8080"},
		{"http", "0x7f.0.0.1:8080", "http://127.0.0.1:8080"}, {"http", "0177.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http", "2130706433:8080", "http://127.0.0.1:8080"}, {"http", "127.0.0.1.:8080", "http://127.0.0.1:8080"},
		{"http", "127.0.0.256:8080", ""}, {"http", "127.0.0.08:8080", ""}, {"http", "a.1:8080", ""},
	} {
		if got := sectionMenuOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("sectionMenuOrigin(%q, %q) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
	if a, b := sectionMenuOrigin("http", "[::ffff:127.0.0.1]:8080"), sectionMenuOrigin("http", "[::ffff:7f00:1]:8080"); a == "" || a != b {
		t.Errorf("IPv4-mapped IPv6 origins differ: %q vs %q", a, b)
	}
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
	ipv6Ctx := render.WithRequestOrigin(render.WithRequestQuery(render.WithRequestPath(context.Background(), "/orders"), "status=open"), "http://[::1]:8080")
	if activeLabel(SectionMenuConfig{Ctx: ipv6Ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "http://[0:0:0:0:0:0:0:1]:08080/orders?status=open"},
	}}}}) != "Open" {
		t.Error("canonical IPv6 absolute tab did not match Open")
	}
	badCtx := render.WithRequestOrigin(render.WithRequestQuery(render.WithRequestPath(context.Background(), "/orders"), "status=open"), "http://example.com:8080")
	if activeLabel(SectionMenuConfig{Ctx: badCtx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "http://example.com:8080:080/orders?status=open"},
	}}}}) != "All" {
		t.Error("malformed double-port authority matched Open")
	}
}

func TestSectionMenuSpeaksCtx(t *testing.T) {
	cfg := SectionMenuConfig{Filter: true, Groups: []SectionGroup{{Label: "Docs", Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	assertContainsAll(t, string(SectionMenu(cfg)), "Sections", "Filter", "No matches")
	cfg.Ctx = frenchInteractive()
	assertContainsAll(t, string(SectionMenu(cfg)), "Rubriques", "Filtrer", "Aucun résultat")
}

func TestSectionMenuDefaultLabelSpeaksCtx(t *testing.T) {
	cfg := SectionMenuConfig{DrawerName: "docs-nav", Groups: []SectionGroup{{Label: "Docs", Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	assertContainsAll(t, string(SectionMenu(cfg))+string(sectionMenuDrawerSlot{cfg: cfg}.Render()), ">Menu<")
	cfg.Ctx = frenchInteractive()
	fr := string(SectionMenu(cfg)) + string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	if strings.Contains(fr, "Menu") || strings.Count(fr, "Sommaire") < 2 {
		t.Errorf("French default label mismatch:\n%s", fr)
	}
}

func TestSectionMenuSheetSpeaksTheRequestLocale(t *testing.T) {
	cfg := SectionMenuConfig{DrawerName: "docs-nav", Groups: []SectionGroup{{Label: "Docs", Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	assertContainsAll(t, string(sectionMenuDrawerSlot{cfg: cfg}.RenderCtx(frenchInteractive())), "Sommaire")
}

func TestPhoneSheetCloseSpeaksCtx(t *testing.T) {
	cfg := PhoneSheetConfig{ID: "s", Title: "Menu"}
	assertContainsAll(t, string(PhoneSheet(cfg, render.Text("body"))), `aria-label="Close"`)
	cfg.Ctx = frenchInteractive()
	assertContainsAll(t, string(PhoneSheet(cfg, render.Text("body"))), `aria-label="Fermer"`)
}

func TestSheetPillNeedsName(t *testing.T) {
	mustPanic(t, "requires Name", func() { SheetPill(SheetPillConfig{Opens: "w"}) })
}

func TestSheetPillNeedsOneOpener(t *testing.T) {
	mustPanic(t, "exactly one", func() { SheetPill(SheetPillConfig{Name: "Menu"}) })
	mustPanic(t, "exactly one", func() { SheetPill(SheetPillConfig{Name: "Menu", Opens: "w", Popover: "p"}) })
}

func TestSheetPillOpensWidgetOrPopover(t *testing.T) {
	if w := string(SheetPill(SheetPillConfig{Name: "Menu", Opens: "nav-sheet"})); !strings.Contains(w, `data-cui-open="nav-sheet"`) || strings.Contains(w, "popovertarget") {
		t.Errorf("Opens mismatch:\n%s", w)
	}
	if p := string(SheetPill(SheetPillConfig{Name: "Menu", Popover: "toc-sheet"})); !strings.Contains(p, `popovertarget="toc-sheet"`) || strings.Contains(p, "data-cui-open") {
		t.Errorf("Popover mismatch:\n%s", p)
	}
}

func TestSheetPillLabelFallsBackToName(t *testing.T) {
	assertContainsAll(t, string(SheetPill(SheetPillConfig{Name: "On this page", Popover: "p"})),
		`<span class="cui-sheet-pill__sr">On this page: </span>`,
		`<span class="cui-sheet-pill__label">On this page</span>`,
		`<span class="cui-sheet-pill__detail"></span>`)
}

func TestSheetPillInlineOrBar(t *testing.T) {
	mustPanic(t, "Inline and Bar are exclusive", func() { SheetPill(SheetPillConfig{Name: "Menu", Popover: "p", Inline: true, Bar: true}) })
}

func TestPhoneSheetTopMarksBarAndSheet(t *testing.T) {
	assertContainsAll(t, string(PhoneSheet(PhoneSheetConfig{ID: "toc-sheet", Title: "On this page", Top: true}, "<ol></ol>")),
		`class="cui-phone-sheet cui-phone-sheet--top"`, `class="cui-sheet-pill cui-sheet-pill--bar"`)
}

func TestSheetPillUnknownSwapPanics(t *testing.T) {
	mustPanic(t, "SheetPill unknown SwapAt", func() { SheetPill(SheetPillConfig{Name: "Menu", Opens: "w", SwapAt: "xl"}) })
}

func TestSheetPillCSSPerSwap(t *testing.T) {
	assertContainsAll(t, sheetPillCSS(style.Theme{}),
		"@media (min-width: 900px) {\n  [data-cui-comp=\"cui-sheet-pill\"]:where(:not(.cui-sheet-pill--swap-md, .cui-sheet-pill--swap-lg)) { display: none; }",
		"@media (min-width: 48rem) {\n  [data-cui-comp=\"cui-sheet-pill\"]:where(.cui-sheet-pill--swap-md) { display: none; }",
		"@media (max-width: 63.99rem) {\n  body:has([data-cui-comp=\"cui-sheet-pill\"]:where(.cui-sheet-pill--swap-lg):not(.cui-sheet-pill--inline, .cui-sheet-pill--bar))",
		`:root:has([data-cui-comp="cui-sheet-pill"]:where(.cui-sheet-pill--swap-lg).cui-sheet-pill--bar) { --ui-sheet-bar-offset:`)
}

func TestPhoneSheetNeedsIDAndTitle(t *testing.T) {
	mustPanic(t, "requires ID", func() { PhoneSheet(PhoneSheetConfig{Title: "T"}, "") })
	mustPanic(t, "requires Title", func() { PhoneSheet(PhoneSheetConfig{ID: "s"}, "") })
}

func TestPhoneSheetWiresPillToPopover(t *testing.T) {
	assertContainsAll(t, string(PhoneSheet(PhoneSheetConfig{ID: "toc-sheet", Title: "On this page", SwapAt: SwapMD}, "<ol></ol>")),
		`class="cui-phone-sheet cui-phone-sheet--swap-md"`, `class="cui-sheet-pill cui-sheet-pill--swap-md"`,
		`popovertarget="toc-sheet"`, `aria-labelledby="toc-sheet-title" class="cui-phone-sheet__sheet" id="toc-sheet" popover="auto" role="dialog"`,
		`<span class="cui-sheet-head__title" id="toc-sheet-title">On this page</span>`,
		`popovertarget="toc-sheet" popovertargetaction="hide"`, `<div class="cui-phone-sheet__body"><ol></ol></div>`)
}

func TestPhoneSheetCSSFlowsAboveSwap(t *testing.T) {
	assertContainsAll(t, phoneSheetCSS(style.Theme{}),
		"@media (min-width: 48rem) {\n  [data-cui-comp=\"cui-phone-sheet\"]:where(.cui-phone-sheet--swap-md) .cui-phone-sheet__sheet,\n  [data-cui-comp=\"cui-phone-sheet\"]:where(.cui-phone-sheet--swap-md) .cui-phone-sheet__body { display: contents; }")
}

func TestPhoneSheetClosesAtOnceWithoutOverlay(t *testing.T) {
	css := phoneSheetCSS(style.Theme{})
	want := "@supports not (overlay: auto) {\n  [data-cui-comp=\"cui-phone-sheet\"] .cui-phone-sheet__sheet:not(:popover-open),\n  [data-cui-comp=\"cui-phone-sheet\"].cui-phone-sheet--top .cui-phone-sheet__sheet:not(:popover-open) { transition: none; }\n}"
	i := strings.Index(css, want)
	if i < 0 || strings.LastIndex(css, `.cui-phone-sheet--top .cui-phone-sheet__sheet {`) > i {
		t.Fatalf("overlay fallback rule missing or outweighed:\n%s", css)
	}
}
