package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ThemePicker(ctx context.Context, themes []ui.ThemeChoice) render.HTML {
	return ui.ThemePicker(ui.ThemePickerConfig{
		Ctx:    ctx,
		Themes: themes,
	})
}
