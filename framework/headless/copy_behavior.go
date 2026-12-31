package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// CopyBehaviorName is the runtime module that binds the copy control's
// data-hui-copy* hooks.
const CopyBehaviorName = "headless-copy"

var ensureCopyBehaviorOnce sync.Once

func ensureCopyBehavior() {
	ensureFeedbackBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureCopyBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(CopyBehaviorName, behaviorsFS.MustString("copy.js"),
			uiregistry.Markers("[data-hui-copy]"), uiregistry.RootScoped())
	})
}
