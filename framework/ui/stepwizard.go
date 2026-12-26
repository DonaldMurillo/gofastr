package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// StepWizardStep is one step in the wizard.
type StepWizardStep struct {
	Heading     string // required
	Description string
	Fields      []render.HTML
}

// StepWizardConfig configures a multi-step form wizard.
type StepWizardConfig struct {
	// Steps are the wizard's steps, at least one.
	Steps []StepWizardStep
	// CurrentStep is the 0-indexed step the server is rendering.
	CurrentStep int
	// Action is the form action URL (required).
	Action string
	// Method defaults to "POST".
	Method string
	// HiddenFields carry earlier steps' values forward.
	HiddenFields []render.HTML
	// Errors renders a ValidationSummary above the step's fields that
	// is focused after a failed submit; it needs ID.
	Errors FieldErrors
	// Summary is the summary's sentence for no one field. Default the framework's.
	Summary string
	// FieldLabels, FieldIDs and FieldOrder are passed to the ValidationSummary.
	FieldLabels map[string]string
	FieldIDs    map[string]string
	FieldOrder  []string
	// Island, when set, makes each submit a region update.
	Island headless.Island
	// SPA opts a POST wizard (without Island) into data-cui-spa client-side
	// submission. GET wizards already emit data-cui-spa by default when Island
	// is unset; set NativeSubmit to force a native browser navigation. Setting
	// both SPA and NativeSubmit panics.
	SPA bool
	// NativeSubmit disables automatic data-cui-spa on GET wizards.
	NativeSubmit bool
	// ID is the form's id; required when Errors or Summary is set.
	ID    string
	Class string
	// ExtraAttrs lands on the <form>; class, id, data-cui-*, method and action are dropped.
	ExtraAttrs html.Attrs
	// Ctx is the request context the wizard's words are said in.
	Ctx context.Context
}

var stepWizardClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:     "fui-step-wizard",
		headless.PartSteps:    "fui-step-wizard__indicator",
		headless.PartStep:     "fui-step-wizard__step-dot",
		headless.PartMarker:   "fui-visually-hidden",
		headless.PartStepText: "fui-visually-hidden",
		headless.PartTitle:    "fui-step-wizard__heading",
		headless.PartDesc:     "fui-step-wizard__description",
		headless.PartBody:     "fui-step-wizard__fields",
		headless.PartActions:  "fui-step-wizard__actions",
		headless.PartPrev:     "fui-step-wizard__back",
		headless.PartNext:     "fui-step-wizard__next",
		headless.PartStatus:   "fui-visually-hidden",
	}
}}

func validateStepWizardConfig(cfg StepWizardConfig) {
	if len(cfg.Steps) == 0 {
		panic("ui: StepWizard requires at least one Step")
	}
	if cfg.Action == "" {
		panic("ui: StepWizard requires Action")
	}
	if cfg.CurrentStep < 0 || cfg.CurrentStep >= len(cfg.Steps) {
		panic("ui: StepWizard CurrentStep out of range")
	}
	if cfg.SPA && cfg.NativeSubmit {
		panic("ui: StepWizard cannot set both SPA and NativeSubmit")
	}
}

func stepWizardHiddenFields(cfg StepWizardConfig, method string) []render.HTML {
	if method != "POST" || cfg.Ctx == nil {
		return cfg.HiddenFields
	}
	tok := middleware.TokenFromContext(cfg.Ctx)
	if tok == "" {
		return cfg.HiddenFields
	}
	hidden := make([]render.HTML, 0, len(cfg.HiddenFields)+1)
	hidden = append(hidden, render.HTML(middleware.CSRFHiddenInput(middleware.MaskCSRFToken(tok))))
	return append(hidden, cfg.HiddenFields...)
}

// StepWizard renders a multi-step form whose Back and Continue submit
// wizard_action=back or next; the server re-renders with the new
// CurrentStep. It panics without steps or Action, or on an out-of-range CurrentStep.
func StepWizard(cfg StepWizardConfig) render.HTML {
	validateStepWizardConfig(cfg)

	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	method := cfg.Method
	if method == "" {
		method = "POST"
	}

	steps := make([]headless.WizardStep, len(cfg.Steps))
	for i, st := range cfg.Steps {
		steps[i] = headless.WizardStep{
			Heading:     st.Heading,
			Description: st.Description,
			Fields:      st.Fields,
		}
	}

	var errors render.HTML
	if len(cfg.Errors) > 0 || cfg.Summary != "" {
		errors = formErrorsSummary(ctx, "StepWizard", cfg.ID, cfg.Summary, cfg.Errors, cfg.FieldLabels, cfg.FieldIDs, cfg.FieldOrder)
	}

	parts := headless.Parts{}
	if rootClass := strings.TrimSpace(cfg.Class); rootClass != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": rootClass}}
	}

	spa := (method == "GET" && !cfg.NativeSubmit) || (method == "POST" && cfg.SPA)
	return stepWizardStyle.WrapHTML(headless.StepWizard(headless.StepWizardProps{
		Steps:        steps,
		Current:      cfg.CurrentStep,
		Action:       cfg.Action,
		Method:       cfg.Method,
		HiddenFields: stepWizardHiddenFields(cfg, method),
		Errors:       errors,
		Island:       cfg.Island,
		SPA:          spa,
		ID:           cfg.ID,
		ExtraAttrs:   headless.Safe(cfg.ExtraAttrs, "class", "id", "method", "action"),
		Parts:        parts,
		Strings:      stringsForReadOnly(ctx),
	}, stepWizardClasses.get()))
}

func stepWizardCSS(_ style.Theme) string {
	return staticCSS("stepWizard.css")
}
