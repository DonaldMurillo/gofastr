package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// CarryBehaviorName is the module that keeps what other guarded forms hold when a save redraws the page.
const CarryBehaviorName = "headless-carry"

var ensureCarryBehaviorOnce sync.Once

func ensureCarryBehavior() {
	ensureLeaveGuardBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureCarryBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(CarryBehaviorName, behaviorsFS.MustString("carry.js"),
			uiregistry.Markers("[data-hui-leave-guard]"), uiregistry.Requires(LeaveGuardBehaviorName))
	})
}
