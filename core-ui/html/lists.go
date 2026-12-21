package html

import "github.com/DonaldMurillo/gofastr/core/render"

// ListConfig configures a list element (<ul> or <ol>). No required fields.
type ListConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// ListItemConfig configures an <li> element. No required fields.
type ListItemConfig struct {
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// OrderedList produces an <ol> element with role="list".
func OrderedList(cfg ListConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "role", RoleList)
	return render.Tag("ol", attrs, children...)
}

// UnorderedList produces a <ul> element with role="list".
func UnorderedList(cfg ListConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "role", RoleList)
	return render.Tag("ul", attrs, children...)
}

// ListItem produces an <li> element. It writes no role: an <li> is a
// listitem already, and its list's role="list" is what keeps Safari from
// dropping the list semantics of an unstyled list.
func ListItem(cfg ListItemConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.Tag("li", attrs, children...)
}

// DescriptionList produces a <dl> element for name-value groups.
func DescriptionList(cfg TextConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.Tag("dl", attrs, children...)
}

// DescriptionTerm produces a <dt> element for a term in a description list.
func DescriptionTerm(cfg TextConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.Tag("dt", attrs, children...)
}

// DescriptionDetail produces a <dd> element for a description in a description list.
func DescriptionDetail(cfg TextConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.Tag("dd", attrs, children...)
}
