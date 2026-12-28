package ui

import (
	"maps"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// WorkbenchConfig configures a Workbench.
type WorkbenchConfig struct {
	// RailWidth is WorkbenchRailNarrow, the default or WorkbenchRailWide; any other value panics.
	RailWidth WorkbenchRailWidth
	// Rail is the left column; it scrolls independently of the pane.
	Rail render.HTML
	// Pane is the right column; it fills the rest in both axes, an <iframe> edge to edge.
	Pane render.HTML

	ID    string
	Class string
	// ExtraAttrs is forwarded to the root without the keys the component owns.
	ExtraAttrs html.Attrs
}

// WorkbenchRailWidth is one of the named rail widths.
type WorkbenchRailWidth string

const (
	// WorkbenchRailDefault is the 320px rail.
	WorkbenchRailDefault WorkbenchRailWidth = ""
	// WorkbenchRailNarrow is the 240px rail.
	WorkbenchRailNarrow WorkbenchRailWidth = "narrow"
	// WorkbenchRailWide is the 480px rail.
	WorkbenchRailWide WorkbenchRailWidth = "wide"
)

// Workbench renders the two-pane inspector shell.
func Workbench(cfg WorkbenchConfig) render.HTML {
	cls := "fui-workbench"
	switch cfg.RailWidth {
	case WorkbenchRailDefault:
	case WorkbenchRailNarrow, WorkbenchRailWide:
		cls += " fui-workbench--rail-" + string(cfg.RailWidth)
	default:
		panic("ui.Workbench: unknown RailWidth " + strconv.Quote(string(cfg.RailWidth)) + "; use WorkbenchRailNarrow, WorkbenchRailWide or the default")
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs := html.Attrs{"class": cls}
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	maps.Copy(attrs, html.SafeExtraAttrs(cfg.ExtraAttrs, "style"))
	railAttrs := html.Attrs{"class": "fui-workbench__rail"}
	if cfg.Rail == "" {
		railAttrs["data-cui-internal"] = ""
	}
	paneAttrs := html.Attrs{"class": "fui-workbench__pane"}
	if cfg.Pane == "" {
		paneAttrs["data-cui-internal"] = ""
	}
	return workbenchStyle.WrapHTML(render.Tag("div", attrs,
		render.Tag("div", railAttrs, cfg.Rail),
		render.Tag("div", paneAttrs, cfg.Pane),
	))
}

var workbenchStyle = registry.LazyStyle{Name: "ui-workbench", CSS: workbenchCSS}

func workbenchCSS(_ style.Theme) string {
	return staticCSS("workbench.css")
}
