package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

func Thumbnail(src, alt string, size ui.ThumbnailSize) render.HTML {
	if thumb := ui.Thumbnail(ui.ThumbnailConfig{
		Src:  src,
		Alt:  alt,
		Size: size,
	}); thumb != "" {
		return thumb
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true, Surface: true},
		ui.Icon(icons.Image, ui.IconConfig{Size: "24", AriaLabel: alt}),
	)
}
