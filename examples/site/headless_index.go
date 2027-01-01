package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type headlessGroup struct {
	ID, Name, Icon string
	Specs          []headless.Spec
}

var headlessGroups = []headlessGroup{
	newHeadlessGroup("forms", "Forms and inputs", "type",
		"Form Field FieldRow Fieldset ConditionalField ValidationSummary Input Textarea Select Password OneTimeCode Color Choice Switch Group InputGroup NumberInput Slider RangeSlider Rating FileUpload FileTrigger MultiSelect TagInput Repeater RepeaterAdd RepeaterRemove StepWizard DatePicker DatePickerMonth Combobox ComboboxRows"),
	newHeadlessGroup("data", "Search, lists and tables", "search",
		"Table Pagination Selection SelectionItem SortableList SortableItems Toolbar ToolbarGroup ToolbarSpacer ToolbarSearch"),
	newHeadlessGroup("actions", "Actions and feedback", "bell",
		"Button CopyButton OptimisticAction ToggleAction Counter Alert SystemBanner Toast ToastStack ToastTemplate NotificationBell Tooltip Progress Spinner Skeleton"),
	newHeadlessGroup("navigation", "Navigation and overlays", "compass",
		"Breadcrumbs Tabs Disclosure Menu Tree Rail TableOfContents Sidebar SidebarRegion SidebarDrawerTrigger PaneHost Overlay BackToTop Steps"),
	newHeadlessGroup("layout", "Layout and display", "layout",
		"Stack Cluster Grid Container Resizable Fullscreen Section Divider Spacer Card PageHeader EmptyState StatCard DetailList Badge Tag Timeline JSONTree Gallery LightboxViewer Carousel"),
}

func newHeadlessGroup(id, name, icon, names string) headlessGroup {
	group := headlessGroup{ID: id, Name: name, Icon: icon}
	for _, specName := range strings.Fields(names) {
		spec, ok := headless.SpecOf(specName)
		if !ok {
			panic("unknown headless spec: " + specName)
		}
		group.Specs = append(group.Specs, spec)
	}
	return group
}

func headlessSlug(name string) string { return strings.ToLower(name) }
func headlessPath(name string) string { return "/headless/" + headlessSlug(name) }

func groupForHeadless(name string) headlessGroup {
	for _, group := range headlessGroups {
		for _, spec := range group.Specs {
			if spec.Name == name {
				return group
			}
		}
	}
	panic("missing headless group: " + name)
}

func headlessBranch() interactive.SectionGroup {
	branch := interactive.SectionGroup{Label: "Headless", Href: "/headless/", Collapsed: true}
	for _, group := range headlessGroups {
		for _, spec := range group.Specs {
			branch.Items = append(branch.Items, interactive.SectionItem{Label: spec.Name, Href: headlessPath(spec.Name), Subgroup: group.Name})
		}
	}
	return branch
}

func headlessFamilyBranch() interactive.SectionGroup {
	branch := interactive.SectionGroup{Label: "Headless", Collapsed: true, Items: []interactive.SectionItem{{Label: "All primitives", Href: "/headless/"}}}
	for _, group := range headlessGroups {
		branch.Items = append(branch.Items, interactive.SectionItem{Label: group.Name, Href: "/headless/?group=" + group.ID})
	}
	return branch
}

type HeadlessIndexScreen struct{}

func (*HeadlessIndexScreen) ScreenTitle(context.Context) string { return "Headless primitives" }
func (*HeadlessIndexScreen) ScreenDescription(context.Context) string {
	return "Unstyled GoFastr primitives with semantic HTML, ARIA roles, keyboard handling, and data-hui-* behavior hooks."
}
func (*HeadlessIndexScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (s *HeadlessIndexScreen) Render() render.HTML      { return s.RenderCtx(context.Background()) }
func (*HeadlessIndexScreen) RenderCtx(ctx context.Context) render.HTML {
	q := app.QueryFromContext(ctx)
	return headlessIndex(strings.TrimSpace(q.Get("q")), q.Get("group"))
}

func headlessIndex(search, selected string) render.HTML {
	browse := search == "" && selected == ""
	options := []ui.FacetOption{{Label: "All families"}}
	var cards []render.HTML
	term := componentSearchTerm(search)
	for _, group := range headlessGroups {
		options = append(options, ui.FacetOption{Value: group.ID, Label: group.Name})
		if browse {
			cards = append(cards, headlessGroupTile(group))
			continue
		}
		if selected != "" && selected != group.ID {
			continue
		}
		for _, spec := range group.Specs {
			if matchesHeadless(spec, group.Name, term) {
				cards = append(cards, ui.Card(ui.CardConfig{
					Heading: "headless." + spec.Name, HeadingLevel: 2, Variant: ui.CardOutlined,
					Description: headlessSpecSummary(spec), Href: headlessPath(spec.Name),
				}))
			}
		}
	}
	results := ui.Grid(ui.GridConfig{Min: "17rem", Gap: ui.GapMD, Fill: true}, cards...)
	if len(cards) == 0 {
		results = ui.EmptyState(ui.EmptyStateConfig{Title: "No matching primitives", Description: "Try another name, hook, or reset the family filter to All families."})
	}
	header := ui.PageHeader(ui.PageHeaderConfig{
		Eyebrow: "framework/headless", Title: "Headless primitives",
		Subtitle: "Unstyled structure, ARIA wiring, and data-hui-* behavior hooks for custom design systems.",
		Actions:  ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, tourLink("Headless guide", "/docs/ui-headless"), tourLink("Live theme demo", dashboardRoutePath("default"))),
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL, Class: docpage.Style.Catalog()},
		header,
		ui.FilterToolbar(ui.FilterToolbarConfig{
			ID: "headless-filters", Label: "Find a headless primitive", ClientNavigation: true, Action: "/headless/",
			Search:     &ui.FilterSearch{Name: "q", Label: "Search headless primitives", Placeholder: "Search primitives or hooks", Value: search},
			Facets:     []ui.Facet{{Name: "group", Label: "Family", Options: options, Value: selected}},
			ApplyLabel: "Search", ResetLabel: "Reset", HideReset: browse,
		}), results, headlessDirectory(browse))
}

func headlessDirectory(browse bool) render.HTML {
	if !browse {
		return ""
	}
	groups := make([]render.HTML, len(headlessGroups))
	for i, group := range headlessGroups {
		links := make([]render.HTML, len(group.Specs))
		for j, spec := range group.Specs {
			links[j] = ui.Link(ui.LinkConfig{Href: headlessPath(spec.Name), Text: spec.Name})
		}
		groups[i] = ui.Collapsible(ui.CollapsibleConfig{Summary: group.Name + " (" + itoa(len(group.Specs)) + ")"},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, links...))
	}
	return ui.Section(ui.SectionConfig{Heading: "All primitives", Description: directoryDescription, Compact: true}, groups...)
}

func matchesHeadless(spec headless.Spec, group, term string) bool {
	if term == "" || strings.Contains(componentSearchTerm(spec.Name), term) || strings.Contains(componentSearchTerm(group), term) {
		return true
	}
	for _, hook := range spec.Hooks {
		if strings.Contains(componentSearchTerm(hook), term) {
			return true
		}
	}
	for _, entry := range styledWrappersFor(spec.Name) {
		if strings.Contains(componentSearchTerm(entry.Name), term) || strings.Contains(componentSearchTerm(entry.Slug), term) {
			return true
		}
	}
	return false
}

func headlessGroupTile(group headlessGroup) render.HTML {
	names := make([]string, min(3, len(group.Specs)))
	for i := range names {
		names[i] = group.Specs[i].Name
	}
	return ui.Card(ui.CardConfig{
		ID: "headless-" + group.ID, Variant: ui.CardOutlined, Href: "/headless/?group=" + group.ID,
		Header: ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween},
			ui.Icon(group.Icon, ui.IconConfig{Size: "26"}), ui.Muted(render.Text(itoa(len(group.Specs))))),
	}, ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
		html.Heading(html.HeadingConfig{Level: 2}, render.Text(group.Name)),
		ui.Muted(render.Text(strings.Join(names, ", ")))))
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func headlessSpecSummary(spec headless.Spec) string {
	if guide, ok := headlessGuides[spec.Name]; ok && guide.Summary != "" {
		return guide.Summary
	}
	parts := pluralCount(len(spec.Anatomy), "part", "parts")
	if len(spec.Hooks) == 0 {
		return parts + " · pure semantic markup"
	}
	return parts + " · " + pluralCount(len(spec.Hooks), "behavior hook", "behavior hooks")
}
