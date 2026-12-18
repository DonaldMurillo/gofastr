package pages

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type tableConfig = ui.DataTableConfig

func table() render.HTML {
	return ui.DataTableRows(tableConfig{}, []ui.Column{{Key: "name", Header: "Name"}}, nil)
}
