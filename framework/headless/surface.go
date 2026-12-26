package headless

import (
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	xhtml "golang.org/x/net/html"
)

// Card parts.
const (
	PartCardHeader Part = "card-header"
	PartCardBody   Part = "card-body"
	PartCardInner  Part = "card-inner"
	PartCardAction Part = "card-action"
	// PartCardTitleLink is the link TitleHref wraps the title's words in.
	PartCardTitleLink Part = "card-title-link"
)

// CardProps configures a card.
type CardProps struct {
	Title        string      // the heading; with Desc empty too, no header renders
	TitleContent render.HTML // composed heading content; wins over Title
	TitleTag     string      // "h1" to "h6", "h3" by default
	Desc         string
	Href         string // makes the whole card one link; a URL the anchor policy refuses panics
	Footer       render.HTML
	Action       render.HTML // a control at the header's end; refused with Href

	// TitleHref links the title's words, the card's one link, which the
	// styling layer can stretch over the whole card while the card's
	// other controls stay reachable. Refused with Href, without a title,
	// with a TitleContent holding a link, or for a URL the anchor policy
	// refuses.
	TitleHref string
	// Article renders the root as an <article>: a card that stands on its
	// own, one of a feed or a grid of items. Refused with Href, whose root
	// is the link.
	Article bool

	ID         string // with a title, the title's id is "<ID>-title"
	ExtraAttrs html.Attrs

	Parts   Parts    // PartCardHeader is the one fillable part
	Strings *Strings // nil means the English defaults
}

// Card renders a card around its body.
// ValidateTitleTag resolves p.TitleTag (default "h3") and panics if it is not
// h1 through h6, matching [Card].
func (p CardProps) ValidateTitleTag() string {
	tag := orDefault(p.TitleTag, "h3")
	if len(tag) != 2 || tag[0] != 'h' || tag[1] < '1' || tag[1] > '6' {
		panic("headless: Card TitleTag must be h1 to h6, not " + strconv.Quote(tag))
	}
	return tag
}

func Card(p CardProps, s Classes, body ...render.HTML) render.HTML {
	titleHref := validateCardLinks(p)
	b, mark := p.Parts.Box(s, PartCardHeader), p.Href == ""
	var header, footer render.HTML
	if p.Title != "" || p.TitleContent != "" || p.Desc != "" || p.Action != "" || b.Filled(PartCardHeader) {
		header = cardHeaderEl(b, p, titleHref, mark)
	}
	if p.Footer != "" {
		footer = b.El("div", PartFooter, nil, p.Footer)
	}
	bodyEl := b.El("div", PartCardBody, internalIf(mark && len(body) == 0, nil), body...)
	own := rootAttrs(p.ExtraAttrs, p.ID, "href")
	if p.Href != "" {
		href := urlsafe.CleanAnchor(p.Href)
		if href == "" {
			panic("headless: Card Href " + strconv.Quote(p.Href) + " is not a URL the anchor policy allows")
		}
		own["href"] = href
		innerOwn := internalIf(!b.Filled(PartCardHeader) && p.TitleContent == "" && len(body) == 0 && p.Footer == "", nil)
		return b.El("a", PartRoot, own, b.El("div", PartCardInner, innerOwn, header, bodyEl, footer))
	}
	tag := "div"
	if p.Article {
		tag = "article"
	}
	return b.El(tag, PartRoot, own, header, bodyEl, footer)
}

func validateCardLinks(p CardProps) string {
	if p.Action != "" && p.Href != "" {
		panic("headless: Card Action and Href together nest a control inside the card's link")
	}
	if p.Article && p.Href != "" {
		panic("headless: Card Article and Href together — a linked card's root is the link; give an article its link with TitleHref")
	}
	if p.TitleHref == "" {
		return ""
	}
	switch {
	case p.Href != "":
		panic("headless: Card TitleHref and Href together nest the title's link inside the card's link")
	case p.Title == "" && p.TitleContent == "":
		panic("headless: Card TitleHref needs a Title — the link's words are the title's")
	case holdsInteractiveContent(string(p.TitleContent)):
		panic("headless: Card TitleHref with a TitleContent that holds a link, a control or a tabindex nests interactive content in the title's link")
	}
	titleHref := urlsafe.CleanAnchor(p.TitleHref)
	if titleHref == "" {
		panic("headless: Card TitleHref " + strconv.Quote(p.TitleHref) + " is not a URL the anchor policy allows")
	}
	return titleHref
}

func cardHeaderEl(b Box, p CardProps, titleHref string, mark bool) render.HTML {
	var titleEl, descEl, actionEl render.HTML
	if p.Title != "" || p.TitleContent != "" {
		tag := p.ValidateTitleTag()
		title := orDefaultHTML(p.TitleContent, render.Text(p.Title))
		if titleHref != "" {
			title = b.El("a", PartCardTitleLink, kv("href", titleHref), title)
		}
		var titleOwn html.Attrs
		if p.ID != "" {
			titleOwn = kv("id", p.ID+"-title")
		}
		// TitleContent is the caller's markup: a title holding it is never marked.
		titleEl = b.El(tag, PartTitle, internalIf(mark && p.Action != "" && p.TitleContent == "", titleOwn), title)
	}
	if p.Desc != "" {
		descEl = b.El("p", PartDesc, internalIf(mark && p.Action != "", nil), render.Text(p.Desc))
	}
	if p.Action != "" {
		actionEl = b.El("div", PartCardAction, nil, p.Action)
	}
	headOwn := internalIf(mark && p.Action == "" && !b.Filled(PartCardHeader), nil)
	return b.El("div", PartCardHeader, headOwn, b.Fill(PartCardHeader, group(titleEl, descEl, actionEl)))
}

func registerSpec_surface_1() {
	registerBuiltin(Spec{
		Name: "Card", Anatomy: []Part{PartRoot, PartTitle, PartCardTitleLink, PartDesc, PartCardHeader, PartCardAction, PartCardBody, PartCardInner, PartFooter},
		Fillable: []Part{PartCardHeader},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Card(CardProps{Title: "Deployments", Parts: parts}, s, render.Text("body"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("titled", "the common card: a heading, a line of context, a body",
					Card(CardProps{Title: "Deployments", Desc: "Last 24 hours"}, s, render.HTML("<p>Nothing yet.</p>"))),
				specCase("bare", "no title and no description means no header — an empty header is a stripe of padding that reads as a mistake",
					Card(CardProps{}, s, render.HTML("<p>Body only.</p>"))),
				specCase("footed", "the footer is where the actions that apply to the whole card live",
					Card(CardProps{Title: "Restart policy", Footer: Button(ButtonProps{Label: "Save", Variant: "primary"}, k.For("Button"))}, s, render.HTML("<p>On failure, up to 3 times.</p>"))),
				specCase("with a header action", "a feed's way to its full list sits at the header's end, beside the title it belongs to, not in a footer under the last row",
					Card(CardProps{Title: "Recent activity", Action: Button(ButtonProps{Label: "Audit log", Href: "/audit", Variant: "ghost"}, k.For("Button"))}, s, render.HTML("<p>Ada created INV-1.</p>"))),
				specCase("an article whose title is its link", "a card that is one item of a feed is an article, and its title carries the one link a styling layer stretches over the card, so the link's name is the title rather than every word on the card and the header action stays its own control",
					Card(CardProps{Title: "Release 0.98", Desc: "Nov 23", TitleHref: "/blog/0-98", Article: true, Action: Button(ButtonProps{Label: "Share", Variant: "ghost"}, k.For("Button"))}, s, render.HTML("<p>Breadcrumbs, copy and cards.</p>"))),
				specCase("the whole card is the link", "an href on the card makes the surface itself the affordance — one focusable link wrapping what the div showed, so the click target is the card a reader can see rather than a Read more crammed into the footer",
					Card(CardProps{Title: "blog", Desc: "2 vCPU, 4 GB", Href: "/apps/blog"}, s, render.HTML("<p>Deployed 3 days ago.</p>"))),
			}
		},
	})
}

// interactiveTags are the elements this check always refuses inside an <a>.
var interactiveTags = map[string]bool{
	"a": true, "button": true, "input": true, "select": true, "textarea": true, "label": true,
	"details": true, "summary": true, "iframe": true, "embed": true, "object": true,
}

// holdsInteractiveContent reports whether markup opens an element an <a>
// may not hold, an image with a usemap, or gives any element a tabindex
// or contenteditable attribute, with a value or without one. It tokenizes the markup, so a
// quoted ">" or an attribute value that names one of these does not
// mislead it, and words in the text are only text.
func holdsInteractiveContent(markup string) bool {
	z := xhtml.NewTokenizer(strings.NewReader(markup))
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return false
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if tag := string(name); interactiveTags[tag] || hasInteractiveAttr(z, tag, hasAttr) {
				return true
			}
		}
	}
}

func hasInteractiveAttr(z *xhtml.Tokenizer, tag string, hasAttr bool) bool {
	for hasAttr {
		var key []byte
		key, _, hasAttr = z.TagAttr()
		switch string(key) {
		case "tabindex", "contenteditable":
			return true
		case "usemap":
			if tag == "img" {
				return true
			}
		case "controls":
			if tag == "audio" || tag == "video" {
				return true
			}
		}
	}
	return false
}
