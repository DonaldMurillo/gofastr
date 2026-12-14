package main

import (
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
)

func componentBranch() interactive.SectionGroup {
	items := make([]interactive.SectionItem, 0, len(componentCatalog))
	for _, entry := range componentCatalog {
		items = append(items, interactive.SectionItem{Label: entry.Name, Href: "/components/" + entry.Slug})
	}
	slices.SortFunc(items, func(left, right interactive.SectionItem) int { return strings.Compare(left.Label, right.Label) })
	return interactive.SectionGroup{Label: "Components", Href: "/components/", Items: items, Collapsed: true}
}

// demoSectionMenuConfig powers the /components/section-menu showcase, a small
// self-contained menu whose drawer is mounted in main.go like any real menu.
//
// Re-exported here as a wrapper because main.go and the catalog both call it
// by this name; gallery owns the actual config.
func demoSectionMenuConfig() interactive.SectionMenuConfig {
	return gallery.DemoSectionMenuConfig()
}

// groupCatalog, category-grouped catalog. Shared here to keep navigation
// in lock-step with the showcase.
func groupCatalog() []componentGroup {
	return gallery.Grouped()
}

// componentGroup is the category-grouped slice the sidebar and the index
// screen iterate. Alias of gallery.Group so callers can keep using the
// unexported name they did when the catalog was local.
type componentGroup = gallery.Group
