package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func CommentThread(label string, comments []ui.Comment) render.HTML {
	return ui.CommentThread(ui.CommentThreadConfig{
		Label:    label,
		Comments: comments,
	})
}
