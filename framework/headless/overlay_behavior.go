package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// OverlayBehaviorName is the module that drives headless.Overlay dialogs,
// edge drawers, and bottom sheets over the shared runtime overlay primitive.
const OverlayBehaviorName = "headless-overlay"

var ensureOverlayBehaviorOnce sync.Once

func ensureOverlayBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureOverlayBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(OverlayBehaviorName, behaviorsFS.MustString("overlay.js"),
			uiregistry.Markers("[data-hui-overlay]"),
			uiregistry.Requires("overlay"))
	})
}
