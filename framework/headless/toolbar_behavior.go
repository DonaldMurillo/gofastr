package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed toolbar.js
var toolbarJS string

// ToolbarBehaviorName is the module that moves overflowing toolbar items into
// the toolbar's disclosure panel when the bar narrows, and restores them as it
// widens.
const ToolbarBehaviorName = "headless-toolbar"

var _ = uiregistry.RegisterBehavior(ToolbarBehaviorName, toolbarJS,
	uiregistry.Markers("[data-hui-toolbar-overflow]"),
	uiregistry.Requires(DisclosureBehaviorName))
