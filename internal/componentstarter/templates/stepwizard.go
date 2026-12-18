package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func StepWizard(ctx context.Context, action string, currentStep int, steps []ui.StepWizardStep, hiddenFields []render.HTML, errs ui.FieldErrors) render.HTML {
	return ui.StepWizard(ui.StepWizardConfig{
		ID:           "step-wizard",
		Ctx:          ctx,
		Action:       action,
		CurrentStep:  currentStep,
		Steps:        steps,
		HiddenFields: hiddenFields,
		Errors:       errs,
	})
}
