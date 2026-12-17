package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PipelineImage(fallback, alt string, width, height int, sources []ui.PipelineSource, blurHash string) render.HTML {
	var placeholder string
	if blurHash != "" {
		placeholder, _ = image.BlurHashDataURL(blurHash, image.BlurHashRenderConfig{})
	}
	return ui.PipelineImage(ui.PipelineImageConfig{
		Fallback:    fallback,
		Alt:         alt,
		Width:       width,
		Height:      height,
		Sources:     sources,
		Placeholder: placeholder,
		Fit:         ui.ImageFitCover,
		Rounded:     true,
	})
}
