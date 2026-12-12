package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// CardNodeConfig configures [CardNode] with lazy [render.Node] slots.
type CardNodeConfig struct {
	Heading        string
	HeadingContent render.Node
	HeadingLevel   int
	Description    string
	Header         render.Node
	Footer         render.Node
	Action         render.Node
	Variant        CardVariant
	Href           string
	HeadingHref    string
	Article        bool
	ID             string
	Class          string
	ExtraAttrs     html.Attrs
}

type cardNode struct {
	cfg  CardNodeConfig
	body []render.Node
}

func (n cardNode) isSimple() bool {
	return n.cfg.Href == "" && n.cfg.HeadingHref == "" && n.cfg.Header == nil && n.cfg.HeadingContent == nil
}

func (n cardNode) RenderTo(w *render.Buf) {
	if !n.isSimple() {
		w.WriteHTML(n.fallbackHTML())
		return
	}
	tag := "div"
	if n.cfg.Article {
		tag = "article"
	}
	w.PutByte('<')
	w.WriteString(tag)
	w.WriteString(` class="fui-card`)
	if n.cfg.Variant != CardElevated && n.cfg.Variant != "" {
		w.WriteString(" fui-card--")
		w.WriteString(string(n.cfg.Variant))
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.PutByte('"')
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id", "href"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.WriteString(` data-cui-comp="ui-card">`)
	n.writeHeader(w)
	n.writeBody(w)
	if n.cfg.Footer != nil {
		w.WriteString(`<div class="fui-card__footer">`)
		n.cfg.Footer.RenderTo(w)
		w.WriteString(`</div>`)
	}
	w.WriteString("</")
	w.WriteString(tag)
	w.PutByte('>')
}

func (n cardNode) writeHeader(w *render.Buf) {
	if n.cfg.Heading == "" && n.cfg.Description == "" && n.cfg.Action == nil {
		return
	}
	hasAction := n.cfg.Action != nil
	w.WriteString(`<div class="fui-card__header"`)
	if !hasAction {
		w.WriteString(` data-cui-internal=""`)
	}
	w.PutByte('>')
	if n.cfg.Heading != "" {
		tTag := "h3"
		if n.cfg.HeadingLevel >= 1 && n.cfg.HeadingLevel <= 6 {
			tTag = "h" + string(rune('0'+n.cfg.HeadingLevel))
		}
		w.PutByte('<')
		w.WriteString(tTag)
		w.WriteString(` class="fui-card__heading"`)
		if hasAction {
			w.WriteString(` data-cui-internal=""`)
		}
		if n.cfg.ID != "" {
			w.WriteAttr("id", n.cfg.ID+"-title")
		}
		w.PutByte('>')
		w.WriteEscaped(n.cfg.Heading)
		w.WriteString("</")
		w.WriteString(tTag)
		w.PutByte('>')
	}
	if n.cfg.Description != "" {
		w.WriteString(`<p class="fui-card__description"`)
		if hasAction {
			w.WriteString(` data-cui-internal=""`)
		}
		w.PutByte('>')
		w.WriteEscaped(n.cfg.Description)
		w.WriteString(`</p>`)
	}
	if hasAction {
		w.WriteString(`<div class="fui-card__action">`)
		n.cfg.Action.RenderTo(w)
		w.WriteString(`</div>`)
	}
	w.WriteString(`</div>`)
}

func (n cardNode) writeBody(w *render.Buf) {
	w.WriteString(`<div class="fui-card__body"`)
	if len(n.body) == 0 {
		w.WriteString(` data-cui-internal=""`)
	}
	w.PutByte('>')
	renderNodes(w, n.body)
	w.WriteString(`</div>`)
}

func (n cardNode) fallbackHTML() render.HTML {
	body := make([]render.HTML, len(n.body))
	for i, child := range n.body {
		body[i] = render.Render(child)
	}
	return Card(CardConfig{
		Heading:        n.cfg.Heading,
		HeadingContent: render.Render(n.cfg.HeadingContent),
		HeadingLevel:   n.cfg.HeadingLevel,
		Description:    n.cfg.Description,
		Header:         render.Render(n.cfg.Header),
		Footer:         render.Render(n.cfg.Footer),
		Action:         render.Render(n.cfg.Action),
		Variant:        n.cfg.Variant,
		Href:           n.cfg.Href,
		HeadingHref:    n.cfg.HeadingHref,
		Article:        n.cfg.Article,
		ID:             n.cfg.ID,
		Class:          n.cfg.Class,
		ExtraAttrs:     headless.Safe(n.cfg.ExtraAttrs, "class", "id", "href"),
	}, body...)
}

// CardNode returns a lazy [render.Node] for [Card].
func CardNode(cfg CardNodeConfig, body ...render.Node) render.Node {
	checkCardVariant(cfg.Variant)
	return cardNode{cfg: cfg, body: body}
}

type collapsibleNode struct {
	cfg  CollapsibleConfig
	body []render.Node
}

func (n collapsibleNode) RenderTo(w *render.Buf) {
	w.WriteString(`<details class="fui-collapsible`)
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-hui-disclosure=""`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if n.cfg.Name != "" {
		w.WriteAttr("name", n.cfg.Name)
	}
	if n.cfg.Open {
		w.WriteString(` open=""`)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "open", "name"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.WriteString(` data-cui-comp="fui-collapsible"><summary class="fui-collapsible__summary" data-cui-internal=""><span data-cui-internal="">`)
	w.WriteEscaped(n.cfg.Summary)
	w.WriteString(`</span></summary><div class="fui-collapsible__content"`)
	if len(n.body) == 0 {
		w.WriteString(` data-cui-internal=""`)
	}
	w.PutByte('>')
	renderNodes(w, n.body)
	w.WriteString(`</div></details>`)
}

// CollapsibleNode returns a lazy [render.Node] for [Collapsible].
func CollapsibleNode(cfg CollapsibleConfig, body ...render.Node) render.Node {
	if cfg.Summary == "" {
		panic("ui: Collapsible requires Summary — a details whose summary says nothing is a button with no name")
	}
	return collapsibleNode{cfg: cfg, body: body}
}

type statCardNode struct {
	cfg StatCardConfig
}

func (n statCardNode) RenderTo(w *render.Buf) {
	if n.cfg.Icon != "" || n.cfg.Href != "" || n.cfg.Action != "" || n.cfg.Trend != "" {
		w.WriteHTML(StatCard(n.cfg))
		return
	}
	w.WriteString(`<div class="fui-stat-card`)
	if n.cfg.Plain {
		w.WriteString(" fui-stat-card--plain")
	}
	if n.cfg.Tile {
		w.WriteString(" fui-stat-card--tile")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-stat-card"`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.WriteString(`><p class="fui-stat-card__label" data-cui-internal="">`)
	w.WriteEscaped(n.cfg.Label)
	w.WriteString(`</p><p class="fui-stat-card__value" data-cui-internal="">`)
	w.WriteEscaped(n.cfg.Value)
	w.WriteString(`</p></div>`)
}

// StatCardNode returns a lazy [render.Node] for [StatCard].
func StatCardNode(cfg StatCardConfig) render.Node {
	if cfg.Label == "" {
		panic("ui: StatCard requires Label")
	}
	if cfg.Value == "" {
		panic("ui: StatCard requires Value")
	}
	return statCardNode{cfg: cfg}
}
