package main

// The site's chrome, wired from the site's own owned-style packages:
// siteheader renders the banner landmark (and owns its sticky bar,
// brand lockup and search pill), sitefooter renders the
// colophon. Both are plain packages of this site, not framework
// components — the composition lives here so the layout below reads as
// the page frame it is.

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/sitefooter"
	"github.com/DonaldMurillo/gofastr/examples/site/siteheader"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
)

// siteHeader keeps the Docs outlet in the shared bar on every route.
func siteHeader(ctx context.Context, docsLink render.HTML, showRadio bool) render.HTML {
	var radio render.HTML
	if showRadio {
		radio = siteradio.HeaderTrigger()
	}
	return siteheader.Render(siteheader.Config{
		Ctx:        ctx,
		Version:    versionLabel(),
		DocsLink:   docsLink,
		DocsDrawer: docsDrawer,
		Radio:      radio,
	})
}

// siteFooter renders the colophon.
func siteFooter() render.HTML {
	return sitefooter.Render(sitefooter.Config{
		Version: versionLabel(),
		Tagline: homeTitle,
		Columns: siteFooterColumns(),
		Bottom: []render.HTML{
			html.Span(html.TextConfig{}, render.Text("© 2026 GoFastr · MIT License.")),
		},
	})
}
