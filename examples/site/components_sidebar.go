package main

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
)

type componentGroup struct {
	ID, Name, Icon string
	Entries        []componentEntry
}

var componentGroups = []componentGroup{
	newComponentGroup("buttons-links", "Actions and shortcuts", "mouse-pointer",
		"button link copybutton toolbar actionlist shortcuthint kbd optimisticaction toggleaction"),
	newComponentGroup("inputs", "Text and number inputs", "type",
		"textfield textarea searchinput passwordinput onetimecode numberfield numberinput inputgroup counter"),
	newComponentGroup("choices", "Choices and sliders", "sliders",
		"checkbox checkboxgroup radio switch toggle select combobox multiselect taginput segmented slider rangeslider rating colorpicker colorfield"),
	newComponentGroup("dates", "Dates and time", "calendar",
		"datefield datepicker datetimefield timepicker"),
	newComponentGroup("forms", "Forms and uploads", "upload-cloud",
		"form formfield formsection formframe validationsummary conditionalfield formrepeater repeater fileupload dropzone stepwizard progresssteps"),
	newComponentGroup("layout", "Layout and structure", "layout",
		"container stack cluster grid resizable center box divider aspectratio sticky card pageheader listdetail workbench panehost fullscreen"),
	newComponentGroup("navigation", "Navigation", "compass",
		"breadcrumbs tabs tabnav segmentedlinks sidebar sidebardrawertrigger sidebarbrand section-menu toc anchoredrail steprail backtotop skiplink tree languagemenu"),
	newComponentGroup("data", "Search and tables", "search",
		"globalsearch commandpalette searchresults filtertoolbar filterchipbar filterrows datatable pagination selection columnpicker sortablelist"),
	newComponentGroup("disclosure", "Menus and dialogs", "layers",
		"menu dropdown tooltip popover collapsible disclosure modal confirmaction drawer drawerbar bottomsheet"),
	newComponentGroup("feedback", "Feedback and loading", "bell",
		"banner consentbanner callout notification notificationbell toast emptystate spinner progress skeleton skeletontimeline skeletonline pollingindicator networkretrybanner"),
	newComponentGroup("tags-badges", "Records and activity", "list",
		"recordsummary detaillist factbox entrylist timeline commentthread changelist shortid tag statusbadge statuspill rating-display"),
	newComponentGroup("charts", "Metrics and charts", "activity",
		"statcard statstrip metricband animatedcounter gauge barchart linechart piechart scatterchart heatmap sparkline waterfall"),
	newComponentGroup("media", "Images and icons", "image",
		"icon image pipelineimage thumbnail avatar avatargroup gallery lightbox carousel"),
	newComponentGroup("code", "Code and documents", "code",
		"codeblock codetabs diffviewer jsonviewer markdown terminalblock"),
	newComponentGroup("marketing", "Patterns and themes", "sun",
		"hero herosplit pricingcard authcard themetoggle themepicker"),
	newComponentGroup("clientside-interactivity", "Interaction recipes", "zap",
		"rpc-signal rpc-open-widget rpc-form-signal rpc-navigate optimisticinlineedit optimisticcreate optimisticdelete optimisticslow signal-store signal-animate scroll-reveal"),
}

func newComponentGroup(id, name, icon, slugs string) componentGroup {
	group := componentGroup{ID: id, Name: name, Icon: icon}
	for _, slug := range strings.Fields(slugs) {
		entry, ok := gallery.Lookup(slug)
		if !ok {
			panic("unknown component: " + slug)
		}
		group.Entries = append(group.Entries, entry)
	}
	return group
}

func groupForComponent(slug string) componentGroup {
	for _, group := range componentGroups {
		for _, entry := range group.Entries {
			if entry.Slug == slug {
				return group
			}
		}
	}
	panic("missing component group: " + slug)
}

func componentBranches() (interactive.SectionGroup, []interactive.SectionItem) {
	branch := interactive.SectionGroup{Label: "Components", Href: "/components/", Collapsed: true}
	var recipes []interactive.SectionItem
	for _, group := range componentGroups {
		for _, entry := range group.Entries {
			item := interactive.SectionItem{Label: entry.Name, Href: "/components/" + entry.Slug, Subgroup: group.Name}
			if group.ID == "clientside-interactivity" {
				recipes = append(recipes, item)
			} else {
				branch.Items = append(branch.Items, item)
			}
		}
	}
	return branch, recipes
}

func demoSectionMenuConfig() interactive.SectionMenuConfig {
	return gallery.DemoSectionMenuConfig()
}
