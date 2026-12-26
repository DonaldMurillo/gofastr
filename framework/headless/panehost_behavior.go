package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var panehostJS = behaviorsFS.MustString("panehost.js")

// PaneHostBehaviorName is the module that binds the pane host's open, close and swap lifecycle, focus, drawer and deep link.
const PaneHostBehaviorName = "headless-panehost"

var _ = uiregistry.RegisterBehavior(PaneHostBehaviorName, panehostJS,
	uiregistry.Markers("[data-hui-panehost]"),
	uiregistry.Requires("overlay"))
