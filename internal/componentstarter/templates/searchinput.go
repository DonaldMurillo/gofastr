package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SearchInput(action, name, query string) render.HTML {
	return ui.SearchInput(ui.SearchInputConfig{
		ID:     name,
		Name:   name,
		Value:  query,
		Action: action,
	})
}
