package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var resizableJS = behaviorsFS.MustString("resizable.js")

// ResizableBehaviorName is the module that drives pointer/touch drag,
// keyboard separator stepping, and width preset buttons for Resizable.
const ResizableBehaviorName = "headless-resizable"

var _ = uiregistry.RegisterBehavior(ResizableBehaviorName, resizableJS,
	uiregistry.Markers("[data-hui-resizable]"))
