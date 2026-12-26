package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var disclosureJS = behaviorsFS.MustString("disclosure.js")

// DisclosureBehaviorName is the runtime module that binds the disclosure hooks.
const DisclosureBehaviorName = "headless-disclosure"

var _ = uiregistry.RegisterBehavior(DisclosureBehaviorName, disclosureJS,
	uiregistry.Markers("[data-hui-disclosure]"),
	uiregistry.Requires("overlay"))
