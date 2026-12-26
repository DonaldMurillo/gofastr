package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var behaviorJS = behaviorsFS.MustString("behavior.js")

// BehaviorName is the runtime module that binds the data-hui-* hooks.
const BehaviorName = "headless"

var _ = uiregistry.RegisterBehavior(BehaviorName, behaviorJS,
	uiregistry.Markers("[data-hui-reveal]", "[data-hui-color]",
		"[data-hui-form-errors]", "[data-hui-action]", "[data-hui-drop]",
		"[data-hui-system]", "[data-hui-table]", "[data-hui-selection]"),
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
