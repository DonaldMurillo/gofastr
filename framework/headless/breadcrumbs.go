package headless

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	PartBreadcrumbList      Part = "breadcrumb-list"
	PartBreadcrumbItem      Part = "breadcrumb-item"
	PartBreadcrumbLink      Part = "breadcrumb-link"
	PartBreadcrumbSeparator Part = "breadcrumb-separator"
)

// Breadcrumb is one step in the trail.
type Breadcrumb struct {
	// Text is the step's visible label. Required.
	Text string
	// Href is the step's destination; the last step without one is the current page.
	Href string
	// Current marks the step as the current page, rendered as text, whatever its Href.
	Current bool
}

// BreadcrumbsProps configures the trail.
type BreadcrumbsProps struct {
	// Label names the landmark; empty takes Strings.BreadcrumbsLabel.
	Label string
	// Items are the steps, shallowest first. Required.
	Items []Breadcrumb
	// SeparatorsInCSS renders no separator element: the styling layer
	// draws the separators as generated content, so they stay out of the
	// trail's text when it is selected and copied.
	SeparatorsInCSS bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// Breadcrumbs renders the trail.
func Breadcrumbs(p BreadcrumbsProps, s Classes) render.HTML {
	if len(p.Items) == 0 {
		panic("headless: Breadcrumbs requires Items — an empty trail is a navigation landmark that names nothing; render nothing at all instead")
	}
	w := p.Strings.readOnly()
	for i, it := range p.Items {
		checkLabel("Breadcrumb "+strconv.Itoa(i), "Text", it.Text)
	}
	b := p.Parts.Box(s)
	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, "aria-label"), "aria-label", orDefault(p.Label, w.BreadcrumbsLabel))

	items := make([]render.HTML, 0, len(p.Items))
	for i, c := range p.Items {
		href := urlsafe.CleanAnchor(c.Href)
		current := c.Current || (c.Href == "" && i == len(p.Items)-1)
		text := render.Text(scrubControlBytes(c.Text))
		var kids []render.HTML
		if i > 0 && !p.SeparatorsInCSS {
			kids = append(kids, b.El("span", PartBreadcrumbSeparator, kv("aria-hidden", "true"), render.Text("/")))
		}
		switch {
		case current:
			kids = append(kids, b.El("span", PartBreadcrumbLink, kv("aria-current", "page"), text))
		case href == "":
			kids = append(kids, b.El("span", PartBreadcrumbLink, nil, text))
		default:
			kids = append(kids, b.El("a", PartBreadcrumbLink, kv("href", href), text))
		}
		items = append(items, b.El("li", PartBreadcrumbItem, nil, kids...))
	}
	return b.El("nav", PartRoot, own, b.El("ol", PartBreadcrumbList, Internal(nil), items...))
}

func registerSpec_breadcrumbs_1() {
	registerBuiltin(Spec{
		Name:    "Breadcrumbs",
		Anatomy: []Part{PartRoot, PartBreadcrumbList, PartBreadcrumbItem, PartBreadcrumbLink, PartBreadcrumbSeparator},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Breadcrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Docs", Href: "/docs/"}, {Text: "Modeling", Href: "/docs/#modeling"}, {Text: "Entities"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a trail ending on the current page", "the ordered list is the hierarchy and the last step names the page as text with aria-current, so a reader knows where they are without a link that goes nowhere",
					Breadcrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Docs", Href: "/docs/"}, {Text: "Entities"}}}, s)),
				specCase("the unlabelled landmark names itself", "a trail with no label of its own still names its navigation landmark — the default word is the one Strings carries, so a translated page says it in the reader's language",
					Breadcrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Here"}}}, s)),
				specCase("separators drawn by the styling layer", "with SeparatorsInCSS the list holds only the steps, and the kit's sheet draws each slash as generated content with empty alternative text, so a copied trail is its words and a screen reader hears no slash",
					Breadcrumbs(BreadcrumbsProps{SeparatorsInCSS: true, Items: []Breadcrumb{{Text: "Home", Href: "/"}, {Text: "Docs", Href: "/docs/"}, {Text: "Entities"}}}, s)),
				specCase("a page linked inside its own trail", "Current turns a linked step into the page's name for itself — the href the caller supplied stays on the steps around it, and the trail still ends in text",
					Breadcrumbs(BreadcrumbsProps{Items: []Breadcrumb{{Text: "Settings", Href: "/settings"}, {Text: "Profile", Href: "/settings/profile", Current: true}}}, s)),
			}
		},
	})
}
