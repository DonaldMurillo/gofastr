package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func CodeBlock(ctx context.Context, filename, language, code string) render.HTML {
	return ui.CodeBlock(ui.CodeBlockConfig{
		Ctx:         ctx,
		Filename:    filename,
		Language:    language,
		Lines:       ui.HighlightLines(code, language),
		ShowCopy:    true,
		LineNumbers: true,
	})
}
