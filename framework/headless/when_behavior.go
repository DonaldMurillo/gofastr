package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// WhenBehaviorName is the runtime module that binds ConditionalField's
// data-hui-when regions.
const WhenBehaviorName = "headless-when"

var ensureWhenBehaviorOnce sync.Once

func ensureWhenBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureWhenBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(WhenBehaviorName, behaviorsFS.MustString("when.js"),
			uiregistry.Markers("[data-hui-when]"), uiregistry.LazyLoad(uiregistry.LazyIdle), uiregistry.RootScoped())
	})
}
