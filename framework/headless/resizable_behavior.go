package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed resizable.js
var resizableJS string

// ResizableBehaviorName is the module that drives pointer/touch drag,
// keyboard separator stepping, and width preset buttons for Resizable.
const ResizableBehaviorName = "headless-resizable"

var _ = uiregistry.RegisterBehavior(ResizableBehaviorName, resizableJS,
	uiregistry.Markers("[data-hui-resizable]"))
