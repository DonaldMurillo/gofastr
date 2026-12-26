package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var tabsJS = behaviorsFS.MustString("tabs.js")

// TabsBehaviorName is the module that binds the tab strips' keyboard contract.
const TabsBehaviorName = "headless-tabs"

var _ = uiregistry.RegisterBehavior(TabsBehaviorName, tabsJS,
	uiregistry.Markers("[data-hui-tabs]"))
