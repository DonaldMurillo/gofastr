package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// TagInputConfig configures a TagInput.
type TagInputConfig struct {
	// Ctx resolves the add and remove names and status lines. Nil
	// means English.
	Ctx context.Context

	// Name, under which every tag submits, and Label are required.
	Name        string
	Label       string
	Values      []string
	Placeholder string
	// MaxLength caps each tag's length; 0 means no cap.
	MaxLength int
	Help      string
	Disabled  bool
	ID        string
	Class     string

	// ExtraAttrs forwards attributes to the root; keys the component
	// owns are dropped.
	ExtraAttrs html.Attrs
}

var tagInputClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:          "fui-tag-input",
		headless.PartLabel:         "fui-tag-input__label",
		headless.PartTagInputZone:  "fui-tag-input__zone",
		headless.PartTagInputList:  "fui-tag-input__list",
		headless.PartTagInputTag:   "fui-tag-input__chip",
		headless.PartDismiss:       "fui-tag-input__chip-remove",
		headless.PartTagInputField: "fui-tag-input__field",
		headless.PartTagInputAdd:   "fui-tag-input__add",
		headless.PartHint:          "fui-tag-input__help",
		headless.PartStatus:        "fui-visually-hidden",
	}
}}

// TagInput renders free-text tags as chips, each with its hidden input
// and a named remove control.
func TagInput(cfg TagInputConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: TagInput requires Name")
	}
	if cfg.Label == "" {
		panic("ui: TagInput requires Label")
	}
	parts := headless.Parts{}
	if rootClass := strings.TrimSpace(modifierClass("is-disabled", cfg.Disabled) +
		" " + cfg.Class); rootClass != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": strings.TrimSpace(rootClass)}}
	}
	return tagInputStyle.WrapHTML(headless.TagInput(headless.TagInputProps{
		Name:        cfg.Name,
		Label:       cfg.Label,
		Values:      cfg.Values,
		Placeholder: cfg.Placeholder,
		MaxLength:   cfg.MaxLength,
		Help:        cfg.Help,
		Disabled:    cfg.Disabled,
		ID:          cfg.ID,
		ExtraAttrs:  headless.Safe(cfg.ExtraAttrs, "class", "id", "role", "aria-label"),
		Parts:       parts,
		Strings:     stringsForReadOnly(cfg.Ctx),
		Ctx:         cfg.Ctx,
	}, tagInputClasses.get()))
}

var tagInputStyle = registry.LazyStyle{Name: "ui-tag-input", CSS: tagInputCSS}

func tagInputCSS(theme style.Theme) string {
	return staticCSS("tagInput.css") + style.TextControlCSS(`[data-cui-comp="ui-tag-input"] .fui-tag-input__field`, theme) + staticCSS("tagInput_2.css")
}
