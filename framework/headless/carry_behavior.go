package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed carry.js
var carryJS string

// CarryBehaviorName is the module that keeps what other guarded forms hold when a save redraws the page.
const CarryBehaviorName = "headless-carry"

var _ = uiregistry.RegisterBehavior(CarryBehaviorName, carryJS,
	uiregistry.Markers("[data-hui-leave-guard]"), uiregistry.Requires(LeaveGuardBehaviorName))
