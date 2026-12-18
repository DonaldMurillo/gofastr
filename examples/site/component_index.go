package main

import (
	"context"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type ComponentsIndexScreen struct{}

func (*ComponentsIndexScreen) ScreenTitle(context.Context) string { return "Components" }
func (*ComponentsIndexScreen) ScreenDescription(context.Context) string {
	return "Browse GoFastr components and interaction recipes with live examples and Go source."
}
func (*ComponentsIndexScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (screen *ComponentsIndexScreen) Render() render.HTML {
	return screen.RenderCtx(context.Background())
}

func (*ComponentsIndexScreen) RenderCtx(ctx context.Context) render.HTML {
	query := app.QueryFromContext(ctx)
	return componentIndex(strings.TrimSpace(query.Get("q")), query.Get("group"))
}

func componentIndex(search, selected string) render.HTML {
	browse := search == "" && selected == ""
	options := []ui.FacetOption{{Label: "All groups"}}
	var cards []render.HTML
	term := componentSearchTerm(search)
	for _, group := range componentGroups {
		options = append(options, ui.FacetOption{Value: group.ID, Label: group.Name})
		if browse {
			cards = append(cards, componentGroupTile(group))
			continue
		}
		if selected != "" && selected != group.ID {
			continue
		}
		for _, entry := range group.Entries {
			if !matchesComponent(entry, group.Name, term) {
				continue
			}
			cards = append(cards, ui.Card(ui.CardConfig{
				Heading: entry.Name, HeadingLevel: 2, Variant: ui.CardOutlined,
				Description: componentGuides[entry.Slug].Use, Href: "/components/" + entry.Slug,
			}))
		}
	}
	results := ui.Grid(ui.GridConfig{Min: "17rem", Gap: ui.GapMD, Fill: true}, cards...)
	if len(cards) == 0 {
		results = ui.EmptyState(ui.EmptyStateConfig{Title: "No matches", Description: "Try another name or reset the group to All groups."})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL, Class: docpage.Style.Catalog()},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Components"}),
		ui.FilterToolbar(ui.FilterToolbarConfig{
			ID: "component-filters", Label: "Find a component", ClientNavigation: true, Action: "/components/",
			Search:     &ui.FilterSearch{Name: "q", Label: "Search components", Placeholder: "Search components", Value: search},
			Facets:     []ui.Facet{{Name: "group", Label: "Group", Options: options, Value: selected}},
			ApplyLabel: "Search", ResetLabel: "Reset", HideReset: browse,
		}), results, componentDirectory(browse))
}

// componentDirectory lists every component page by group under the browse
// tiles. The tiles filter through ?group=, which a static mirror ignores;
// these plain links reach each page there and in llm.md.
func componentDirectory(browse bool) render.HTML {
	if !browse {
		return ""
	}
	var groups []render.HTML
	for _, group := range componentGroups {
		var links []render.HTML
		for _, entry := range group.Entries {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/components/" + entry.Slug, Text: entry.Name}))
		}
		groups = append(groups, ui.Collapsible(ui.CollapsibleConfig{Summary: group.Name + " (" + itoa(len(group.Entries)) + ")"},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, links...)))
	}
	return ui.Section(ui.SectionConfig{Heading: "All components", Description: directoryDescription, Compact: true}, groups...)
}

const directoryDescription = "Browse every entry by group—works on static mirrors and offline docs too."

func componentSearchTerm(raw string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			return unicode.ToLower(char)
		}
		return -1
	}, raw)
}

var componentAliases = map[string]string{
	"datepicker": "calendar", "modal": "dialog", "drawer": "offcanvas", "collapsible": "accordion",
	"combobox": "autocomplete", "toast": "snackbar", "breadcrumbs": "trail", "spinner": "loader",
	"switch": "toggle", "shortcuthint": "hotkey", "toc": "table of contents", "dropzone": "drag and drop",
}

func matchesComponent(entry componentEntry, group, term string) bool {
	for _, key := range []string{entry.Name, entry.Slug, group, componentAliases[entry.Slug]} {
		if strings.Contains(componentSearchTerm(key), term) {
			return true
		}
	}
	return false
}

func componentGroupTile(group componentGroup) render.HTML {
	var names []string
	for _, entry := range group.Entries[:min(3, len(group.Entries))] {
		names = append(names, entry.Name)
	}
	var sample render.HTML
	switch group.ID {
	case "buttons-links":
		sample = html.Kbd(html.TextConfig{}, render.Text("⌘ K"))
	case "charts":
		sample = ui.Sparkline(ui.SparklineConfig{Values: []float64{1, 3, 2, 4, 8, 5, 7, 9}, Height: 24})
	case "tags-badges":
		sample = ui.StatusBadge(ui.StatusBadgeConfig{Label: "Published", Variant: ui.StatusSuccess, Dot: true})
	case "feedback":
		sample = ui.StatusBadge(ui.StatusBadgeConfig{Label: "Pending", Variant: ui.StatusWarning, Dot: true})
	default:
		sample = ui.Icon(group.Icon, ui.IconConfig{Size: "26"})
	}
	alias := map[string]string{"forms": "wizards", "clientside-interactivity": "optimistic-ui", "disclosure": "overlays"}[group.ID]
	return ui.Card(ui.CardConfig{ID: group.ID, Variant: ui.CardOutlined, Href: "/components/?group=" + group.ID,
		Header: ui.Cluster(ui.ClusterConfig{ID: alias, Align: ui.AlignCenter, Justify: ui.JustifyBetween}, sample, ui.Muted(render.Text(itoa(len(group.Entries)))))},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
			html.Heading(html.HeadingConfig{Level: 2}, render.Text(group.Name)),
			ui.Muted(render.Text(strings.Join(names, ", ")))))
}
