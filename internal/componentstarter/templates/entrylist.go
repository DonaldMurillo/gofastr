package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func EntryList(label string, entries []ui.Entry) render.HTML {
	return ui.EntryList(ui.EntryListConfig{
		Label:   label,
		Entries: entries,
	})
}
