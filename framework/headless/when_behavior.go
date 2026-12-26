package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var whenJS = behaviorsFS.MustString("when.js")

// WhenBehaviorName is the runtime module that binds ConditionalField's
// data-hui-when regions.
const WhenBehaviorName = "headless-when"

var _ = uiregistry.RegisterBehavior(WhenBehaviorName, whenJS,
	uiregistry.Markers("[data-hui-when]"))
