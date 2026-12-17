package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ConditionalField(whenName, whenValue string, children ...render.HTML) render.HTML {
	return ui.ConditionalField(ui.ConditionalFieldConfig{
		WhenName:  whenName,
		WhenValue: whenValue,
		Children:  children,
	})
}
