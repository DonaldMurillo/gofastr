package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// ToolbarBehaviorName is the module that moves overflowing toolbar items into
// the toolbar's disclosure panel when the bar narrows, and restores them as it
// widens.
const ToolbarBehaviorName = "headless-toolbar"

var ensureToolbarBehaviorOnce sync.Once

func ensureToolbarBehavior() {
	ensureDisclosureBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureToolbarBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(ToolbarBehaviorName, behaviorsFS.MustString("toolbar.js"),
			uiregistry.Markers("[data-hui-toolbar-overflow]"), uiregistry.LazyLoad(uiregistry.LazyIdle),
			uiregistry.Requires(DisclosureBehaviorName))
	})
}
