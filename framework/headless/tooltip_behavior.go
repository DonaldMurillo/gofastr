package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// TooltipBehaviorName is the runtime module that raises a Tooltip's pop
// into the top layer and makes it hoverable and dismissable.
const TooltipBehaviorName = "headless-tooltip"

var ensureTooltipBehaviorOnce sync.Once

func ensureTooltipBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureTooltipBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(TooltipBehaviorName, behaviorsFS.MustString("tooltip.js"),
			uiregistry.Markers("[data-hui-tooltip]"))
	})
}
