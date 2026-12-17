package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FileUpload(ctx context.Context, name, label, accept, fieldErr string) render.HTML {
	return ui.FileUpload(ui.FileUploadConfig{
		Ctx:       ctx,
		Name:      name,
		Label:     label,
		Accept:    accept,
		MaxSizeMB: 10,
		Error:     fieldErr,
	})
}
