package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// SortableDragBehaviorName is the runtime module that drags a sortable row by its grip.
const SortableDragBehaviorName = "headless-sortabledrag"

var ensureSortableDragBehaviorOnce sync.Once

func ensureSortableDragBehavior() {
	ensureSortableListBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureSortableDragBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(SortableDragBehaviorName, behaviorsFS.MustString("sortabledrag.js"),
			uiregistry.Markers("[data-hui-sortable]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-sortable-grip]"),
			uiregistry.Requires(SortableListBehaviorName))
	})
}
