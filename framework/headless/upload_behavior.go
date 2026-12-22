package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed upload.js
var uploadJS string

// UploadBehaviorName is the runtime module that refuses a file over a
// field's limit as it is chosen and takes chosen files back.
const UploadBehaviorName = "headless-upload"

var _ = uiregistry.RegisterBehavior(UploadBehaviorName, uploadJS,
	uiregistry.Markers("[data-hui-drop-max]", "[data-hui-drop-clear]"))
