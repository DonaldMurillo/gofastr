package ui

import (
	"strings"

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

func resolveOptionalNode(n render.Node) (render.HTML, bool) {
	if n == nil {
		return "", false
	}
	if h, ok := n.(render.HTML); ok {
		return h, h != ""
	}
	h := render.Render(n)
	return h, h != ""
}

func resolveOptionalNodes(nodes []render.Node) (render.HTML, bool) {
	if len(nodes) == 0 {
		return "", false
	}
	pb := render.AcquireBuf(256)
	defer render.ReleaseBuf(pb)
	renderNodes(pb, nodes)
	if pb.Len() == 0 {
		return "", false
	}
	return pb.HTML(), true
}

func (n cardNode) RenderTo(w *render.Buf) {
	headerHTML, hasHeader := resolveOptionalNode(n.cfg.Header)
	headingContentHTML, hasHeadingContent := resolveOptionalNode(n.cfg.HeadingContent)
	if n.cfg.Href != "" || n.cfg.HeadingHref != "" || hasHeader || hasHeadingContent {
		w.WriteHTML(n.fallbackHTML(headerHTML, headingContentHTML))
		return
	}
	tag := "div"
	if n.cfg.Article {
		tag = "article"
	}
	var classB strings.Builder
	classB.WriteString("fui-card")
	if n.cfg.Variant != CardElevated && n.cfg.Variant != "" {
		classB.WriteString(" fui-card--")
		classB.WriteString(string(n.cfg.Variant))
	}
	if n.cfg.Class != "" {
		classB.WriteByte(' ')
		classB.WriteString(n.cfg.Class)
	}
	writeSimpleRootOpen(w, tag, classB.String(), n.cfg.ID, "ui-card", headless.Safe(n.cfg.ExtraAttrs, "class", "id", "href"))
	n.writeHeader(w)
	n.writeBody(w)
	if footerHTML, hasFooter := resolveOptionalNode(n.cfg.Footer); hasFooter {
		w.WriteString(`<div class="fui-card__footer">`)
		w.WriteHTML(footerHTML)
		w.WriteString(`</div>`)
	}
	w.WriteString("</")
	w.WriteString(tag)
	w.PutByte('>')
}

func (n cardNode) writeHeader(w *render.Buf) {
	actionHTML, hasAction := resolveOptionalNode(n.cfg.Action)
	if n.cfg.Heading == "" && n.cfg.Description == "" && !hasAction {
		return
	}
	w.WriteString(`<div class="fui-card__header"`)
	if !hasAction {
		w.WriteString(` data-cui-internal=""`)
	}
	w.PutByte('>')
	if n.cfg.Heading != "" {
		tTag := "h3"
		if n.cfg.HeadingLevel > 0 {
			tTag = headless.CardProps{TitleTag: "h" + string(rune('0'+n.cfg.HeadingLevel))}.ValidateTitleTag()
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
		w.WriteHTML(actionHTML)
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

func (n cardNode) fallbackHTML(headerHTML, headingContentHTML render.HTML) render.HTML {
	body := make([]render.HTML, len(n.body))
	for i, child := range n.body {
		body[i] = render.Render(child)
	}
	return Card(CardConfig{
		Heading:        n.cfg.Heading,
		HeadingContent: headingContentHTML,
		HeadingLevel:   n.cfg.HeadingLevel,
		Description:    n.cfg.Description,
		Header:         headerHTML,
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
	if cfg.Heading != "" && cfg.HeadingLevel > 0 {
		headless.CardProps{TitleTag: "h" + string(rune('0'+cfg.HeadingLevel))}.ValidateTitleTag()
	}
	return cardNode{cfg: cfg, body: body}
}

type collapsibleNode struct {
	cfg  CollapsibleConfig
	body []render.Node
}

func (n collapsibleNode) RenderTo(w *render.Buf) {
	class := "fui-collapsible"
	if n.cfg.Class != "" {
		class += " " + n.cfg.Class
	}
	safe := headless.Safe(n.cfg.ExtraAttrs, "open", "name")
	w.WriteString("<details")
	if len(safe) == 0 {
		w.WriteAttr("class", class)
		w.WriteString(` data-hui-disclosure=""`)
		if n.cfg.ID != "" {
			w.WriteAttr("id", n.cfg.ID)
		}
		if n.cfg.Name != "" {
			w.WriteAttr("name", n.cfg.Name)
		}
		if n.cfg.Open {
			w.WriteString(` open=""`)
		}
	} else {
		var stack [16]attrKV
		kvs := appendSafeMap(stack[:0], safe)
		kvs = append(kvs, attrKV{k: "class", v: class}, attrKV{k: "data-hui-disclosure", v: ""})
		kvs = appendAttrKV(kvs, "id", n.cfg.ID)
		kvs = appendAttrKV(kvs, "name", n.cfg.Name)
		if n.cfg.Open {
			kvs = append(kvs, attrKV{k: "open", v: ""})
		}
		writeSortedAttrs(w, kvs)
	}
	w.WriteString(` data-cui-comp="fui-collapsible"><summary class="fui-collapsible__summary" data-cui-internal=""><span data-cui-internal="">`)
	w.WriteEscaped(n.cfg.Summary)
	w.WriteString(`</span></summary><div class="fui-collapsible__content"`)
	if len(n.body) == 0 {
		w.WriteString(` data-cui-internal=""></div></details>`)
		return
	}
	pb := render.AcquireBuf(2 << 10)
	defer render.ReleaseBuf(pb)
	renderNodes(pb, n.body)
	if pb.Len() == 0 || headless.OwnedSlot(render.HTML(pb.Bytes())) {
		w.WriteString(` data-cui-internal=""`)
	}
	w.PutByte('>')
	w.WriteBytes(pb.Bytes())
	w.WriteString(`</div></details>`)
}

// CollapsibleNode returns a lazy [render.Node] for [Collapsible].
func CollapsibleNode(cfg CollapsibleConfig, body ...render.Node) render.Node {
	if cfg.Summary == "" {
		panic("ui: Collapsible requires Summary — a details whose summary says nothing is a button with no name")
	}
	headless.DisclosureProps{Summary: render.Text(cfg.Summary), Name: cfg.Name}.Validate()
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
	var classB strings.Builder
	classB.WriteString("fui-stat-card")
	if n.cfg.Plain {
		classB.WriteString(" fui-stat-card--plain")
	}
	if n.cfg.Tile {
		classB.WriteString(" fui-stat-card--tile")
	}
	if n.cfg.Class != "" {
		classB.WriteByte(' ')
		classB.WriteString(n.cfg.Class)
	}
	writeSimpleRootOpen(w, "div", classB.String(), n.cfg.ID, "ui-stat-card", headless.Safe(n.cfg.ExtraAttrs, "class", "id"))
	w.WriteString(`<p class="fui-stat-card__label" data-cui-internal="">`)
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
	headless.StatCardProps{Label: cfg.Label, Value: cfg.Value, Direction: string(cfg.Direction)}.Validate()
	return statCardNode{cfg: cfg}
}
