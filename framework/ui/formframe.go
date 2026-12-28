package ui

import (
	"maps"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// FormFrameConfig configures a FormFrame.
type FormFrameConfig struct {
	// Main is the wide column's content; empty drops the column.
	Main []render.HTML

	// Side is the narrow column's content; empty drops the column.
	Side []render.HTML

	// SideWidth names the side column's width; an unknown name panics.
	SideWidth FormFrameSideWidth

	// SidePanel draws the side column as a panel that sticks beside the fields.
	SidePanel bool

	ID    string
	Class string
	// ExtraAttrs lands on the root; style is dropped.
	ExtraAttrs html.Attrs
}

// FormFrameSideWidth is one of the named side-rail widths.
type FormFrameSideWidth string

const (
	// FormFrameSideDefault is the 16rem rail.
	FormFrameSideDefault FormFrameSideWidth = ""
	// FormFrameSideNarrow is the 12rem rail.
	FormFrameSideNarrow FormFrameSideWidth = "narrow"
	// FormFrameSideWide is the 22rem rail.
	FormFrameSideWide FormFrameSideWidth = "wide"
)

// FormFrame renders a record form's main and side columns, stacked when narrow.
func FormFrame(cfg FormFrameConfig) render.HTML {
	cls := "fui-form-frame"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	switch cfg.SideWidth {
	case FormFrameSideDefault, FormFrameSideNarrow, FormFrameSideWide:
		if cfg.SideWidth != FormFrameSideDefault {
			cls += " fui-form-frame--side-" + string(cfg.SideWidth)
		}
	default:
		panic("ui: FormFrame unknown SideWidth " + string(cfg.SideWidth) +
			`. Pick one of: "" (default), narrow, wide`)
	}
	if cfg.SidePanel {
		cls += " fui-form-frame--side-panel"
	}
	attrs := html.Attrs{"class": cls}
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	maps.Copy(attrs, html.SafeExtraAttrs(cfg.ExtraAttrs, "style"))

	withSide := len(cfg.Side) > 0
	colsCls := "fui-form-frame__columns"
	if withSide && len(cfg.Main) > 0 {
		colsCls += " fui-form-frame--with-side"
	}
	var cols []render.HTML
	if len(cfg.Main) > 0 {
		cols = append(cols, render.Tag("div", html.Attrs{"class": "fui-form-frame__main"}, cfg.Main...))
	}
	if withSide {
		cols = append(cols, render.Tag("div", html.Attrs{"class": "fui-form-frame__side"}, cfg.Side...))
	}
	var inner []render.HTML
	if len(cols) > 0 {
		inner = append(inner, render.Tag("div", html.Attrs{"class": colsCls}, cols...))
	}
	return formFrameStyle.WrapHTML(render.Tag("div", attrs, inner...))
}

var formFrameStyle = registry.LazyStyle{Name: "ui-form-frame", CSS: formFrameCSS}

func formFrameCSS(_ style.Theme) string {
	return staticCSS("formFrame.css")
}
