package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type InvoiceRow struct {
	Customer string
	Amount   string
}

func DataTable(items []InvoiceRow) render.HTML {
	return ui.DataTable(ui.DataTableConfig{Caption: "Invoices"}, items,
		ui.TextColumn(ui.Column{Header: "Customer", RowHeader: true}, func(row InvoiceRow) string { return row.Customer }),
		ui.TextColumn(ui.Column{Header: "Amount", Align: "end"}, func(row InvoiceRow) string { return row.Amount }),
	)
}
