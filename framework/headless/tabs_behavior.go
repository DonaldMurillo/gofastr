package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// TabsBehaviorName is the module that binds the tab strips' keyboard contract.
const TabsBehaviorName = "headless-tabs"

var ensureTabsBehaviorOnce sync.Once

func ensureTabsBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureTabsBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(TabsBehaviorName, behaviorsFS.MustString("tabs.js"),
			uiregistry.Markers("[data-hui-tabs]"), uiregistry.RootScoped())
	})
}
