package searchfield

import (
	"maps"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type Field struct {
	Class, Label, Placeholder string
	Name, ID                  string
	SafeAttrs                 html.Attrs
}

func (field Field) Render() render.HTML {
	attrs := html.Attrs{
		"type":        "search",
		"class":       field.Class,
		"aria-label":  field.Label,
		"placeholder": field.Placeholder,
	}
	if field.Name != "" {
		attrs["name"] = field.Name
	}
	if field.ID != "" {
		attrs["id"] = field.ID
	}
	maps.Copy(attrs, field.SafeAttrs)
	return render.VoidTag("input", attrs)
}
