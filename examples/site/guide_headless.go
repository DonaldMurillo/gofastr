package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var headlessSpecByLower = func() map[string]headless.Spec {
	specs := make(map[string]headless.Spec)
	for _, spec := range headless.Specs() {
		specs[asciiLower(spec.Name)] = spec
	}
	return specs
}()

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// headlessSlugSpecs maps component gallery slugs whose styled name differs from
// (or pairs with multiple) framework/headless Specs. Slugs not listed here fall
// back to matching entry.Name against headless.Specs().
var headlessSlugSpecs = map[string][]string{
	"anchoredrail":       {"Rail"},
	"animatedcounter":    {"Counter"},
	"banner":             {"SystemBanner", "Alert"},
	"bottomsheet":        {"Overlay"},
	"callout":            {"Alert"},
	"checkbox":           {"Choice"},
	"checkboxgroup":      {"Group", "Choice"},
	"cluster":            {"Cluster", "Spacer"},
	"codetabs":           {"Tabs"},
	"collapsible":        {"Disclosure"},
	"colorfield":         {"Field", "Color"},
	"combobox":           {"Combobox", "ComboboxRows"},
	"commandpalette":     {"Combobox", "ComboboxRows"},
	"datatable":          {"Table"},
	"datefield":          {"Field", "Input"},
	"datepicker":         {"DatePicker", "DatePickerMonth"},
	"datetimefield":      {"Field", "Input"},
	"drawer":             {"Overlay"},
	"dropdown":           {"Disclosure"},
	"dropzone":           {"FileUpload"},
	"filtertoolbar":      {"Toolbar", "ToolbarSearch"},
	"formfield":          {"Field", "FieldRow"},
	"formrepeater":       {"Repeater", "RepeaterAdd", "RepeaterRemove"},
	"formsection":        {"Fieldset"},
	"fullscreen":         {"Fullscreen"},
	"globalsearch":       {"Combobox", "ComboboxRows"},
	"jsonviewer":         {"JSONTree"},
	"lightbox":           {"LightboxViewer"},
	"link":               {"Button"},
	"modal":              {"Overlay"},
	"networkretrybanner": {"SystemBanner"},
	"notification":       {"Alert", "Toast"},
	"numberfield":        {"Field", "Input"},
	"onetimecode":        {"Field", "OneTimeCode"},
	"passwordinput":      {"Field", "Password"},
	"popover":            {"Overlay"},
	"progresssteps":      {"Steps"},
	"radio":              {"Group", "Choice"},
	"rating":             {"Rating"},
	"repeater":           {"Repeater", "RepeaterAdd", "RepeaterRemove"},
	"resizable":          {"Resizable"},
	"searchinput":        {"Field", "Input"},
	"select":             {"Field", "Select"},
	"selection":          {"Selection", "SelectionItem"},
	"sidebar":            {"Sidebar", "SidebarRegion"},
	"skeleton":           {"Skeleton"},
	"skeletonline":       {"Skeleton"},
	"skeletontimeline":   {"Skeleton"},
	"sortablelist":       {"SortableList", "SortableItems"},
	"statusbadge":        {"Badge"},
	"steprail":           {"Rail", "Steps"},
	"textarea":           {"Field", "Textarea"},
	"textfield":          {"Field", "Input"},
	"timepicker":         {"Field", "Input"},
	"toast":              {"Toast", "ToastStack", "ToastTemplate"},
	"toolbar":            {"Toolbar", "ToolbarGroup", "ToolbarSpacer", "ToolbarSearch"},
}

var headlessNoPropsStruct = []string{"ComboboxRows", "DatePickerMonth", "FieldRow", "SidebarDrawerTrigger", "SidebarRegion", "SortableItems", "ToolbarGroup", "ToolbarSpacer"}

func headlessSpecsFor(slug, name string) []headless.Spec {
	if names, ok := headlessSlugSpecs[slug]; ok {
		out := make([]headless.Spec, 0, len(names))
		for _, specName := range names {
			if spec, found := headless.SpecOf(specName); found {
				out = append(out, spec)
			}
		}
		return out
	}
	if spec, found := headlessSpecByLower[asciiLower(name)]; found {
		return []headless.Spec{spec}
	}
	return nil
}

func headlessSection(slug, name string) render.HTML {
	specs := headlessSpecsFor(slug, name)
	if len(specs) == 0 {
		return ""
	}
	links := make([]render.HTML, 0, len(specs)+1)
	for _, spec := range specs {
		links = append(links, tourLink("headless."+spec.Name, headlessPath(spec.Name)))
	}
	links = append(links, tourLink("Headless components guide", "/docs/ui-headless"))
	return ui.Section(ui.SectionConfig{
		ID:          "headless",
		Heading:     "Headless primitive",
		Description: "Need your own stylesheet while keeping GoFastr's roles, keyboard handling, and behavior hooks? Inspect the dedicated headless primitive docs for parts, slots, and rendered HTML.",
		Compact:     true,
	}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, links...))
}

func partNames(parts []headless.Part) []string {
	out := make([]string, len(parts))
	for i, part := range parts {
		out[i] = string(part)
	}
	return out
}

func codeList(items []string) render.HTML {
	nodes := make([]render.HTML, 0, len(items))
	for _, item := range items {
		nodes = append(nodes, ui.Tag(ui.TagConfig{Label: item}))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, nodes...)
}
