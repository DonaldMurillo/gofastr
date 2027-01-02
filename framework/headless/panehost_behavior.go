package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// PaneHostBehaviorName is the module that binds the pane host's open, close and swap lifecycle, focus, drawer and deep link.
const PaneHostBehaviorName = "headless-panehost"

var ensurePaneHostBehaviorOnce sync.Once

func ensurePaneHostBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensurePaneHostBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(PaneHostBehaviorName, behaviorsFS.MustString("panehost.js"),
			uiregistry.Markers("[data-hui-panehost]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-pane-deeplink]", "[data-hui-pane-open]"),
			uiregistry.Requires("overlay"))
	})
}
