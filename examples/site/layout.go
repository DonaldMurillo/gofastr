package main

// =============================================================================
// Site identity shared by the chrome and the SEO surfaces.
//
// The header and footer themselves are the site's own owned-style
// packages now (examples/site/siteheader, examples/site/sitefooter):
// their markup, their stylesheets, their tokens. main.go's layout wires
// them around the primary slot; see those packages for the contract.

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

func mainLayout(docsLink *app.Outlet) *app.Layout {
	return app.NewNodeLayout("main", app.LayoutSpec{Outlets: []*app.Outlet{docsLink}}, func(ctx context.Context, l *app.LayoutTree) render.Node {
		if sitesearch.Indexing(ctx) {
			return render.Func(func(w *render.Buf) {
				w.WriteString("<header>")
				l.PlaceNode(docsLink).RenderTo(w)
				w.WriteString("</header>")
				l.PrimaryNode().RenderTo(w)
			})
		}
		return ui.StackNode(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
			siteHeader(ctx, l.Place(docsLink)),
			l.PrimaryNode(),
			siteFooter(),
			siteradio.Payload(),
		)
	})
}

type docsOutlets struct {
	Crumbs *app.Outlet
	Pager  *app.Outlet
	Rail   *app.Outlet
}

func docsLayout() (*app.Layout, docsOutlets) {
	return sectionDocLayout("docs", docsRailMenuConfig)
}

func headlessLayout() (*app.Layout, docsOutlets) {
	return sectionDocLayout("headless", docsSectionMenuConfig)
}

func sectionDocLayout(name string, buildMenu func() interactive.SectionMenuConfig) (*app.Layout, docsOutlets) {
	o := docsOutlets{
		Crumbs: app.NewOutlet("crumbs"),
		Pager:  app.NewOutlet("pager"),
		Rail:   app.NewOutlet("rail"),
	}
	return app.NewNodeLayout(name, app.LayoutSpec{Outlets: []*app.Outlet{o.Crumbs, o.Pager, o.Rail}}, func(ctx context.Context, l *app.LayoutTree) render.Node {
		menu := buildMenu()
		menu.Ctx = ctx
		menu.DrawerName = ""
		menu.ID = siteRailID
		return docpage.LayerNode(docpage.LayerNodeConfig{
			Nav:    interactive.SectionMenu(menu),
			Crumbs: l.PlaceNode(o.Crumbs),
			Body:   l.PrimaryNode(),
			Pager:  l.PlaceNode(o.Pager),
			Rail:   l.PlaceNode(o.Rail),
		})
	}), o
}

// siteRailID names the section-docs rail, so site code can find it
// without reading the section menu's own classes.
const siteRailID = "site-rail"

var (
	docsRailMenuOnce sync.Once
	docsRailMenuVal  interactive.SectionMenuConfig
)

func docsRailMenuConfig() interactive.SectionMenuConfig {
	docsRailMenuOnce.Do(func() {
		menu := docsSectionMenuConfig()
		menu.Groups = slices.Clone(menu.Groups)
		for i := range menu.Groups {
			if menu.Groups[i].Href == "/headless/" {
				menu.Groups[i] = headlessFamilyBranch()
				break
			}
		}
		docsRailMenuVal = menu
	})
	return docsRailMenuVal
}

// groupScreen builds a group member from a component the way App.Register
// does: title, description, and type read from the component's own
// metadata interfaces, then the registration options applied.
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

// siteVersion is the release the site shows, stamped at build time.
// release.yml and the gofastr.dev build stamp the release tag they build from:
//
//	go build "-ldflags=-X=main.siteVersion=${TAG#v}" ./examples/site/
//
// scripts/dev-watch.sh and Makefile build-examples stamp the latest tag:
//
//	-ldflags "-X 'main.siteVersion=$(git describe --tags --abbrev=0 | sed s/^v//)'"
//
// The "dev" fallback is what an un-injected `go build`/`go run` shows locally,
// so the deployed site always matches the tag it was built from, instead of a
// hand-bumped constant drifting behind releases.
var siteVersion = "dev"

// siteOrigin is the origin the gofastr.dev build stamps at link time:
//
//	-ldflags "-X 'main.siteOrigin=https://gofastr.dev'"
//
// It stays empty in local builds, tests and the release's docs archive, and
// only the stamped build streams the public radio station.
var siteOrigin string

// defaultOrigin is where the site is served.
const defaultOrigin = "https://gofastr.dev"

// publicURL is the origin the site declares to crawlers and agents: og:image,
// the sitemap's BaseURL, canonicals and every agent-ready discovery URL.
func publicURL() string {
	if siteOrigin != "" {
		return siteOrigin
	}
	return defaultOrigin
}

// versionLabel renders siteVersion for display: bare for the local "dev"
// fallback, "v"-prefixed for a real injected release (e.g. "v0.8.0"). Keeps
// the brand badge + aria-label from ever reading the malformed "vdev".
func versionLabel() string {
	if siteVersion == "" || siteVersion == "dev" {
		return siteVersion
	}
	return "v" + siteVersion
}

// siteInstallTarget keeps the public install command reproducible. Deployed
// builds receive the release tag through siteVersion; local source builds
// intentionally point at main rather than pretending @latest is pinned.
func siteInstallTarget() string {
	if siteVersion == "" || siteVersion == "dev" {
		return "main"
	}
	return versionLabel()
}

// siteFooterColumns is the colophon's link columns.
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
