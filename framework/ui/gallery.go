package ui

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// GalleryVariant picks the surface layout: a grid, a scroll-snap strip
// or masonry columns.
type GalleryVariant string

const (
	GalleryGrid    GalleryVariant = ""
	GalleryStrip   GalleryVariant = "strip"
	GalleryMasonry GalleryVariant = "masonry"
)

// GalleryCaptionMode picks where captions render.
type GalleryCaptionMode string

const (
	GalleryCaptionBelow   GalleryCaptionMode = ""        // <figcaption> under each thumb
	GalleryCaptionOverlay GalleryCaptionMode = "overlay" // gradient + text over the bottom of each thumb on hover/focus
	GalleryCaptionOff     GalleryCaptionMode = "off"     // no caption
)

// GalleryItem is one entry.
type GalleryItem struct {
	// Src is the full-resolution image URL (required).
	Src string
	// Thumb is the thumbnail URL. Defaults to Src.
	Thumb string
	// Alt is the accessible image description (required).
	Alt string
	// Caption is optional text shown per CaptionMode.
	Caption string
	// Width / Height size the thumbnail. Default 200×150.
	Width  int
	Height int
}

// GalleryConfig configures a Gallery.
type GalleryConfig struct {
	// Ctx is the request context the default label is said in.
	Ctx context.Context

	Variant GalleryVariant
	// Items are the entries (≥1).
	Items []GalleryItem
	// Label names the gallery list. Default "Image gallery".
	Label string
	// Columns is the most columns a grid or masonry shows (1 to 12,
	// default 3); grid tracks never shrink below --ui-gallery-min.
	Columns int
	// Gap between thumbs. Default GapMD.
	Gap Gap
	// Lightbox is the Name of a paired Lightbox each item opens.
	Lightbox string
	// HrefFn returns each item's destination; ignored when Lightbox is set.
	HrefFn func(i int, it GalleryItem) string
	// CaptionMode controls caption rendering. Default Below.
	CaptionMode GalleryCaptionMode
	ID          string
	Class       string
	// ExtraAttrs lands on the root <ul>; class, id, data-cui-* and aria-label are dropped.
	ExtraAttrs html.Attrs
}

// Gallery renders the thumbnail surface. Without Lightbox or HrefFn an
// item's anchor opens Src in a new tab. It panics without items, on an
// item without Alt, or on an unknown Variant, CaptionMode or Gap.
func Gallery(cfg GalleryConfig) render.HTML {
	if len(cfg.Items) == 0 {
		panic("ui: Gallery requires ≥1 Item")
	}
	switch cfg.Variant {
	case GalleryGrid, GalleryStrip, GalleryMasonry:
	default:
		panic("ui: Gallery unknown Variant " + string(cfg.Variant) +
			`. Pick one of: "" (grid), strip, masonry`)
	}
	switch cfg.CaptionMode {
	case GalleryCaptionBelow, GalleryCaptionOverlay, GalleryCaptionOff:
	default:
		panic("ui: Gallery unknown CaptionMode " + string(cfg.CaptionMode))
	}
	label := cfg.Label
	if label == "" {
		label = i18nui.GalleryLabel.Text(cfg.Ctx)
	}
	cols := cfg.Columns
	if cols == 0 {
		cols = 3
	}
	gap := cfg.Gap
	if gap != "" && gap != "xs" && gap != "sm" && gap != "lg" && gap != "xl" {
		panic("ui: Gallery unknown Gap " + string(gap))
	}

	rootCls := "fui-gallery"
	if cfg.Variant != GalleryGrid {
		rootCls += " fui-gallery--" + string(cfg.Variant)
	}
	if cfg.CaptionMode != GalleryCaptionBelow {
		rootCls += " fui-gallery--cap-" + string(cfg.CaptionMode)
	}
	if gap != "" {
		rootCls += " fui-gallery--gap-" + string(gap)
	}
	if cfg.Variant != GalleryStrip {
		rootCls += " fui-gallery--cols-" + strconv.Itoa(min(max(cols, 1), 12))
	}
	if cfg.Class != "" {
		rootCls += " " + cfg.Class
	}

	classes := headless.Classes{
		headless.PartRoot:    rootCls,
		headless.PartControl: "fui-gallery__row",
		headless.PartHeader:  "fui-gallery__figure",
		headless.PartLabel:   "fui-gallery__item",
		headless.PartBody:    "fui-gallery__thumb",
		headless.PartText:    "fui-gallery__caption",
	}

	items := make([]headless.GalleryItem, len(cfg.Items))
	for i, it := range cfg.Items {
		caption := it.Caption
		if cfg.CaptionMode == GalleryCaptionOff {
			caption = ""
		}
		items[i] = headless.GalleryItem{
			Src: it.Src, Thumb: it.Thumb, Alt: it.Alt,
			Caption: caption, Width: it.Width, Height: it.Height,
		}
	}

	var perItem map[int]html.Attrs
	if cfg.HrefFn == nil {
		perItem = make(map[int]html.Attrs, len(items))
		for i, it := range items {
			if urlsafe.CleanAnchor(it.Src) == "" {
				continue
			}
			perItem[i] = html.Attrs{"target": "_blank", "rel": "noopener"}
		}
	}

	var hrefFn func(i int, it headless.GalleryItem) string
	if cfg.HrefFn != nil && cfg.Lightbox == "" {
		hrefFn = func(i int, it headless.GalleryItem) string {
			return cfg.HrefFn(i, cfg.Items[i])
		}
	}

	var lightbox headless.GalleryLightbox
	if cfg.Lightbox != "" {
		group := cfg.ID
		if group == "" {
			group = cfg.Lightbox + "-gallery"
		}
		lightbox = headless.GalleryLightbox{Name: cfg.Lightbox, Group: group}
	}

	out := headless.Gallery(headless.GalleryProps{
		Items:             items,
		Label:             label,
		HrefFn:            hrefFn,
		Lightbox:          lightbox,
		ExtraAttrsPerItem: perItem,
		ID:                cfg.ID,
		ExtraAttrs:        headless.Safe(cfg.ExtraAttrs, "aria-label"),
		Parts: headless.Parts{Attrs: headless.PartAttrs{
			headless.PartBody: {"loading": "lazy"},
		}},
	}, classes)
	return galleryStyle.WrapHTML(out)
}

var galleryStyle = registry.LazyStyle{Name: "ui-gallery", CSS: galleryCSS}

func galleryCSS(_ style.Theme) string {
	return staticCSS("gallery.css")
}
