package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var readyJS = behaviorsFS.MustString("ready.js")

// ReadyBehaviorName is the module that fetches, while the page is idle, what its forms need.
const ReadyBehaviorName = "headless-ready"

var _ = uiregistry.RegisterBehavior(ReadyBehaviorName, readyJS,
	uiregistry.Markers("[data-cui-spa]", "[data-cui-confirm]", "[data-hui-leave-guard]"),
	uiregistry.LoadIdle())
