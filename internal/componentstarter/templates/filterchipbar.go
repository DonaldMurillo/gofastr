package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FilterChipBar(ctx context.Context, signal, clearAllPath string, filters []ui.FilterChip) render.HTML {
	return ui.FilterChipBar(ui.FilterChipBarConfig{
		Ctx:          ctx,
		SignalName:   signal,
		ClearAllPath: clearAllPath,
		Filters:      filters,
	})
}
