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

var tagInputClasses = headless.Classes{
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
		Strings:     StringsFor(cfg.Ctx),
		Ctx:         cfg.Ctx,
	}, tagInputClasses))
}

var tagInputStyle = registry.RegisterStyle("ui-tag-input", tagInputCSS)

func tagInputCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-tag-input"] {
  display: grid;
  gap: var(--spacing-xs, 2px);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__label {
  font-weight: var(--font-weight-medium);
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text, #09090B);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__zone {
  position: relative;
  box-sizing: border-box;
  display: flex;
  flex-wrap: wrap;
  gap: var(--spacing-sm, 4px);
  align-items: center;
  min-block-size: var(--spacing-touch-target, 44px);
  padding-block: var(--spacing-sm, 4px);
  padding-inline: var(--spacing-md, 8px) calc(var(--ui-tag-input-add-size, 28px) + var(--spacing-md, 8px));
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  border-radius: var(--radii-md, 8px);
  background: var(--color-surface, #FFFFFF);
  box-shadow: var(--shadow-xs);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__zone:focus-within {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__list {
  display: contents;
}
[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove] {
  display: inline-flex;
  align-items: center;
  gap: var(--spacing-xs, 2px);
  padding-block: var(--spacing-xs, 2px);
  padding-inline: var(--spacing-md, 8px) var(--spacing-xs, 2px);
  /* A soft secondary chip, the shadcn badge-in-input look: the solid
     primary chip shouted over the value it labels. */
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text, #09090B);
  border-radius: var(--radii-md, 8px);
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-medium);
}
/* Knobs: --ui-tag-input-remove-size (20px) is the chip remove
   button's square; --ui-tag-input-field-min-height (28px) holds the
   inline text field open; --ui-tag-input-add-size (28px) is the Add
   button's square. */
[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove] > button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: var(--ui-tag-input-remove-size, 20px);
  height: var(--ui-tag-input-remove-size, 20px);
  background: transparent;
  border-radius: var(--radii-full, 9999px);
  border: 0;
  color: var(--color-text-muted, #52525B);
  cursor: pointer;
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  line-height: 1;
}
[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove] > button:hover {
  color: var(--color-text, #09090B);
  background: color-mix(in oklab, var(--color-text, #09090B) 8%, transparent);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__field {
  flex: 1 1 8rem;
  min-inline-size: 0;
  border: 0;
  outline: 0;
  background: transparent;
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text, #09090B);
  min-block-size: var(--ui-tag-input-field-min-height, 28px);
  padding: 0;
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__field::placeholder { color: var(--color-text-subtle); }
/* Phones and touch devices keep text-base so iOS does not zoom into the focused control. */
@media (max-width: 767.98px) {
  [data-cui-comp="ui-tag-input"] .fui-tag-input__field { font-size: var(--text-base, 1rem); }
}
@media (pointer: coarse) {
  [data-cui-comp="ui-tag-input"] .fui-tag-input__field { font-size: var(--text-base, 1rem); }
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__add {
  position: absolute;
  inset-inline-end: var(--spacing-sm, 4px);
  inset-block-end: calc((var(--spacing-touch-target, 44px) - var(--ui-tag-input-add-size, 28px) - var(--stroke-thin, 1px) * 2) / 2);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-inline-size: var(--ui-tag-input-add-size, 28px);
  min-block-size: var(--ui-tag-input-add-size, 28px);
  border: 0;
  border-radius: var(--radii-sm, 6px);
  background: transparent;
  font: inherit;
  font-weight: var(--font-weight-medium);
  color: var(--color-text-muted, #52525B);
  cursor: pointer;
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__add:hover {
  color: var(--color-text, #09090B);
  background: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__add:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__help {
  margin: 0;
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text-muted, #52525B);
}
[data-cui-comp="ui-tag-input"].is-disabled .fui-tag-input__zone {
  background: var(--color-surface-soft, #F4F4F5);
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}
[data-cui-comp="ui-tag-input"] .fui-tag-input__field:disabled,
[data-cui-comp="ui-tag-input"] .fui-tag-input__add:disabled,
[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove] > button:disabled {
  cursor: not-allowed;
}
/* Scoped copy of the visually-hidden recipe: the status live region
   must not be seen on a page that loads only this sheet. */
[data-cui-comp="ui-tag-input"] .fui-visually-hidden {
  position: absolute;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
}`
}
