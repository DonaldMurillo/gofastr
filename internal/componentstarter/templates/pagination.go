package components

import (
	"context"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Pagination(ctx context.Context, path string, query url.Values, page, pages int) render.HTML {
	return ui.Pagination(ui.PaginationConfig{
		Ctx:   ctx,
		Path:  path,
		Query: query,
		Page:  page,
		Pages: pages,
	})
}
