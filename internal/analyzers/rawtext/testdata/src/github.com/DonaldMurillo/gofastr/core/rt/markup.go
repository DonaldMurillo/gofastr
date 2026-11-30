package rt

import "github.com/DonaldMurillo/gofastr/core/render"

// Markup or a template is not a label.
func markupText() {
	_ = render.Text("<b>Hello there</b>")
	_ = render.Text("{{ .Hello }} there")
}
