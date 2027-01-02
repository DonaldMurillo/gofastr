package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// DisclosureBehaviorName is the runtime module that binds the disclosure hooks.
const DisclosureBehaviorName = "headless-disclosure"

var ensureDisclosureBehaviorOnce sync.Once

func ensureDisclosureBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureDisclosureBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(DisclosureBehaviorName, behaviorsFS.MustString("disclosure.js"),
			uiregistry.Markers("[data-hui-disclosure]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-disclosure-persist]"),
			uiregistry.Requires("overlay"))
	})
}
