package html

import "github.com/DonaldMurillo/gofastr/core/render"

// TableConfig configures a <table> element. Automatically adds role="table".
type TableConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// CaptionConfig configures a <caption> element. No required fields.
type CaptionConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// TableSectionConfig configures thead/tbody/tfoot elements.
type TableSectionConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// TableRowConfig configures a <tr> element.
type TableRowConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// THConfig configures a <th> element. Scope defaults to "col" (columnheader).
type THConfig struct {
	Scope      string // defaults to "col"
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// TDConfig configures a <td> element.
type TDConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// Table produces a <table> element with role="table".
func Table(cfg TableConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTable(mapAttrSink{attrs})
	return render.Tag("table", attrs, children...)
}

// Caption produces a <caption> element for a table description.
func Caption(cfg CaptionConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.Tag("caption", attrs, children...)
}

// Thead produces a <thead> element with role="rowgroup".
func Thead(cfg TableSectionConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTableSection(mapAttrSink{attrs})
	return render.Tag("thead", attrs, children...)
}

// Tbody produces a <tbody> element with role="rowgroup".
func Tbody(cfg TableSectionConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTableSection(mapAttrSink{attrs})
	return render.Tag("tbody", attrs, children...)
}

// Tfoot produces a <tfoot> element with role="rowgroup".
func Tfoot(cfg TableSectionConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTableSection(mapAttrSink{attrs})
	return render.Tag("tfoot", attrs, children...)
}

// TableRow produces a <tr> element with role="row".
func TableRow(cfg TableRowConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTableRow(mapAttrSink{attrs})
	return render.Tag("tr", attrs, children...)
}

// TH produces a <th> element.
func TH(cfg THConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTH(mapAttrSink{attrs}, cfg.Scope)
	return render.Tag("th", attrs, children...)
}

// TD produces a <td> element with role="cell".
func TD(cfg TDConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	applyTD(mapAttrSink{attrs})
	return render.Tag("td", attrs, children...)
}
