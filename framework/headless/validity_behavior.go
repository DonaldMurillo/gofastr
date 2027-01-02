package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// ValidityBehaviorName is the runtime module that copies the browser's
// :user-invalid verdict onto aria-invalid for every Field and Choice.
const ValidityBehaviorName = "headless-validity"

var ensureValidityBehaviorOnce sync.Once

func ensureValidityBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureValidityBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(ValidityBehaviorName, behaviorsFS.MustString("validity.js"),
			uiregistry.Markers("[data-hui-field]", "[data-hui-choice]", "[data-hui-validation-live]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-validation-live]"), uiregistry.RootScoped())
	})
}
