package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// NumbersBehaviorName is the runtime module that writes a number-mode
// signal (data-cui-signal-mode="number") in the hydration root's or page's locale.
const NumbersBehaviorName = "headless-numbers"

var ensureNumbersBehaviorOnce sync.Once

func ensureNumbersBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureNumbersBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(NumbersBehaviorName, behaviorsFS.MustString("numbers.js"),
			uiregistry.Markers(`[data-cui-signal-mode="number"]`), uiregistry.RootScoped())
	})
}
