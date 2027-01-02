package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// ResizableBehaviorName is the module that drives pointer/touch drag,
// keyboard separator stepping, and width preset buttons for Resizable.
const ResizableBehaviorName = "headless-resizable"

var ensureResizableBehaviorOnce sync.Once

func ensureResizableBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureResizableBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(ResizableBehaviorName, behaviorsFS.MustString("resizable.js"),
			uiregistry.Markers("[data-hui-resizable]"), uiregistry.LazyLoad(uiregistry.LazyIdle))
	})
}
