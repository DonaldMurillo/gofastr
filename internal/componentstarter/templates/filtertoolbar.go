package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FilterToolbar(ctx context.Context, action, query string, facets []ui.Facet, sort []ui.SortOption, sortValue string) render.HTML {
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		Ctx:              ctx,
		Action:           action,
		ClientNavigation: true,
		Search: &ui.FilterSearch{
			Name:        "q",
			Value:       query,
			Placeholder: "Search…",
			Label:       "Search",
		},
		Facets:    facets,
		Sort:      sort,
		SortValue: sortValue,
	})
}
