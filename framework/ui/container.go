package ui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// ContainerWidth picks the max-inline-size cap.
type ContainerWidth string

const (
	// ContainerNarrow caps at ~640px: long-form prose, marketing.
	ContainerNarrow ContainerWidth = "narrow"
	// ContainerDefault caps at ~1080px: most pages.
	ContainerDefault ContainerWidth = ""
	// ContainerWide caps at the wide width (1280px default): dashboards.
	ContainerWide ContainerWidth = "wide"
	// ContainerPage caps at the page measure (--size-page-width, 66rem), the column a
	// recipe's main shares with its header and footer bands; the gutter sits outside it.
	ContainerPage ContainerWidth = "page"
	// ContainerFull removes the cap; padding still applies.
	ContainerFull ContainerWidth = "full"
)

// ContainerPad picks the block padding between the site header, the content and
// the footer. A padded container also takes the page gutter, except in an app frame.
type ContainerPad string

const (
	// ContainerPadNone adds no block padding.
	ContainerPadNone ContainerPad = ""
	// ContainerPadPage pads both ends: the main region of a marketing or editorial page.
	ContainerPadPage ContainerPad = "page"
	// ContainerPadEnd pads only the end, clearing the footer.
	ContainerPadEnd ContainerPad = "end"
)

// ContainerConfig configures a Container.
type ContainerConfig struct {
	// Width picks the max-inline-size. Defaults to ContainerDefault.
	Width ContainerWidth
	// Pad picks the block padding. Defaults to ContainerPadNone.
	Pad ContainerPad
	// Start pins the column to the inline start with no gutter, for a frame that pads
	// its own content. The default centers it.
	Start bool
	// Query opts this container into CSS container queries by setting
	// container-type: inline-size on the root (.fui-container--query).
	// Off by default so containment and fixed-positioning contexts stay explicit.
	Query bool
	// As picks the tag, "div" by default.
	As    string
	ID    string
	Class string
	// ExtraAttrs is forwarded to the root without the keys the component owns.
	ExtraAttrs html.Attrs
}

func containerModifierClass(cfg ContainerConfig) string {
	class := strings.TrimSpace(cfg.Class)
	switch cfg.Pad {
	case ContainerPadNone:
	case ContainerPadPage, ContainerPadEnd:
		class = strings.TrimSpace("fui-container--pad-" + string(cfg.Pad) + " " + class)
	default:
		panic("ui: Container unknown Pad " + string(cfg.Pad) +
			`. Pick one of: "" (none), page, end`)
	}
	if cfg.Start {
		class = strings.TrimSpace("fui-container--start " + class)
	}
	if cfg.Query {
		class = strings.TrimSpace("fui-container--query " + class)
	}
	return class
}

// Container renders a max-width wrapper.
func Container(cfg ContainerConfig, children ...render.HTML) render.HTML {
	return render.Render(ContainerNode(cfg, htmlNodes(children)...))
}

var containerStyle = registerStaticCSS("ui-container", "container.css")
