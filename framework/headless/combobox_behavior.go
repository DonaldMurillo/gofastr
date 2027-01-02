package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// ComboboxBehaviorName is the runtime module that binds the combobox's
// hooks and owns its keyboard contract.
const ComboboxBehaviorName = "headless-combobox"

var ensureComboboxBehaviorOnce sync.Once

func ensureComboboxBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureComboboxBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(ComboboxBehaviorName, behaviorsFS.MustString("combobox.js"),
			uiregistry.Markers("[data-hui-combobox-input]"), uiregistry.LazyLoad(uiregistry.LazyEager, "[data-hui-combobox-pick]"))
	})
}
