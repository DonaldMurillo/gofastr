package ui

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// Entry is one row of an EntryList.
type Entry struct {
	// Title and Href are required.
	Title string
	Href  string
	// Source names where Href leads, beside the title.
	Source string
	// Meta is the caller's markup for the line under the title.
	Meta render.HTML
	ID   string
}

// EntryListConfig configures an EntryList.
type EntryListConfig struct {
	Entries []Entry
	// Label names the list. Required.
	Label string
	// Ranked draws an <ol> numbered from Start (at least 1).
	Ranked bool
	Start  int
	ID     string
	Class  string
	// ExtraAttrs land on the list; class, id, style, start, aria-label
	// and data-cui-* are the component's. A role replaces role="list".
	ExtraAttrs html.Attrs
}

// EntryList renders a dense list of links to read, each with a source
// and a meta line. It panics without a Label.
func EntryList(cfg EntryListConfig) render.HTML {
	if cfg.Label == "" {
		panic("ui: EntryList requires Label — the page may hold more than one list")
	}
	items := make([]render.HTML, len(cfg.Entries))
	for i, e := range cfg.Entries {
		head := []render.HTML{render.Tag("a", map[string]string{
			"class": "fui-entry-list__title", "href": urlsafe.CleanAnchor(e.Href),
		}, render.Text(e.Title))}
		if e.Source != "" {
			head = append(head, render.Tag("span", map[string]string{"class": "fui-entry-list__source"}, render.Text(e.Source)))
		}
		kids := []render.HTML{headless.Own(render.Tag("div", map[string]string{"class": "fui-entry-list__head"}, head...))}
		if e.Meta != "" {
			kids = append(kids, render.Tag("div", map[string]string{"class": "fui-entry-list__meta"}, e.Meta))
		}
		attrs := map[string]string{"class": "fui-entry-list__item"}
		if e.ID != "" {
			attrs["id"] = e.ID
		}
		item := render.Tag("li", attrs, kids...)
		if e.Meta == "" {
			item = headless.Own(item)
		}
		items[i] = item
	}
	attrs := headless.Safe(cfg.ExtraAttrs, "class", "id", "start", "aria-label")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	cls := "fui-entry-list"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs["class"] = cls
	attrs["aria-label"] = cfg.Label
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	tag := "ul"
	if _, set := attrs["role"]; !set && !cfg.Ranked {
		attrs["role"] = "list"
	}
	if cfg.Ranked {
		tag = "ol"
		attrs["class"] += " fui-entry-list--ranked"
		attrs["start"] = strconv.Itoa(max(cfg.Start, 1))
	}
	return entryListStyle.WrapHTML(render.Tag(tag, attrs, items...))
}

var entryListStyle = registry.LazyStyle{Name: "ui-entry-list", CSS: entryListCSS}

func entryListCSS(_ style.Theme) string {
	return staticCSS("entryList.css")
}
