package main

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func codeBlock(filename string, lines []render.HTML) render.HTML {
	return ui.CodeBlock(ui.CodeBlockConfig{Filename: filename, Lines: lines, ShowCopy: true, LineNumbers: true})
}

func codeBlockScroll(filename, code, lang string) render.HTML {
	return ui.CodeBlock(ui.CodeBlockConfig{
		Filename: filename, Lines: ui.HighlightLines(code, lang), ShowCopy: true, LineNumbers: true, Scroll: true,
	})
}

func ln(parts ...render.HTML) render.HTML {
	if len(parts) == 0 {
		return render.Raw("​")
	}
	return render.Join(parts...)
}

func tokenSpan(class, s string) render.HTML {
	return render.Tag("span", map[string]string{"class": class}, render.Text(s))
}

func kw(s string) render.HTML   { return tokenSpan("tk-kw", s) }
func fn_(s string) render.HTML  { return tokenSpan("tk-fn", s) }
func str_(s string) render.HTML { return tokenSpan("tk-str", s) }
func pn(s string) render.HTML   { return tokenSpan("tk-pn", s) }
func itoa(n int) string         { return strconv.Itoa(n) }
