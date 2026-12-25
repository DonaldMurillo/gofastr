package ui

import (
	"maps"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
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
	cls := cls("fui-form-frame", cfg.Class)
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

var formFrameStyle = registerStaticStyle("ui-form-frame", `[data-cui-comp="ui-form-frame"] { container-type: inline-size; inline-size: 100%; }
[data-cui-comp="ui-form-frame"] .fui-form-frame__columns { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--spacing-lg, 16px); align-items: start; }
[data-cui-comp="ui-form-frame"] .fui-form-frame__main, [data-cui-comp="ui-form-frame"] .fui-form-frame__side { display: grid; gap: var(--spacing-lg, 16px); min-inline-size: 0; }
[data-cui-comp="ui-form-frame"].fui-form-frame--side-panel .fui-form-frame__side { padding: var(--spacing-lg, 16px); background: var(--color-surface); border: var(--stroke-thin, 1px) solid var(--color-border); border-radius: var(--radii-lg, 10px); }
[data-cui-comp="ui-form-frame"].fui-form-frame--side-narrow { --ui-form-frame-side: var(--ui-form-frame-side-narrow, 12rem); }
[data-cui-comp="ui-form-frame"].fui-form-frame--side-wide { --ui-form-frame-side: var(--ui-form-frame-side-wide, 22rem); }
@container (min-width: 48rem) {
  [data-cui-comp="ui-form-frame"] .fui-form-frame__main { max-inline-size: var(--ui-form-frame-main-max, 45rem); }
  [data-cui-comp="ui-form-frame"] .fui-form-frame__columns.fui-form-frame--with-side { grid-template-columns: minmax(0, 1fr) var(--ui-form-frame-side, 16rem); }
  [data-cui-comp="ui-form-frame"].fui-form-frame--side-panel .fui-form-frame__side { position: sticky; inset-block-start: calc(var(--ui-sticky-top, 0px) + var(--spacing-lg, 16px)); }
}`)
