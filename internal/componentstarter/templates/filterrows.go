package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FilterRows(ctx context.Context, action string, fields, operators []ui.SelectOption, rows []ui.FilterRow) render.HTML {
	return ui.Form(ui.FormConfig{
		Ctx:         ctx,
		Action:      action,
		Method:      "GET",
		SubmitLabel: "Apply filters",
	},
		ui.FilterRows(ui.FilterRowsConfig{
			Ctx:        ctx,
			ID:         "filter-rows",
			FieldName:  "f",
			OpName:     "op",
			ValueName:  "v",
			Legend:     "Filter conditions",
			FieldLabel: "Field",
			OpLabel:    "Operator",
			ValueLabel: "Value",
			Fields:     fields,
			Operators:  operators,
			Rows:       rows,
		}),
	)
}
