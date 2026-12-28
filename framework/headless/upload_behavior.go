package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// UploadBehaviorName is the module that refuses a file over a field's limit and takes chosen files back.
const UploadBehaviorName = "headless-upload"

var ensureUploadBehaviorOnce sync.Once

func ensureUploadBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadBehaviorName, behaviorsFS.MustString("upload.js"),
			uiregistry.Markers("[data-hui-drop]"))
	})
}
