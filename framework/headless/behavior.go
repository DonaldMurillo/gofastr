package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// BehaviorName is the runtime module that binds the data-hui-* hooks.
const BehaviorName = "headless"

var ensureBehaviorOnce sync.Once

func ensureBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(BehaviorName, behaviorsFS.MustString("behavior.js"),
			uiregistry.Markers("[data-hui-reveal]", "[data-hui-color]",
				"[data-hui-form-errors]", "[data-hui-action]", "[data-hui-drop]",
				"[data-hui-system]", "[data-hui-table]", "[data-hui-selection]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-form-errors]"),
			uiregistry.Interactions(
				uiregistry.Interaction{
					Event:    "click",
					Selector: "[data-hui-table-sort]",
				},
				uiregistry.Interaction{
					Event:    "click",
					Selector: "[data-hui-page]",
				},
			),
			uiregistry.Requires("action"))
	})
}
