package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed carry.js
var carryJS string

// CarryBehaviorName is the runtime module that keeps what the other guarded forms on a page hold
// when a save redraws it.
const CarryBehaviorName = "headless-carry"

var _ = uiregistry.RegisterBehavior(CarryBehaviorName, carryJS,
	uiregistry.Markers("[data-hui-leave-guard]"), uiregistry.Requires(LeaveGuardBehaviorName))
