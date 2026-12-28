package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// WizardBehaviorName is the runtime module that binds the step wizard's data-hui-* hooks on the island path.
const WizardBehaviorName = "headless-wizard"

var ensureWizardBehaviorOnce sync.Once

func ensureWizardBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureWizardBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(WizardBehaviorName, behaviorsFS.MustString("wizard.js"),
			uiregistry.Markers("[data-hui-step-wizard]"))
	})
}
