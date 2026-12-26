package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var uploadJS = behaviorsFS.MustString("upload.js")

// UploadBehaviorName is the module that refuses a file over a field's limit and takes chosen files back.
const UploadBehaviorName = "headless-upload"

var _ = uiregistry.RegisterBehavior(UploadBehaviorName, uploadJS,
	uiregistry.Markers("[data-hui-drop]"))
