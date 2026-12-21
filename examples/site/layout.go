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
	return app.NewLayout("main", app.LayoutSpec{Outlets: []*app.Outlet{docsLink}}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
			siteHeader(ctx, l.Place(docsLink)),
			l.Primary(),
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
	return app.NewLayout(name, app.LayoutSpec{Outlets: []*app.Outlet{o.Crumbs, o.Pager, o.Rail}}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		menu := buildMenu()
		menu.Ctx = ctx
		menu.DrawerName = ""
		menu.ID = siteRailID
		return docpage.Layer(docpage.LayerConfig{
			Nav:    interactive.SectionMenu(menu),
			Crumbs: l.Place(o.Crumbs),
			Body:   l.Primary(),
			Pager:  l.Place(o.Pager),
			Rail:   l.Place(o.Rail),
		})
	}), o
}

// siteRailID names the section-docs rail, so site code can find it
// without reading the section menu's own classes.
const siteRailID = "site-rail"

func docsRailMenuConfig() interactive.SectionMenuConfig {
	menu := docsSectionMenuConfig()
	menu.Groups = slices.Clone(menu.Groups)
	for i := range menu.Groups {
		if menu.Groups[i].Href == "/headless/" {
			menu.Groups[i] = headlessFamilyBranch()
			break
		}
	}
	return menu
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
// pages.yml and release.yml stamp the release tag they build from:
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

// siteOrigin is the public origin the site declares to crawlers and agents:
// og:url, the sitemap's BaseURL, and (via resolveBaseURL) every agent-ready
// discovery URL. It is a variable, not a constant, so a deployment can point
// it at its own hostname at build time via
//
//	-ldflags "-X 'main.siteOrigin=https://example.com'"
//
// The default is the origin the site is actually served from today. It used
// to be hardcoded to a domain that resolves to nothing, which pointed every link
// preview, sitemap entry, and agent card at a dead host, the one class of SEO
// bug that no page-level test catches, because each page was internally
// consistent with the wrong origin.
var siteOrigin = "https://donaldmurillo.github.io/gofastr"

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
			{Label: "Journal", Href: "https://github.com/DonaldMurillo/gofastr/commits/main", External: true},
		}},
		{Title: "Use", Links: []sitefooter.Link{
			{Label: "Components", Href: "/components/"},
			{Label: "Headless", Href: "/headless/"},
			{Label: "Examples", Href: "/examples"},
			{Label: "Plugins", Href: "/plugins"},
			{Label: "Kiln (experimental)", Href: "/kiln"},
			{Label: "CLI", Href: "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/cmd/gofastr", External: true},
		}},
		{Title: "Make", Links: []sitefooter.Link{
			{Label: "Contribute", Href: "https://github.com/DonaldMurillo/gofastr/blob/main/CONTRIBUTING.md", External: true},
			{Label: "RFCs", Href: "https://github.com/DonaldMurillo/gofastr/tree/main/docs", External: true},
			{Label: "Releases", Href: "https://github.com/DonaldMurillo/gofastr/releases", External: true},
		}},
		{Title: "Elsewhere", Links: []sitefooter.Link{
			{Label: "GitHub", Href: "https://github.com/DonaldMurillo/gofastr", External: true},
			{Label: "pkg.go.dev", Href: "https://pkg.go.dev/github.com/DonaldMurillo/gofastr", External: true},
			{Label: "Discussions", Href: "https://github.com/DonaldMurillo/gofastr/discussions", External: true},
		}},
	}
}
