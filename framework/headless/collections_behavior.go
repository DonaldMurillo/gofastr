package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// CollectionsBehaviorName is the runtime module that binds the tag
// input's and the repeater's hooks.
const CollectionsBehaviorName = "headless-collections"

var ensureCollectionsBehaviorOnce sync.Once

func ensureCollectionsBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureCollectionsBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(CollectionsBehaviorName, behaviorsFS.MustString("collections.js"),
			uiregistry.Markers("[data-hui-tag-input]", "[data-hui-repeater]"))
	})
}
