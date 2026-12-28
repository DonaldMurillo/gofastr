package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// MenuBehaviorName is the module that binds the menu's hooks and its keyboard contract.
const MenuBehaviorName = "headless-menu"

var ensureMenuBehaviorOnce sync.Once

func ensureMenuBehavior() {
	ensureDisclosureBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureMenuBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(MenuBehaviorName, behaviorsFS.MustString("menu.js"),
			uiregistry.Markers("[data-hui-menu]", "[data-hui-menu-trigger]"),
			uiregistry.Requires(DisclosureBehaviorName, "widgets"))
	})
}
