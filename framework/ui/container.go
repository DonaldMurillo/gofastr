package ui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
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

var containerClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:                "fui-container",
		headless.Part("root--size-sm"):   "fui-container--narrow",
		headless.Part("root--size-lg"):   "fui-container--wide",
		headless.Part("root--size-page"): "fui-container--page",
		headless.Part("root--size-full"): "fui-container--full",
	}
}}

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
	size := ""
	switch cfg.Width {
	case ContainerNarrow:
		size = "sm"
	case ContainerDefault:
	case ContainerPage:
		size = "page"
	case ContainerWide:
		size = "lg"
	case ContainerFull:
		size = "full"
	default:
		panic("ui: Container unknown Width " + string(cfg.Width) +
			`. Pick one of: narrow, "" (default), page, wide, full`)
	}
	class := containerModifierClass(cfg)
	return containerStyle.WrapHTML(headless.Container(headless.ContainerProps{
		Size:       size,
		Tag:        cfg.As,
		ID:         cfg.ID,
		ExtraAttrs: headless.Safe(cfg.ExtraAttrs, "class", "id"),
		Parts:      rootClassParts(class),
	}, containerClasses.get(), children...))
}

var containerStyle = registry.LazyStyle{Name: "ui-container", CSS: containerCSS}

func containerCSS(_ style.Theme) string {
	return staticCSS("container.css")
}
