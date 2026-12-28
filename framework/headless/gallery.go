package headless

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// GalleryItem is one entry.
type GalleryItem struct {
	Src     string // required: the full image; an unsafe one degrades to the blank stub and a # link
	Thumb   string // the thumbnail, Src by default
	Alt     string // required: the image's description
	Caption string
	Width   int // the thumbnail's width, 200 by default
	Height  int // the thumbnail's height, 150 by default
}

// GalleryProps configures the gallery.
type GalleryProps struct {
	Items             []GalleryItem                      // required, at least one
	Label             string                             // required: names the list
	HrefFn            func(i int, it GalleryItem) string // per-item destination; empty keeps the full image
	ExtraAttrsPerItem map[int]html.Attrs                 // through Safe, on item N's anchor
	Lightbox          GalleryLightbox                    // opens a framework lightbox instead of navigating

	ID         string
	ExtraAttrs html.Attrs

	Parts Parts
}

// GalleryLightbox names the lightbox a gallery's items open; it is a typed prop because its keys are data-cui-* wiring.
type GalleryLightbox struct {
	Name  string // required for the wiring: the Name of a mounted framework/ui.Lightbox
	Group string // the data-fui-lightbox-group the viewer's nav walks; "<Name>-gallery" by default
}

// Gallery renders the image list.
func Gallery(p GalleryProps, s Classes) render.HTML {
	if len(p.Items) == 0 {
		panic("headless: Gallery requires at least one item — an empty gallery is a list that lists nothing")
	}
	checkLabel("Gallery", "Label", p.Label)
	if p.Lightbox.Name != "" {
		checkNoControlBytes("Gallery", "Lightbox.Name", p.Lightbox.Name)
		checkNoControlBytes("Gallery", "Lightbox.Group", p.Lightbox.Group)
	}
	b := p.Parts.Box(s)
	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, "aria-label"), "aria-label", scrubControlBytes(p.Label))
	items := make([]render.HTML, len(p.Items))
	for i, it := range p.Items {
		items[i] = galleryItem(b, i, it, p)
	}
	return b.El("ul", PartRoot, own, items...)
}

func cleanGalleryImage(src string) string {
	return orDefault(urlsafe.Clean(src, urlsafe.ImageSource), "/__gofastr/blank.png")
}

func galleryItem(b Box, i int, it GalleryItem, p GalleryProps) render.HTML {
	requireNonEmpty("Gallery item", "Src", it.Src, "a link to nothing is not a fallback")
	alt := scrubControlBytes(it.Alt)
	requireNonEmpty("Gallery item", "Alt", alt, "an image with no description is decoration lying about being content")
	href := safeHref(it.Src)
	if p.HrefFn != nil {
		if h := p.HrefFn(i, it); h != "" {
			href = safeHref(h)
		}
	}
	w, h := it.Width, it.Height
	if w == 0 {
		w = 200
	}
	if h == 0 {
		h = 150
	}
	linkAttrs := putKV(Safe(p.ExtraAttrsPerItem[i], "href"), "href", href)
	if p.Lightbox.Name != "" {
		applyGalleryLightbox(linkAttrs, it, alt, p.Lightbox)
	}
	img := b.El("img", PartBody, kv("src", cleanGalleryImage(orDefault(it.Thumb, it.Src)), "alt", alt, "width", strconv.Itoa(w), "height", strconv.Itoa(h)))
	link := b.El("a", PartLabel, linkAttrs, img)
	if it.Caption == "" {
		return b.El("li", PartControl, Internal(nil), link)
	}
	return b.El("li", PartControl, Internal(nil),
		b.El("figure", PartHeader, nil, link, b.El("figcaption", PartText, nil, render.Tag("span", nil, render.Text(scrubControlBytes(it.Caption))))))
}

func applyGalleryLightbox(linkAttrs html.Attrs, it GalleryItem, alt string, lb GalleryLightbox) {
	group := orDefault(lb.Group, lb.Name+"-gallery")
	dl := "src=" + deeplinkEscape(cleanGalleryImage(it.Src)) + "&alt=" + deeplinkEscape(alt) + "&group=" + deeplinkEscape(group)
	if it.Caption != "" {
		dl += "&caption=" + deeplinkEscape(scrubControlBytes(it.Caption))
	}
	putKV(linkAttrs, "data-cui-open", lb.Name, "data-cui-deeplink", dl)
	//gofastr:allow(layerprefix) the gallery link carries the framework lightbox module's group key by explicit Wiring; the hui family is the unwired render
	linkAttrs["data-fui-lightbox-group"] = group
}

// deeplinkEscape encodes a deeplink key or value for the runtime's split on & and = and its decodeURIComponent.
func deeplinkEscape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

func registerSpec_gallery_1() {
	registerBuiltin(Spec{
		Name: "Gallery", Anatomy: []Part{PartRoot, PartControl, PartHeader, PartLabel, PartBody, PartText},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Gallery(GalleryProps{Label: "Screenshots", Items: []GalleryItem{{Src: "/a.png", Alt: "A"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a gallery with captions", "every item is a real link to the full image, so the gallery works with no script at all",
					Gallery(GalleryProps{Label: "Screenshots", Items: []GalleryItem{{Src: "/one.png", Alt: "The dashboard", Caption: "Overview"}, {Src: "/two.png", Alt: "The settings", Thumb: "/two-thumb.png"}}}, s)),
				specCase("a gallery with per-item hrefs", "a caller's href replaces the full-image fallback per item, and an unsafe one degrades instead of shipping",
					Gallery(GalleryProps{Label: "Photos", HrefFn: func(i int, it GalleryItem) string {
						if i == 0 {
							return "/detail/one"
						}
						return "javascript:alert(1)"
					}, Items: []GalleryItem{{Src: "/one.png", Alt: "One"}, {Src: "/two.png", Alt: "Two"}}}, s)),
				specCase("a gallery wired to a lightbox", "the click opens the named overlay through the widget runtime's open contract, and the anchor keeps the full-image href for a reader with no script",
					Gallery(GalleryProps{Label: "Shots", Lightbox: GalleryLightbox{Name: "docs", Group: "docs-gallery"}, Items: []GalleryItem{{Src: "/one.png", Alt: "The dashboard", Caption: "Overview"}}}, s)),
			}
		},
	})
}
