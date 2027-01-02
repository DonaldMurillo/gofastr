package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// SidebarBehaviorName is the module that binds the sidebar's collapse state and its collapse and group toggles.
const SidebarBehaviorName = "headless-sidebar"

var ensureSidebarBehaviorOnce sync.Once

func ensureSidebarBehavior() {
	ensureDisclosureBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureSidebarBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(SidebarBehaviorName, behaviorsFS.MustString("sidebar.js"),
			uiregistry.Markers("[data-hui-sidebar]", "[data-hui-sidebar-group-toggle]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-sidebar-storage]"),
			uiregistry.Requires("widgets"))
	})
}
