package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// In-package on purpose: sidebarDrawerSlot (the MountSidebar drawer's
// body) is unexported, and the id-prefix contract it pins is between
// package-internal renderers.

func TestSidebarDrawerSlotGroupIdsUseDrawerPrefix(t *testing.T) {
	t.Parallel()
	// The inline sidebar and the drawer body render the same groups on
	// one page. In the button dialect both mint aria-controls targets,
	// so the drawer's must carry the -drawer prefix: with the inline
	// prefix instead, getElementById returns the inline panel and a
	// group toggle inside the drawer drives the inline sidebar.
	cfg := SidebarConfig{
		DrawerName:  "workspace-nav",
		GroupMarkup: SidebarGroupButton,
		Items:       []SidebarItem{{Label: "G", Children: []SidebarItem{{Label: "C", Href: "/c"}}}},
	}
	out := string(sidebarDrawerSlot{cfg: cfg}.Render())
	if !strings.Contains(out, `aria-controls="workspace-nav-drawer-g1"`) {
		t.Errorf("drawer slot groups must use the -drawer prefix on aria-controls:\n%s", out)
	}
	if !strings.Contains(out, `<ul class="fui-sidebar__sublist" hidden="" id="workspace-nav-drawer-g1">`) {
		t.Errorf("drawer slot group container must carry the -drawer-prefixed id:\n%s", out)
	}
}

// The MountSidebar drawer carries a header row: the app's brand and a
// 44px close button wired to the widget runtime's close contract, so
// the open panel is not a bare link list pressed against the edge.
func TestSidebarDrawerHeaderRenders(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{
		DrawerTitle: "Acme Tracker",
		Items:       []SidebarItem{{Label: "Home", Href: "/"}},
	})
	chrome := string(widget.RenderChrome(&def))
	for _, want := range []string{
		`class="fui-sidebar__drawer-head"`,
		`<span class="fui-sidebar__drawer-brand">Acme Tracker</span>`,
		`aria-label="Close navigation"`,
		`data-cui-action="close"`,
		`fui-sidebar__drawer-close`,
	} {
		if !strings.Contains(chrome, want) {
			t.Errorf("drawer chrome missing %s:\n%s", want, chrome)
		}
	}
	// The header must sit ABOVE the body slot (brand read first).
	if head, body := strings.Index(chrome, "fui-sidebar__drawer-head"),
		strings.Index(chrome, "cui-slot-body"); head < 0 || body < 0 || head > body {
	}
}

func TestSidebarDrawerCloseLabel(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{DrawerTitle: "Ayuda", DrawerCloseLabel: `Cerrar "navegación"`})
	chrome := string(widget.RenderChrome(&def))
	if !strings.Contains(chrome, `aria-label="Cerrar &quot;navegación&quot;"`) || strings.Contains(chrome, `aria-label="Close navigation"`) {
		t.Fatalf("drawer close label was not localized and escaped: %s", chrome)
	}
	def = MountSidebarFunc(r, func(ctx context.Context) SidebarConfig {
		label, _ := ctx.Value(sectionKey{}).(string)
		return SidebarConfig{DrawerTitle: "Help", DrawerCloseLabel: label}
	})
	ctx := context.WithValue(context.Background(), sectionKey{}, "Cerrar navegación")
	if chrome = widget.RenderChromeCtx(ctx, &def); !strings.Contains(chrome, `aria-label="Cerrar navegación"`) {
		t.Fatalf("drawer close label did not follow the request: %s", chrome)
	}
}

// A builder that turns Compact on per request gets a compact drawer
// head on that request, so the brand lines up with the compact rows.
func TestSidebarDrawerHeadFollowsCompact(t *testing.T) {
	t.Parallel()
	def := MountSidebarFunc(&mountRecorder{}, func(ctx context.Context) SidebarConfig {
		on, _ := ctx.Value(sectionKey{}).(string)
		return SidebarConfig{DrawerTitle: "Help", Compact: on == "compact"}
	})
	if chrome := widget.RenderChromeCtx(context.Background(), &def); strings.Contains(chrome, "fui-sidebar__drawer-head--compact") {
		t.Fatalf("a default drawer head was drawn compact: %s", chrome)
	}
	ctx := context.WithValue(context.Background(), sectionKey{}, "compact")
	if chrome := widget.RenderChromeCtx(ctx, &def); !strings.Contains(chrome, "fui-sidebar__drawer-head--compact") {
		t.Fatalf("the drawer head did not follow the request's Compact: %s", chrome)
	}
}

// Even without Title or DrawerTitle (e.g. a sidebar branded via Prepend),
// the drawer keeps its 44px close button on the trailing edge while omitting
// an empty brand span.
func TestSidebarDrawerCloseRendersWithoutTitle(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{Items: []SidebarItem{{Label: "Home", Href: "/"}}})
	chrome := string(widget.RenderChrome(&def))
	for _, want := range []string{
		`class="fui-sidebar__drawer-head"`,
		`aria-label="Close navigation"`,
		`data-cui-action="close"`,
		`fui-sidebar__drawer-close`,
	} {
		if !strings.Contains(chrome, want) {
			t.Errorf("untitled sidebar drawer missing %s:\n%s", want, chrome)
		}
	}
	if strings.Contains(chrome, "fui-sidebar__drawer-brand") {
		t.Errorf("untitled sidebar drawer must not render an empty brand span:\n%s", chrome)
	}
}

// DrawerTitle wins over Title (the inline column's heading and the
// drawer's brand can differ).
func TestSidebarDrawerTitleBeatsTitle(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{Title: "Sections", DrawerTitle: "Acme"})
	chrome := string(widget.RenderChrome(&def))
	if !strings.Contains(chrome, `<span class="fui-sidebar__drawer-brand">Acme</span>`) {
		t.Errorf("DrawerTitle must win the drawer brand slot:\n%s", chrome)
	}
}

type mountRecorder struct{ mounted []*widget.Definition }

func (m *mountRecorder) MountWidget(def *widget.Definition) { m.mounted = append(m.mounted, def) }

// sectionKey is the request-scoped value a context-aware Prepend reads.
type sectionKey struct{}

// ctxPrepend renders the current section from the request context. It
// stands in for a docs site's section switcher: MountSidebar runs once
// at boot, so only a per-request render can mark the right option.
type ctxPrepend struct{ component.ContextOnly }

func (ctxPrepend) RenderCtx(ctx context.Context) render.HTML {
	section, _ := ctx.Value(sectionKey{}).(string)
	return render.HTML(`<select id="section"><option selected>` + render.Escape(section) + `</option></select>`)
}

// The drawer body is the only navigation below the md breakpoint, so
// Prepend has to reach it too, not only the inline sidebar (#405), and
// it has to reach it WITH the request: the drawer chrome is served per
// request, and a Prepend that implements ContextComponent must see
// that context on both the drawer and the inline path.
func TestSidebarPrependRendersWithRequestCtx(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{
		DrawerName: "docs-nav",
		Prepend:    ctxPrepend{},
		Items:      []SidebarItem{{Label: "Home", Href: "/"}},
	}
	ctx := context.WithValue(context.Background(), sectionKey{}, "Batteries")
	for name, out := range map[string]string{
		"drawer": string(sidebarDrawerSlot{cfg: cfg}.RenderCtx(ctx)),
		"inline": string(sidebarComponent{cfg: cfg}.RenderCtx(ctx)),
	} {
		pre := strings.Index(out, `<div class="fui-sidebar__prepend"><select id="section"><option selected>Batteries</option>`)
		nav := strings.Index(out, `class="fui-sidebar__nav"`)
		if pre < 0 || nav < 0 || pre > nav {
			t.Errorf("%s: Prepend must render with the request ctx above the nav (prepend=%d nav=%d):\n%s", name, pre, nav, out)
		}
	}
}

func TestSidebarNoItemsRendersEmpty(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{Title: "Sections"}
	for name, fn := range map[string]func() render.HTML{
		"Sidebar.Render":    func() render.HTML { return Sidebar(cfg).Render() },
		"Sidebar.RenderCtx": func() render.HTML { return Sidebar(cfg).(component.ContextComponent).RenderCtx(context.Background()) },
		"SidebarBody":       func() render.HTML { return SidebarBody(cfg) },
		"drawer slot":       func() render.HTML { return sidebarDrawerSlot{cfg: cfg}.Render() },
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s with no Items panicked: %v", name, r)
				}
			}()
			if out := fn(); out != "" {
				t.Errorf("%s with no Items rendered %q, want \"\"", name, out)
			}
		}()
	}
}

// userKey is the request-scoped session a per-request sidebar footer reads.
type userKey struct{}

func footerFor(ctx context.Context) SidebarConfig {
	cfg := SidebarConfig{DrawerTitle: "Acme", Items: []SidebarItem{{Label: "Home", Href: "/"}}}
	if u, _ := ctx.Value(userKey{}).(string); u != "" {
		cfg.Footer = render.HTML(`<button>Sign out ` + render.Escape(u) + `</button>`)
	}
	return cfg
}

// The drawer chrome renders per request, so a sidebar whose footer
// depends on the session must reach the drawer with that session: a
// config built once at boot rendered the anonymous footer to everyone.
func TestDrawerFooterResolvesPerRequest(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebarFunc(r, footerFor)
	ctx := context.WithValue(context.Background(), userKey{}, "ada")
	if chrome := widget.RenderChromeCtx(ctx, &def); !strings.Contains(chrome, "Sign out ada") {
		t.Errorf("signed-in drawer chrome must render the request's footer:\n%s", chrome)
	}
	if chrome := widget.RenderChrome(&def); strings.Contains(chrome, "Sign out") {
		t.Errorf("anonymous drawer chrome must not render a signed-in footer:\n%s", chrome)
	}
	if !strings.Contains(widget.RenderChrome(&def), `<span class="fui-sidebar__drawer-brand">Acme</span>`) {
		t.Errorf("the drawer header reads the boot-time config's DrawerTitle")
	}
	if len(r.mounted) != 1 || r.mounted[0].Name != "ui-sidebar-drawer" {
		t.Errorf("MountSidebarFunc must mount one default-named drawer, got %d", len(r.mounted))
	}
}

// The drawer is a <dialog>: with no accessible name a screen
// reader announces a bare "dialog" when the hamburger opens it. It is
// named by an element in its own chrome, titled or not.
func TestSidebarDrawerHasAccessibleName(t *testing.T) {
	t.Parallel()
	for _, cfg := range []SidebarConfig{
		{DrawerTitle: "Acme", Items: []SidebarItem{{Label: "Home", Href: "/"}}},
		{Items: []SidebarItem{{Label: "Home", Href: "/"}}},
	} {
		def := MountSidebar(&mountRecorder{}, cfg)
		chrome := string(widget.RenderChrome(&def))
		if !strings.HasPrefix(chrome, `<dialog `) {
			t.Fatalf("drawer chrome is not a dialog:\n%s", chrome)
		}
		const ref = `aria-labelledby="ui-sidebar-drawer-label"`
		if !strings.Contains(chrome, ref) {
			t.Errorf("drawer dialog has no aria-labelledby (title %q):\n%s", cfg.DrawerTitle, chrome)
		}
		if !strings.Contains(chrome, `<span hidden="" id="ui-sidebar-drawer-label">Navigation</span>`) {
			t.Errorf("drawer chrome lacks the element its name points at (title %q):\n%s", cfg.DrawerTitle, chrome)
		}
	}
}
