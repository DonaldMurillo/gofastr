package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// JSONViewerConfig configures a JSONViewer.
type JSONViewerConfig struct {
	// Ctx localizes the type words and counts; nil uses English.
	Ctx   context.Context
	Value any
	// OpenDepth is the depth rendered open: 0 the root, -1 everything.
	OpenDepth int
	// MaxStringLen cuts longer strings on the server with "…", a bound on
	// the bytes sent; 0 is no limit.
	MaxStringLen int
	// EllipsizeStrings draws each string value on one line, cut with a
	// CSS ellipsis where it overflows; the full value stays in the page,
	// so find-in-page, selection and copy see all of it.
	EllipsizeStrings bool
	ID               string
	Class            string
	// ExtraAttrs land on the root, minus class, id and data-cui-*.
	ExtraAttrs html.Attrs
}

// JSONViewer renders any Go value as a collapsible <details> tree
// through headless.JSONTree, with keys sorted.
func JSONViewer(cfg JSONViewerConfig) render.HTML {
	cls := "fui-json-viewer"
	if cfg.EllipsizeStrings {
		cls += " fui-json-viewer--ellipsis"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	parts := headless.Parts{Attrs: headless.PartAttrs{
		headless.PartRoot:      {"class": cls},
		headless.PartControl:   {"class": "fui-json-viewer__node"},
		headless.PartTitle:     {"class": "fui-json-viewer__summary"},
		headless.PartLabel:     {"class": "fui-json-viewer__key"},
		headless.PartBody:      {"class": "fui-json-viewer__list"},
		headless.PartText:      {"class": "fui-json-viewer__item"},
		headless.PartJSONColon: {"class": "fui-json-viewer__colon"},
		headless.PartJSONType:  {"class": "fui-json-viewer__type"},
		headless.PartJSONCount: {"class": "fui-json-viewer__count"},
		headless.PartJSONStr:   {"class": "fui-json-viewer__str"},
		headless.PartJSONNum:   {"class": "fui-json-viewer__num"},
		headless.PartJSONBool:  {"class": "fui-json-viewer__bool"},
		headless.PartJSONNull:  {"class": "fui-json-viewer__null"},
		headless.PartJSONEmpty: {"class": "fui-json-viewer__empty"},
	}}
	return jsonViewerStyle.WrapHTML(headless.JSONTree(headless.JSONTreeProps{
		Value:        cfg.Value,
		OpenDepth:    cfg.OpenDepth,
		MaxStringLen: cfg.MaxStringLen,
		ID:           cfg.ID,
		ExtraAttrs:   html.SafeExtraAttrs(cfg.ExtraAttrs),
		Parts:        parts,
		Strings:      stringsForReadOnly(cfg.Ctx),
	}, nil))
}

var jsonViewerStyle = registry.LazyStyle{Name: "ui-json-viewer", CSS: jsonViewerCSS}

func jsonViewerCSS(_ style.Theme) string {
	return staticCSS("jsonViewer.css")
}
