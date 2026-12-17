package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Lightbox(name, label string, pages ...string) *widget.Builder {
	return ui.Lightbox(ui.LightboxConfig{
		Name:          name,
		Label:         label,
		NavArrows:     true,
		ShowCaption:   true,
		AllowDownload: true,
		Pages:         pages,
	})
}
