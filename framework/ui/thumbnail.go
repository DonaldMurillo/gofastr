package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// ThumbnailSize sets the box's edge.
type ThumbnailSize string

const (
	ThumbnailSM ThumbnailSize = "sm" // 2rem, a table row
	ThumbnailMD ThumbnailSize = ""   // 4rem (default)
	ThumbnailLG ThumbnailSize = "lg" // 8rem, a record page
)

// ThumbnailConfig configures a thumbnail.
type ThumbnailConfig struct {
	// Src is the image URL; one the image policy refuses draws nothing.
	Src string
	// Alt is the image's accessible name; empty marks it decorative.
	Alt  string
	Size ThumbnailSize

	ID    string
	Class string

	// ExtraAttrs lands on the root <span>; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

var thumbnailStyle = registry.LazyStyle{Name: "ui-thumbnail", CSS: thumbnailCSS}

// Thumbnail renders a lazily loaded image covering a square box. It
// returns "" when Src is empty or refused.
func Thumbnail(cfg ThumbnailConfig) render.HTML {
	src := urlsafe.Clean(cfg.Src, urlsafe.ImageSource)
	if src == "" {
		return ""
	}
	cls := "fui-thumbnail"
	if cfg.Size != ThumbnailMD {
		cls += " fui-thumbnail--" + string(cfg.Size)
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	img := html.Image(html.ImageConfig{
		Src: src, Alt: cfg.Alt, Class: "fui-thumbnail__img",
		ExtraAttrs: html.Attrs{"loading": "lazy", "decoding": "async", "data-cui-internal": ""},
	})
	return thumbnailStyle.WrapHTML(html.Span(html.TextConfig{Class: cls, ID: cfg.ID, ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)}, img))
}

func thumbnailCSS(_ style.Theme) string {
	return staticCSS("thumbnail.css")
}
