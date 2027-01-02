package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// ControlsBehaviorName is the runtime module that binds the counter,
// number input, slider and range slider hooks.
const ControlsBehaviorName = "headless-controls"

var ensureControlsBehaviorOnce sync.Once

func ensureControlsBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureControlsBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(ControlsBehaviorName, behaviorsFS.MustString("controls.js"),
			uiregistry.Markers("[data-hui-counter-value]", "[data-hui-counter-animate]", "[data-hui-number-input-decrement]",
				"[data-hui-slider-output]", "[data-hui-range-slider]", "[data-hui-json]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-counter-animate]"), uiregistry.RootScoped())
	})
}
