package ui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// DetailItem is one label/value row.
type DetailItem struct {
	Label string
	Value render.HTML
}

// DetailListConfig configures a DetailList.
type DetailListConfig struct {
	Items []DetailItem
	Class string
	// Inline keeps short pairs on one line in a narrow pane.
	Inline bool
	// Stacked draws each value boxed under its label like a locked
	// form field.
	Stacked bool
	// Spread draws side-column facts: label at the start, value at the
	// end, one line. Inline, Stacked and Spread are exclusive.
	Spread bool
	// ExtraAttrs land on the <dl>; class, id, style and data-cui-* are
	// the component's.
	ExtraAttrs html.Attrs
}

var detailListClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:        "fui-detail-list",
		headless.PartDetailRow:   "fui-detail-list__row",
		headless.PartDetailTerm:  "fui-detail-list__label",
		headless.PartDetailValue: "fui-detail-list__value",
	}
}}

// DetailList renders a label/value <dl> on headless.DetailList. An item
// with no Value draws the empty-value mark; no items renders nothing.
func DetailList(cfg DetailListConfig) render.HTML {
	if len(cfg.Items) == 0 {
		return render.HTML("")
	}
	rows := make([]headless.DetailRow, 0, len(cfg.Items))
	for _, it := range cfg.Items {
		value := it.Value
		if value == "" {
			value = headless.Own(EmptyValue())
		}
		rows = append(rows, headless.DetailRow{Label: it.Label, Value: value})
	}
	attrs := headless.Safe(cfg.ExtraAttrs, "class", "id")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	if (cfg.Inline && cfg.Stacked) || (cfg.Spread && (cfg.Inline || cfg.Stacked)) {
		panic("ui: DetailList Inline, Stacked and Spread are exclusive")
	}
	class := ""
	switch {
	case cfg.Inline:
		class = "fui-detail-list--inline"
	case cfg.Stacked:
		class = "fui-detail-list--stacked"
	case cfg.Spread:
		class = "fui-detail-list--spread"
	}
	if cfg.Class != "" {
		class = strings.TrimSpace(class + " " + cfg.Class)
	}
	if class != "" {
		attrs["class"] = class
	}
	return detailListStyle.WrapHTML(headless.DetailList(headless.DetailListProps{
		Rows: rows,
		Parts: headless.Parts{Attrs: headless.PartAttrs{
			headless.PartRoot: attrs,
		}},
	}, detailListClasses.get()))
}

var detailListStyle = registry.LazyStyle{Name: "ui-detail-list", CSS: detailListCSS}

func detailListCSS(_ style.Theme) string {
	return staticCSS("detailList.css")
}
