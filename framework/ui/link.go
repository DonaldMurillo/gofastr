package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// LinkVariant chooses the visual treatment of a Link.
type LinkVariant string

const (
	LinkInline LinkVariant = ""       // a link in prose, underlined
	LinkAction LinkVariant = "action" // a row action with a touch-target tap area
	LinkMuted  LinkVariant = "muted"  // a quiet "see all" link
	LinkTitle  LinkVariant = "title"  // a record's name heading a row or card
)

// LinkConfig configures a Link.
type LinkConfig struct {
	Href    string // required
	Text    string // required visible text
	Variant LinkVariant
	// External opens the link in a new tab with target="_blank" and
	// rel="noopener noreferrer", and owns target and rel against ExtraAttrs.
	External bool
	Class    string
	ID       string
	// ExtraAttrs reach the <a>, data-cui-* wiring included; class, id,
	// href, on* handlers and control-byte values are dropped, along with
	// target and rel when External is set.
	ExtraAttrs html.Attrs
}

// Link renders an anchor with a typed variant; an unsafe Href becomes "#".
func Link(cfg LinkConfig) render.HTML {
	if cfg.Href == "" {
		panic("ui: Link requires Href")
	}
	if cfg.Text == "" {
		panic("ui: Link requires Text")
	}
	switch cfg.Variant {
	case LinkInline, LinkAction, LinkMuted, LinkTitle:
	default:
		panic("ui: Link unknown Variant " + string(cfg.Variant) +
			`. Pick one of: "" (inline), action, muted, title`)
	}
	cls := "fui-link"
	if cfg.Variant != LinkInline {
		cls += " fui-link--" + string(cfg.Variant)
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	href := urlsafe.CleanAnchor(cfg.Href)
	if href == "" {
		href = "#"
	}
	owned := []string{"href"}
	if cfg.External {
		owned = append(owned, "target", "rel")
	}
	extra := html.SafeCarrierAttrs(scrubAttrs(cfg.ExtraAttrs), owned...)
	if cfg.External {
		if extra == nil {
			extra = html.Attrs{}
		}
		extra["target"] = "_blank"
		extra["rel"] = "noopener noreferrer"
	}
	return linkStyle.WrapHTML(html.Link(html.LinkConfig{
		Href:       href,
		Text:       cfg.Text,
		Class:      cls,
		ID:         cfg.ID,
		ExtraAttrs: extra,
	}))
}

var linkStyle = registry.LazyStyle{Name: "ui-link", CSS: linkCSS}

func linkCSS(_ style.Theme) string {
	return staticCSS("link.css")
}
