package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed ready.js
var readyJS string

// ReadyBehaviorName is the runtime module that fetches, while the page is
// idle, what its forms need to be sent, asked about and guarded.
const ReadyBehaviorName = "headless-ready"

var _ = uiregistry.RegisterBehavior(ReadyBehaviorName, readyJS,
	uiregistry.Markers("[data-cui-spa]", "[data-cui-confirm]", "[data-hui-leave-guard]"),
	uiregistry.LoadIdle())
