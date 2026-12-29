package desktopui_test

import (
	"context"
	"strings"
	"testing"

	desktopui "github.com/DonaldMurillo/gofastr/battery/desktop/ui"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// FloatingToolbar composes ui.Toolbar (semantics, groups, runtime
// behavior unchanged) inside the glass capsule. The framework toolbar
// keeps its own marker; the wrapper only adds the surface.
func TestFloatingToolbarComposesUIToolbar(t *testing.T) {
	out := string(desktopui.FloatingToolbar(ui.ToolbarConfig{
		Label:  "Timer actions",
		Groups: []ui.ToolbarGroup{{Children: []render.HTML{plain(`<button>Start</button>`)}}},
	}))
	for _, w := range []string{
		`data-cui-comp="desktopui-floating-toolbar"`,
		`data-cui-comp="ui-toolbar"`,
		`role="group"`,
		`aria-label="Timer actions"`,
		`data-cui-comp="desktopui-glass"`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("floating toolbar missing %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Errorf("floating toolbar must not emit an inline style:\n%s", out)
	}
}

// The capsule override beats ui-toolbar's own chrome at higher
// specificity, and the wrapper floats at the sticky layer.
func TestFloatingToolbarCSS(t *testing.T) {
	css := componentCSS(t, "desktopui-floating-toolbar")
	for _, w := range []string{
		`[data-cui-comp="desktopui-floating-toolbar"] {`,
		"position: sticky",
		"var(--z-sticky",
		`[data-cui-comp="desktopui-floating-toolbar"] [data-cui-comp="ui-toolbar"]`,
		"background: transparent",
		"border: none",
		"border-radius: var(--radii-full",
	} {
		if !strings.Contains(css, w) {
			t.Errorf("floating toolbar CSS missing %q:\n%s", w, css)
		}
	}
}

// Inspector is a labelled glass side panel composing ui.DetailList.
func TestInspectorComposesDetailList(t *testing.T) {
	out := string(desktopui.Inspector(desktopui.InspectorConfig{
		Label: "Task details",
		Title: "Write the brief",
		Items: []ui.DetailItem{
			{Label: "Phase", Value: render.Text("Work")},
		},
	}))
	for _, w := range []string{
		`data-cui-comp="desktopui-inspector"`,
		`data-cui-comp="desktopui-glass"`,
		`role="region"`,
		`aria-label="Task details"`,
		`>Write the brief</h2>`,
		`data-cui-comp="ui-detail-list"`,
		`<dt`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("inspector missing %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Errorf("inspector must not emit an inline style:\n%s", out)
	}
}

// Inspector requires a Label: an unnamed region is a landmark nobody
// can navigate.
func TestInspectorRequiresLabel(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Inspector with empty Label must panic")
		}
	}()
	_ = desktopui.Inspector(desktopui.InspectorConfig{})
}

// Sheet renders the thick-glass dialog surface: one glass element, a
// labelled header, the body, an optional footer. The preset widget
// chrome paints its own opaque panel, so hosts wanting the glass look
// pass Sheet as the widget Skeleton, not as slot content under the
// default chrome.
func TestSheetSurface(t *testing.T) {
	out := string(desktopui.Sheet(desktopui.SheetConfig{
		Title:  "Discard draft?",
		Footer: plain(`<button>Discard</button>`),
	}, plain(`<p>The draft is unsaved.</p>`)))
	for _, w := range []string{
		`data-cui-comp="desktopui-sheet"`,
		`data-cui-comp="desktopui-glass"`,
		`desktopui-glass--thick`,
		`role="dialog"`,
		`aria-label="Discard draft?"`,
		`>Discard draft?</h2>`,
		`The draft is unsaved.`,
		`desktopui-sheet__footer`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("sheet missing %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Errorf("sheet must not emit an inline style:\n%s", out)
	}
}

func TestSheetRequiresTitle(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Sheet with empty Title must panic")
		}
	}()
	_ = desktopui.Sheet(desktopui.SheetConfig{}, plain("x"))
}

// Popover is the compact thick-glass surface: dialog role, tighter
// padding, capped width.
func TestPopoverSurface(t *testing.T) {
	out := string(desktopui.Popover(desktopui.PopoverConfig{
		Title: "Quick actions",
	}, plain(`<p>Pick one.</p>`)))
	for _, w := range []string{
		`data-cui-comp="desktopui-popover"`,
		`desktopui-glass--thick`,
		`role="dialog"`,
		`aria-label="Quick actions"`,
		`Pick one.`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("popover missing %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Errorf("popover must not emit an inline style:\n%s", out)
	}
}

// Both overlay surfaces inherit the glass accessibility rules (opaque
// under reduce-transparency) through the shared glass class; their own
// sheets add only structure and sizing.
func TestOverlayCSSAddsStructure(t *testing.T) {
	for _, name := range []string{"desktopui-sheet", "desktopui-popover"} {
		css := componentCSS(t, name)
		if !strings.Contains(css, "max-inline-size") {
			t.Errorf("%s CSS missing the width cap:\n%s", name, css)
		}
	}
	popoverCSS := componentCSS(t, "desktopui-popover")
	if !strings.Contains(popoverCSS, "--desktop-popover-width") {
		t.Errorf("popover CSS missing its width knob:\n%s", popoverCSS)
	}
}

// InspectorSplit puts the inspector in the trailing column at its own
// width beside a content column that takes the rest, wrapping below
// only when the content would drop under 20rem.
func TestInspectorSplitTrailingColumn(t *testing.T) {
	out := string(desktopui.InspectorSplit(plain(`<p>body</p>`), plain(`<aside>facts</aside>`)))
	body := strings.Index(out, "<p>body</p>")
	facts := strings.Index(out, "<aside>facts</aside>")
	if !strings.Contains(out, `data-cui-comp="desktopui-inspector-split"`) || body < 0 || facts < body {
		t.Fatalf("split must render content then inspector under its marker:\n%s", out)
	}
	if strings.Contains(out, "style=") {
		t.Errorf("split must not emit an inline style:\n%s", out)
	}
	css := componentCSS(t, "desktopui-inspector-split")
	for _, w := range []string{
		"flex: 1 1 20rem;",
		"flex: 0 0 var(--desktop-inspector-width, 260px);",
		"flex-wrap: wrap;",
	} {
		if !strings.Contains(css, w) {
			t.Errorf("split CSS missing %q:\n%s", w, css)
		}
	}
}

// Each glass panel's rule must match the element WrapHTML marks: the
// marker lands on the panel itself, so a descendant selector left the
// inspector (and the sheet and popover) unpadded, its rows running
// into the glass edge.
func TestPanelRulesMatchMarkedElement(t *testing.T) {
	cases := []struct{ name, out string }{
		{"inspector", string(desktopui.Inspector(desktopui.InspectorConfig{Label: "Facts"}))},
		{"sheet", string(desktopui.Sheet(desktopui.SheetConfig{Title: "Discard?"}))},
		{"popover", string(desktopui.Popover(desktopui.PopoverConfig{Title: "More"}))},
	}
	for _, c := range cases {
		marker := `data-cui-comp="desktopui-` + c.name + `"`
		i := strings.Index(c.out, marker)
		if i < 0 {
			t.Fatalf("%s: no marker:\n%s", c.name, c.out)
		}
		tag := c.out[strings.LastIndex(c.out[:i], "<"):i]
		if !strings.Contains(tag, `class="desktopui-`+c.name+`"`) {
			t.Fatalf("%s: marker is not on the panel element:\n%s", c.name, c.out)
		}
		css := componentCSS(t, "desktopui-"+c.name)
		if !strings.Contains(css, `[data-cui-comp="desktopui-`+c.name+`"].desktopui-`+c.name+` {`) {
			t.Errorf("%s: panel rule does not target the marked element:\n%s", c.name, css)
		}
	}
}

// The inspector caps the DetailList label column: the page default
// grows it to 13rem, which wrapped every value in a 260px panel.
func TestInspectorCapsDetailLabelColumn(t *testing.T) {
	css := componentCSS(t, "desktopui-inspector")
	if !strings.Contains(css, "--ui-detail-list-label-track: minmax(4rem, 6rem);") {
		t.Errorf("inspector does not cap the detail label column:\n%s", css)
	}
}

// The demo page: one screen through the real host pipeline (framework
// App, uihost mount, desktop theme, desktop layout), rendering every
// desktop component. This is the bundle proof: when a page uses the
// components, their registered styles are served.
type demoScreen struct{}

func (s *demoScreen) ScreenTitle(ctx context.Context) string { return "Desktop UI demo" }
func (s *demoScreen) ScreenDescription(ctx context.Context) string {
	return "Every desktop component on one page"
}

func (s *demoScreen) Render() render.HTML {
	return ui.Stack(ui.StackConfig{}, []render.HTML{
		desktopui.FloatingToolbar(ui.ToolbarConfig{
			Label:  "Demo actions",
			Groups: []ui.ToolbarGroup{{Children: []render.HTML{plain(`<button>Start</button>`)}}},
		}),
		desktopui.Inspector(desktopui.InspectorConfig{
			Label: "Demo inspector",
			Title: "Selection",
			Items: []ui.DetailItem{{Label: "Phase", Value: render.Text("Work")}},
		}),
		desktopui.Sheet(desktopui.SheetConfig{Title: "Discard draft?"},
			plain(`<p>The draft is unsaved.</p>`)),
		desktopui.Popover(desktopui.PopoverConfig{Title: "Quick actions"},
			plain(`<p>Pick one.</p>`)),
	}...)
}

// demoApp assembles the framework App the way a host does: the theme on
// the UI app, screens registered with the desktop layout, uihost
// mounted, everything behind the in-memory harness.
func demoApp(t *testing.T) *framework.TestApp {
	t.Helper()
	site := appui.NewApp("desktop-ui-demo")
	site.WithTheme(desktopui.ThemeFor("darwin"))
	sidebar := appui.NewStaticComponent(desktopui.SourceList(desktopui.SourceListConfig{
		Sections: []desktopui.SourceSection{{
			Title: "Views",
			Items: []desktopui.SourceItem{{Label: "Demo", Href: "/"}},
		}},
	}))
	site.Register("/", &demoScreen{}, desktopui.Layout(sidebar))
	host := uihost.New(site)
	return framework.TestHarness(t, framework.NewUIHostApp(host,
		framework.WithConfig(framework.AppConfig{Name: "desktop-ui-demo"})))
}

// A page that uses the desktop components gets their stylesheets: the
// page links every used component (plus the LoadAlways layout sheet),
// and the linked CSS serves the real rules, not an empty shell.
func TestDemoPageBundlesDesktopStyles(t *testing.T) {
	ta := demoApp(t)
	body := ta.Get("/").Body()

	// The page rendered through the desktop layout with the sidebar.
	for _, w := range []string{
		`data-cui-layout="desktop"`,
		`data-cui-comp="desktopui-sourcelist"`,
		`data-cui-comp="desktopui-glass"`,
		`data-cui-comp="desktopui-floating-toolbar"`,
		`data-cui-comp="desktopui-inspector"`,
		`data-cui-comp="desktopui-sheet"`,
		`data-cui-comp="desktopui-popover"`,
	} {
		if !strings.Contains(body, w) {
			t.Errorf("demo page missing %q", w)
		}
	}

	// Every used component's stylesheet is linked: multi-component
	// pages take the single comp-bundle.css?names=… link (the desktop
	// components all appear in its names list), single-component pages
	// take per-component links. Either form must name every component
	// the page used, plus the eager layout sheet no marker names.
	for _, name := range []string{
		"desktopui-layout",
		"desktopui-sourcelist",
		"desktopui-glass",
		"desktopui-floating-toolbar",
		"desktopui-inspector",
		"desktopui-sheet",
		"desktopui-popover",
	} {
		if !strings.Contains(body, name+".css") && !bundleLists(body, name) {
			t.Errorf("demo page does not link %s.css:\n%s", name, excerptLinks(body))
		}
	}

	// The linked component CSS serves the real rules under the desktop
	// theme: the layout's zone knobs, the glass recipe, the source
	// list's capsule.
	layoutCSS := ta.Get("/__gofastr/comp/desktopui-layout.css").Body()
	for _, w := range []string{
		"--desktop-sidebar-top-inset: 52px;",
		"background-color: transparent",
	} {
		if !strings.Contains(layoutCSS, minify.ServedCSS(w)) {
			t.Errorf("served desktopui-layout.css missing %q:\n%s", w, layoutCSS)
		}
	}
	glassCSS := ta.Get("/__gofastr/comp/desktopui-glass.css").Body()
	if !strings.Contains(glassCSS, "backdrop-filter:") {
		t.Errorf("served desktopui-glass.css missing the blur recipe:\n%s", glassCSS)
	}
	listCSS := ta.Get("/__gofastr/comp/desktopui-sourcelist.css").Body()
	if !strings.Contains(listCSS, minify.ServedCSS("--desktop-sourcelist-row: 28px")) {
		t.Errorf("served desktopui-sourcelist.css missing the native row metric:\n%s", listCSS)
	}

	// app.css carries the desktop theme's :root tokens, the applied
	// theme proving itself through the host pipeline.
	appCSS := ta.Get("/__gofastr/app.css").Body()
	for _, w := range []string{
		"--text-base: 13px;",
		"--font-body: -apple-system, system-ui, ui-sans-serif, sans-serif;",
		"--color-accent: #007AFF;",
	} {
		if !strings.Contains(appCSS, minify.ServedCSS(w)) {
			t.Errorf("app.css missing the desktop token %q", w)
		}
	}
}

// bundleLists reports whether the page's comp-bundle link names the
// component.
func bundleLists(body, name string) bool {
	i := strings.Index(body, "data-cui-bundle=\"")
	if i == -1 {
		return false
	}
	rest := body[i+len(`data-cui-bundle="`):]
	j := strings.Index(rest, "\"")
	if j == -1 {
		return false
	}
	for _, n := range strings.Split(rest[:j], ",") {
		if n == name {
			return true
		}
	}
	return false
}

// excerptLinks lists the stylesheet links for a failure message.
func excerptLinks(body string) string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, ".css") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return strings.Join(out, "\n")
}

// Glass renders its children inside the marker with the thick modifier
// only when asked, and never emits an inline style.
func TestGlassRendersMarkerAndVariant(t *testing.T) {
	out := string(desktopui.Glass(desktopui.GlassConfig{}, plain("<p>hi</p>")))
	if !strings.Contains(out, `data-cui-comp="desktopui-glass"`) {
		t.Errorf("missing glass marker:\n%s", out)
	}
	if strings.Contains(out, "desktopui-glass--thick") {
		t.Errorf("thin glass carries the thick modifier:\n%s", out)
	}
	if strings.Contains(out, "style=") {
		t.Errorf("glass must not emit an inline style:\n%s", out)
	}

	thick := string(desktopui.Glass(desktopui.GlassConfig{Thick: true}, plain("<p>hi</p>")))
	if !strings.Contains(thick, `data-cui-comp="desktopui-glass"`) || !strings.Contains(thick, "desktopui-glass--thick") {
		t.Errorf("thick glass missing marker or modifier:\n%s", thick)
	}
}

// The glass CSS is the honest recipe from the plan: blur + saturate
// (never an SVG reference filter, WebKit bug 245510), a translucent
// fill, and a 1px inset rim highlight. Both the prefixed and
// unprefixed backdrop-filter spellings ship (unprefixed since Safari
// 18, prefixed since 9).
func TestGlassCSSRecipe(t *testing.T) {
	css := componentCSS(t, "desktopui-glass")
	for _, w := range []string{
		"backdrop-filter:",
		"-webkit-backdrop-filter:",
		"saturate(",
		"blur(",
		"box-shadow: inset 0 0 0 var(--stroke-thin, 1px)",
	} {
		if !strings.Contains(css, w) {
			t.Errorf("glass CSS missing %q:\n%s", w, css)
		}
	}
	if strings.Contains(css, "url(#") {
		t.Errorf("glass CSS must not reference an SVG filter (WebKit bug 245510):\n%s", css)
	}
	if strings.Contains(css, "feDisplacementMap") {
		t.Errorf("glass CSS must not use displacement:\n%s", css)
	}
}

// Under html.desktop-reduce-transparency the surface is opaque Surface
// with no filter; under html.desktop-inactive the fill flattens and the
// accent dims to TextMuted. The runtime module sets those classes; the
// CSS only reads them.
func TestGlassAccessibilityAndInactiveRules(t *testing.T) {
	css := componentCSS(t, "desktopui-glass")
	for _, w := range []string{
		"html.desktop-reduce-transparency",
		"backdrop-filter: none",
		"html.desktop-inactive",
		"--color-accent: var(--color-text-muted",
	} {
		if !strings.Contains(css, w) {
			t.Errorf("glass CSS missing %q:\n%s", w, css)
		}
	}
}

// componentCSS builds one registered component's stylesheet under the
// desktop theme, the same way the host's /__gofastr/comp/<name>.css
// endpoint does.
func componentCSS(t *testing.T, name string) string {
	t.Helper()
	e, ok := registry.Lookup(name)
	if !ok {
		t.Fatalf("component %q is not registered", name)
	}
	return e.CSSFor(desktopui.ThemeFor("darwin"))
}

func plain(s string) render.HTML { return render.HTML(s) }

// Glass carries a hairline edge and a drop shadow on both weights:
// over a flat page the blur has nothing to show, and without them the
// floating toolbar read as a bare button and the inspector as loose
// rows (the 2026-09-22 captures).
func TestGlassHasEdgeOverFlatContent(t *testing.T) {
	css := componentCSS(t, "desktopui-glass")
	edge := "0 0 0 calc(var(--stroke-thin, 1px) / 2) color-mix(in oklab, var(--color-text, #000000) 14%, transparent)"
	if n := strings.Count(css, edge); n != 2 {
		t.Errorf("glass hairline edge appears %d times, want 2 (regular and thick):\n%s", n, css)
	}
	if !strings.Contains(css, "var(--shadow-md") {
		t.Errorf("regular glass has no drop shadow:\n%s", css)
	}
}

// Layout returns a core-ui layout named "desktop": the same Layout
// every screen registers with, so SPA navigation, layer keys, and the
// one-<main> rule all hold.
func TestLayoutIsCoreUILayout(t *testing.T) {
	l := desktopui.Layout(sidebarComp{})
	if l == nil {
		t.Fatal("Layout returned nil")
	}
	if l.Name != "desktop" || desktopui.LayoutName != "desktop" {
		t.Errorf("layout name = %q, LayoutName = %q, want desktop", l.Name, desktopui.LayoutName)
	}
	var _ *appui.Layout = l
}

// Wrapping a screen through the layout emits the frame: the sidebar
// <nav> landmark around the sidebar component, then the content
// <main>, both inside .desktopui-frame.
func TestLayoutRendersFrame(t *testing.T) {
	out := string(desktopui.Layout(sidebarComp{}).WrapCtx(context.Background(), plain("<p>content</p>")))
	for _, w := range []string{
		"layout-desktop",
		`data-cui-layout="desktop"`,
		`class="desktopui-frame"`,
		`aria-label="Sidebar"`,
		"desktopui-frame__sidebar",
		`desktopui-sourcelist">nav`,
		`id="main-content"`,
		"<p>content</p>",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("desktop layout missing %q:\n%s", w, out)
		}
	}
	if strings.Index(out, "desktopui-frame__sidebar") > strings.Index(out, "<main") {
		t.Errorf("sidebar must precede main:\n%s", out)
	}
	if strings.Contains(out, "style=") {
		t.Errorf("layout must not emit an inline style:\n%s", out)
	}
}

// A nil sidebar renders the content column alone: no empty nav
// landmark.
func TestLayoutNilSidebarHasNoNav(t *testing.T) {
	out := string(desktopui.Layout(nil).WrapCtx(context.Background(), plain("<p>x</p>")))
	if strings.Contains(out, "<nav") {
		t.Errorf("nil sidebar emitted a nav:\n%s", out)
	}
	if strings.Count(out, "<main") != 1 {
		t.Errorf("want one <main>:\n%s", out)
	}
}

// The layout stylesheet places the zones: transparent html/body so
// the native material shows through, the sidebar at the declared
// width with the measured traffic-light zone reserved at its top, and
// an opaque content column.
func TestLayoutCSS(t *testing.T) {
	css := componentCSS(t, "desktopui-layout")
	for _, w := range []string{
		"html:has(.desktopui-frame), body:has(.desktopui-frame) { background-color: transparent; }",
		"--desktop-sidebar-width: 220px;",
		"--desktop-sidebar-top-inset: 52px;",
		"flex: 0 0 var(--desktop-sidebar-width",
		"padding-top: var(--desktop-sidebar-top-inset",
		"background: var(--desktop-sidebar-surface, transparent)",
	} {
		if !strings.Contains(css, w) {
			t.Errorf("layout CSS missing %q:\n%s", w, css)
		}
	}
	if got := cssProperty(t, css, ".desktopui-frame > .layout-content", "background-color"); !strings.HasPrefix(got, "var(--color-background") {
		t.Errorf("content column background = %q, want the theme background", got)
	}
}

// The layout sheet is LoadAlways: the transparent-html rule must be in
// the first-paint bundle, not fetched after hydration, or the window
// flashes an opaque page before the link lands.
func TestLayoutStyleIsEager(t *testing.T) {
	e, ok := lookup(t, "desktopui-layout")
	if !ok {
		t.Fatal("desktopui-layout not registered")
	}
	if e.Load != registry.LoadAlways {
		t.Errorf("desktopui-layout load mode = %d, want LoadAlways(%d)", e.Load, registry.LoadAlways)
	}
}

// SidebarTopInset is measured, not sourced: the Notes capture
// (light-active-notes.png) puts the first sidebar row's box top 51.5
// pt below the window's top edge, with the traffic lights ending at
// 32.5 pt; the layout rounds the reservation to 52.
func TestSidebarTopInsetMeasured(t *testing.T) {
	if desktopui.SidebarTopInset != 52 {
		t.Errorf("SidebarTopInset = %d, want 52", desktopui.SidebarTopInset)
	}
	if desktopui.DefaultSidebarWidth != 220 {
		t.Errorf("DefaultSidebarWidth = %d, want 220", desktopui.DefaultSidebarWidth)
	}
}

// In dark mode the sidebar surface must differ from the content
// surface: the capture comparison (dark-active-focus.png against
// dark-active-notes.png) showed both columns rendering the same
// near-black with no divider, because the dark vibrancy sidebar
// material lands on the same #1E1E1E as the content background. The
// dark re-declaration carries a tint; the light default stays
// transparent.
func TestDarkSidebarSurfaceDiffersFromContent(t *testing.T) {
	css := componentCSS(t, "desktopui-layout")
	decl := cssProperty(t, css, ":root[data-color-scheme=\"dark\"] .desktopui-frame", "--desktop-sidebar-surface")
	if decl == "" || decl == "transparent" {
		t.Fatalf("dark block does not re-declare a distinct --desktop-sidebar-surface (got %q):\n%s", decl, css)
	}
	content := cssProperty(t, css, ".desktopui-frame > main", "background-color")
	if decl == content {
		t.Fatalf("dark sidebar surface equals the content surface %q:\n%s", content, css)
	}
	// The OS-preference path re-declares the same tint, the same shape
	// the theme's token emitter uses (the data-color-scheme attribute
	// or the media query, whichever fires first).
	if !strings.Contains(css, "@media (prefers-color-scheme: dark)") {
		t.Errorf("layout CSS lacks the prefers-color-scheme dark block:\n%s", css)
	}
}

// cssProperty finds one rule's declaration. The layout sheet is
// hand-written CSS, so the test reads it with a line scan rather than
// a real parser; the sheet's shape (one declaration per line) is under
// this package's control.
func cssProperty(t *testing.T, css, selector, prop string) string {
	t.Helper()
	lines := strings.Split(css, "\n")
	inRule := false
	var depth int
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if strings.Contains(ln, selector) && strings.HasSuffix(trimmed, "{") {
			inRule = true
			depth = 1
			continue
		}
		if !inRule {
			continue
		}
		depth += strings.Count(ln, "{") - strings.Count(ln, "}")
		if strings.HasPrefix(trimmed, prop+":") {
			return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.SplitN(trimmed, ":", 2)[1]), ";"))
		}
		if depth <= 0 {
			inRule = false
		}
	}
	return ""
}

// sidebarComp is a minimal sidebar component for the layout test.
type sidebarComp struct{}

func (sidebarComp) Render() render.HTML {
	return plain(`<div class="desktopui-sourcelist">nav</div>`)
}

// lookup returns a registered component entry by name.
func lookup(t *testing.T, name string) (*registry.Entry, bool) {
	t.Helper()
	return registry.Lookup(name)
}

// A narrow window keeps the sidebar beside the content: the web
// content row stacks the nav above the page under 48rem, which in the
// 480-point settings window put the whole source list on top of the
// form (the 2026-09-22 capture). The desktop frame has no narrow-width
// rule at all.
func TestLayoutHoldsRowWhenNarrow(t *testing.T) {
	css := componentCSS(t, "desktopui-layout")
	if strings.Contains(css, "max-width") {
		t.Errorf("desktop frame carries a narrow-width rule:\n%s", css)
	}
	if got := cssProperty(t, css, ".desktopui-frame {", "display"); got != "flex" {
		t.Errorf("frame display = %q, want flex", got)
	}
}

// WindowLayout is the sidebar-less window: transparent page and
// content column, and the traffic-light zone reserved at the top.
func TestWindowLayoutCSS(t *testing.T) {
	l := desktopui.WindowLayout()
	if l.Name != desktopui.WindowLayoutName {
		t.Fatalf("WindowLayout name = %q, want %q", l.Name, desktopui.WindowLayoutName)
	}
	out := string(l.WrapCtx(context.Background(), plain("<p>x</p>")))
	if !strings.Contains(out, "desktopui-frame--window") || strings.Contains(out, "<nav") {
		t.Errorf("window layout markup wrong:\n%s", out)
	}
	css := componentCSS(t, "desktopui-layout")
	col := ".desktopui-frame--window > .layout-content"
	if got := cssProperty(t, css, col, "background-color"); got != "transparent" {
		t.Errorf("window layout content background = %q, want transparent", got)
	}
	if got := cssProperty(t, css, col, "padding"); !strings.HasPrefix(got, "52px var(--spacing-xl") {
		t.Errorf("window layout content padding = %q, want the 52px traffic-light zone over xl gutters", got)
	}
}

// A floating widget window is transparent and small: the page behind
// the screen's surface must paint nothing, and the frame must not
// force a viewport-tall body or a padded column. The first widget
// rendered a white slab with its button cut off; a screenshot caught
// it, no DOM assertion could.
func TestWidgetLayoutIsTransparentAndCompact(t *testing.T) {
	l := desktopui.WidgetLayout()
	if l.Name != desktopui.WidgetLayoutName {
		t.Fatalf("WidgetLayout name = %q, want %q", l.Name, desktopui.WidgetLayoutName)
	}
	out := string(l.WrapCtx(context.Background(), plain("<p>body</p>")))
	if strings.Count(out, "<main") != 1 {
		t.Fatalf("WidgetLayout must emit exactly one <main> landmark:\n%s", out)
	}
	for _, tag := range []string{"<header", "<footer", "<nav"} {
		if strings.Contains(out, tag) {
			t.Errorf("WidgetLayout emitted %s:\n%s", tag, out)
		}
	}
	css := componentCSS(t, "desktopui-layout")
	if got := cssProperty(t, css, ".desktopui-frame--widget {", "min-block-size"); got != "0" {
		t.Errorf("widget frame min-block-size = %q, want 0", got)
	}
	col := ".desktopui-frame--widget > .layout-content"
	if got := cssProperty(t, css, col, "background-color"); got != "transparent" {
		t.Errorf("widget content background = %q, want transparent", got)
	}
	if got := cssProperty(t, css, col, "padding"); got != "var(--desktop-widget-padding, 8px)" {
		t.Errorf("widget content padding = %q, want the widget padding knob", got)
	}
}

// The desktop frames tighten the framework controls' shared block
// padding; the web default (10px) stays everywhere else.
func TestLayoutsSetControlDensity(t *testing.T) {
	css := componentCSS(t, "desktopui-layout")
	if decl := cssProperty(t, css, "html:has(.desktopui-frame) {", "--ui-control-padding-y"); decl != "4px" {
		t.Errorf("--ui-control-padding-y = %q, want 4px", decl)
	}
}

func sampleList() desktopui.SourceListConfig {
	return desktopui.SourceListConfig{
		Label: "Tasks",
		Sections: []desktopui.SourceSection{
			{
				Title: "Views",
				Items: []desktopui.SourceItem{
					{Label: "Today", Href: "/", Count: "3"},
					{Label: "History", Href: "/history", Count: "128"},
				},
			},
			{
				Items: []desktopui.SourceItem{
					{Label: "Settings", Href: "/settings"},
				},
			},
		},
		CurrentPath: "/history",
	}
}

// SourceList renders the marker, labelled sections, links with the
// row class, a right-aligned count, and aria-current from CurrentPath
// for first paint. No inline style.
func TestSourceListMarkup(t *testing.T) {
	out := string(desktopui.SourceList(sampleList()))
	for _, w := range []string{
		`data-cui-comp="desktopui-sourcelist"`,
		`class="desktopui-sourcelist__header"`,
		`>Views</h2>`,
		`href="/history"`,
		`>History</span>`,
		`class="desktopui-sourcelist__count">128</span>`,
		`href="/settings"`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("source list missing %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Errorf("source list must not emit an inline style:\n%s", out)
	}
	// Exactly one current item: the /history row, not / or /settings.
	if n := strings.Count(out, `aria-current="page"`); n != 1 {
		t.Errorf("want exactly 1 aria-current, got %d:\n%s", n, out)
	}
	// An unlabeled section emits no header element.
	if n := strings.Count(out, "desktopui-sourcelist__header"); n != 1 {
		t.Errorf("want exactly 1 section header, got %d:\n%s", n, out)
	}
	// A row without a Count renders no count span (Settings).
	if n := strings.Count(out, "desktopui-sourcelist__count"); n != 2 {
		t.Errorf("want exactly 2 count spans, got %d:\n%s", n, out)
	}
}

// The current row also carries the runtime's own active class, the
// marker the activelink module reconciles: it clears stale
// aria-current only from links that carry the class it stamps, so a
// server-rendered marker without it survives the module's first sweep
// and two rows read as current after a navigation that lands before
// the module idle-loads.
func TestSourceListStampsRuntimeActiveClass(t *testing.T) {
	out := string(desktopui.SourceList(sampleList()))
	if !strings.Contains(out, `class="desktopui-sourcelist__item active"`) || !strings.Contains(out, `aria-current="page"`) {
		t.Errorf("the current row must carry the runtime active class beside aria-current:\n%s", out)
	}
	if n := strings.Count(out, "__item active"); n != 1 {
		t.Errorf("want exactly 1 row carrying the active class, got %d:\n%s", n, out)
	}
	// The non-current rows keep the plain class.
	if n := strings.Count(out, `class="desktopui-sourcelist__item"`); n != 2 {
		t.Errorf("want exactly 2 plain rows, got %d:\n%s", n, out)
	}
}

// The source list's CSS, against the native capture metrics: rows at
// the measured native height with the theme's body token (the desktop
// theme resolves it to the HIG 13px size), a soft selection whose text keeps the
// normal color (measured on the Notes capture: fill #EFEFEF over a
// #F9F9F9 sidebar in light, #2F2F2F over #212121 in dark, both within
// a couple of points of a 5% mix of the text color), the accent
// reserved for the keyboard focus ring, and a grayed selection when
// the window is inactive.
func TestSourceListCSS(t *testing.T) {
	css := componentCSS(t, "desktopui-sourcelist")
	for _, w := range []string{
		"background: transparent",
		"--desktop-sourcelist-row: 28px",
		"min-height: var(--desktop-sourcelist-row, 28px)",
		"font-size: var(--text-base, 1rem)",
		"background: color-mix(in oklab, var(--color-text, #000000) 5%, transparent)",
		"font-size: var(--text-xs",
		"outline:",
		"var(--color-accent",
		"html.desktop-inactive",
	} {
		if !strings.Contains(css, w) {
			t.Errorf("source list CSS missing %q:\n%s", w, css)
		}
	}
	// The selection is a soft rounded rect, not a primary button: no
	// accent fill, no white text, no capsule.
	for _, banned := range []string{
		"background: var(--color-accent",
		"var(--radii-full",
		"color: var(--color-primary-fg",
	} {
		if strings.Contains(css, banned) {
			t.Errorf("source list CSS still ships the web-nav selection (%q):\n%s", banned, css)
		}
	}
}

// Labels are HTML-escaped; a javascript: href degrades to # the same
// way ui.Sidebar's links do.
func TestSourceListEscapesAndSanitizes(t *testing.T) {
	cfg := desktopui.SourceListConfig{
		Label: "Evil",
		Sections: []desktopui.SourceSection{{
			Items: []desktopui.SourceItem{
				{Label: `<b>&"x"`, Href: "javascript:alert(1)"},
			},
		}},
	}
	out := string(desktopui.SourceList(cfg))
	if strings.Contains(out, "javascript:") {
		t.Errorf("javascript: href survived:\n%s", out)
	}
	if !strings.Contains(out, `href="#"`) {
		t.Errorf("rejected href must degrade to #:\n%s", out)
	}
	if strings.Contains(out, "<b>") {
		t.Errorf("label was not escaped:\n%s", out)
	}
}

var _ render.HTML = ""

func TestSurfacesCarryTheirOptionalParts(t *testing.T) {
	list := sampleList()
	list.Sections[0].Items[0].Icon = `<svg data-icon="today"></svg>`
	list.Footer = plain(`<a href="/account">Account</a>`)
	skeleton := desktopui.SheetSkeleton(desktopui.SheetConfig{Title: "Rename"})
	for name, tc := range map[string]struct {
		out  render.HTML
		want []string
	}{
		"glass": {
			desktopui.Glass(desktopui.GlassConfig{Class: "notes-panel", ExtraAttrs: html.Attrs{"data-test": "panel", "class": "dropped"}}),
			[]string{`class="desktopui-glass notes-panel"`, `data-test="panel"`},
		},
		"inspector": {
			desktopui.Inspector(desktopui.InspectorConfig{Label: "Details", Footer: plain(`<button>Edit</button>`)}),
			[]string{`<div class="desktopui-inspector__footer"><button>Edit</button></div>`},
		},
		"sheet skeleton": {
			skeleton(map[string]render.HTML{"body": plain(`<input name="title">`), "footer": plain(`<button>Save</button>`)}),
			[]string{`>Rename</h2><input name="title"><div class="desktopui-sheet__footer"><button>Save</button></div>`},
		},
		"source list": {
			desktopui.SourceList(list),
			[]string{
				`<span class="desktopui-sourcelist__icon" aria-hidden="true"><svg data-icon="today"></svg></span><span class="desktopui-sourcelist__label">Today</span>`,
				`<div class="desktopui-sourcelist__footer"><a href="/account">Account</a></div></div>`,
			},
		},
	} {
		for _, w := range tc.want {
			if !strings.Contains(string(tc.out), w) {
				t.Errorf("%s missing %q:\n%s", name, w, tc.out)
			}
		}
	}
	if bare := string(skeleton(nil)); strings.Contains(bare, "desktopui-sheet__footer") || strings.Count(bare, "<input") != 0 {
		t.Errorf("a sheet with no slots drew a body or footer:\n%s", bare)
	}
	if n := strings.Count(string(desktopui.SourceList(list)), "desktopui-sourcelist__icon"); n != 1 {
		t.Errorf("%d icon spans, want one for the row that has an icon", n)
	}
}
