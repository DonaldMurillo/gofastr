package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type SEOScreen struct{}

func (*SEOScreen) ScreenTitle(context.Context) string { return "SEO" }
func (*SEOScreen) ScreenDescription(context.Context) string {
	return "Per-page SEO: canonical URL, hreflang alternates, JSON-LD article schema, plus sitewide sitemap.xml and robots.txt."
}
func (*SEOScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (*SEOScreen) ScreenCanonical() string    { return publicURL() + "/seo" }
func (*SEOScreen) ScreenHreflangs() []uihost.HreflangLink {
	u := publicURL() + "/seo"
	return []uihost.HreflangLink{{Lang: "en", URL: u}, {Lang: "x-default", URL: u}}
}
func (*SEOScreen) ScreenSchema(context.Context) []seo.Thing {
	article := seo.NewArticle()
	article.Headline = "GoFastr SEO module"
	article.Description = "How per-page SEO tags compose in GoFastr."
	article.URL = publicURL() + "/seo"
	article.DatePublished = "2026-06-01"
	return []seo.Thing{article, seo.NewBreadcrumbList(
		seo.BreadcrumbItem{Name: "Home", URL: publicURL() + "/"},
		seo.BreadcrumbItem{Name: "SEO", URL: publicURL() + "/seo"},
	)}
}

func (*SEOScreen) Render() render.HTML {
	li := func(c ...render.HTML) render.HTML { return html.ListItem(html.ListItemConfig{}, c...) }
	return seoPage(
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow: "Demo · SEO", Title: "SEO",
			Subtitle: "Per-page SEO is wired through four small interfaces. Implement the ones you need, skip the rest. The uihost auto-emits the right tags in <head>. View-source on this page to see them.",
		}),
		ui.Section(ui.SectionConfig{Heading: "Check public pages", Compact: true}, html.Paragraph(html.TextConfig{}, render.Text("Run "), codeText("gofastr verify"), render.Text(" to check metadata, crawl rules and sitemap coverage in Chrome. Public pages fail above 2.5 s LCP, 0.1 CLS or 200 ms keyboard INP. Missing lab measurements also fail. "), ui.Link(ui.LinkConfig{Href: "/docs/seo#browser-audit", Text: "Read the audit guide"}))),
		ui.Section(ui.SectionConfig{Heading: "Per-page interfaces", Compact: true}, html.UnorderedList(html.ListConfig{},
			li(codeText("app.ScreenDescriber"), render.Text(" → "), codeText(`<meta name="description">`), render.Text(". The most-forgotten SEO tag.")),
			li(codeText("uihost.ScreenCanonical"), render.Text(" → "), codeText(`<link rel="canonical">`), render.Text(". Stops query-string variants fragmenting ranking.")),
			li(codeText("uihost.ScreenHreflangs"), render.Text(" → one "), codeText(`<link rel="alternate">`), render.Text(" per locale.")),
			li(codeText("uihost.ScreenSchema"), render.Text(" → one "), codeText(`<script type="application/ld+json">`), render.Text(" per item. This page emits an Article + a BreadcrumbList.")),
		)),
		ui.Section(ui.SectionConfig{Heading: "Bundle alternative: ScreenSEO", Compact: true}, html.Paragraph(html.TextConfig{},
			render.Text("Prefer one method over four? "), codeText("ScreenSEO(ctx)"),
			render.Text(" bundles description, canonical, hreflangs, robots, OG, Twitter Card, and JSON-LD into a single declaration. "),
			ui.Link(ui.LinkConfig{Href: "/seo-bundle", Text: "See the ScreenSEO bundle demo →"}),
		)),
		ui.Section(ui.SectionConfig{Heading: "Sitewide endpoints", Compact: true}, html.UnorderedList(html.ListConfig{},
			li(ui.Link(ui.LinkConfig{Href: "/sitemap.xml", Text: "/sitemap.xml"}), render.Text(": uihost.WithSitemap. Lists every reachable route.")),
			li(ui.Link(ui.LinkConfig{Href: "/robots.txt", Text: "/robots.txt"}), render.Text(": uihost.WithRobots. References the sitemap when both are configured.")),
		)),
	)
}

func seoPage(blocks ...render.HTML) render.HTML {
	return ui.Container(ui.ContainerConfig{Pad: ui.ContainerPadPage}, ui.Stack(ui.StackConfig{Gap: ui.GapXL}, blocks...))
}

type SEOBundleScreen struct{}

func (*SEOBundleScreen) ScreenTitle(context.Context) string { return "SEO bundle (ScreenSEO)" }
func (*SEOBundleScreen) ScreenType() app.ScreenType         { return app.ScreenPage }
func (*SEOBundleScreen) ScreenSEO(context.Context) uihost.SEO {
	article := seo.NewArticle()
	article.Headline = "GoFastr SEO bundle"
	article.Description = "All per-page SEO declared in one struct."
	u := publicURL() + "/seo-bundle"
	return uihost.SEO{
		Description: "Bundle-style SEO declaration in one method.", Canonical: u,
		Hreflangs: []uihost.HreflangLink{{Lang: "en", URL: u}, {Lang: "x-default", URL: u}},
		Robots:    "index,follow",
		OG:        &uihost.OG{Title: "GoFastr SEO bundle", Description: "Per-page SEO from one method.", URL: u, Type: "article"},
		Twitter:   &uihost.TwitterCard{Card: "summary_large_image", Title: "GoFastr SEO bundle", Description: "Per-page SEO from one method."},
		Schema:    []seo.Thing{article},
	}
}

func (*SEOBundleScreen) Render() render.HTML {
	return seoPage(
		ui.Breadcrumbs(ui.BreadcrumbsConfig{}, ui.Crumb{Text: "SEO", Href: "/seo"}, ui.Crumb{Text: "ScreenSEO bundle", Current: true}),
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow: "Demo · SEO", Title: "SEO bundle: ScreenSEO",
			Subtitle: "Same tags as the per-concern interfaces, packed into one method. View-source to see every tag the bundle emitted in <head>.",
		}),
		ui.Section(ui.SectionConfig{Heading: "Bundle vs per-concern", Compact: true}, textList(
			"Empty bundle fields fall through to per-concern interfaces, so a screen can mix both.",
			"Bundle fields ALWAYS win when non-empty. Don't implement both for the same field expecting per-concern to take precedence.",
			"Returning zero-value SEO opts the screen out of all per-page emission.",
		)),
	)
}
