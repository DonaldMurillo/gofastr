package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// MultiSelectBehaviorName is the runtime module that binds the
// multiselect's chips strip, chip remove buttons and click-outside close.
const MultiSelectBehaviorName = "headless-multiselect"

var ensureMultiSelectBehaviorOnce sync.Once

func ensureMultiSelectBehavior() {
	ensureDisclosureBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureMultiSelectBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(MultiSelectBehaviorName, behaviorsFS.MustString("multiselect.js"),
			uiregistry.Markers("[data-hui-multiselect]"), uiregistry.LazyLoad(uiregistry.LazyIdle),
			uiregistry.Requires(DisclosureBehaviorName))
	})
}
