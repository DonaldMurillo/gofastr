package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type catalogItem struct{ ID, Name, Category, Price, Blurb string }

var catalogItems = []catalogItem{
	{"kettle", "Pour-over kettle", "Brewing", "$68", "Gooseneck spout with a counterweighted handle. Holds a 60 ml/s pour without wrist strain."},
	{"grinder", "Hand grinder", "Brewing", "$95", "Conical burrs, 36 clicks per rotation. Repeatable from espresso to French press."},
	{"scale", "Brew scale", "Measurement", "$42", "0.1 g resolution with a built-in timer. Auto-tares when a vessel lands on it."},
	{"server", "Glass server", "Serving", "$34", "600 ml borosilicate carafe. Reads clearly against a light background for judging extraction."},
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

const catalogListID = "catalog-list"

type CatalogScreen struct{ component.ContextOnly }

func (*CatalogScreen) ScreenTitle(context.Context) string { return "Catalog example" }
func (*CatalogScreen) ScreenDescription(context.Context) string {
	return "A list whose detail route opens as a drawer when you click through, and as a full page when you load its URL directly."
}
func (*CatalogScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (*CatalogScreen) RenderCtx(context.Context) render.HTML {
	rows := make([]render.HTML, len(catalogItems))
	for i, it := range catalogItems {
		rows[i] = ui.Card(ui.CardConfig{
			Variant: ui.CardRow, Heading: it.Category, HeadingLevel: 2,
			Description: it.Name + " \u00b7 " + it.Price, Href: "/examples/catalog/" + it.ID,
		})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow: "Example · Intercepting route", Title: "Catalog",
			Subtitle: "Click a product: its own route opens as a drawer over this list. Press Escape or Back to close. The list never reloaded. Open the same URL in a new tab and it renders as a full page.",
		}),
		ui.Stack(ui.StackConfig{ID: catalogListID, Gap: ui.GapSM}, rows...),
	)
}

type CatalogItemScreen struct {
	component.ContextOnly
	id string
}

func (s *CatalogItemScreen) SetParams(p map[string]string) { s.id = p["id"] }
func (*CatalogItemScreen) ScreenType() app.ScreenType      { return app.ScreenPage }
func (*CatalogItemScreen) StaticPaths(context.Context) []map[string]string {
	out := make([]map[string]string, len(catalogItems))
	for i, it := range catalogItems {
		out[i] = map[string]string{"id": it.ID}
	}
	return out
}
func (s *CatalogItemScreen) ScreenTitle(context.Context) string {
	if it, ok := catalogByID(s.id); ok {
		return it.Name
	}
	return "Product"
}
func (s *CatalogItemScreen) ScreenDescription(context.Context) string {
	if it, ok := catalogByID(s.id); ok {
		return it.Blurb
	}
	return "Catalog product detail."
}

func (s *CatalogItemScreen) RenderCtx(ctx context.Context) render.HTML {
	it, ok := catalogByID(s.id)
	if !ok {
		return ui.Stack(ui.StackConfig{}, ui.EmptyState(ui.EmptyStateConfig{
			Title: "No such product", Description: "That catalog id does not exist.", HeadingLevel: 2,
			Action: ui.Link(ui.LinkConfig{Href: "/examples/catalog", Text: "Back to the catalog"}),
		}))
	}
	path := "/examples/catalog/" + it.ID
	_, inOverlay := app.OverlayFromContext(ctx)
	var parts []render.HTML
	if inOverlay {
		prev, next := catalogNeighbors(it.ID)
		parts = append(parts, ui.DrawerBar(ui.DrawerBarConfig{Path: path, Prev: prev, Next: next, CopyURL: publicURL() + path, PageURL: path, Ctx: ctx}))
	}
	parts = append(parts,
		html.Heading(html.HeadingConfig{Level: 1}, render.Text(it.Name)),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{{Label: "Category", Value: render.Text(it.Category)}, {Label: "Price", Value: render.Text(it.Price)}}}),
		html.Paragraph(html.TextConfig{}, render.Text(it.Blurb)),
	)
	if !inOverlay {
		parts = append(parts, ui.Cluster(ui.ClusterConfig{}, ui.LinkButton(ui.LinkButtonConfig{Label: "Back to catalog", Href: "/examples/catalog", Variant: ui.ButtonGhost})))
	}
	return ui.Stack(ui.StackConfig{}, parts...)
}
