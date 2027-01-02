package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// ReadyBehaviorName is the module that fetches, while the page is idle, what its forms need.
const ReadyBehaviorName = "headless-ready"

var ensureReadyBehaviorOnce sync.Once

func ensureReadyBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureReadyBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(ReadyBehaviorName, behaviorsFS.MustString("ready.js"),
			uiregistry.Markers("[data-cui-spa]", "[data-cui-confirm]", "[data-hui-leave-guard]"), uiregistry.LazyLoad(uiregistry.LazyIdle),
			uiregistry.LoadIdle())
	})
}
