package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SearchResults(ctx context.Context, action, query string, results []ui.SearchResult, total, page, perPage int) render.HTML {
	return ui.SearchResults(ui.SearchResultsConfig{
		Ctx:     ctx,
		Action:  action,
		Query:   query,
		Results: results,
		Total:   total,
		Page:    page,
		PerPage: perPage,
	})
}
