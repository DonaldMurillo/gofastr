package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// DatePickerBehaviorName is the runtime module that binds the date
// picker's grid keyboard, the pick into the native inputs, and focus
// across a month swap.
const DatePickerBehaviorName = "headless-datepicker"

var ensureDatePickerBehaviorOnce sync.Once

func ensureDatePickerBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureDatePickerBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(DatePickerBehaviorName, behaviorsFS.MustString("datepicker.js"),
			uiregistry.Markers("[data-hui-datepicker]"),
			uiregistry.Interactions(
				uiregistry.Interaction{Event: "click", Selector: "[data-hui-date]"},
				uiregistry.Interaction{Event: "click", Selector: "[data-hui-datepicker-nav]"},
			))
	})
}
