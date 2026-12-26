package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var tooltipJS = behaviorsFS.MustString("tooltip.js")

// TooltipBehaviorName is the runtime module that raises a Tooltip's pop
// into the top layer and makes it hoverable and dismissable.
const TooltipBehaviorName = "headless-tooltip"

var _ = uiregistry.RegisterBehavior(TooltipBehaviorName, tooltipJS,
	uiregistry.Markers("[data-hui-tooltip]"))
