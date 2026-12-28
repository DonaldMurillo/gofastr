package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// Change is one field's edit; an empty From or To draws the empty mark.
type Change struct {
	Label string
	From  render.HTML
	To    render.HTML
}

// ChangeListConfig configures a ChangeList.
type ChangeListConfig struct {
	Changes []Change
	// Ctx resolves the hidden "from" / "to" words; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs land on the <ul>; class, id, style and data-cui-* are
	// the component's.
	ExtraAttrs html.Attrs
}

// ChangeList renders one row per field: the label, the old value in
// <del>, the new in <ins>. It panics on an empty Changes.
func ChangeList(cfg ChangeListConfig) render.HTML {
	if len(cfg.Changes) == 0 {
		panic("ui: ChangeList requires at least one Change")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	from := i18nui.ChangeFrom.Text(ctx)
	to := i18nui.ChangeTo.Text(ctx)
	own := func(tag, class string, kids ...render.HTML) render.HTML {
		return headless.Own(render.Tag(tag, map[string]string{"class": class}, kids...))
	}
	side := func(tag, class, word string, v render.HTML) render.HTML {
		lead := own("span", "fui-visually-hidden", render.Text(word+" "))
		if v == "" {
			return own(tag, class, lead, headless.Own(EmptyValue()))
		}
		return render.Tag(tag, map[string]string{"class": class}, lead, v)
	}
	items := make([]render.HTML, len(cfg.Changes))
	for i, c := range cfg.Changes {
		arrow := headless.Own(render.Tag("span", map[string]string{"class": "fui-change-list__arrow", "aria-hidden": "true"}, render.Text("→")))
		item := render.Tag("li", map[string]string{"class": "fui-change-list__item"},
			own("span", "fui-change-list__label", render.Text(c.Label)),
			side("del", "fui-change-list__from", from, c.From),
			arrow,
			side("ins", "fui-change-list__to", to, c.To),
		)
		if c.From == "" && c.To == "" {
			item = headless.Own(item)
		}
		items[i] = item
	}
	attrs := headless.Safe(cfg.ExtraAttrs, "class", "id")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	cls := "fui-change-list"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs["class"] = cls
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	return changeListStyle.WrapHTML(render.Tag("ul", attrs, items...))
}

var changeListStyle = registry.LazyStyle{Name: "ui-change-list", CSS: changeListCSS}

func changeListCSS(_ style.Theme) string {
	return staticCSS("changeList.css")
}
