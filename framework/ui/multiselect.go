package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// MultiSelectOption is one checkbox option.
type MultiSelectOption = headless.MultiSelectOption

// MultiSelectConfig configures one multiselect.
type MultiSelectConfig struct {
	// Name, shared by every checkbox, Label and Options are required.
	Name  string
	Label string
	// Placeholder is shown when nothing is picked; it defaults to the
	// localized "Choose…".
	Placeholder string
	Options     []MultiSelectOption
	// Open renders the disclosure expanded.
	Open bool

	ID    string
	Class string
	// ExtraAttrs forwards attributes to the wrapper; keys the component
	// owns are dropped.
	ExtraAttrs html.Attrs

	Ctx context.Context
}

// MultiSelect renders a checkbox group in a disclosure, with a chips
// strip the module rebuilds from the checkboxes.
func MultiSelect(cfg MultiSelectConfig) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:             "fui-multiselect",
		headless.PartMultiSelectChips: "fui-multiselect__chips",
		headless.PartSummary:          "fui-multiselect__summary",
		headless.PartPanel:            "fui-multiselect__panel",
		headless.PartMultiSelectGroup: "fui-multiselect__group",
		headless.PartMultiSelectRow:   "fui-multiselect__row",
		headless.PartControl:          "fui-multiselect__check",
		headless.PartLabel:            "fui-multiselect__row-label",
	}
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	out := headless.MultiSelect(headless.MultiSelectProps{
		Name:        cfg.Name,
		Label:       cfg.Label,
		Options:     cfg.Options,
		Open:        cfg.Open,
		Placeholder: cfg.Placeholder,
		ID:          cfg.ID,
		ExtraAttrs:  headless.Safe(cfg.ExtraAttrs, "class", "id"),
		Strings:     stringsForReadOnly(cfg.Ctx),
		Ctx:         cfg.Ctx,
	}, classes)
	return multiselectStyle.WrapHTML(out)
}

var multiselectStyle = registry.LazyStyle{Name: "ui-multiselect", CSS: multiselectCSS}

func multiselectCSS(_ style.Theme) string {
	return staticCSS("multiselect.css")
}
