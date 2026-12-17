package components

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Repeater(ctx context.Context, name, label string, items []render.HTML) render.HTML {
	return ui.Repeater(ui.RepeaterConfig{
		Ctx:      ctx,
		Name:     name,
		Label:    label,
		MinItems: 1,
		Items:    items,
		Template: func(index int) render.HTML {
			return ui.TextField(ui.TextFieldConfig{
				Ctx:   ctx,
				Name:  fmt.Sprintf("%s[%d]", name, index),
				Label: fmt.Sprintf("%s %d", label, index+1),
			})
		},
	})
}
