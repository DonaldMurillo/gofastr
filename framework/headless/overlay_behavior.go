package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed overlay.js
var overlayJS string

// OverlayBehaviorName is the module that drives headless.Overlay dialogs,
// edge drawers, and bottom sheets over the shared runtime overlay primitive.
const OverlayBehaviorName = "headless-overlay"

var _ = uiregistry.RegisterBehavior(OverlayBehaviorName, overlayJS,
	uiregistry.Markers("[data-hui-overlay]"),
	uiregistry.Requires("overlay"))
