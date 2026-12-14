package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SearchInput(action, name, query string) render.HTML {
	var extra map[string]string
	if query != "" {
		extra = map[string]string{"value": query}
	}
	return ui.SearchInput(ui.SearchInputConfig{
		ID:         name,
		Name:       name,
		Action:     action,
		ExtraAttrs: extra,
	})
}
