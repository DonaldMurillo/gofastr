package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var fullscreenJS = behaviorsFS.MustString("fullscreen.js")

// FullscreenBehaviorName is the module that promotes Fullscreen content into
// its top-layer <dialog> and restores it inline on close or Escape.
const FullscreenBehaviorName = "headless-fullscreen"

var _ = uiregistry.RegisterBehavior(FullscreenBehaviorName, fullscreenJS,
	uiregistry.Markers("[data-hui-fullscreen]"))
