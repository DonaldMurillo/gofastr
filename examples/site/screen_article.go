package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type ArticleScreen struct{}

func (*ArticleScreen) ScreenTitle(context.Context) string { return "Reader-ready pages" }
func (*ArticleScreen) ScreenDescription(context.Context) string {
	return "How GoFastr turns a normal screen into an article a browser's Reader Mode detects."
}

func (*ArticleScreen) Render() render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage}, ui.Stack(ui.StackConfig{},
		html.Heading(html.HeadingConfig{Level: 1}, render.Text("Reader-ready pages")),
		html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("By Donald Murillo · "), html.Time(html.TimeConfig{Datetime: "2026-08-01"}, render.Text("August 1, 2026")))),
		html.Paragraph(html.TextConfig{},
			render.Text("Safari, Firefox, and Edge each ship a built-in Reader Mode: a button in the address bar that strips a page to its article and re-renders it in a clean, distraction-free view. The button only appears when the browser is confident the page "),
			html.Em(html.TextConfig{}, render.Text("is")),
			render.Text(" an article. In GoFastr that confidence comes from a single option on the screen's registration. No article-specific code.")),
		html.Heading(html.HeadingConfig{Level: 2}, render.Text("One option, no metadata")),
		html.Paragraph(html.TextConfig{},
			render.Text("This page is a normal screen: it has a title and a description and renders prose, exactly like any other. The only addition is "),
			codeText("app.AsArticle()"), render.Text(" on its registration. That makes the framework wrap the content in an "),
			codeText("<article>"), render.Text(" element (the tag Safari Reader and Firefox's Readability engine scan for), synthesize an "),
			codeText("Article"), render.Text(" JSON-LD block (which Safari Reader reads for its title and date), and set "),
			codeText("og:type=article"), render.Text(". The headline and description come from the screen's own title and description. Nothing is duplicated.")),
		ui.Markdown(ui.MarkdownConfig{Source: "```go\n// Any normal screen + one option = reader-ready.\nsite.Register(\"/posts/:slug\", &PostScreen{}, layout, app.AsArticle())\n\n// PostScreen is an ordinary screen: title + prose, nothing more.\ntype PostScreen struct{ post Post }\nfunc (s *PostScreen) ScreenTitle(ctx context.Context) string { return s.post.Title }\nfunc (s *PostScreen) Render() render.HTML { /* the post body */ }\n\n```"}),
		html.Heading(html.HeadingConfig{Level: 2}, render.Text("When you want a byline or a date in JSON-LD")),
		html.Paragraph(html.TextConfig{},
			render.Text("This page shows its byline in the visible prose, which Reader Mode picks up on its own. If you'd rather give the browser structured metadata, so every reader view shows a consistent byline and publication date whatever the prose, implement the optional "),
			codeText("ScreenArticle"), render.Text(" interface alongside "), codeText("AsArticle"),
			render.Text(". Its fields (author, date, cover image) fill what the screen's title can't carry. But for the common case you just read, the one option is the whole feature.")),
	))
}
