package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// NavigationBehaviorName is the module that binds back-to-top, the theme controls and the keyboard shortcuts.
const NavigationBehaviorName = "headless-navigation"

var ensureNavigationBehaviorOnce sync.Once

func ensureNavigationBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureNavigationBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(NavigationBehaviorName, behaviorsFS.MustString("navigation.js"),
			uiregistry.Markers("[data-hui-back-to-top]", "[data-hui-theme-toggle]", "[data-hui-theme-picker]",
				"[data-hui-shortcut-focus]", "[data-hui-shortcut-click]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-back-to-top]", "[data-hui-theme-option]", "[data-hui-theme-pick]"))
	})
}
