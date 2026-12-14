package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Dropzone(ctx context.Context, name, label, accept, fieldErr string) render.HTML {
	return ui.FileDropzone(ui.FileDropzoneConfig{
		Ctx:         ctx,
		Name:        name,
		Label:       label,
		Accept:      accept,
		ShowPreview: true,
		MaxSizeMB:   10,
		Error:       fieldErr,
	})
}
