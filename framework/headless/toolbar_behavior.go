package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var toolbarJS = behaviorsFS.MustString("toolbar.js")

// ToolbarBehaviorName is the module that moves overflowing toolbar items into
// the toolbar's disclosure panel when the bar narrows, and restores them as it
// widens.
const ToolbarBehaviorName = "headless-toolbar"

var _ = uiregistry.RegisterBehavior(ToolbarBehaviorName, toolbarJS,
	uiregistry.Markers("[data-hui-toolbar-overflow]"),
	uiregistry.Requires(DisclosureBehaviorName))
