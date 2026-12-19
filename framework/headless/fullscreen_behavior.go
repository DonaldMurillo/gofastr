package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed fullscreen.js
var fullscreenJS string

// FullscreenBehaviorName is the module that promotes Fullscreen content into
// its top-layer <dialog> and restores it inline on close or Escape.
const FullscreenBehaviorName = "headless-fullscreen"

var _ = uiregistry.RegisterBehavior(FullscreenBehaviorName, fullscreenJS,
	uiregistry.Markers("[data-hui-fullscreen]"))
