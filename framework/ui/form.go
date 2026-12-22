package ui

import (
	"context"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// FieldErrors maps field names to messages, as ValidationRegistry.Validate returns.
type FieldErrors map[string]string

// FormConfig wraps a server-rendered <form>.
type FormConfig struct {
	// Action is the form's URL. Required; one the anchor policy refuses panics.
	Action string

	// Method is the native method, "POST" (default) or "GET".
	Method string

	// Errors renders a ValidationSummary above the fields; it requires ID.
	Errors FieldErrors

	// Summary is the summary's sentence that belongs to no one field.
	Summary string

	// FieldLabels, FieldIDs and FieldOrder are passed to the ValidationSummary.
	FieldLabels map[string]string
	FieldIDs    map[string]string
	FieldOrder  []string

	// SubmitLabel is the submit button's label; empty reads "Save".
	SubmitLabel string

	// SubmitVariant defaults to ButtonPrimary. A form that is not the page's
	// main action takes ButtonSecondary.
	SubmitVariant ButtonVariant

	// HideSubmit omits the submit button.
	HideSubmit bool

	// SubmitFullWidth stretches the submit button to the form's width.
	SubmitFullWidth bool

	// Wide lifts the readable-measure cap so a FormFrame inside can split.
	Wide bool

	NoValidate bool

	// Multipart sets enctype="multipart/form-data".
	Multipart bool

	// SPA opts a POST form into data-cui-spa client-side submission
	// (no full-page reload). GET forms already emit data-cui-spa by
	// default; set NativeSubmit to opt a GET form back into a full
	// browser navigation. Setting both SPA and NativeSubmit panics.
	SPA bool

	// NativeSubmit disables automatic data-cui-spa on GET forms so the
	// browser performs a native document navigation on submit.
	NativeSubmit bool

	// Ctx, on a POST form, stamps the request's masked CSRF token as _csrf.
	Ctx context.Context

	ID    string
	Class string
	// ExtraAttrs lands on the <form>; wiring keys go through the request seam.
	ExtraAttrs html.Attrs

	// LeaveGuard is the sentence asked before unsaved edits are left.
	LeaveGuard string
	// LeaveGuardTitle, LeaveGuardAccept and LeaveGuardCancel word the guard's dialog.
	LeaveGuardTitle  string
	LeaveGuardAccept string
	LeaveGuardCancel string
	// LeaveGuardAnyQuery says that the action or hidden inputs name the record, so what the form holds
	// comes back after another form's save even when the page's query changed.
	LeaveGuardAnyQuery bool
}

// Form renders a <form>: an optional error summary, the fields, a submit button.
func Form(cfg FormConfig, fields ...render.HTML) render.HTML {
	method := validateFormConfig(cfg)
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	body := formBody(method, cfg.Ctx, fields)
	actions := formSubmitAction(ctx, cfg)
	errorsHTML := formErrorsIfAny(ctx, cfg)
	request, plain := splitFormAttrs(cfg.ExtraAttrs)

	return formStyle.WrapHTML(headless.Form(headless.FormProps{
		Action:             cfg.Action,
		Method:             method,
		Errors:             errorsHTML,
		Actions:            actions,
		NoValidate:         cfg.NoValidate,
		Multipart:          cfg.Multipart,
		SPA:                formShouldSPA(method, cfg, request),
		LeaveGuard:         cfg.LeaveGuard,
		LeaveGuardTitle:    cfg.LeaveGuardTitle,
		LeaveGuardAccept:   cfg.LeaveGuardAccept,
		LeaveGuardCancel:   cfg.LeaveGuardCancel,
		LeaveGuardAnyQuery: cfg.LeaveGuardAnyQuery,
		Request:            request,
		ID:                 cfg.ID,
		ExtraAttrs:         plain,
		Parts:              rootClassParts(formRootClass(cfg)),
	}, formClasses, body...))
}

func validateFormConfig(cfg FormConfig) string {
	if cfg.Action == "" {
		panic("ui: Form requires Action")
	}
	method := cfg.Method
	if method == "" {
		method = "POST"
	}
	if method != "GET" && method != "POST" {
		panic("ui: Form Method must be GET or POST, got " + method)
	}
	if cfg.SPA && cfg.NativeSubmit {
		panic("ui: Form cannot set both SPA and NativeSubmit")
	}
	return method
}

func formBody(method string, ctx context.Context, fields []render.HTML) []render.HTML {
	body := make([]render.HTML, 0, len(fields)+1)
	if method == "POST" && ctx != nil {
		if tok := middleware.TokenFromContext(ctx); tok != "" {
			body = append(body, render.HTML(middleware.CSRFHiddenInput(middleware.MaskCSRFToken(tok))))
		}
	}
	return append(body, fields...)
}

func formSubmitAction(ctx context.Context, cfg FormConfig) render.HTML {
	if cfg.HideSubmit {
		return ""
	}
	submitLabel := cfg.SubmitLabel
	if submitLabel == "" {
		submitLabel = i18nui.FormSave.Text(ctx)
	}
	return headless.Own(Button(ButtonConfig{Ctx: ctx, Label: submitLabel, Type: "submit", Variant: cfg.SubmitVariant}))
}

func formErrorsIfAny(ctx context.Context, cfg FormConfig) render.HTML {
	if len(cfg.Errors) == 0 && cfg.Summary == "" {
		return ""
	}
	return formErrorsSummary(ctx, "Form", cfg.ID, cfg.Summary, cfg.Errors, cfg.FieldLabels, cfg.FieldIDs, cfg.FieldOrder)
}

func formRootClass(cfg FormConfig) string {
	rootClass := cfg.Class
	if cfg.SubmitFullWidth {
		rootClass = strings.TrimSpace(rootClass + " fui-form--block-actions")
	}
	if cfg.Wide {
		rootClass = strings.TrimSpace(rootClass + " fui-form--wide")
	}
	return rootClass
}

func formShouldSPA(method string, cfg FormConfig, request html.Attrs) bool {
	if _, hasSPA := request["data-cui-spa"]; hasSPA && cfg.NativeSubmit {
		panic("ui: Form cannot set both data-cui-spa and NativeSubmit")
	}
	if _, hasRPC := request["data-cui-rpc"]; hasRPC {
		return false
	}
	if _, hasSPA := request["data-cui-spa"]; hasSPA {
		return false
	}
	return (method == "GET" && !cfg.NativeSubmit) || (method == "POST" && cfg.SPA)
}

func splitFormAttrs(extra html.Attrs) (request, plain html.Attrs) {
	request, plain = html.Attrs{}, html.Attrs{}
	for k, v := range extra {
		lk := strings.ToLower(k)
		if _, dup := request[lk]; dup {
			panic("ui: ExtraAttrs carries " + lk + " under two spellings; one attribute, one spelling")
		}
		if _, dup := plain[lk]; dup {
			panic("ui: ExtraAttrs carries " + lk + " under two spellings; one attribute, one spelling")
		}
		switch {
		case strings.HasPrefix(lk, "data-cui-"), strings.HasPrefix(lk, "data-fui-"), strings.HasPrefix(lk, "data-action-"):
			request[lk] = v
		default:
			plain[lk] = v
		}
	}
	return request, plain
}

// FormFieldFor renders a FormField whose Error is errs[name].
func FormFieldFor(errs FieldErrors, name string, cfg FormFieldConfig) render.HTML {
	if errs != nil {
		if msg, ok := errs[name]; ok {
			cfg.Error = msg
		}
	}
	return FormField(cfg)
}

// ValidationSummaryConfig configures a ValidationSummary.
type ValidationSummaryConfig struct {
	// ID names the summary's root. Required.
	ID     string
	Errors FieldErrors
	// General is a text row, after the field errors, for no one field.
	General string
	// FieldLabels names each field in its row; the field name otherwise.
	FieldLabels map[string]string
	// FieldIDs maps field names to control ids; nil targets the field name.
	FieldIDs map[string]string
	// FieldOrder orders the rows; the rest follow alphabetically.
	FieldOrder []string
	// Live renders the summary shell hidden when Errors is empty so
	// headless-validity populates native client-side constraint errors
	// (required, pattern, min/max, type) immediately while keeping
	// server-rendered errors authoritative.
	Live       bool
	Title      string
	Class      string
	ExtraAttrs html.Attrs
	// Ctx resolves the default title; nil reads English.
	Ctx context.Context
}

func orderedErrorFields(errs FieldErrors, order []string) []string {
	ordered := make([]string, 0, len(errs))
	seen := make(map[string]bool, len(errs))
	for _, name := range order {
		if _, ok := errs[name]; ok && !seen[name] {
			ordered = append(ordered, name)
			seen[name] = true
		}
	}
	leftover := make([]string, 0)
	for name := range errs {
		if !seen[name] {
			leftover = append(leftover, name)
		}
	}
	sort.Strings(leftover)
	return append(ordered, leftover...)
}

func validationSummaryErrors(cfg ValidationSummaryConfig) []headless.FieldError {
	ordered := orderedErrorFields(cfg.Errors, cfg.FieldOrder)
	errs := make([]headless.FieldError, 0, len(ordered)+1)
	for _, field := range ordered {
		label := field
		if l, ok := cfg.FieldLabels[field]; ok {
			label = l
		}
		target := field
		if cfg.FieldIDs != nil {
			target = cfg.FieldIDs[field]
		}
		errs = append(errs, headless.FieldError{For: target, Message: label + ": " + cfg.Errors[field]})
	}
	if cfg.General != "" {
		errs = append(errs, headless.FieldError{Message: cfg.General})
	}
	return errs
}

// ValidationSummary renders a form's errors, each linking to its field.
func ValidationSummary(cfg ValidationSummaryConfig) render.HTML {
	if len(cfg.Errors) == 0 && cfg.General == "" && !cfg.Live {
		return ""
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	titleText := cfg.Title
	if titleText == "" {
		titleText = i18nui.ValidationSummaryTitle.Text(ctx)
	}
	return validationSummaryStyle.WrapHTML(headless.ValidationSummary(headless.ValidationSummaryProps{
		Title:   titleText,
		Level:   2,
		Errors:  validationSummaryErrors(cfg),
		Live:    cfg.Live,
		ID:      cfg.ID,
		Strings: StringsFor(ctx),
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs,
			"role", "tabindex", "aria-labelledby", "hidden"),
	}, withRootClass(validationSummaryClasses, cfg.Class)))
}

var validationSummaryStyle = registry.RegisterStyle("ui-validation-summary", validationSummaryCSS)

func validationSummaryCSS(_ style.Theme) string {
	return `.fui-validation-summary {
  display: grid;
  gap: var(--spacing-sm, 4px);
  padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px);
  /* The destructive-alert shape Banner uses: the danger hue tints the
     hairline and the title, with no side stripe. */
  border: var(--stroke-thin, 1px) solid color-mix(in oklab, var(--color-danger, #B91C1C) 35%, var(--color-border, #E4E4E7));
  border-radius: var(--radii-lg, 10px);
  background: var(--color-surface, #FFFFFF);
}
.fui-validation-summary[hidden] {
  display: none;
}
.fui-validation-summary:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
.fui-validation-summary__title {
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-semibold);
  margin: 0;
  color: var(--color-danger, #B91C1C);
}
.fui-validation-summary__list {
  margin: 0;
  padding-inline-start: var(--spacing-lg, 16px);
  list-style: disc;
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text, #09090B);
}
.fui-validation-summary__list a {
  display: inline-flex;
  align-items: center;
  min-block-size: var(--ui-validation-summary-link-min-height, 24px);
  color: var(--color-danger, #B91C1C);
  text-decoration: underline;
}
.fui-validation-summary__list a:hover {
  color: var(--color-text, #09090B);
}`
}

// formErrorsSummary renders the ValidationSummary Form and StepWizard share
// when they carry errors or a summary. It panics when id is empty: the
// summary's id derives from it, and two summaries on one page would share
// one title id. component names the caller in that panic.
func formErrorsSummary(ctx context.Context, component, id, summary string, errs FieldErrors, fieldLabels, fieldIDs map[string]string, fieldOrder []string) render.HTML {
	if id == "" {
		panic("ui: " + component + " rendering Errors requires ID — the summary's id is derived from it (" + component + "Config.ID + \"-errors\"), and two summaries on one page would share one title id")
	}
	general := summary
	if general == "" {
		general = i18nui.FormErrorsSummary.Text(ctx)
	}
	return headless.Own(ValidationSummary(ValidationSummaryConfig{
		ID:          id + "-errors",
		Errors:      errs,
		General:     general,
		FieldLabels: fieldLabels,
		FieldIDs:    fieldIDs,
		FieldOrder:  fieldOrder,
		Title:       i18nui.FormHasErrors.Text(ctx),
		Ctx:         ctx,
	}))
}
