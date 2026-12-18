package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ListDetail(ctx context.Context, listLabel, backHref string, list, detail render.HTML) render.HTML {
	return ui.ListDetail(ui.ListDetailConfig{
		Ctx:              ctx,
		ListLabel:        listLabel,
		MobileSinglePane: true,
		BackHref:         backHref,
		List:             list,
		Detail:           detail,
	})
}
