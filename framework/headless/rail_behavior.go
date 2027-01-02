package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// RailBehaviorName is the module that marks the rail's active entry and owns the observer the table of contents shares.
const RailBehaviorName = "headless-rail"

var ensureRailBehaviorOnce sync.Once

func ensureRailBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureRailBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(RailBehaviorName, behaviorsFS.MustString("rail.js"),
			uiregistry.Markers("[data-hui-rail]"), uiregistry.LazyLoad(uiregistry.LazyIdle))
	})
}
