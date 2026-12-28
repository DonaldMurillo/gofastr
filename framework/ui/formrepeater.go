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

var formRepeaterClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot: "fui-form-repeater", headless.PartLabel: "fui-visually-hidden",
		headless.PartRepeaterItems: "fui-form-repeater__items", headless.PartRepeaterItem: "fui-form-repeater__item",
		headless.PartRepeaterFields: "fui-form-repeater__item-fields",
		headless.PartActions:        "fui-form-repeater__item-actions",
		headless.PartDismiss:        buttonClassTokens(ButtonDanger, ButtonSizeDefault) + " fui-form-repeater__remove",
		headless.PartRepeaterAdd:    buttonClassTokens(ButtonSecondary, ButtonSizeDefault) + " fui-form-repeater__add",
		headless.PartStatus:         "fui-visually-hidden",
	}
}}

// FormRepeater renders repeating field groups whose Add submits
// <Name>_add=1 and whose Remove submits <Name>_remove=<index>.
func FormRepeater(cfg FormRepeaterConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: FormRepeater requires Name")
	}
	ctx := bgCtx(cfg.Ctx)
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
	classes := formRepeaterClasses.get()
	if cfg.AddIconOnly || cfg.RemoveIconOnly {
		classes = cloneClasses(formRepeaterClasses.get())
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
		Strings:       stringsForReadOnly(ctx),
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

func buildRepeaterButton(fn, label, ariaInit, icon string, iconOnly bool, variant, defaultVariant ButtonVariant, size ButtonSize, rpcPath, signal, class string) (cls, aria string, island headless.Island, content []render.HTML) {
	if variant == "" {
		variant = defaultVariant
	}
	v := buttonVariant(fn, variant)
	checkButtonSize(fn, size)
	aria = ariaInit
	lbl, resolvedIcon := buttonIcon(fn, label, icon, iconOnly, &aria)
	cls = buttonClassTokens(v, size)
	if iconOnly {
		cls += " fui-button--icon-only"
	}
	cls = joinNonEmpty(cls, class)
	if resolvedIcon != "" {
		content = append(content, headless.Own(resolvedIcon))
	}
	if lbl != "" {
		content = append(content, render.Text(lbl))
	}
	if rpcPath != "" {
		island = headless.Island{Endpoint: rpcPath, Signal: signal}
	}
	return cls, aria, island, content
}

// RepeaterAddButton renders a button-styled submit wired to
// headless-collections' add action so callers can place it anywhere inside
// a FormRepeater or Repeater (for example, in Header).
func RepeaterAddButton(cfg RepeaterAddButtonConfig) render.HTML {
	ctx := bgCtx(cfg.Ctx)
	label := orDefaultStr(cfg.Label, stringsForReadOnly(ctx).RepeaterAdd)
	cls, aria, island, content := buildRepeaterButton("RepeaterAddButton", label, "", cfg.Icon, cfg.IconOnly, cfg.Variant, ButtonSecondary, cfg.Size, cfg.RPCPath, cfg.Signal, cfg.Class)
	return buttonStyle.WrapHTML(headless.RepeaterAdd(headless.RepeaterAddProps{
		Name:        cfg.Name,
		ControlName: cfg.ControlName,
		Value:       cfg.Value,
		AriaLabel:   aria,
		Disabled:    cfg.Disabled,
		Action:      cfg.RPCPath,
		Island:      island,
		ExtraAttrs:  headless.Safe(cfg.ExtraAttrs, "class", "type", "name", "value", "disabled", "aria-label"),
		Strings:     stringsForReadOnly(ctx),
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
	ctx := bgCtx(cfg.Ctx)
	label := orDefaultStr(cfg.Label, i18nui.RepeaterRemove.Text(ctx))
	cls, aria, island, content := buildRepeaterButton("RepeaterRemoveButton", label, cfg.Label, cfg.Icon, cfg.IconOnly, cfg.Variant, ButtonGhost, cfg.Size, cfg.RPCPath, cfg.Signal, cfg.Class)
	return buttonStyle.WrapHTML(headless.RepeaterRemove(headless.RepeaterRemoveProps{
		Name:        cfg.Name,
		Index:       cfg.Index,
		ControlName: cfg.ControlName,
		AriaLabel:   aria,
		Disabled:    cfg.Disabled,
		Action:      cfg.RPCPath,
		Island:      island,
		ExtraAttrs:  headless.Safe(cfg.ExtraAttrs, "class", "type", "name", "value", "disabled", "aria-label"),
		Strings:     stringsForReadOnly(ctx),
	}, headless.Classes{headless.PartRoot: cls}, content...))
}

func formRepeaterCSS(_ style.Theme) string {
	return staticCSS("formRepeater.css")
}
