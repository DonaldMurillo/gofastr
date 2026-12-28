package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// BellBehaviorName is the runtime module that keeps the bell's accessible name
// saying the count its badge shows.
const BellBehaviorName = "headless-bell"

var ensureBellBehaviorOnce sync.Once

func ensureBellBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureBellBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(BellBehaviorName, behaviorsFS.MustString("bell.js"),
			uiregistry.Markers("[data-hui-notification-bell]"))
	})
}
