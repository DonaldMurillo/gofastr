package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var copyJS = behaviorsFS.MustString("copy.js")

// CopyBehaviorName is the runtime module that binds the copy control's
// data-hui-copy* hooks.
const CopyBehaviorName = "headless-copy"

var _ = uiregistry.RegisterBehavior(CopyBehaviorName, copyJS,
	uiregistry.Markers("[data-hui-copy]"))
