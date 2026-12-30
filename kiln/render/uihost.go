package render

import (
	"context"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	corerender "github.com/DonaldMurillo/gofastr/core/render"
	corerouter "github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func applyUIHostPages(fwApp *framework.App, w *world.World) error {
	name := w.App.Name
	if name == "" {
		name = "Kiln"
	}
	site := coreapp.NewApp(name).WithTheme(worldTheme(w.App))
	site.NoLLMMD = !w.App.LLMMD

	defaultLayout, layouts := buildUIHostLayouts(fwApp, name, w.Nav)
	site.SetDefaultLayout(defaultLayout)
	registerUIHostScreens(site, w.Pages, defaultLayout, layouts)
	fwApp.Mount(uihost.New(site, uiHostOptions(w)...))
	return nil
}

func newContainedLayout(name string) *coreapp.Layout {
	return coreapp.NewLayout(name, coreapp.LayoutSpec{}, func(ctx context.Context, l *coreapp.LayoutTree) corerender.HTML {
		return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
			ui.ContentRow(ui.ContentRowConfig{},
				ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())))
	})
}

func buildUIHostLayouts(fwApp *framework.App, name string, navItems []world.NavItem) (*coreapp.Layout, map[string]*coreapp.Layout) {
	defaultLayout := newContainedLayout("app")
	if len(navItems) > 0 {
		sidebarCfg := ui.SidebarConfig{Title: name, Items: sidebarItems(navItems)}
		defaultLayout = coreapp.NewLayout("app", coreapp.LayoutSpec{}, func(ctx context.Context, l *coreapp.LayoutTree) corerender.HTML {
			nav, _ := component.SafeRenderCtx(ctx, ui.Sidebar(sidebarCfg))
			return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
				ui.ContentRow(ui.ContentRowConfig{Sidebar: nav}, l.Primary()))
		})
		ui.MountSidebar(routerMounter{fwApp.Router()}, sidebarCfg)
	}
	return defaultLayout, map[string]*coreapp.Layout{
		"app":       defaultLayout,
		"marketing": newContainedLayout("marketing"),
	}
}

func registerUIHostScreens(site *coreapp.App, pages map[string]*world.Page, defaultLayout *coreapp.Layout, layouts map[string]*coreapp.Layout) {
	paths := make([]string, 0, len(pages))
	for path := range pages {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		page := pages[path]
		if page == nil {
			continue
		}
		layout := resolvePageLayout(page, defaultLayout, layouts)
		site.RegisterScreen(&coreapp.Screen{
			Path: path, Name: page.Name, Title: page.Title,
			Description: page.Description, Type: screenType(page.Type),
			Component: &worldScreen{page: page}, Layout: layout,
		}, layout)
	}
}

func resolvePageLayout(page *world.Page, defaultLayout *coreapp.Layout, layouts map[string]*coreapp.Layout) *coreapp.Layout {
	if page.Layout == nil || page.Layout.Name == "" {
		return defaultLayout
	}
	layout, ok := layouts[page.Layout.Name]
	if !ok {
		layout = newContainedLayout(page.Layout.Name)
		layouts[page.Layout.Name] = layout
	}
	return layout
}

func uiHostOptions(w *world.World) []uihost.Option {
	opts := []uihost.Option{uihost.WithExtraScripts("/.kiln/reload.js?w=" + WorldStamp(w))}
	if w.App.StaticDir != "" {
		opts = append(opts, uihost.WithStaticDir(w.App.StaticDir))
	}
	if w.App.LLMMD {
		opts = append(opts, uihost.WithPublicLLMMD())
	}
	if w.App.PWA.Enabled {
		opts = append(opts, uihost.WithPWA(uiHostPWAConfig(w.App)))
	}
	return opts
}

func uiHostPWAConfig(app world.AppConfig) uihost.PWAConfig {
	deny := []string{"/kiln", "/mcp"}
	if prefix := world.CleanAPIPrefix(app.APIPrefix); prefix != "" && prefix != "api" {
		deny = append(deny, "/"+prefix)
	}
	if authPath := strings.TrimSpace(app.Auth.BasePath); authPath != "" && authPath != "/auth" {
		deny = append(deny, authPath)
	}
	return uihost.PWAConfig{
		Name: app.PWA.Name, ShortName: app.PWA.ShortName,
		Description: app.PWA.Description, StartURL: sameOriginPWAPath(app.PWA.StartURL),
		Scope: sameOriginPWAPath(app.PWA.Scope), Display: uihost.PWADisplay(app.PWA.Display),
		ThemeColor: app.PWA.ThemeColor, BackgroundColor: app.PWA.BackgroundColor,
		DenyPaths: deny,
	}
}

func sameOriginPWAPath(v string) string {
	normalized := strings.ReplaceAll(strings.ToLower(v), "\\", "/")
	if v == "" ||
		(strings.HasPrefix(v, "/") && !strings.HasPrefix(normalized, "//") && !strings.Contains(normalized, "://")) {
		return v
	}
	return "/"
}

type worldScreen struct{ page *world.Page }

func (s worldScreen) Render() corerender.HTML {
	return corerender.Tag("div", map[string]string{"data-cui-trusted": ""}, RenderNode(s.page.Tree))
}

func screenType(value string) coreapp.ScreenType {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "drawer":
		return coreapp.ScreenDrawer
	case "sheet":
		return coreapp.ScreenSheet
	case "dialog":
		return coreapp.ScreenDialog
	default:
		return coreapp.ScreenPage
	}
}

func sidebarItems(items []world.NavItem) []ui.SidebarItem {
	out := make([]ui.SidebarItem, 0, len(items))
	for _, item := range items {
		var roles []string
		if item.Role != "" {
			roles = []string{item.Role}
		}
		out = append(out, ui.SidebarItem{
			Label: item.Label, Href: item.Href, Roles: roles,
			Children: sidebarItems(item.Items),
		})
	}
	return out
}

type routerMounter struct{ r *corerouter.Router }

func (m routerMounter) MountWidget(def *widget.Definition) { widget.Mount(m.r, def) }

func safeThemeKey(k string) bool {
	if k == "" || len(k) > 64 {
		return false
	}
	for i, r := range k {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// ThemeError reports why the design system refuses the theme c asks for.
func ThemeError(c world.AppConfig) error {
	t := worldTheme(c)
	style.AutoFillNames(&t)
	return t.Validate()
}

func worldTheme(c world.AppConfig) style.Theme {
	t := uitheme.Default()
	for key, value := range c.Theme {
		if !world.SafeThemeValue(value) {
			continue
		}
		switch key {
		case "primary":
			t.Colors.Primary.Value = value
		case "primary-fg":
			t.Colors.PrimaryFg.Value = value
		case "secondary":
			t.Colors.Secondary.Value = value
		case "background":
			t.Colors.Background.Value = value
		case "surface":
			t.Colors.Surface.Value = value
		case "surface-soft":
			t.Colors.SurfaceSoft.Value = value
		case "text":
			t.Colors.Text.Value = value
		case "text-muted":
			t.Colors.TextMuted.Value = value
		case "text-subtle":
			t.Colors.TextSubtle.Value = value
		case "border":
			t.Colors.Border.Value = value
		case "border-strong":
			t.Colors.BorderStrong.Value = value
		case "accent":
			t.Colors.Accent.Value = value
		case "success":
			t.Colors.Success.Value = value
		case "warning":
			t.Colors.Warning.Value = value
		case "danger":
			t.Colors.Danger.Value = value
		case "danger-fg":
			t.Colors.DangerFg.Value = value
		case "info":
			t.Colors.Info.Value = value
		case "font_body":
			t.Fonts.Body.Value = value
		case "font_heading", "font_display":
			t.Fonts.Heading.Value = value
		}
	}
	for key, value := range c.ThemeDark {
		if safeThemeKey(key) && world.SafeThemeValue(value) {
			t.DarkColors[key] = value
		}
	}
	return t
}
