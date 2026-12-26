package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var wizardJS = behaviorsFS.MustString("wizard.js")

// WizardBehaviorName is the runtime module that binds the step wizard's data-hui-* hooks on the island path.
const WizardBehaviorName = "headless-wizard"

var _ = uiregistry.RegisterBehavior(WizardBehaviorName, wizardJS,
	uiregistry.Markers("[data-hui-step-wizard]"))
