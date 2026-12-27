package gallery

import (
	stdhtml "html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/internal/retired"
)

var (
	formTagRE       = regexp.MustCompile(`(?is)<form\b[^>]*>`)
	formAttrRE      = regexp.MustCompile(`(?is)\s([a-z-]+)="([^"]*)"`)
	demoIDRe        = regexp.MustCompile(`\sid="([^"]*)"`)
	demoRefRe       = regexp.MustCompile(`\s(aria-labelledby|aria-describedby|aria-controls|aria-owns|aria-activedescendant|for|list)="([^"]*)"`)
	classSelectorRe = regexp.MustCompile(`\.(-?[A-Za-z_][A-Za-z0-9_-]*)`)
	docHref         = regexp.MustCompile(`href="(/docs/[^"]*)"`)
	codeDocHref     = regexp.MustCompile(`"(/docs/[^"\s]*)"`)
	openRe          = regexp.MustCompile(`data-cui-open="([^"]*)"`)
	classAttrRe     = regexp.MustCompile(`class="([^"]*)"`)
	uiSelectorRe    = regexp.MustCompile(`\.ui-[A-Za-z0-9_-]+`)
	componentAt     = func(slug string) string { return "/components/" + slug }
)

func TestAccessorsReturnRegisteredValues(t *testing.T) {
	if code := CodeSnippet("metricband"); code == "" {
		t.Error(`CodeSnippet("metricband") returned empty`)
	}
	if code := CodeSnippet("no-such-slug"); code != "" {
		t.Errorf(`CodeSnippet("no-such-slug") = %q, want ""`, code)
	}
	if !IsNoteOnly("datatable") {
		t.Error(`IsNoteOnly("datatable") = false, want true`)
	}
	if IsNoteOnly("no-such-slug") {
		t.Error(`IsNoteOnly("no-such-slug") = true, want false`)
	}
}

func TestAgentsMDHasNoPhantomSymbols(t *testing.T) {
	b, err := os.ReadFile("agents.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "NoteOnlySlugs") {
		t.Error("framework/gallery/agents.md advertises NoteOnlySlugs, which is not exported")
	}
}

func TestAgentsMDAdvertisedAccessorsExist(t *testing.T) {
	if CodeSnippet("modal") == "" {
		t.Error(`CodeSnippet("modal") is empty`)
	}
	if got := PkgForSlug("button"); got != "framework/ui" {
		t.Errorf(`PkgForSlug("button") = %q, want framework/ui`, got)
	}
	if !IsNoteOnly("datatable") {
		t.Error(`IsNoteOnly("datatable") = false`)
	}
	if got := CategorySlug("Buttons & links"); got != "buttons-links" {
		t.Errorf(`CategorySlug("Buttons & links") = %q, want buttons-links`, got)
	}
}

func TestDatePickerDemoDaysMatchTheShownMonth(t *testing.T) {
	for _, month := range []string{"", "2026-11", "2025-06", "not-a-month"} {
		if !DatePickerDemo(month).Days["2026-11-04"].Disabled {
			t.Errorf("month %q: November 4 is not marked full", month)
		}
	}
	if cfg := DatePickerDemo("2026-12"); !cfg.Days["2026-12-04"].Disabled || cfg.Days["2026-11-04"].Disabled {
		t.Error("December's days are not December's")
	}
}

func TestDatePickerDemoDaysCrossGregorianMonth(t *testing.T) {
	ctx := i18n.WithContext(t.Context(), i18n.Locale{Tag: "fa-IR"})
	cfg := DatePickerDemoFor(ctx, "2026-11-22")
	if !cfg.Days["2026-11-22"].Disabled || !cfg.Days["2026-12-04"].Disabled {
		t.Error("the Persian month should mark full nights in both Gregorian months")
	}
	if cfg.Days["2026-11-04"].Disabled || cfg.Days["2026-12-22"].Disabled {
		t.Error("the previous and next Persian months should have no availability entries")
	}
}

func demoFormRoutes(t *testing.T) *router.Router {
	t.Helper()
	routes := router.New()
	MountDemoFormRoute(routes, componentAt)
	return routes
}

func postDemoForm(routes *router.Router, action string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, action, strings.NewReader("email=demo%40example.test&password=example-password"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

func assertDemoPagesPanic(t *testing.T, pages []string) {
	t.Helper()
	for _, page := range pages {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("demo page %q was accepted", page)
				}
			}()
			MountDemoFormRoute(router.New(), func(string) string { return page })
		}()
	}
}

func TestDemoFormsRedirectToDemo(t *testing.T) {
	routes := demoFormRoutes(t)
	posted, wizard := 0, 0
	for _, e := range Catalog {
		p, w := checkCatalogDemoForms(t, routes, e)
		posted += p
		wizard += w
	}
	if posted < 5 {
		t.Fatalf("found %d POST demo forms, want at least 5", posted)
	}
	if wizard != 1 {
		t.Fatalf("found %d host-owned StepWizard POST forms, want 1", wizard)
	}
}

func checkCatalogDemoForms(t *testing.T, routes *router.Router, e Entry) (posted, wizard int) {
	t.Helper()
	for _, tag := range formTagRE.FindAllString(string(e.Demo()), -1) {
		attrs := map[string]string{}
		for _, m := range formAttrRE.FindAllStringSubmatch(tag, -1) {
			attrs[strings.ToLower(m[1])] = stdhtml.UnescapeString(m[2])
		}
		if strings.ToUpper(attrs["method"]) != http.MethodPost {
			continue
		}
		if e.Slug == "stepwizard" && attrs["action"] == "/forms/wizard" {
			wizard++
			continue
		}
		posted++
		action, err := url.Parse(attrs["action"])
		if err != nil {
			t.Fatalf("%s: form action %q: %v", e.Slug, attrs["action"], err)
		}
		base, _ := url.Parse(componentAt(e.Slug))
		if rec := postDemoForm(routes, base.ResolveReference(action).String()); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != componentAt(e.Slug) {
			t.Errorf("%s: form action %q answered %d Location %q, want 303 to %q", e.Slug, attrs["action"], rec.Code, rec.Header().Get("Location"), componentAt(e.Slug))
		}
	}
	return posted, wizard
}

func TestDemoFormRefusesUnknownDemo(t *testing.T) {
	routes := demoFormRoutes(t)
	for _, demo := range []string{"", "no-such-demo", "https://evil.example", "//evil.example", "/components/form"} {
		if rec := postDemoForm(routes, DemoFormPath+"?demo="+demo); rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
			t.Errorf("demo=%q answered %d Location %q, want 404", demo, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestDemoFormRouteRefusesForeignPage(t *testing.T) {
	assertDemoPagesPanic(t, []string{"https://evil.example/x", "//evil.example/x", `/\evil.example`, "components/x", ""})
}

func TestDemosWriteEachIDOnceAndResolveTheirReferences(t *testing.T) {
	for _, g := range Grouped() {
		for _, e := range g.Entries {
			if e.Demo != nil {
				checkDemoIDs(t, e.Slug, string(e.Demo()))
			}
		}
	}
}

func checkDemoIDs(t *testing.T, slug, h string) {
	t.Helper()
	ids := map[string]int{}
	for _, m := range demoIDRe.FindAllStringSubmatch(h, -1) {
		ids[m[1]]++
	}
	for id, n := range ids {
		if n > 1 {
			t.Errorf("%s: id %q is written %d times", slug, id, n)
		}
	}
	for _, m := range demoRefRe.FindAllStringSubmatch(h, -1) {
		for _, ref := range strings.Fields(m[2]) {
			if ids[ref] == 0 {
				t.Errorf("%s: %s names %q, which the demo does not hold", slug, m[1], ref)
			}
		}
	}
}

func TestIconDemoShowsCopyableCatalog(t *testing.T) {
	entry, ok := Lookup("icon")
	if !ok {
		t.Fatal("icon demo missing from catalog")
	}
	got := string(entry.Demo())
	for _, name := range icons.Names() {
		if !strings.Contains(got, `data-icon-name="`+name+`"`) {
			t.Errorf("icon %q is absent from preview", name)
		}
		if !strings.Contains(got, `aria-label="Copy `+name+` icon name"`) || !strings.Contains(got, `data-hui-copy-target="icon-name-`+name+`"`) {
			t.Errorf("icon %q is not a named copy control", name)
		}
	}
	if n := strings.Count(got, `width="24"`); n < len(icons.Names()) {
		t.Errorf("only %d full-size drawings", n)
	}
	if strings.Contains(got, `<style`) || strings.Contains(got, ` style=`) || strings.Contains(got, `<script`) {
		t.Fatal("icon demo requires inline styling or scripts")
	}
	if CodeSnippet("icon") == "" {
		t.Fatal("icon demo has no usage example")
	}
	if !strings.Contains(got, "Sources: ") || !strings.Contains(got, "Feather, commit 3dc050d") || !strings.Contains(got, "Lucide, commit 7faf876") || !strings.Contains(got, "Retrieved October 24 and 25, 2026") {
		t.Fatal("icon demo lost its upstream attribution or retrieval date")
	}
}

func TestIconCatalogSearchAndCategory(t *testing.T) {
	for _, tc := range []struct {
		name, query, category string
		want, absent          []string
	}{
		{"alias", "PENCIL", "", []string{"edit"}, []string{"edit-3", "search"}},
		{"words", "arrow_down", "arrows", []string{"arrow-down", "arrow-down-circle"}, []string{"arrow-up", "chevron-down"}},
		{"category", "", "security", []string{"shield", "key", "lock"}, []string{"search", "folder"}},
		{"combined", "folder", "security", nil, []string{"folder", "shield"}},
		{"unknown category", "folder", "not-a-category", []string{"folder"}, []string{"shield"}},
		{"category words", "security", "", []string{"key", "shield"}, []string{"search"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkIconCatalogCase(t, tc.name, tc.query, tc.category, tc.want, tc.absent)
		})
	}
}

func checkIconCatalogCase(t *testing.T, name, query, category string, want, absent []string) {
	t.Helper()
	got := string(RenderIconCatalog(IconCatalogConfig{Action: "/components/icon", Search: query, Category: category}))
	for _, icon := range want {
		if !strings.Contains(got, `data-icon-name="`+icon+`"`) {
			t.Errorf("missing %q", icon)
		}
	}
	for _, icon := range absent {
		if strings.Contains(got, `data-icon-name="`+icon+`"`) {
			t.Errorf("unexpected %q", icon)
		}
	}
	if !strings.Contains(got, `id="icon-catalog-header"`) || !strings.Contains(got, `method="GET"`) {
		t.Error("missing sticky header or GET form")
	}
	if name == "combined" && !strings.Contains(got, "No icons found") {
		t.Error("missing empty state")
	}
}

func TestImageDemosLinkUIPackage(t *testing.T) {
	for _, slug := range []string{"image", "pipelineimage"} {
		if got := PkgForSlug(slug); got != "framework/ui" {
			t.Errorf("%s API package = %s, want framework/ui", slug, got)
		}
	}
}

func TestCatalogEmitsNoRetiredMarkup(t *testing.T) {
	set := retired.Current()
	for _, e := range Catalog {
		for _, f := range set.Check([]byte(e.Demo())) {
			t.Errorf("catalog entry %q: %s", e.Slug, f.Message())
		}
	}
}

type gateSlot struct{}

func (gateSlot) Render() render.HTML { return render.HTML(`<p>body</p>`) }

func TestWidgetChromeEmitsNoRetiredMarkup(t *testing.T) {
	set := retired.Current()
	for _, pos := range []widget.Position{
		widget.BottomRight, widget.BottomCenter, widget.BottomLeft,
		widget.TopRight, widget.TopCenter, widget.TopLeft,
		widget.Center, widget.Top, widget.Bottom, widget.Edge, widget.EdgeRight,
	} {
		chrome := widget.RenderChrome(&widget.Definition{
			Name: "retired-gate-" + string(pos), Position: pos,
			Slots: []widget.Slot{{Name: "body", Component: gateSlot{}}},
		})
		if chrome == "" {
			t.Fatalf("position %s rendered no chrome", pos)
		}
		for _, f := range set.Check([]byte(chrome)) {
			t.Errorf("widget chrome at %s: %s", pos, f.Message())
		}
	}
}

func TestSheetsSelectNoRetiredClasses(t *testing.T) {
	set, th, checked := retired.Current(), style.DefaultTheme(), 0
	for _, e := range registry.All() {
		if e.StyleFn == nil {
			continue
		}
		checked++
		seen := map[string]bool{}
		for _, m := range classSelectorRe.FindAllStringSubmatch(e.CSSFor(th), -1) {
			if seen[m[1]] {
				continue
			}
			seen[m[1]] = true
			for _, f := range set.Check([]byte(`<i class="` + m[1] + `">`)) {
				t.Errorf("sheet %q selects .%s: %s", e.Name, m[1], f.Message())
			}
		}
	}
	if checked == 0 {
		t.Fatal("no registered sheet was found")
	}
}

func TestSidebarDemoLinksNameDocPages(t *testing.T) {
	var walk func([]ui.SidebarItem)
	walk = func(items []ui.SidebarItem) {
		for _, it := range items {
			walk(it.Children)
			if it.Href != "" {
				checkDocLink(t, it.Href)
			}
		}
	}
	walk(SidebarShowcaseConfig.Items)
}

func checkDocLink(t *testing.T, href string) {
	t.Helper()
	page, anchor, _ := strings.Cut(href, "#")
	slug, ok := strings.CutPrefix(page, "/docs/")
	if !ok {
		t.Errorf("%s: not a /docs/ link", href)
		return
	}
	src, err := os.ReadFile(filepath.Join("..", "docs", "content", slug+".md"))
	if err != nil {
		t.Errorf("%s: no docs page: %v", href, err)
		return
	}
	if anchor != "" && !strings.Contains(string(markdown.RenderHTML(string(src))), `id="`+anchor+`"`) {
		t.Errorf("%s: page has no heading #%s", href, anchor)
	}
}

func TestShowcaseDocLinksNameDocPages(t *testing.T) {
	for _, e := range Catalog {
		var hrefs []string
		for _, m := range docHref.FindAllStringSubmatch(string(e.Demo()), -1) {
			hrefs = append(hrefs, stdhtml.UnescapeString(m[1]))
		}
		for _, m := range codeDocHref.FindAllStringSubmatch(CodeSnippet(e.Slug), -1) {
			hrefs = append(hrefs, m[1])
		}
		for _, href := range hrefs {
			if href != "/docs/" && !strings.HasPrefix(href, "/docs/#") {
				t.Run(e.Slug, func(t *testing.T) { checkDocLink(t, href) })
			}
		}
	}
}

func TestSweepCategorySlugIsLowerDashed(t *testing.T) {
	for in, want := range map[string]string{
		"Buttons & links": "buttons-links", "  Data (additions) ": "data-additions",
		"A--B__C": "a-b-c", "&&": "", "Charts2": "charts2",
	} {
		if got := CategorySlug(in); got != want {
			t.Errorf("CategorySlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSweepGroupedKeepsCatalogOrder(t *testing.T) {
	var firstSeen []string
	for _, e := range Catalog {
		if !slices.Contains(firstSeen, e.Category) {
			firstSeen = append(firstSeen, e.Category)
		}
	}
	if got := Categories(); !slices.Equal(got, firstSeen) {
		t.Fatalf("Categories() = %v, want %v", got, firstSeen)
	}
	for _, g := range Grouped() {
		want := ByCategory(g.Name)
		if len(want) != len(g.Entries) {
			t.Fatalf("group %q has %d entries, ByCategory %d", g.Name, len(g.Entries), len(want))
		}
		for i := range want {
			if want[i].Slug != g.Entries[i].Slug {
				t.Errorf("group %q entry %d = %q, want %q", g.Name, i, g.Entries[i].Slug, want[i].Slug)
			}
		}
	}
	if DemoFor("no-such-slug") != nil || ByCategory("no such category") != nil {
		t.Error("unknown slug/category should return nil")
	}
}

func TestSweepEveryDeleteTriggerOpensAMountedModal(t *testing.T) {
	mounted := map[string]bool{}
	for _, b := range OptimisticDeleteModals() {
		mounted[b.Build().Name] = true
	}
	opened := 0
	for _, m := range openRe.FindAllStringSubmatch(string(RenderOptimisticDeleteDemoFor(InitialOptimisticNotes)), -1) {
		opened++
		if !mounted[m[1]] {
			t.Errorf("trigger opens %q, which OptimisticDeleteModals does not mount", m[1])
		}
	}
	if opened != len(InitialOptimisticNotes)+1 {
		t.Fatalf("found %d delete triggers, want %d", opened, len(InitialOptimisticNotes)+1)
	}
}

func TestSweepEmptyOptimisticListsStillRender(t *testing.T) {
	if RenderOptimisticCreateList(nil) == "" || RenderOptimisticDeleteList(nil) == "" {
		t.Fatal("empty optimistic list renders nothing")
	}
}

type readTrap struct{ read bool }

func (r *readTrap) Read([]byte) (int, error) { r.read = true; return 0, io.EOF }

func TestSweepDemoFormKeepsNothing(t *testing.T) {
	routes := demoFormRoutes(t)
	body := &readTrap{}
	req := httptest.NewRequest(http.MethodPost, DemoFormPath+"?demo=form", body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || body.read {
		t.Fatalf("demo form answered %d read=%v, want 303/false", rec.Code, body.read)
	}
	assertDemoPagesPanic(t, []string{"/x\ny", "/x\x7f", "/x\ty"})
}

func TestSweepGalleryRegistersNoStylesheet(t *testing.T) {
	own := funcPkg(t, CategorySlug)
	for _, e := range registry.All() {
		if e.StyleFn != nil && funcPkg(t, e.StyleFn) == own {
			t.Errorf("sheet %q is defined in framework/gallery", e.Name)
		}
	}
}

func TestDemoFormRouteRefusesControlBytesInTheFragment(t *testing.T) {
	assertDemoPagesPanic(t, []string{"/components/form#x\ny", "/components/form#x\ty", "/components/form#x\x7fy"})
	MountDemoFormRoute(router.New(), func(string) string { return "/components/form#details" })
}

func TestCatalogRendersNoUIClassTokens(t *testing.T) {
	for _, e := range Catalog {
		bad := map[string]bool{}
		for _, m := range classAttrRe.FindAllStringSubmatch(string(e.Demo()), -1) {
			for _, tok := range strings.Fields(m[1]) {
				if strings.HasPrefix(tok, "ui-") {
					bad[tok] = true
				}
			}
		}
		for _, tok := range slices.Sorted(maps.Keys(bad)) {
			t.Errorf("catalog entry %q renders class %q", e.Slug, tok)
		}
	}
}

func TestFrameworkUISheetsSelectNoUIClassTokens(t *testing.T) {
	uiPkg, th, checked := funcPkg(t, ui.Button), style.DefaultTheme(), 0
	for _, e := range registry.All() {
		if e.StyleFn == nil || funcPkg(t, e.StyleFn) != uiPkg {
			continue
		}
		checked++
		if sel := uiSelectorRe.FindString(e.CSSFor(th)); sel != "" {
			t.Errorf("sheet %q selects %q", e.Name, sel)
		}
	}
	if checked == 0 {
		t.Fatal("no framework/ui sheet was found")
	}
}

func funcPkg(t *testing.T, fn any) string {
	t.Helper()
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func {
		t.Fatalf("%v is not a function", fn)
	}
	name := runtime.FuncForPC(v.Pointer()).Name()
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[:i] + "/" + strings.SplitN(name[i+1:], ".", 2)[0]
	}
	return strings.SplitN(name, ".", 2)[0]
}
