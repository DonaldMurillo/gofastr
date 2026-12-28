package ui

import (
	"context"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// TextAreaConfig configures a TextArea.
type TextAreaConfig struct {
	// Name is the form-field name. Required.
	Name string
	// Label is the accessible label. Required.
	Label       string
	Value       string
	Placeholder string
	// Rows is the initial row count; zero is 3.
	Rows int
	// Autogrow grows the height with the content as it is typed.
	Autogrow bool
	// Dictate enables on-device speech-to-text dictation on the textarea (data-cui-dictate).
	Dictate bool
	// DictateModel overrides the model name in data-cui-dictate="<model>".
	DictateModel string
	// DictateWorker overrides the compute worker in data-cui-dictate-worker.
	DictateWorker string
	// DictateLang sets the language code in data-cui-dictate-lang.
	DictateLang string
	// DictateStatus controls the built-in status pill ("none" or target element id).
	DictateStatus string
	// Monospace draws the text in the mono font token.
	Monospace bool
	// JSON checks the text as JSON in the browser; the server still validates.
	JSON bool
	// Ctx carries the render ID scope and resolves the JSON check's sentence; nil reads English.
	Ctx       context.Context
	Required  bool
	Disabled  bool
	Help      string
	Error     string
	MinLength int
	MaxLength int
	// ID is the control's id; empty derives from Name via Ctx's ID scope.
	ID    string
	Class string
	// ExtraAttrs lands on the <textarea>; keys the component owns are dropped.
	ExtraAttrs html.Attrs
	// LabelHidden hides the label from view but not from assistive tech.
	LabelHidden bool
}

// TextArea renders a labelled multi-line text input.
func TextArea(cfg TextAreaConfig) render.HTML {
	id := fieldID(cfg.Ctx, "TextArea", cfg.Name, cfg.Label, cfg.ID)
	rows := cfg.Rows
	if rows == 0 {
		rows = 3
	}
	extra := html.SafeExtraAttrs(cfg.ExtraAttrs,
		"name", "rows", "placeholder", "disabled", "required", "minlength", "maxlength",
		"aria-invalid", "aria-describedby")
	if extra == nil {
		extra = html.Attrs{}
	}
	if cfg.MinLength > 0 {
		extra["minlength"] = strconv.Itoa(cfg.MinLength)
	}
	if cfg.MaxLength > 0 {
		extra["maxlength"] = strconv.Itoa(cfg.MaxLength)
	}

	control := func(c headless.FieldControl) render.HTML {
		return headless.Own(textAreaStyle.WrapHTML(headless.Textarea(headless.TextareaProps{
			Name:          cfg.Name,
			DescribedBy:   c.DescribedBy,
			Value:         cfg.Value,
			Placeholder:   cfg.Placeholder,
			Rows:          rows,
			Required:      c.Required,
			Disabled:      cfg.Disabled,
			Invalid:       c.Invalid,
			Autogrow:      cfg.Autogrow,
			Dictate:       cfg.Dictate,
			DictateModel:  cfg.DictateModel,
			DictateWorker: cfg.DictateWorker,
			DictateLang:   cfg.DictateLang,
			DictateStatus: cfg.DictateStatus,
			JSON:          jsonSentence(cfg.JSON, cfg.Ctx),
			ID:            c.ID,
			Extra:         extra,
		}, textAreaClasses.get())))
	}
	class := labelHiddenClass(cfg.LabelHidden, cfg.Class)
	if cfg.Monospace {
		class = strings.TrimSpace("fui-textarea--mono " + class)
	}
	return formFieldStyle.WrapHTML(headless.Field(headless.FieldProps{
		Label:    cfg.Label,
		For:      id,
		Hint:     cfg.Help,
		Error:    cfg.Error,
		Required: cfg.Required,
		Parts:    rootClassParts(class),
	}, fieldClasses.get(), control))
}

func jsonSentence(on bool, ctx context.Context) string {
	if !on {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return i18nui.TextAreaInvalidJSON.Text(ctx)
}

var textAreaStyle = registry.LazyStyle{Name: "ui-textarea", CSS: textAreaCSS}

func textAreaCSS(theme style.Theme) string {
	return style.TextControlCSS(".fui-textarea", theme) + staticCSS("textArea.css")
}
