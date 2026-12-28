// Package docpage is the GoFastr site's article shell.
package docpage

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type Config struct {
	Ctx         context.Context
	Nav         render.HTML
	Crumbs      []ui.Crumb
	CrumbsLabel string
	Pager       *PagerConfig
	// Framed says the page sits in an app frame (ui.ContentRow with a
	// Sidebar) whose content area already pads by the gutter; the shell
	// then adds no inline gutter of its own.
	Framed bool
}

func Render(cfg Config, body ...render.HTML) render.HTML {
	children := make([]render.HTML, 0, 2)
	if cfg.Nav != "" {
		children = append(children, html.Div(html.DivConfig{Class: Style.Nav()}, cfg.Nav))
	}
	article := make([]render.HTML, 0, len(body)+2)
	if len(cfg.Crumbs) > 0 {
		article = append(article, html.Div(html.DivConfig{Class: Style.Crumbs()}, Crumbs(cfg.Ctx, cfg.CrumbsLabel, cfg.Crumbs)))
	}
	article = append(article, body...)
	if cfg.Pager != nil {
		article = append(article, Pager(*cfg.Pager))
	}
	children = append(children, html.Article(html.ArticleConfig{Class: Style.Content()}, article...))
	return Style.Scope(html.Div(html.DivConfig{Class: Style.RootWith(RootVariants{Framed: cfg.Framed})}, children...))
}

type LayerConfig struct {
	Nav render.HTML
	// Crumbs is the cell above the body, filled with Crumbs(...). An empty cell (an unfilled outlet) takes no room.
	Crumbs render.HTML
	Body   render.HTML
	Pager  render.HTML
	Rail   render.HTML
}

// LayerNodeConfig is [LayerConfig] with streamed cells.
type LayerNodeConfig struct {
	Nav, Crumbs, Body, Pager, Rail render.Node
}

func Layer(cfg LayerConfig) render.HTML {
	return render.Render(LayerNode(LayerNodeConfig{Nav: cfg.Nav, Crumbs: cfg.Crumbs, Body: cfg.Body, Pager: cfg.Pager, Rail: cfg.Rail}))
}

// LayerNode streams the shell into the page buffer without copying the article.
func LayerNode(cfg LayerNodeConfig) render.Node {
	return html.DivNode(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-scope": Style.OwnedSheet().Name()}},
		ui.SkipLink(ui.SkipLinkConfig{Target: "docs-article", Text: "Skip to article"}),
		html.DivNode(html.DivConfig{Class: Style.Nav()}, cfg.Nav),
		html.DivNode(html.DivConfig{Class: Style.Rail()}, cfg.Rail),
		render.El("article", html.Attrs{"class": Style.Content(), "id": "docs-article", "tabindex": "-1"},
			html.DivNode(html.DivConfig{Class: Style.Crumbs()}, cfg.Crumbs), cfg.Body, cfg.Pager),
	)
}

func Crumbs(ctx context.Context, label string, items []ui.Crumb) render.HTML {
	return ui.Breadcrumbs(ui.BreadcrumbsConfig{Items: items, Label: label, Ctx: ctx, CompactMobile: true})
}

type PagerConfig struct {
	PrevHref, PrevLabel string
	NextHref, NextLabel string

	// PrevDir and NextDir are the small direction labels; they default to "← Previous" and "Next →".
	PrevDir string
	// PrevDir and NextDir are the small direction labels; they default to "← Previous" and "Next →".
	NextDir string
}

func Pager(cfg PagerConfig) render.HTML {
	prevDir, nextDir := cfg.PrevDir, cfg.NextDir
	if prevDir == "" {
		prevDir = "← Previous"
	}
	if nextDir == "" {
		nextDir = "Next →"
	}
	prev := html.LinkHTML(html.LinkHTMLConfig{Href: cfg.PrevHref, Class: Style.Page(), Content: pagerCard(prevDir, cfg.PrevLabel)})
	var next render.HTML
	if cfg.NextHref != "" {
		next = html.LinkHTML(html.LinkHTMLConfig{Href: cfg.NextHref, Class: Style.PageWith(PageVariants{Next: true}), Content: pagerCard(nextDir, cfg.NextLabel)})
	}
	return html.Div(html.DivConfig{Class: Style.PagerFoot()}, html.Nav(html.NavConfig{Class: Style.Pager(), Label: "Docs pages"}, prev, next))
}

func pagerCard(dir, label string) render.HTML {
	return render.Join(
		html.Span(html.TextConfig{Class: Style.Dir()}, render.Text(dir)),
		html.Span(html.TextConfig{Class: Style.PageTitle()}, render.Text(label)),
	)
}
