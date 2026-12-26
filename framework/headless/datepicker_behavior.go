package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var datepickerJS = behaviorsFS.MustString("datepicker.js")

// DatePickerBehaviorName is the runtime module that binds the date
// picker's grid keyboard, the pick into the native inputs, and focus
// across a month swap.
const DatePickerBehaviorName = "headless-datepicker"

var _ = uiregistry.RegisterBehavior(DatePickerBehaviorName, datepickerJS,
	uiregistry.Markers("[data-hui-datepicker]"),
	uiregistry.Interactions(
		uiregistry.Interaction{Event: "click", Selector: "[data-hui-date]"},
		uiregistry.Interaction{Event: "click", Selector: "[data-hui-datepicker-nav]"},
	))
