package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var carryJS = behaviorsFS.MustString("carry.js")

// CarryBehaviorName is the module that keeps what other guarded forms hold when a save redraws the page.
const CarryBehaviorName = "headless-carry"

var _ = uiregistry.RegisterBehavior(CarryBehaviorName, carryJS,
	uiregistry.Markers("[data-hui-leave-guard]"), uiregistry.Requires(LeaveGuardBehaviorName))
