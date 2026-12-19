package ui

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// FormRepeaterConfig configures a dynamic repeating field group.
type FormRepeaterConfig struct {
	// ID is the caller's; empty derives one from Name within Ctx's scope.
	ID string
	// Name prefixes the add and remove submit names. Required.
	Name string

	// Items holds each row's rendered fields.
	Items [][]render.HTML

	// MinItems is the row count below which Remove is disabled.
	MinItems int

	// MaxItems is the row count at which Add is disabled; zero is unlimited.
	MaxItems    int
	AddLabel    string
	RemoveLabel string
	// AddIcon / RemoveIcon draw a registered icon inside the built-in Add
	// or Remove button; AddIconOnly / RemoveIconOnly hide the visible text
	// while keeping the accessible aria-label.
	AddIcon        string
	AddIconOnly    bool
	RemoveIcon     string
	RemoveIconOnly bool
	// Header is optional markup rendered inside the repeater above the
	// items list (for example, a group title with a custom-placed
	// RepeaterAddButton when HideAdd is true).
	Header render.HTML
	// HideAdd and HideRemove suppress the built-in Add / per-row Remove
	// buttons so callers can place RepeaterAddButton / RepeaterRemoveButton
	// anywhere inside the repeater while keeping focus-restore and Enter-key
	// behavior.
	HideAdd    bool
	HideRemove bool
	Class      string
	ExtraAttrs html.Attrs

	// Ctx resolves the default labels; nil reads English.
	Ctx context.Context
}

var formRepeaterClasses = headless.Classes{
	headless.PartRoot:           "fui-form-repeater",
	headless.PartLabel:          "fui-visually-hidden",
	headless.PartRepeaterItems:  "fui-form-repeater__items",
	headless.PartRepeaterItem:   "fui-form-repeater__item",
	headless.PartRepeaterFields: "fui-form-repeater__item-fields",
	headless.PartActions:        "fui-form-repeater__item-actions",
	headless.PartDismiss:        buttonClassTokens(ButtonDanger, ButtonSizeDefault) + " fui-form-repeater__remove",
	headless.PartRepeaterAdd:    buttonClassTokens(ButtonSecondary, ButtonSizeDefault) + " fui-form-repeater__add",
	headless.PartStatus:         "fui-visually-hidden",
}

// FormRepeater renders repeating field groups whose Add submits
// <Name>_add=1 and whose Remove submits <Name>_remove=<index>.
func FormRepeater(cfg FormRepeaterConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: FormRepeater requires Name")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.MaxItems > 0 && cfg.MinItems > cfg.MaxItems {
		panic("ui: FormRepeater MinItems (" + strconv.Itoa(cfg.MinItems) +
			") must not exceed MaxItems (" + strconv.Itoa(cfg.MaxItems) + ")")
	}

	items := make([]headless.RepeaterItem, len(cfg.Items))
	for i, fields := range cfg.Items {
		items[i] = headless.RepeaterItem{Fields: fields}
	}

	addLabel := cfg.AddLabel
	if addLabel == "" {
		addLabel = i18nui.RepeaterAdd.Text(ctx)
	}
	removeLabel := cfg.RemoveLabel
	if removeLabel == "" {
		removeLabel = i18nui.RepeaterRemove.Text(ctx)
	}
	addContent := repeaterButtonContent("FormRepeater", addLabel, cfg.AddIcon, cfg.AddIconOnly)
	removeContent := repeaterButtonContent("FormRepeater", removeLabel, cfg.RemoveIcon, cfg.RemoveIconOnly)

	parts := headless.Parts{}
	if cfg.Class != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": cfg.Class}}
	}
	classes := formRepeaterClasses
	if cfg.AddIconOnly || cfg.RemoveIconOnly {
		classes = cloneClasses(formRepeaterClasses)
		if cfg.AddIconOnly {
			classes[headless.PartRepeaterAdd] += " fui-button--icon-only"
		}
		if cfg.RemoveIconOnly {
			classes[headless.PartDismiss] += " fui-button--icon-only"
		}
	}

	return formRepeaterStyle.WrapHTML(headless.Repeater(headless.RepeaterProps{
		Name:          cfg.Name,
		Items:         items,
		MinItems:      cfg.MinItems,
		MaxItems:      cfg.MaxItems,
		AddLabel:      cfg.AddLabel,
		RemoveLabel:   cfg.RemoveLabel,
		AddContent:    addContent,
		RemoveContent: removeContent,
		Header:        cfg.Header,
		HideAdd:       cfg.HideAdd,
		HideRemove:    cfg.HideRemove,
		AddName:       cfg.Name + "_add",
		AddValue:      "1",
		RemoveName:    cfg.Name + "_remove",
		ID:            scopedControlID(cfg.Ctx, cfg.ID, cfg.Name, "-items"),
		ExtraAttrs:    headless.Safe(cfg.ExtraAttrs, "class", "id", "role", "aria-label", "aria-live"),
		Parts:         parts,
		Strings:       StringsFor(ctx),
	}, classes))
}

func repeaterButtonContent(comp, label, iconName string, iconOnly bool) render.HTML {
	if iconName == "" && !iconOnly {
		return ""
	}
	aria := ""
	lbl, icon := buttonIcon(comp, label, iconName, iconOnly, &aria)
	if icon == "" {
		return ""
	}
	if lbl == "" {
		return headless.Own(icon)
	}
	return headless.Own(render.Join(icon, html.Span(html.TextConfig{}, render.Text(lbl))))
}

func cloneClasses(in headless.Classes) headless.Classes {
	out := make(headless.Classes, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// RepeaterAddButtonConfig configures a custom-placed Add button for a
// FormRepeater or Repeater using HideAdd: true.
type RepeaterAddButtonConfig struct {
	Name        string
	Label       string
	ControlName string
	Value       string
	Icon        string
	IconOnly    bool
	Variant     ButtonVariant
	Size        ButtonSize
	Disabled    bool
	RPCPath     string
	Signal      string
	Class       string
	ExtraAttrs  html.Attrs
	Ctx         context.Context
}

// RepeaterAddButton renders a button-styled submit wired to
// headless-collections' add action so callers can place it anywhere inside
// a FormRepeater or Repeater (for example, in Header).
func RepeaterAddButton(cfg RepeaterAddButtonConfig) render.HTML {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	label := cfg.Label
	if label == "" {
		label = StringsFor(ctx).RepeaterAdd
	}
	v := cfg.Variant
	if v == "" {
		v = ButtonSecondary
	}
	v = buttonVariant("RepeaterAddButton", v)
	checkButtonSize("RepeaterAddButton", cfg.Size)
	aria := ""
	lbl, icon := buttonIcon("RepeaterAddButton", label, cfg.Icon, cfg.IconOnly, &aria)
	cls := buttonClassTokens(v, cfg.Size)
	if cfg.IconOnly {
		cls += " fui-button--icon-only"
	}
	cls = joinNonEmpty(cls, cfg.Class)
	var content []render.HTML
	if icon != "" {
		content = append(content, headless.Own(icon))
	}
	if lbl != "" {
		content = append(content, render.Text(lbl))
	}
	var island headless.Island
	if cfg.RPCPath != "" {
		island = headless.Island{Endpoint: cfg.RPCPath, Signal: cfg.Signal}
	}
	return buttonStyle.WrapHTML(headless.RepeaterAdd(headless.RepeaterAddProps{
		Name:        cfg.Name,
		ControlName: cfg.ControlName,
		Value:       cfg.Value,
		AriaLabel:   aria,
		Disabled:    cfg.Disabled,
		Action:      cfg.RPCPath,
		Island:      island,
		ExtraAttrs:  headless.Safe(cfg.ExtraAttrs, "class", "type", "name", "value", "disabled", "aria-label"),
		Strings:     StringsFor(ctx),
	}, headless.Classes{headless.PartRoot: cls}, content...))
}

// RepeaterRemoveButtonConfig configures a custom-placed per-row Remove
// button for a FormRepeater or Repeater using HideRemove: true.
type RepeaterRemoveButtonConfig struct {
	Name        string
	Index       int
	Label       string
	ControlName string
	Icon        string
	IconOnly    bool
	Variant     ButtonVariant
	Size        ButtonSize
	Disabled    bool
	RPCPath     string
	Signal      string
	Class       string
	ExtraAttrs  html.Attrs
	Ctx         context.Context
}

// RepeaterRemoveButton renders a button-styled submit wired to
// headless-collections' remove action for row Index so callers can place
// it anywhere inside a repeater row.
func RepeaterRemoveButton(cfg RepeaterRemoveButtonConfig) render.HTML {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	v := cfg.Variant
	if v == "" {
		v = ButtonGhost
	}
	v = buttonVariant("RepeaterRemoveButton", v)
	checkButtonSize("RepeaterRemoveButton", cfg.Size)
	label := cfg.Label
	if label == "" {
		label = i18nui.RepeaterRemove.Text(ctx)
	}
	aria := cfg.Label
	lbl, icon := buttonIcon("RepeaterRemoveButton", label, cfg.Icon, cfg.IconOnly, &aria)
	cls := buttonClassTokens(v, cfg.Size)
	if cfg.IconOnly {
		cls += " fui-button--icon-only"
	}
	cls = joinNonEmpty(cls, cfg.Class)
	var content []render.HTML
	if icon != "" {
		content = append(content, headless.Own(icon))
	}
	if lbl != "" {
		content = append(content, render.Text(lbl))
	}
	var island headless.Island
	if cfg.RPCPath != "" {
		island = headless.Island{Endpoint: cfg.RPCPath, Signal: cfg.Signal}
	}
	return buttonStyle.WrapHTML(headless.RepeaterRemove(headless.RepeaterRemoveProps{
		Name:        cfg.Name,
		Index:       cfg.Index,
		ControlName: cfg.ControlName,
		AriaLabel:   aria,
		Disabled:    cfg.Disabled,
		Action:      cfg.RPCPath,
		Island:      island,
		ExtraAttrs:  headless.Safe(cfg.ExtraAttrs, "class", "type", "name", "value", "disabled", "aria-label"),
		Strings:     StringsFor(ctx),
	}, headless.Classes{headless.PartRoot: cls}, content...))
}

func formRepeaterCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-form-repeater"] {
  display: grid;
  gap: var(--spacing-md);
}
[data-cui-comp="ui-form-repeater"] .fui-form-repeater__items {
  display: grid;
  gap: var(--spacing-md);
  list-style: none;
  margin: 0;
  padding: 0;
}
[data-cui-comp="ui-form-repeater"] .fui-form-repeater__item {
  display: grid;
  gap: var(--spacing-sm);
  padding: var(--spacing-md);
  border: var(--stroke-thin, 1px) solid var(--color-border);
  border-radius: var(--radii-md);
  background: var(--color-surface);
}
[data-cui-comp="ui-form-repeater"] .fui-form-repeater__item-fields {
  display: grid;
  gap: var(--spacing-sm);
}
[data-cui-comp="ui-form-repeater"] .fui-form-repeater__item-actions {
  display: flex;
  justify-content: flex-end;
}
[data-cui-comp="ui-form-repeater"] .fui-form-repeater__add {
  justify-self: start;
}
/* Scoped copy of the visually-hidden recipe: the group label and the
   status live region must not be seen on a page that loads only this
   sheet. */
[data-cui-comp="ui-form-repeater"] .fui-visually-hidden {
  position: absolute;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
}
`
}
