package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// FullscreenBehaviorName is the module that promotes Fullscreen content into
// its top-layer <dialog> and restores it inline on close or Escape.
const FullscreenBehaviorName = "headless-fullscreen"

var ensureFullscreenBehaviorOnce sync.Once

func ensureFullscreenBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureFullscreenBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(FullscreenBehaviorName, behaviorsFS.MustString("fullscreen.js"),
			uiregistry.Markers("[data-hui-fullscreen]"))
	})
}
