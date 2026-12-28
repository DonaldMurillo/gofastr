package ui

import (
	"github.com/DonaldMurillo/gofastr/core/render"
)

// InlineCode renders escaped text as an inline <code>; blocks use CodeBlock.
func InlineCode(text string) render.HTML {
	return inlineCodeStyle.WrapHTML(render.Tag("code",
		map[string]string{"class": "fui-code"}, render.Text(text)))
}

// InlineCodeDanger is InlineCode in the danger tone, for an error message.
func InlineCodeDanger(text string) render.HTML {
	return inlineCodeStyle.WrapHTML(render.Tag("code",
		map[string]string{"class": "fui-code fui-code--danger"}, render.Text(text)))
}

var inlineCodeStyle = registerStaticCSS("ui-code", "inlineCode.css")
