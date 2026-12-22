package main

// The intercepting-route example (#130 slice 5): one detail screen that
// presents two ways depending on how you got to it.
//
//   - /examples/catalog        the list
//   - /examples/catalog/:id    the detail, a real, shareable, indexable
//                              page that renders standalone on a hard
//                              load, refresh, or external link
//
// Clicking a row on the list soft-navigates to the detail URL and the
// runtime presents it as a drawer over the list, which stays mounted
// behind it. Back, ESC, and the backdrop all close it and cost no
// refetch. Copy the URL out of the address bar mid-overlay and open it
// in a new tab: the same route renders as a full page.
//
// That split is the whole point, and it is why this is NOT a widget deep
// link. A deep link would keep the URL on the list
// (/examples/catalog?modal=…) and the detail would have no page of its
// own. Here the page IS the canonical render and the overlay is a
// presentation of it, the server decides which one you get, from the
// origin the client reports (see core-ui/app/intercept.go).

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type catalogItem struct {
	ID, Name, Category, Price, Blurb string
}

var catalogItems = []catalogItem{
	{ID: "kettle", Name: "Pour-over kettle", Category: "Brewing", Price: "$68", Blurb: "Gooseneck spout with a counterweighted handle. Holds a 60 ml/s pour without wrist strain."},
	{ID: "grinder", Name: "Hand grinder", Category: "Brewing", Price: "$95", Blurb: "Conical burrs, 36 clicks per rotation. Repeatable from espresso to French press."},
	{ID: "scale", Name: "Brew scale", Category: "Measurement", Price: "$42", Blurb: "0.1 g resolution with a built-in timer. Auto-tares when a vessel lands on it."},
	{ID: "server", Name: "Glass server", Category: "Serving", Price: "$34", Blurb: "600 ml borosilicate carafe. Reads clearly against a light background for judging extraction."},
}

func catalogByID(id string) (catalogItem, bool) {
	for _, it := range catalogItems {
		if it.ID == id {
			return it, true
		}
	}
	return catalogItem{}, false
}

func catalogNeighbors(id string) (prev, next string) {
	for i, it := range catalogItems {
		if it.ID != id {
			continue
		}
		if i > 0 {
			prev = "/examples/catalog/" + catalogItems[i-1].ID
		}
		if i+1 < len(catalogItems) {
			next = "/examples/catalog/" + catalogItems[i+1].ID
		}
		return prev, next
	}
	return "", ""
}

// ── list ────────────────────────────────────────────────────────────

type CatalogScreen struct{ component.ContextOnly }

func (s *CatalogScreen) ScreenTitle(ctx context.Context) string { return "Catalog example" }
func (s *CatalogScreen) ScreenDescription(ctx context.Context) string {
	return "A list whose detail route opens as a drawer when you click through, and as a full page when you load its URL directly."
}
func (s *CatalogScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *CatalogScreen) RenderCtx(_ context.Context) render.HTML {
	rows := make([]render.HTML, 0, len(catalogItems))
	for _, it := range catalogItems {
		// A row card is one keyboard-focusable link to the item's own
		// route; the soft navigation from this list presents it as a
		// drawer (InterceptFrom on the detail's registration).
		rows = append(rows, ui.Card(ui.CardConfig{
			Variant:      ui.CardRow,
			Heading:      it.Category,
			HeadingLevel: 2,
			Description:  it.Name + " \u00b7 " + it.Price,
			Href:         "/examples/catalog/" + it.ID,
		}))
	}

	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow: "Example · Intercepting route",
			Title:   "Catalog",
			Subtitle: "Click a product: its own route opens as a drawer over this list. " +
				"Press Escape or Back to close. The list never reloaded. Open the same URL " +
				"in a new tab and it renders as a full page.",
		}),
		ui.Stack(ui.StackConfig{ID: catalogListID, Gap: ui.GapSM}, rows...),
	)
}

// catalogListID names the list region; the intercept e2e test watches it
// stay mounted behind the drawer.
const catalogListID = "catalog-list"

// ── detail ──────────────────────────────────────────────────────────

// CatalogItemScreen renders one product. Registered as an ordinary page
// with app.InterceptFrom, so this same method serves both the standalone
// page and the drawer, there is no second render path to keep in sync.
type CatalogItemScreen struct {
	component.ContextOnly
	id string
}

func (s *CatalogItemScreen) SetParams(p map[string]string) { s.id = p["id"] }

// StaticPaths lists every product, so the static export, the sitemap and
// llm.md write the detail pages the list links to.
func (s *CatalogItemScreen) StaticPaths(context.Context) []map[string]string {
	out := make([]map[string]string, 0, len(catalogItems))
	for _, it := range catalogItems {
		out = append(out, map[string]string{"id": it.ID})
	}
	return out
}
func (s *CatalogItemScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (s *CatalogItemScreen) ScreenTitle(ctx context.Context) string {
	if it, ok := catalogByID(s.id); ok {
		return it.Name
	}
	return "Product"
}
func (s *CatalogItemScreen) ScreenDescription(ctx context.Context) string {
	if it, ok := catalogByID(s.id); ok {
		return it.Blurb
	}
	return "Catalog product detail."
}

func (s *CatalogItemScreen) RenderCtx(ctx context.Context) render.HTML {
	it, ok := catalogByID(s.id)
	if !ok {
		return ui.Stack(ui.StackConfig{},
			ui.EmptyState(ui.EmptyStateConfig{
				Title:        "No such product",
				Description:  "That catalog id does not exist.",
				HeadingLevel: 2,
				Action:       ui.Link(ui.LinkConfig{Href: "/examples/catalog", Text: "Back to the catalog"}),
			}),
		)
	}

	path := "/examples/catalog/" + it.ID
	_, inOverlay := app.OverlayFromContext(ctx)
	var parts []render.HTML
	if inOverlay {
		prev, next := catalogNeighbors(it.ID)
		parts = append(parts, ui.DrawerBar(ui.DrawerBarConfig{
			Path:    path,
			Prev:    prev,
			Next:    next,
			CopyURL: publicURL() + path,
			PageURL: path,
			Ctx:     ctx,
		}))
	}
	parts = append(parts,
		html.Heading(html.HeadingConfig{Level: 1}, render.Text(it.Name)),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "Category", Value: render.Text(it.Category)},
			{Label: "Price", Value: render.Text(it.Price)},
		}}),
		html.Paragraph(html.TextConfig{}, render.Text(it.Blurb)),
	)
	if !inOverlay {
		parts = append(parts, ui.Cluster(ui.ClusterConfig{}, ui.LinkButton(ui.LinkButtonConfig{
			Label:   "Back to catalog",
			Href:    "/examples/catalog",
			Variant: ui.ButtonGhost,
		})))
	}
	return ui.Stack(ui.StackConfig{}, parts...)
}
