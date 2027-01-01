package main

import (
	"context"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/examples/site/sitefooter"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func mainLayout(docsLink *app.Outlet, radioVisible func() bool) *app.Layout {
	return app.NewNodeLayout("main", app.LayoutSpec{Outlets: []*app.Outlet{docsLink}}, func(ctx context.Context, l *app.LayoutTree) render.Node {
		if sitesearch.Indexing(ctx) {
			return render.Func(func(w *render.Buf) {
				w.WriteString("<header>")
				l.PlaceNode(docsLink).RenderTo(w)
				w.WriteString("</header>")
				l.PrimaryNode().RenderTo(w)
			})
		}
		showRadio := radioVisible == nil || radioVisible()
		var radioPayload render.HTML
		if showRadio {
			radioPayload = siteradio.Payload()
		}
		return ui.StackNode(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
			siteHeader(ctx, l.Place(docsLink), showRadio), l.PrimaryNode(), siteFooter(), radioPayload)
	})
}

type docsOutlets struct{ Crumbs, Pager, Rail *app.Outlet }

func docsLayout() (*app.Layout, docsOutlets) { return sectionDocLayout("docs", docsRailMenuConfig) }
func headlessLayout() (*app.Layout, docsOutlets) {
	return sectionDocLayout("headless", docsSectionMenuConfig)
}

const siteRailID = "site-rail"

func sectionDocLayout(name string, buildMenu func() interactive.SectionMenuConfig) (*app.Layout, docsOutlets) {
	o := docsOutlets{Crumbs: app.NewOutlet("crumbs"), Pager: app.NewOutlet("pager"), Rail: app.NewOutlet("rail")}
	return app.NewNodeLayout(name, app.LayoutSpec{Outlets: []*app.Outlet{o.Crumbs, o.Pager, o.Rail}}, func(ctx context.Context, l *app.LayoutTree) render.Node {
		menu := buildMenu()
		menu.Ctx, menu.DrawerName, menu.ID = ctx, "", siteRailID
		return docpage.LayerNode(docpage.LayerNodeConfig{
			Nav: interactive.SectionMenu(menu), Crumbs: l.PlaceNode(o.Crumbs),
			Body: l.PrimaryNode(), Pager: l.PlaceNode(o.Pager), Rail: l.PlaceNode(o.Rail),
		})
	}), o
}

var docsRailMenuConfig = sync.OnceValue(func() interactive.SectionMenuConfig {
	menu := docsSectionMenuConfig()
	menu.Groups = slices.Clone(menu.Groups)
	for i := range menu.Groups {
		if menu.Groups[i].Href == "/headless/" {
			menu.Groups[i] = headlessFamilyBranch()
			break
		}
	}
	return menu
})

func groupScreen(path string, comp component.Component, opts ...app.ScreenOption) *app.Screen {
	s := app.NewScreen(path, comp)
	if t, ok := comp.(app.ScreenTitler); ok {
		//gofastr:allow(guardbypass) the App.Register boot-time read: a panicking title stops the site before it serves
		s.Title = t.ScreenTitle(context.Background())
	}
	if d, ok := comp.(app.ScreenDescriber); ok {
		s.Description = d.ScreenDescription(context.Background())
	}
	if ty, ok := comp.(app.ScreenTyper); ok {
		s.Type = ty.ScreenType()
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Stamped at build time via -ldflags -X=main.siteVersion=... and -X=main.siteOrigin=...
var (
	siteVersion = "dev"
	siteOrigin  string
)

const defaultOrigin = "https://gofastr.dev"

func publicURL() string {
	if siteOrigin != "" {
		return siteOrigin
	}
	return defaultOrigin
}

func versionLabel() string {
	if siteVersion == "" || siteVersion == "dev" {
		return siteVersion
	}
	return "v" + siteVersion
}

func siteInstallTarget() string {
	if siteVersion == "" || siteVersion == "dev" {
		return "main"
	}
	return versionLabel()
}

func siteFooterColumns() []sitefooter.Column {
	return []sitefooter.Column{
		{Title: "Read", Links: []sitefooter.Link{
			{Label: "Get started", Href: "/get-started"},
			{Label: "Why GoFastr?", Href: "/philosophy"},
			{Label: "All docs", Href: "/docs/"},
			{Label: "FAQ", Href: "/faq"},
		}},
		{Title: "Use", Links: []sitefooter.Link{
			{Label: "Components", Href: "/components/"},
			{Label: "Headless", Href: "/headless/"},
			{Label: "Examples", Href: "/examples"},
			{Label: "Plugins", Href: "/plugins"},
			{Label: "Kiln (experimental)", Href: "/kiln"},
			{Label: "CLI", Href: "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/cmd/gofastr", External: true},
		}},
		{Title: "Project", Links: []sitefooter.Link{
			{Label: "Changelog", Href: "/changelog"},
			{Label: "Roadmap", Href: "/roadmap"},
			{Label: "Security", Href: "/security"},
			{Label: "License", Href: "/license"},
			{Label: "Cookies", Href: "/cookies"},
			{Label: "Contribute", Href: "/contributing"},
		}},
		{Title: "Elsewhere", Links: []sitefooter.Link{
			{Label: "GitHub", Href: "https://github.com/DonaldMurillo/gofastr", External: true},
			{Label: "pkg.go.dev", Href: "https://pkg.go.dev/github.com/DonaldMurillo/gofastr", External: true},
			{Label: "Ask a question", Href: "https://github.com/DonaldMurillo/gofastr/issues/new?template=question.md", External: true},
			{Label: "GoFastr FM", Href: "https://media.gofastr.dev/", External: true},
		}},
	}
}
