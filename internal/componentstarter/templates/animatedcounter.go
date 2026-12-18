package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func AnimatedCounter(ctx context.Context, to int, prefix, suffix string) render.HTML {
	return ui.AnimatedCounter(ui.AnimatedCounterConfig{
		Ctx:        ctx,
		To:         to,
		DurationMs: 900,
		Prefix:     prefix,
		Suffix:     suffix,
	})
}
